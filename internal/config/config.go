package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	DefaultPort          = 9000
	DefaultDiscoveryPort = 9999
	DefaultDataDir       = "./data"
	DefaultUIAddr        = "127.0.0.1:8080"
)

// DataDirs holds the resolved directory and metadata file paths under --data-dir.
type DataDirs struct {
	Root        string
	Shared      string
	Downloads   string
	Outbox      string
	Locks       string
	History     string
	HistoryFile string
	RuntimeFile string
	// SettingsFile keeps what must survive a restart: peer ID, name, ghost mode.
	SettingsFile string
	// IdentityFile holds the device's private key, encrypted to the Windows account.
	IdentityFile string
	// TrustedFile lists the devices the user has paired with.
	TrustedFile string
}

// NewDataDirs resolves the standard LANShare directory layout rooted at root.
func NewDataDirs(root string) (DataDirs, error) {
	trimmed := strings.TrimSpace(root)
	if trimmed == "" {
		return DataDirs{}, errors.New("data-dir must not be empty")
	}
	absRoot, err := filepath.Abs(trimmed)
	if err != nil {
		return DataDirs{}, fmt.Errorf("resolve data-dir %q: %w", root, err)
	}
	historyDir := filepath.Join(absRoot, "history")
	return DataDirs{
		Root:         absRoot,
		Shared:       filepath.Join(absRoot, "shared"),
		Downloads:    filepath.Join(absRoot, "downloads"),
		Outbox:       filepath.Join(absRoot, "outbox"),
		Locks:        filepath.Join(absRoot, ".locks"),
		History:      historyDir,
		HistoryFile:  filepath.Join(historyDir, "history.jsonl"),
		RuntimeFile:  filepath.Join(absRoot, "runtime.json"),
		SettingsFile: filepath.Join(absRoot, "settings.json"),
		IdentityFile: filepath.Join(absRoot, "identity.key"),
		TrustedFile:  filepath.Join(absRoot, "trusted.json"),
	}, nil
}

// Ensure creates the root and {shared, downloads, outbox, .locks, history} directories if missing.
func (d DataDirs) Ensure() error {
	if d.Root == "" {
		return errors.New("data dirs not initialized")
	}
	dirs := []string{d.Root, d.Shared, d.Downloads, d.Outbox, d.Locks, d.History}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create directory %q: %w", dir, err)
		}
	}
	return nil
}

// Config holds parsed and validated CLI options for lanshare.
type Config struct {
	Port          int
	DiscoveryPort int
	Peers         []string
	DataDir       string
	Name          string
	// NameExplicit is true when --name was passed; it then beats a saved name.
	NameExplicit bool
	UIAddr       string
	Worker       bool
	// Tray runs LANShare as a desktop app: tray icon, notifications, page opened in the browser.
	Tray bool
	Dirs DataDirs
}

// stringSliceFlag implements flag.Value for repeatable flags like --peer.
type stringSliceFlag []string

func (s *stringSliceFlag) String() string {
	return strings.Join(*s, ",")
}

func (s *stringSliceFlag) Set(value string) error {
	v := strings.TrimSpace(value)
	if v == "" {
		return errors.New("peer value must not be empty")
	}
	*s = append(*s, v)
	return nil
}

// ParseFlags parses CLI arguments into a validated Config.
func ParseFlags(args []string) (Config, error) {
	defaultName, err := os.Hostname()
	if err != nil || strings.TrimSpace(defaultName) == "" {
		defaultName = "lanshare-node"
	}

	fs := flag.NewFlagSet("lanshare", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	var cfg Config
	var peers stringSliceFlag

	fs.IntVar(&cfg.Port, "port", DefaultPort, "TCP control port (0 for ephemeral)")
	fs.IntVar(&cfg.DiscoveryPort, "discovery-port", DefaultDiscoveryPort, "UDP broadcast discovery port (0 to disable)")
	fs.Var(&peers, "peer", "Manual peer ip:port (repeatable)")
	fs.StringVar(&cfg.DataDir, "data-dir", DefaultDataDir, "Root data directory for shared, downloads, outbox, and history")
	fs.StringVar(&cfg.Name, "name", defaultName, "Human-readable peer display name")
	fs.StringVar(&cfg.UIAddr, "ui-addr", DefaultUIAddr, "Local HTTP bind address for Web UI")
	fs.BoolVar(&cfg.Tray, "tray", false, "Open the page and stay in the notification area, as a double-click does")
	fs.BoolVar(&cfg.Worker, "worker", false, "Run in internal child transfer-worker mode")

	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	if fs.NArg() > 0 {
		return Config{}, fmt.Errorf("unexpected positional arguments: %v", fs.Args())
	}

	fs.Visit(func(f *flag.Flag) {
		if f.Name == "name" {
			cfg.NameExplicit = true
		}
	})
	cfg.Peers = append([]string(nil), peers...)
	cfg.Name = strings.TrimSpace(cfg.Name)
	cfg.DataDir = strings.TrimSpace(cfg.DataDir)
	cfg.UIAddr = strings.TrimSpace(cfg.UIAddr)

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}

	if !cfg.Worker {
		dirs, err := NewDataDirs(cfg.DataDir)
		if err != nil {
			return Config{}, err
		}
		cfg.Dirs = dirs
	} else if cfg.DataDir != "" {
		if dirs, err := NewDataDirs(cfg.DataDir); err == nil {
			cfg.Dirs = dirs
		}
	}

	return cfg, nil
}

// Validate checks port ranges, manual peer addresses, UI address, name, and data-dir.
func (c Config) Validate() error {
	if c.Worker {
		return nil
	}
	if err := validatePort(c.Port, true, "port"); err != nil {
		return err
	}
	if err := validatePort(c.DiscoveryPort, true, "discovery-port"); err != nil {
		return err
	}
	if c.Name == "" {
		return errors.New("name must not be empty")
	}
	if c.DataDir == "" {
		return errors.New("data-dir must not be empty")
	}
	if err := validateHostPort(c.UIAddr, true, "ui-addr"); err != nil {
		return err
	}
	// The web UI has no login; its Host/Origin guard only accepts loopback, so a
	// LAN-facing bind would expose a listener that rejects every request anyway.
	if host, _, _ := net.SplitHostPort(c.UIAddr); !isLoopbackHost(host) {
		return fmt.Errorf("invalid ui-addr %q: host must be loopback (127.0.0.1, ::1 or localhost)", c.UIAddr)
	}
	for _, peer := range c.Peers {
		if err := validateHostPort(peer, false, "peer"); err != nil {
			return err
		}
	}
	return nil
}

func validatePort(port int, allowZero bool, name string) error {
	minPort := 1
	if allowZero {
		minPort = 0
	}
	if port < minPort || port > 65535 {
		return fmt.Errorf("invalid %s %d: must be between %d and 65535", name, port, minPort)
	}
	return nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func validateHostPort(addr string, allowZeroPort bool, field string) error {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid %s %q: %w", field, addr, err)
	}
	if strings.TrimSpace(host) == "" {
		return fmt.Errorf("invalid %s %q: host must not be empty", field, addr)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return fmt.Errorf("invalid %s %q: port must be numeric", field, addr)
	}
	if err := validatePort(port, allowZeroPort, field+" port"); err != nil {
		return err
	}
	return nil
}
