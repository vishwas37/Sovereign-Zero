package cluster

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/vishwas37/Sovereign-Zero/ledger"
)

// Inspect challenges an individual node. A fresh signed local reading can
// still be behind the cluster, especially during an election or partition.
func (c Config) Inspect(ctx context.Context, id uint64) (Status, error) {
	var s Status
	if id < 1 || id > Count {
		return s, errors.New("invalid node")
	}
	n, err := c.Genesis.Open()
	if err != nil {
		return s, err
	}
	var nonce [24]byte
	rand.Read(nonce[:])
	challenge := hex.EncodeToString(nonce[:])
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	data, err := c.request(ctx, id, "/status?challenge="+challenge, nil)
	if err != nil {
		return s, err
	}
	p, err := c.open(n.ID(), "status", data)
	if err != nil {
		return s, err
	}
	if p.Sender != id || json.Unmarshal(p.Data, &s) != nil || s.ID != id || s.Challenge != challenge || s.Chain != n.ID() {
		return Status{}, errors.New("invalid status")
	}
	// A signed status can still contain an invalid tip. Never pass arbitrary
	// voter strings to observers that expect a SHA3-384 identifier.
	if len(s.Tip) != 96 || s.Leader > Count {
		return Status{}, errors.New("invalid status fields")
	}
	if _, err := hex.DecodeString(s.Tip); err != nil {
		return Status{}, errors.New("invalid status tip")
	}
	if c.Distributed() && (s.Slot == 0 || s.Leader != coordinator(s.Slot)) {
		return Status{}, errors.New("inconsistent coordinator report")
	}
	return s, nil
}

func (c Config) Replay(ctx context.Context, s Status) (*ledger.Network, error) {
	return c.ReplayWith(ctx, s, nil)
}

// ReplayWith visits verified blocks in order. Discard all results if the
// replay fails, including when the final hash differs from the signed tip.
func (c Config) ReplayWith(ctx context.Context, s Status, visit func(ledger.NetworkHeader, string)) (*ledger.Network, error) {
	n, err := c.Genesis.Open()
	if err != nil {
		return nil, err
	}
	if s.ID < 1 || s.ID > Count || s.Chain != n.ID() {
		return nil, errors.New("wrong network")
	}
	for i := uint64(1); i <= s.Height; i++ {
		data, err := c.request(ctx, s.ID, fmt.Sprintf("/block/%d", i), nil)
		if err != nil {
			return nil, err
		}
		h, err := n.ApplyRecord(data)
		if err != nil {
			return nil, fmt.Errorf("block %d: %w", i, err)
		}
		if visit != nil {
			visit(h, n.Tip())
		}
	}
	return n, n.CheckTip(s.Tip)
}

func (c Config) Leader(ctx context.Context) (Status, error) {
	var best Status
	for id := uint64(1); id <= Count; id++ {
		s, err := c.Inspect(ctx, id)
		if err == nil && s.Leader == id && s.Term > best.Term {
			best = s
		}
	}
	if best.ID == 0 {
		return best, errors.New("no leader, check nodes and wait for an election")
	}
	return best, nil
}

func (c Config) Sign(ctx context.Context, w ledger.Store, from, to string, amount uint64) ([]byte, error) {
	chain, err := c.Read(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := w.SignAt(chain.Chain, from, to, amount)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(tx)
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// Submit never re-signs a payment. Distributed validators can keep working
// on the same signed bytes even if the caller times out.
func (c Config) Submit(ctx context.Context, raw []byte) (*ledger.Network, error) {
	if c.IsBFT() {
		if raw == nil {
			return nil, errors.New("missing payment")
		}
		return c.submitBFT(ctx, raw)
	}
	if _, err := ledger.DecodeTransfer(raw); err != nil {
		return nil, err
	}
	s, err := c.Leader(ctx)
	if err != nil {
		return nil, err
	}
	n, err := c.Replay(ctx, s)
	if err != nil {
		return nil, err
	}
	block, err := c.request(ctx, s.ID, "/submit", raw)
	if err != nil {
		return nil, err
	}
	if err = n.Apply(block); err != nil {
		return nil, err
	}
	var b ledger.NetworkBlock
	if err = json.Unmarshal(block, &b); err != nil {
		return nil, err
	}
	tx, err := json.Marshal(b.Header.Transfer)
	if err != nil || !bytes.Equal(append(tx, '\n'), raw) {
		return nil, errors.New("unexpected transaction")
	}
	after, err := c.Inspect(ctx, s.ID)
	if err != nil || after.Tip != n.Tip() {
		return nil, errors.New("tip moved or unavailable, check history")
	}
	return n, nil
}
