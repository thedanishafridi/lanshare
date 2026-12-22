// Package phone lets a phone's browser on the same network exchange files with this
// device. It has its own listener and its own few routes: nothing of the control UI can be
// reached through it. The link is plain HTTP, because phone browsers refuse a certificate
// they don't know.
package phone

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"lanshare/internal/model"
	"lanshare/internal/protocol"
	"lanshare/internal/qr"
	"lanshare/internal/transfer"
)

const (
	inviteTTL  = 2 * time.Minute
	askTTL     = time.Minute
	sessionTTL = 10 * time.Minute // without a request
	sweepEvery = 10 * time.Second
	maxPhones  = 8

	// Wrong codes allowed before the invite is withdrawn.
	maxWrongCodes = 10
)

var (
	// ErrGhost reports that ghost mode keeps phones out.
	ErrGhost = errors.New("ghost mode is on")
	// ErrNoNetwork reports that this device has no address a phone could open.
	ErrNoNetwork = errors.New("this device is not on a network")
	// ErrNotFound reports an unknown phone or request.
	ErrNotFound = errors.New("phone not found")
)

// Upload is a set of files the user agreed to receive.
type Upload = transfer.Upload

// Config wires the gate to the node.
type Config struct {
	// Host is the address to listen on; empty picks the address on the local network.
	Host      string
	Name      func() string // this device's name
	Ghost     func() bool
	SharedDir string
	List      func() ([]protocol.FileMeta, error)
	Offer     func(ctx context.Context, from transfer.UploadSender, files []protocol.BatchFile) (*Upload, error)
	OnChange  func(model.PhoneState)
	Logger    *slog.Logger
}

// Gate is the phone entrance. It listens only while a code is shown or a phone is connected.
type Gate struct {
	cfg Config

	mu       sync.Mutex
	server   *http.Server
	host     string // address and port phones use; other Host headers are refused
	base     context.Context
	stopBase context.CancelFunc
	invite   *invite
	asking   *request
	sessions map[string]*session // by phone ID
}

type invite struct {
	model.PhoneInvite
	code  string
	wrong int
}

type request struct {
	phone  model.Phone
	answer chan bool // buffered; gets at most one value
}

type session struct {
	phone    model.Phone
	token    string
	addr     string
	lastSeen time.Time
	busy     int // requests in progress
	ctx      context.Context
	end      context.CancelFunc
	upload   *Upload
	uploadID string
}

// New returns a closed gate.
func New(cfg Config) *Gate {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Gate{cfg: cfg, sessions: make(map[string]*session)}
}

// State returns what the UI shows.
func (g *Gate) State() model.PhoneState {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.stateLocked()
}

func (g *Gate) stateLocked() model.PhoneState {
	st := model.PhoneState{Phones: []model.Phone{}}
	if g.invite != nil {
		inv := g.invite.PhoneInvite
		st.Invite = &inv
	}
	if g.asking != nil {
		p := g.asking.phone
		st.Asking = &p
	}
	for _, s := range g.sessions {
		st.Phones = append(st.Phones, s.phone)
	}
	sortPhones(st.Phones)
	return st
}

func (g *Gate) changed() {
	if g.cfg.OnChange != nil {
		g.cfg.OnChange(g.State())
	}
}

// Invite shows a new code, opening the entrance if it is closed. An older code stops working.
func (g *Gate) Invite() (model.PhoneState, error) {
	if g.cfg.Ghost() {
		return model.PhoneState{}, ErrGhost
	}
	g.mu.Lock()
	err := g.openLocked()
	if err == nil {
		err = g.inviteLocked()
	}
	st := g.stateLocked()
	g.mu.Unlock()
	if err != nil {
		g.closeIfIdle()
		return model.PhoneState{}, err
	}
	g.changed()
	return st, nil
}

func (g *Gate) inviteLocked() error {
	code := randomCode()
	url := "http://" + g.host + "/#" + code
	c, err := qr.Encode(url)
	if err != nil {
		return err
	}
	g.invite = &invite{code: code, PhoneInvite: model.PhoneInvite{
		URL: url, QRPath: c.Path(), QRSize: qr.Size, ExpiresAt: time.Now().Add(inviteTTL).UTC(),
	}}
	return nil
}

// EndInvite takes the code off the screen. Connected phones stay.
func (g *Gate) EndInvite() {
	g.mu.Lock()
	g.invite = nil
	g.answerLocked(false)
	g.mu.Unlock()
	g.closeIfIdle()
	g.changed()
}

// Answer lets the asking phone in, or refuses it.
func (g *Gate) Answer(id string, allow bool) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.asking == nil || g.asking.phone.ID != id {
		return ErrNotFound
	}
	g.answerLocked(allow)
	return nil
}

func (g *Gate) answerLocked(allow bool) {
	if g.asking == nil {
		return
	}
	select {
	case g.asking.answer <- allow:
	default:
	}
}

// Disconnect ends one phone's session and whatever it is transferring.
func (g *Gate) Disconnect(id string) error {
	g.mu.Lock()
	s := g.sessions[id]
	delete(g.sessions, id)
	g.mu.Unlock()
	if s == nil {
		return ErrNotFound
	}
	s.end()
	g.closeIfIdle()
	g.changed()
	return nil
}

// Close ends every session and stops listening.
func (g *Gate) Close() {
	g.mu.Lock()
	g.invite = nil
	g.answerLocked(false)
	for id, s := range g.sessions {
		s.end()
		delete(g.sessions, id)
	}
	g.mu.Unlock()
	g.closeIfIdle()
	g.changed()
}

func (g *Gate) openLocked() error {
	if g.server != nil {
		return nil
	}
	host := g.cfg.Host
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		var err error
		if host, err = localAddress(); err != nil {
			return err
		}
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		return fmt.Errorf("open the phone entrance: %w", err)
	}
	g.base, g.stopBase = context.WithCancel(context.Background())
	base := g.base
	g.host = ln.Addr().String()
	srv := &http.Server{
		Handler:           g.handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    16 << 10,
		BaseContext:       func(net.Listener) context.Context { return base },
		ErrorLog:          slog.NewLogLogger(g.cfg.Logger.Handler(), slog.LevelDebug),
	}
	g.server = srv
	go func() {
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			g.cfg.Logger.Warn("phone entrance stopped", "err", err)
		}
	}()
	go g.sweep(base)
	g.cfg.Logger.Info("phone entrance open", "addr", g.host)
	return nil
}

// closeIfIdle stops listening once no code is shown and nobody is connected or asking.
func (g *Gate) closeIfIdle() {
	g.mu.Lock()
	srv := g.server
	if srv == nil || g.invite != nil || g.asking != nil || len(g.sessions) > 0 {
		g.mu.Unlock()
		return
	}
	g.server = nil
	stop := g.stopBase
	g.mu.Unlock()
	// Shutdown lets a last answer ("not allowed", "disconnected") still reach the phone.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			_ = srv.Close()
		}
		stop()
		g.cfg.Logger.Info("phone entrance closed")
	}()
}

// sweep withdraws old codes and ends sessions whose page has been closed for a while.
func (g *Gate) sweep(ctx context.Context) {
	tick := time.NewTicker(sweepEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			if g.expire(now) {
				g.closeIfIdle()
				g.changed()
			}
		}
	}
}

func (g *Gate) expire(now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	changed := false
	if g.invite != nil && now.After(g.invite.ExpiresAt) {
		g.invite, changed = nil, true
	}
	for id, s := range g.sessions {
		if s.busy == 0 && now.Sub(s.lastSeen) > sessionTTL {
			s.end()
			delete(g.sessions, id)
			changed = true
		}
	}
	return changed
}

// join spends the code and waits for the person at this device to answer.
func (g *Gate) join(ctx context.Context, code, name, addr string) (*session, error) {
	g.mu.Lock()
	inv := g.invite
	if inv == nil || time.Now().After(inv.ExpiresAt) {
		g.mu.Unlock()
		return nil, errCodeOld
	}
	if subtle.ConstantTimeCompare([]byte(code), []byte(inv.code)) != 1 {
		if inv.wrong++; inv.wrong >= maxWrongCodes {
			g.invite = nil
			g.cfg.Logger.Warn("phone code withdrawn after wrong guesses", "addr", addr)
		}
		g.mu.Unlock()
		return nil, errCodeOld
	}
	if g.asking != nil || len(g.sessions) >= maxPhones {
		g.mu.Unlock()
		return nil, errBusy
	}
	req := &request{answer: make(chan bool, 1), phone: model.Phone{ID: randomCode(), Name: name}}
	g.invite, g.asking = nil, req
	g.mu.Unlock()
	g.changed()

	allowed := false
	timeout := time.NewTimer(askTTL)
	defer timeout.Stop()
	select {
	case allowed = <-req.answer:
	case <-timeout.C:
	case <-ctx.Done():
	}

	g.mu.Lock()
	g.asking = nil
	var s *session
	if allowed && ctx.Err() == nil && !g.cfg.Ghost() {
		req.phone.ConnectedAt = time.Now().UTC()
		s = &session{phone: req.phone, token: randomCode(), addr: addr, lastSeen: time.Now()}
		s.ctx, s.end = context.WithCancel(g.base)
		g.sessions[s.phone.ID] = s
	}
	g.mu.Unlock()
	g.closeIfIdle()
	g.changed()
	if s == nil {
		return nil, errDeclined
	}
	return s, nil
}

// find returns the session of a cookie and marks it in use until done is called.
func (g *Gate) find(token string) (s *session, done func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, c := range g.sessions {
		if subtle.ConstantTimeCompare([]byte(token), []byte(c.token)) == 1 {
			s = c
		}
	}
	if s == nil {
		return nil, nil
	}
	s.lastSeen = time.Now()
	s.busy++
	return s, func() {
		g.mu.Lock()
		s.busy--
		s.lastSeen = time.Now()
		g.mu.Unlock()
	}
}

func randomCode() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // never fails; it ends the program instead
	return base64.RawURLEncoding.EncodeToString(b)
}

// localAddress is the IPv4 address this device uses on its network. Dialling UDP picks the
// route without sending anything.
func localAddress() (string, error) {
	if conn, err := net.Dial("udp4", "192.0.2.1:9"); err == nil {
		defer func() { _ = conn.Close() }()
		if a, ok := conn.LocalAddr().(*net.UDPAddr); ok && usable(a.IP) {
			return a.IP.String(), nil
		}
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return "", err
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && usable(n.IP) {
			return n.IP.String(), nil
		}
	}
	return "", ErrNoNetwork
}

func usable(ip net.IP) bool {
	return ip.To4() != nil && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !ip.IsUnspecified()
}

// phoneName turns a browser's User-Agent into a name a person recognises.
func phoneName(ua string) string {
	switch {
	case strings.Contains(ua, "iPhone"):
		return "iPhone"
	case strings.Contains(ua, "iPad"):
		return "iPad"
	case strings.Contains(ua, "Android"):
		// "(Linux; Android 14; Pixel 8)"; newer browsers send only "K" for the model.
		_, rest, _ := strings.Cut(ua, "Android")
		rest, _, _ = strings.Cut(rest, ")")
		if parts := strings.Split(rest, ";"); len(parts) > 1 {
			model, _, _ := strings.Cut(strings.TrimSpace(parts[len(parts)-1]), " Build/")
			if len(model) > 2 && len(model) <= 32 && !strings.ContainsFunc(model, notPlain) {
				return model
			}
		}
		return "Android phone"
	case strings.Contains(ua, "Windows"), strings.Contains(ua, "Macintosh"), strings.Contains(ua, "Linux"):
		return "A computer's browser"
	}
	return "A phone"
}

func notPlain(r rune) bool { return r < ' ' || r > '~' }
