package app

import (
	"context"
	"fmt"

	"lanshare/internal/config"
	"lanshare/internal/model"
	"lanshare/internal/protocol"
	"lanshare/internal/transfer"
)

// maxConcurrentProbes bounds the dials made to announce a rename to known peers.
const maxConcurrentProbes = 8

// loadIdentity reads settings.json and resolves this run's peer ID and name:
// --name, else the saved name, else the hostname already in cfg.
func loadIdentity(cfg *config.Config, optsPeerID string) (saved config.Settings, peerID string, nameIsDefault bool, err error) {
	path := cfg.Dirs.SettingsFile
	saved, err = config.LoadSettings(path)
	if err != nil {
		return saved, "", false, err
	}

	peerID = optsPeerID
	if peerID == "" && saved.PeerID != "" {
		if !model.IsValidUUIDv4(saved.PeerID) {
			return saved, "", false, fmt.Errorf("corrupt settings file %q: peer_id is not a UUIDv4", path)
		}
		peerID = saved.PeerID
	}
	if peerID == "" {
		if peerID, err = model.NewUUID(); err != nil {
			return saved, "", false, fmt.Errorf("generate node peer_id: %w", err)
		}
	}

	if !cfg.NameExplicit && saved.Name != "" {
		name, err := config.ValidateName(saved.Name)
		if err != nil {
			return saved, "", false, fmt.Errorf("corrupt settings file %q: %w", path, err)
		}
		cfg.Name = name
	}
	return saved, peerID, !cfg.NameExplicit && saved.Name == "", nil
}

// NodeInfo returns the current name and ghost mode.
func (n *Node) NodeInfo() protocol.NodeResponse {
	n.mu.Lock()
	defer n.mu.Unlock()
	return protocol.NodeResponse{Name: n.cfg.Name, NameIsDefault: n.nameIsDefault, Ghost: n.ghost}
}

// SetName renames the node, persisting the name and announcing it without a restart.
func (n *Node) SetName(name string) error {
	_, err := n.update(&name, nil)
	return err
}

// SetGhost turns ghost mode on or off and persists it. While on, no beacons are sent
// and every inbound control connection is closed; outbound requests still work.
func (n *Node) SetGhost(on bool) error {
	_, err := n.update(nil, &on)
	return err
}

// update validates, persists and then applies a change; nil fields stay as they are.
func (n *Node) update(name *string, ghost *bool) (protocol.NodeResponse, error) {
	var clean string
	if name != nil {
		var err error
		if clean, err = config.ValidateName(*name); err != nil {
			return protocol.NodeResponse{}, err
		}
	}

	n.settingsMu.Lock()
	defer n.settingsMu.Unlock()

	next := n.saved
	if name != nil {
		next.Name = clean
	}
	if ghost != nil {
		next.Ghost = *ghost
	}
	if err := config.SaveSettings(n.cfg.Dirs.SettingsFile, next); err != nil {
		return protocol.NodeResponse{}, err
	}
	n.saved = next

	n.mu.Lock()
	renamed := name != nil && clean != n.cfg.Name
	if name != nil {
		n.cfg.Name = clean
		n.nameIsDefault = false
	}
	if ghost != nil {
		n.ghost = *ghost
	}
	sup, disc, coord := n.supervisor, n.disc, n.coord
	running := disc != nil && !n.stopped
	n.mu.Unlock()

	// Go silent before the new name is applied, and come back only after it.
	if ghost != nil && *ghost {
		if sup != nil {
			sup.SetGhost(true)
		}
		if disc != nil {
			disc.SetGhost(true)
		}
		if g := n.phoneGate(); g != nil {
			g.Close()
		}
	}
	if name != nil {
		if sup != nil {
			sup.SetName(clean)
		}
		if disc != nil {
			disc.SetName(clean)
		}
	}
	if ghost != nil && !*ghost {
		if sup != nil {
			sup.SetGhost(false)
		}
		if disc != nil {
			disc.SetGhost(false)
		}
	}

	info := n.NodeInfo()
	if running {
		if err := n.writeRuntimeFile(); err != nil {
			// The change is already saved and live; only the inspection file is stale.
			n.logger.Warn("runtime.json not updated", "err", err)
		}
		if renamed && !info.Ghost {
			n.probeKnownPeers(coord.Context(), sup)
		}
	}
	n.broker.PublishNode(info)
	if n.opts.OnNode != nil {
		n.opts.OnNode(info)
	}
	return info, nil
}

// probeKnownPeers exchanges HELLO with every known peer in the background, so peers
// that added this node by address learn its new name.
func (n *Node) probeKnownPeers(ctx context.Context, sup *transfer.Supervisor) {
	seen := make(map[string]bool)
	for _, rec := range n.store.PeersSnapshot() {
		if rec.Peer.IP == "" || rec.Peer.Port <= 0 || seen[rec.Peer.Addr()] {
			continue
		}
		addr := rec.Peer.Addr()
		seen[addr] = true
		go func() {
			select {
			case n.probeSlots <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-n.probeSlots }()
			if n.NodeInfo().Ghost {
				return
			}
			if err := sup.ProbePeer(ctx, addr); err != nil {
				n.logger.Debug("rename probe failed", "addr", addr, "err", err)
			}
		}()
	}
}
