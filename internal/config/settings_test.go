package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSettingsRoundTripAndCorruptFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")

	if got, err := LoadSettings(path); err != nil || got != (Settings{}) {
		t.Fatalf("missing file: %+v, %v", got, err)
	}
	want := Settings{PeerID: "2b1f0c9e-6a3d-4c5e-9f10-7a8b9c0d1e2f", Name: "Lab PC", Ghost: true}
	for _, s := range []Settings{{Name: "old"}, want} {
		if err := SaveSettings(path, s); err != nil {
			t.Fatalf("SaveSettings: %v", err)
		}
	}
	if got, err := LoadSettings(path); err != nil || got != want {
		t.Fatalf("round trip: %+v, %v", got, err)
	}
	if left, err := os.ReadDir(filepath.Dir(path)); err != nil || len(left) != 1 {
		t.Fatalf("temp file left behind: %v, %v", left, err)
	}

	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSettings(path); err == nil || !strings.Contains(err.Error(), "settings.json") {
		t.Fatalf("corrupt file error must name the path, got %v", err)
	}
}

func TestParseFlagsRecordsExplicitName(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{{nil, false}, {[]string{"--name", "x"}, true}} {
		cfg, err := ParseFlags(tc.args)
		if err != nil || cfg.NameExplicit != tc.want {
			t.Fatalf("ParseFlags(%v).NameExplicit = %v, %v", tc.args, cfg.NameExplicit, err)
		}
	}
}
