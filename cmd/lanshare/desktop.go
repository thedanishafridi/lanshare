//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"lanshare/internal/app"
	"lanshare/internal/config"
	"lanshare/internal/model"
	"lanshare/internal/protocol"
	"lanshare/internal/tray"
)

// runDesktop is what a double-click gets: no terminal, the page in the browser, an icon in the
// tray. A second double-click only brings the page back.
func runDesktop(ctx context.Context, cfg config.Config, opts app.NodeOptions) error {
	if !tray.Claim(cfg.DataDir) {
		// The first copy may still be starting, before it has a window to ask.
		for range 40 {
			if tray.OpenRunning(cfg.DataDir) {
				return nil
			}
			time.Sleep(250 * time.Millisecond)
		}
		return errors.New("LANShare is already running but isn't answering. End lanshare.exe in Task Manager and try again")
	}
	if err := cfg.Dirs.Ensure(); err != nil {
		return err
	}
	if tray.OwnConsole() {
		if f, err := os.Create(filepath.Join(cfg.Dirs.Root, "lanshare.log")); err == nil {
			defer f.Close()
			opts.Logger = config.NewLoggerWithWriter(f, slog.LevelInfo)
		}
		tray.DropConsole()
	}
	// Nobody is there to pick other ports, so step aside when the usual ones are taken.
	if !free(cfg.UIAddr) {
		cfg.UIAddr = "127.0.0.1:0"
	}
	if cfg.Port != 0 && !free(net.JoinHostPort(opts.TCPListenHost, strconv.Itoa(cfg.Port))) {
		cfg.Port = 0
	}

	ctx, quit := context.WithCancel(ctx)
	defer quit()

	var icon *tray.Tray
	started := make(chan struct{})
	told := sync.Map{}
	opts.OnOffer = func(o model.IncomingOffer) {
		<-started
		if _, seen := told.LoadOrStore(o.TransferID, true); seen || tray.PageInFront() {
			return
		}
		what := o.FileName
		if o.BatchCount > 1 {
			what = fmt.Sprintf("%d files", o.BatchCount)
		}
		icon.Notify(o.SenderName+" wants to send you "+what, "Click to accept or decline")
	}
	opts.OnPairing = func(p model.Pairing) {
		<-started
		if p.Incoming && p.State == model.PairingCompare && !tray.PageInFront() {
			icon.Notify(p.PeerName+" wants to pair with this device", "Click to compare the code")
		}
	}
	asked := sync.Map{}
	opts.OnPhones = func(st model.PhoneState) {
		<-started
		if st.Asking == nil {
			return
		}
		if _, seen := asked.LoadOrStore(st.Asking.ID, true); !seen && !tray.PageInFront() {
			icon.Notify(st.Asking.Name+" wants to connect", "Click to allow it or not")
		}
	}
	opts.OnNode = func(info protocol.NodeResponse) {
		<-started
		icon.Update(info.Name, info.Ghost)
	}

	node, err := app.NewNode(cfg, opts)
	if err != nil {
		return err
	}
	if err := node.Start(ctx); err != nil {
		return err
	}
	open := func() {
		if err := tray.OpenURL("http://" + node.UIAddr()); err != nil {
			opts.Logger.Error("open browser", "err", err)
		}
	}
	info := node.NodeInfo()
	icon, err = tray.Start(tray.Options{
		DataDir: cfg.DataDir,
		Name:    info.Name,
		Ghost:   info.Ghost,
		OnOpen:  open,
		OnGhost: func(on bool) {
			if err := node.SetGhost(on); err != nil {
				opts.Logger.Error("ghost mode", "err", err)
			}
		},
		OnQuit: quit,
	})
	if err != nil {
		return err
	}
	close(started)
	open()

	<-ctx.Done()
	icon.Close()
	return node.Stop()
}

func free(addr string) bool {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return false
	}
	return l.Close() == nil
}
