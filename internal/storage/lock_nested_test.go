//go:build windows

package storage

import (
	"os"
	"path/filepath"
	"testing"
)

// A file that came with its folder must not leave a .locks directory in what the user received.
func TestLockPathForNestedTargetUsesDataDirLocks(t *testing.T) {
	root := t.TempDir()
	locks := filepath.Join(root, LocksDirName)
	if err := os.MkdirAll(locks, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"a.txt", "trip/a.txt", "trip/day1/deep/a.txt"} {
		got := LockPathFor(filepath.Join(root, "downloads", filepath.FromSlash(rel)))
		if filepath.Dir(got) != locks {
			t.Errorf("LockPathFor(%s) = %s, want it in %s", rel, got, locks)
		}
	}
}
