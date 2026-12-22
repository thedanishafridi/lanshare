//go:build windows

package secure

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"

	"lanshare/internal/model"
)

// ErrNotTrusted means no paired device has the given fingerprint.
var ErrNotTrusted = errors.New("not a paired device")

// Book is the list of devices the user has paired with. The fingerprint decides everything;
// names and peer IDs are only labels.
type Book struct {
	path string
	mu   sync.Mutex
	list []model.TrustedDevice
}

// OpenBook reads the list at path. An empty path keeps the list in memory only.
func OpenBook(path string) (*Book, error) {
	b := &Book{path: path}
	if path == "" {
		return b, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return b, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read paired devices: %w", err)
	}
	if err := json.Unmarshal(raw, &b.list); err != nil {
		return nil, fmt.Errorf("corrupt paired devices file %q: %w", path, err)
	}
	for _, d := range b.list {
		if len(d.Fingerprint) != 64 {
			return nil, fmt.Errorf("corrupt paired devices file %q: bad fingerprint for %q", path, d.Name)
		}
	}
	return b, nil
}

// List returns a copy, in the order the devices were paired.
func (b *Book) List() []model.TrustedDevice {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]model.TrustedDevice{}, b.list...)
}

// Get looks a device up by its key.
func (b *Book) Get(fingerprint string) (model.TrustedDevice, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if i := b.find(fingerprint); i >= 0 {
		return b.list[i], true
	}
	return model.TrustedDevice{}, false
}

// ByPeerID finds the paired device that last used peerID, so a send to it can insist on its key.
func (b *Book) ByPeerID(peerID string) (model.TrustedDevice, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, d := range b.list {
		if peerID != "" && d.PeerID == peerID {
			return d, true
		}
	}
	return model.TrustedDevice{}, false
}

// Borrowed reports whether a device that isn't paired uses the name of one that is.
func (b *Book) Borrowed(fingerprint, name string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.find(fingerprint) < 0 && slices.ContainsFunc(b.list, func(d model.TrustedDevice) bool {
		return strings.EqualFold(strings.TrimSpace(d.Name), strings.TrimSpace(name))
	})
}

// Put adds a device or replaces the entry with the same key.
func (b *Book) Put(d model.TrustedDevice) error {
	return b.change(func(list []model.TrustedDevice) ([]model.TrustedDevice, error) {
		if i := find(list, d.Fingerprint); i >= 0 {
			list[i] = d
			return list, nil
		}
		return append(list, d), nil
	})
}

// SetAutoAccept chooses whether files from a device arrive without asking.
func (b *Book) SetAutoAccept(fingerprint string, on bool) error {
	return b.edit(fingerprint, func(d *model.TrustedDevice) { d.AutoAccept = on })
}

// Relabel keeps a paired device's name and peer ID current. It reports whether they changed.
func (b *Book) Relabel(fingerprint, name, peerID string) (bool, error) {
	d, ok := b.Get(fingerprint)
	if !ok || (d.Name == name && d.PeerID == peerID) {
		return false, nil
	}
	return true, b.edit(fingerprint, func(d *model.TrustedDevice) { d.Name, d.PeerID = name, peerID })
}

// Remove forgets a device. It takes effect on its next request.
func (b *Book) Remove(fingerprint string) error {
	return b.change(func(list []model.TrustedDevice) ([]model.TrustedDevice, error) {
		i := find(list, fingerprint)
		if i < 0 {
			return nil, ErrNotTrusted
		}
		return slices.Delete(list, i, i+1), nil
	})
}

func (b *Book) edit(fingerprint string, fn func(*model.TrustedDevice)) error {
	return b.change(func(list []model.TrustedDevice) ([]model.TrustedDevice, error) {
		i := find(list, fingerprint)
		if i < 0 {
			return nil, ErrNotTrusted
		}
		fn(&list[i])
		return list, nil
	})
}

// change saves first and only then takes effect, so the file and memory never disagree.
func (b *Book) change(fn func([]model.TrustedDevice) ([]model.TrustedDevice, error)) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	next, err := fn(slices.Clone(b.list))
	if err != nil {
		return err
	}
	if b.path != "" {
		raw, err := json.MarshalIndent(next, "", "  ")
		if err != nil {
			return err
		}
		tmp := b.path + ".tmp"
		if err := os.WriteFile(tmp, raw, 0o600); err != nil {
			return fmt.Errorf("save paired devices: %w", err)
		}
		if err := os.Rename(tmp, b.path); err != nil {
			return fmt.Errorf("save paired devices: %w", err)
		}
	}
	b.list = next
	return nil
}

func (b *Book) find(fingerprint string) int { return find(b.list, fingerprint) }

func find(list []model.TrustedDevice, fingerprint string) int {
	return slices.IndexFunc(list, func(d model.TrustedDevice) bool {
		return fingerprint != "" && d.Fingerprint == fingerprint
	})
}
