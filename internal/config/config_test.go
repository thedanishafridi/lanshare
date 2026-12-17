package config

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseFlagsDefaults(t *testing.T) {
	cfg, err := ParseFlags(nil)
	if err != nil {
		t.Fatalf("ParseFlags(nil) error: %v", err)
	}
	if cfg.Port != DefaultPort {
		t.Fatalf("Port = %d, want %d", cfg.Port, DefaultPort)
	}
	if cfg.DiscoveryPort != DefaultDiscoveryPort {
		t.Fatalf("DiscoveryPort = %d, want %d", cfg.DiscoveryPort, DefaultDiscoveryPort)
	}
	if cfg.UIAddr != DefaultUIAddr {
		t.Fatalf("UIAddr = %q, want %q", cfg.UIAddr, DefaultUIAddr)
	}
	if cfg.DataDir != DefaultDataDir {
		t.Fatalf("DataDir = %q, want %q", cfg.DataDir, DefaultDataDir)
	}
	if cfg.Name == "" {
		t.Fatal("expected non-empty default Name")
	}
	if cfg.Worker {
		t.Fatal("expected Worker to default to false")
	}
	if len(cfg.Peers) != 0 {
		t.Fatalf("expected 0 default peers, got %v", cfg.Peers)
	}
}

func TestParseFlagsCustomAndRepeatablePeers(t *testing.T) {
	tmp := t.TempDir()
	args := []string{
		"--port", "9100",
		"--discovery-port", "9998",
		"--peer", "192.168.1.10:9000",
		"--peer", "192.168.1.20:9001",
		"--data-dir", tmp,
		"--name", "Alice-PC",
		"--ui-addr", "127.0.0.1:8081",
	}

	cfg, err := ParseFlags(args)
	if err != nil {
		t.Fatalf("ParseFlags() unexpected error: %v", err)
	}
	if cfg.Port != 9100 || cfg.DiscoveryPort != 9998 {
		t.Fatalf("unexpected ports: port=%d discovery=%d", cfg.Port, cfg.DiscoveryPort)
	}
	if cfg.Name != "Alice-PC" || cfg.UIAddr != "127.0.0.1:8081" {
		t.Fatalf("unexpected name/ui-addr: name=%q ui=%q", cfg.Name, cfg.UIAddr)
	}
	if len(cfg.Peers) != 2 || cfg.Peers[0] != "192.168.1.10:9000" || cfg.Peers[1] != "192.168.1.20:9001" {
		t.Fatalf("unexpected peers: %v", cfg.Peers)
	}

	if err := cfg.Dirs.Ensure(); err != nil {
		t.Fatalf("DataDirs.Ensure() error: %v", err)
	}
	if want := filepath.Join(cfg.Dirs.Root, ".locks"); cfg.Dirs.Locks != want {
		t.Fatalf("Locks = %q, want %q", cfg.Dirs.Locks, want)
	}
	for _, dir := range []string{cfg.Dirs.Shared, cfg.Dirs.Downloads, cfg.Dirs.Outbox, cfg.Dirs.Locks, cfg.Dirs.History} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("expected directory %q to exist: %v", dir, err)
		}
		if !info.IsDir() {
			t.Fatalf("expected %q to be a directory", dir)
		}
	}
	if want := filepath.Join(cfg.Dirs.History, "history.jsonl"); cfg.Dirs.HistoryFile != want {
		t.Fatalf("HistoryFile = %q, want %q", cfg.Dirs.HistoryFile, want)
	}
	if want := filepath.Join(cfg.Dirs.Root, "runtime.json"); cfg.Dirs.RuntimeFile != want {
		t.Fatalf("RuntimeFile = %q, want %q", cfg.Dirs.RuntimeFile, want)
	}
}

func TestParseFlagsWorkerMode(t *testing.T) {
	cfg, err := ParseFlags([]string{"--worker"})
	if err != nil {
		t.Fatalf("ParseFlags(--worker) error: %v", err)
	}
	if !cfg.Worker {
		t.Fatal("expected Worker to be true")
	}
}

func TestParseFlagsValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"negative_port", []string{"--port", "-1"}},
		{"port_too_large", []string{"--port", "70000"}},
		{"negative_discovery_port", []string{"--discovery-port", "-5"}},
		{"bad_peer_no_port", []string{"--peer", "192.168.1.5"}},
		{"bad_peer_zero_port", []string{"--peer", "192.168.1.5:0"}},
		{"bad_peer_empty_host", []string{"--peer", ":9000"}},
		{"bad_ui_addr", []string{"--ui-addr", "not-an-addr"}},
		{"ui_addr_all_interfaces", []string{"--ui-addr", "0.0.0.0:8080"}},
		{"ui_addr_lan_ip", []string{"--ui-addr", "192.168.1.5:8080"}},
		{"empty_name", []string{"--name", "   "}},
		{"empty_data_dir", []string{"--data-dir", "  "}},
		{"unexpected_positional", []string{"extra-arg"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseFlags(tc.args); err == nil {
				t.Fatalf("expected error for args %v, got nil", tc.args)
			}
		})
	}
}

func TestNewLoggerIncludesPIDAndPPID(t *testing.T) {
	var buf bytes.Buffer
	logger := NewLoggerWithWriter(&buf, slog.LevelInfo)

	logger.Info("first message", "step", 1)
	logger.Warn("second message", "step", 2)

	wantPID := fmt.Sprintf("pid=%d", os.Getpid())
	wantPPID := fmt.Sprintf("ppid=%d", os.Getppid())

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 log lines, got %d: %q", len(lines), buf.String())
	}
	for i, line := range lines {
		if !strings.Contains(line, wantPID) {
			t.Errorf("line %d missing %s: %q", i, wantPID, line)
		}
		if !strings.Contains(line, wantPPID) {
			t.Errorf("line %d missing %s: %q", i, wantPPID, line)
		}
	}
}
