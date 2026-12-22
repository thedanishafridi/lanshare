package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"lanshare/internal/model"
	"lanshare/internal/progress"
	"lanshare/internal/protocol"
	"lanshare/internal/security"
	"lanshare/internal/storage"
)

type nodeWebBackend struct {
	node *Node
}

func (b *nodeWebBackend) StateSnapshot(ctx context.Context) protocol.StateResponse {
	rt := b.node.RuntimeInfo()
	self := b.node.NodeInfo()
	history, _ := b.node.History().List(ctx)
	if history == nil {
		history = []model.HistoryRecord{}
	}
	var pairing *model.Pairing
	if sup := b.node.Supervisor(); sup != nil {
		pairing = sup.PairingSnapshot()
	}
	return protocol.StateResponse{
		PeerID:        rt.PeerID,
		Name:          rt.Name,
		PID:           os.Getpid(),
		PPID:          os.Getppid(),
		TCPPort:       rt.TCPPort,
		DiscoveryPort: rt.UDPPort,
		UIAddr:        rt.UIAddr,
		Peers:         b.node.peers(),
		Trusted:       b.node.trust.List(),
		Pairing:       pairing,
		Phones:        b.node.phoneState(),
		Offers:        b.node.Store().OffersSnapshot(),
		Transfers:     b.node.Store().TransfersSnapshot(),
		History:       history,
		NameIsDefault: self.NameIsDefault,
		Ghost:         self.Ghost,
	}
}

func (b *nodeWebBackend) UpdateNode(name *string, ghost *bool) (protocol.NodeResponse, error) {
	return b.node.update(name, ghost)
}

func (b *nodeWebBackend) PeersSnapshot() []model.Peer {
	return b.node.peers()
}

func (b *nodeWebBackend) AddManualPeer(addr, name string) (model.Peer, error) {
	disc := b.node.Discovery()
	if disc == nil {
		return model.Peer{}, errors.New("discovery service not started")
	}
	rec, err := disc.RegisterManualPeer(addr, name)
	if err != nil {
		return model.Peer{}, err
	}
	return rec.Peer, nil
}

func (b *nodeWebBackend) ListPeerFiles(ctx context.Context, peerID string) (protocol.PeerFilesResponse, error) {
	peerAddr, resolvedID, resolvedName, err := b.resolvePeerTarget(peerID, "")
	if err != nil {
		return protocol.PeerFilesResponse{}, err
	}
	resp, err := b.node.ListPeerFiles(ctx, peerAddr)
	if err != nil {
		return protocol.PeerFilesResponse{}, err
	}
	if resp.PeerID == "" {
		resp.PeerID = resolvedID
	}
	if resp.PeerName == "" {
		resp.PeerName = resolvedName
	}
	return protocol.PeerFilesResponse(resp), nil
}

func (b *nodeWebBackend) OffersSnapshot() []model.IncomingOffer {
	return b.node.Store().OffersSnapshot()
}

func (b *nodeWebBackend) AcceptOffer(ctx context.Context, transferID string) (model.IncomingOffer, error) {
	return b.node.AcceptOffer(ctx, transferID)
}

func (b *nodeWebBackend) RejectOffer(transferID, reason string) (model.IncomingOffer, error) {
	return b.node.RejectOffer(transferID, reason)
}

func (b *nodeWebBackend) StartPull(ctx context.Context, peerID, peerAddr, relPath string) (model.TransferJob, error) {
	addr, id, name, err := b.resolvePeerTarget(peerID, peerAddr)
	if err != nil {
		return model.TransferJob{}, err
	}
	job, _, err := b.node.StartPull(ctx, addr, id, name, relPath)
	return job, err
}

func (b *nodeWebBackend) StartPush(ctx context.Context, peerID, peerAddr, stagedRelPath string) (model.TransferJob, error) {
	addr, id, name, err := b.resolvePeerTarget(peerID, peerAddr)
	if err != nil {
		return model.TransferJob{}, err
	}
	job, doneCh, err := b.node.StartPush(ctx, addr, id, name, stagedRelPath)
	if err != nil {
		return model.TransferJob{}, err
	}
	if stagedPath, resolveErr := security.ResolveSafeFilePath(b.OutboxDir(), stagedRelPath); resolveErr == nil && doneCh != nil {
		go func() {
			<-doneCh
			rmCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = storage.RetrySharingViolation(rmCtx, func() error {
				rmErr := os.Remove(stagedPath)
				if os.IsNotExist(rmErr) {
					return nil
				}
				return rmErr
			})
		}()
	}
	return job, nil
}

func (b *nodeWebBackend) CancelTransfer(transferID string) (model.TransferJob, bool) {
	job, exists := b.node.Store().GetTransfer(transferID)
	exit, cancelled := b.node.CancelTransfer(transferID)
	if cancelled && exit.Err != nil {
		b.node.logger.Warn("cancel: worker did not exit cleanly", "transfer_id", transferID, "pid", exit.PID, "err", exit.Err)
	}
	if !exists && !cancelled {
		return model.TransferJob{}, false
	}
	if updated, ok := b.node.Store().GetTransfer(transferID); ok {
		job = updated
	}
	return job, true
}

func (b *nodeWebBackend) ListHistory(ctx context.Context) ([]model.HistoryRecord, error) {
	recs, err := b.node.History().List(ctx)
	if err != nil {
		return nil, err
	}
	if recs == nil {
		return []model.HistoryRecord{}, nil
	}
	return recs, nil
}

func (b *nodeWebBackend) Broker() *progress.Broker {
	return b.node.Broker()
}

func (b *nodeWebBackend) OutboxDir() string {
	return b.node.Config().Dirs.Outbox
}

func (b *nodeWebBackend) resolvePeerTarget(peerID, peerAddr string) (addr, id, name string, err error) {
	if peerID != "" {
		if rec, ok := b.node.Store().GetPeer(peerID); ok {
			return rec.Peer.Addr(), rec.Peer.ID, rec.Peer.Name, nil
		}
	}
	if peerAddr != "" {
		if rec, ok := b.node.Store().FindPeerByAddr(peerAddr); ok {
			return peerAddr, rec.Peer.ID, rec.Peer.Name, nil
		}
		return strings.TrimSpace(peerAddr), peerID, peerAddr, nil
	}
	return "", "", "", fmt.Errorf("peer %q not found", peerID)
}
