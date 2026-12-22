//go:build windows

package app

import (
	"context"
	"errors"

	"lanshare/internal/model"
	"lanshare/internal/syncstate"
	"lanshare/internal/transfer"
)

var errNotStarted = errors.New("node not started")

// peers is the peer table with what is known about each device's key.
func (n *Node) peers() []model.Peer {
	list := n.store.ModelPeersSnapshot()
	sup := n.Supervisor()
	if sup == nil {
		return list
	}
	for i := range list {
		key := sup.DeviceAt(list[i].Addr())
		if key == "" {
			continue
		}
		if _, paired := n.trust.Get(key); paired {
			list[i].Fingerprint = key
		}
		list[i].NameBorrowed = n.trust.Borrowed(key, list[i].Name)
	}
	return list
}

func (n *Node) publishPeers() { n.broker.PublishPeers(n.peers()) }

func (n *Node) publishTrust() {
	n.broker.PublishTrusted(n.trust.List())
	n.publishPeers()
}

// checkPairedPeer contacts a device that says it is a paired one, so the peer list can show
// whether it holds the right key.
func (n *Node) checkPairedPeer(ctx context.Context, sup *transfer.Supervisor, rec syncstate.PeerRecord) {
	_, paired := n.trust.ByPeerID(rec.Peer.ID)
	if n.NodeInfo().Ghost || !paired && !n.trust.Borrowed("", rec.Peer.Name) {
		return
	}
	select {
	case n.probeSlots <- struct{}{}:
	case <-ctx.Done():
		return
	}
	defer func() { <-n.probeSlots }()
	if err := sup.ProbePeer(ctx, rec.Peer.Addr()); err != nil {
		n.logger.Debug("paired device check failed", "addr", rec.Peer.Addr(), "err", err)
	}
}

func (b *nodeWebBackend) StartPairing(ctx context.Context, peerID string) (model.Pairing, error) {
	addr, _, _, err := b.resolvePeerTarget(peerID, "")
	if err != nil {
		return model.Pairing{}, err
	}
	sup := b.node.Supervisor()
	if sup == nil {
		return model.Pairing{}, errNotStarted
	}
	return sup.StartPairing(ctx, addr)
}

func (b *nodeWebBackend) AnswerPairing(id string, match bool) error {
	sup := b.node.Supervisor()
	if sup == nil {
		return errNotStarted
	}
	return sup.AnswerPairing(id, match)
}

func (b *nodeWebBackend) SetAutoAccept(fingerprint string, on bool) error {
	if err := b.node.trust.SetAutoAccept(fingerprint, on); err != nil {
		return err
	}
	b.node.publishTrust()
	return nil
}

func (b *nodeWebBackend) RemoveTrusted(fingerprint string) error {
	if err := b.node.trust.Remove(fingerprint); err != nil {
		return err
	}
	b.node.publishTrust()
	return nil
}
