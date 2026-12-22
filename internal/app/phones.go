package app

import (
	"lanshare/internal/model"
	"lanshare/internal/phone"
	"lanshare/internal/transfer"
)

// newPhoneGate builds the phone entrance; it stays closed until the user asks for a code.
func (n *Node) newPhoneGate(sup *transfer.Supervisor) *phone.Gate {
	return phone.New(phone.Config{
		Host:      n.opts.TCPListenHost,
		Name:      func() string { return n.NodeInfo().Name },
		Ghost:     func() bool { return n.NodeInfo().Ghost },
		SharedDir: n.cfg.Dirs.Shared,
		List:      n.indexer.List,
		Offer:     sup.OfferUpload,
		Logger:    n.logger,
		OnChange: func(st model.PhoneState) {
			n.broker.PublishPhones(st)
			if n.opts.OnPhones != nil {
				n.opts.OnPhones(st)
			}
		},
	})
}

func (n *Node) phoneGate() *phone.Gate {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.phones
}

func (n *Node) phoneState() model.PhoneState {
	if g := n.phoneGate(); g != nil {
		return g.State()
	}
	return model.PhoneState{Phones: []model.Phone{}}
}

func (b *nodeWebBackend) InvitePhone() (model.PhoneState, error) {
	g := b.node.phoneGate()
	if g == nil {
		return model.PhoneState{}, errNotStarted
	}
	return g.Invite()
}

func (b *nodeWebBackend) EndPhoneInvite() {
	if g := b.node.phoneGate(); g != nil {
		g.EndInvite()
	}
}

func (b *nodeWebBackend) AnswerPhone(id string, allow bool) error {
	g := b.node.phoneGate()
	if g == nil {
		return errNotStarted
	}
	return g.Answer(id, allow)
}

func (b *nodeWebBackend) DisconnectPhone(id string) error {
	g := b.node.phoneGate()
	if g == nil {
		return errNotStarted
	}
	return g.Disconnect(id)
}
