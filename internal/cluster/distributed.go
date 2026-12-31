package cluster

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/vishwas37/Sovereign-Zero/ledger"
)

// Time schedules work only. The durable promises and two certificate checks
// still determine which block may be committed, even across clock skew.
const slotDuration = 4 * time.Second
const phaseBudget = 700 * time.Millisecond

func slot(t time.Time) uint64         { return uint64(t.UnixMilli() / slotDuration.Milliseconds()) }
func coordinator(round uint64) uint64 { return round%Count + 1 }

type queued struct {
	Height      uint64
	Previous    string
	Transaction []byte
}

func validatePayment(n *ledger.Network, raw []byte) error {
	tx, err := ledger.DecodeTransfer(raw)
	if err != nil {
		return err
	}
	return n.CheckTransfer(tx)
}

// One pending transfer per height. Only the wallet can call the queue route.
// An acknowledgement persists the request but does not assert finality.
func (v *bftVoter) enqueue(q queued) error {
	n := v.n.chain
	if !v.n.cfg.Distributed() || q.Height != n.Height()+1 || q.Previous != n.Tip() {
		return errors.New("wrong queue position")
	}
	if err := validatePayment(n, q.Transaction); err != nil {
		return err
	}
	if v.d.Prepared != nil && !matches(v.d.Prepared.Block, q.Transaction) {
		return errors.New("different prepared payment")
	}
	if v.d.Pending != nil {
		if bytes.Equal(v.d.Pending, q.Transaction) {
			return nil
		}
		return errors.New("pending slot occupied")
	}
	v.d.Pending = q.Transaction
	return v.persist()
}

func (c Config) Queue(ctx context.Context, raw []byte) (uint64, error) {
	if !c.Distributed() {
		return 0, errors.New("queue needs a distributed network")
	}
	r, err := c.latest(ctx, true)
	if err != nil {
		return 0, err
	}
	if err = validatePayment(r.chain, raw); err != nil {
		return 0, err
	}
	q := queued{r.chain.Height() + 1, r.chain.Tip(), raw}
	replies, err := c.exchange(ctx, "queue", q)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, reply := range replies {
		if string(reply) == "true" {
			count++
		}
	}
	if count < ledger.Quorum {
		return 0, errors.New("queue outcome uncertain, inspect history before retrying")
	}
	return q.Height, nil
}

func (c Config) submitDistributed(ctx context.Context, raw []byte) (*ledger.Network, error) {
	height, err := c.Queue(ctx, raw)
	if err != nil {
		return nil, err
	}
	ticker := time.NewTicker(450 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, errors.New("confirmation timed out, the queued payment may still settle")
		case <-ticker.C:
		}
		var results [Count]replica
		parallel(ctx, func(ctx context.Context, id uint64) {
			r, err := c.certified(ctx, id)
			if err == nil && r.chain.Height() >= height {
				results[id-1] = r
			}
		})
		seen := make(map[string]int)
		for _, r := range results {
			if r.chain == nil {
				continue
			}
			cert, err := ledger.DecodeCertificate(r.records[height-1])
			if err != nil || !matches(cert.Block, raw) {
				return nil, errors.New("another payment committed at the queued height")
			}
			tip := r.chain.Tip()
			seen[tip]++
			if seen[tip] >= ledger.Quorum {
				return r.chain, nil
			}
		}
	}
}

// Both the local and remote paths enter the same voting state machine.
func (v *bftVoter) localStep(path string, raw []byte) ([]byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.halted {
		return nil, errors.New("halted")
	}
	return v.post(v.n.id, path, raw, time.Now())
}

func (v *bftVoter) post(id uint64, path string, raw []byte, now time.Time) ([]byte, error) {
	if v.n.cfg.Distributed() {
		switch path {
		case "/bft/queue":
			if id != 0 {
				return nil, errors.New("wallet required")
			}
			var q queued
			if err := json.Unmarshal(raw, &q); err != nil {
				return nil, err
			}
			if err := v.enqueue(q); err != nil {
				return nil, err
			}
			return []byte("true"), nil
		case "/bft/install":
			// Installation always checks a complete commit certificate.
		default:
			var header struct{ Round uint64 }
			if json.Unmarshal(raw, &header) != nil || header.Round != slot(now) || id != coordinator(header.Round) {
				return nil, errors.New("not the coordinator for this slot")
			}
		}
	}
	result, err := v.handle(path, raw)
	if err != nil {
		return nil, err
	}
	return json.Marshal(result)
}

// A scheduled validator has no wallet key. It can only resume a payment
// already signed by its sender. Never hold the voter mutex across an RPC.
func (v *bftVoter) drive(ctx context.Context, now time.Time) {
	round := slot(now)
	if coordinator(round) != v.n.id {
		return
	}
	elapsed := now.Sub(now.Truncate(slotDuration))
	if elapsed < 250*time.Millisecond || elapsed > time.Second {
		return
	}
	v.mu.Lock()
	if v.halted || v.d.Round >= round || (len(v.d.Pending) == 0 && v.d.Prepared == nil) {
		v.mu.Unlock()
		return
	}
	tx := v.d.Pending
	if v.d.Prepared != nil {
		var block ledger.NetworkBlock
		if json.Unmarshal(v.d.Prepared.Block, &block) != nil {
			v.mu.Unlock()
			return
		}
		data, _ := json.Marshal(block.Header.Transfer)
		tx = append(data, '\n')
	}
	n := v.n.chain.Snapshot()
	c := v.n.cfg
	c.local = v
	v.mu.Unlock()
	call, cancel := context.WithDeadline(ctx, now.Truncate(slotDuration).Add(slotDuration))
	defer cancel()
	if err := c.coordinate(call, n, tx, round); err == nil {
		fmt.Printf("coordinator=%d slot=%d installed height=%d tip=%s\n", v.n.id, round, n.Height(), n.Tip())
	}
}

// Pull missing certificates independently of the wallet or current leader.
// A lone peer can supply a record, but cannot replace the quorum proof.
func (v *bftVoter) catchUp(ctx context.Context) {
	v.mu.Lock()
	if v.halted {
		v.mu.Unlock()
		return
	}
	height := v.n.chain.Height() + 1
	v.mu.Unlock()
	var records [Count][]byte
	call, cancel := context.WithTimeout(ctx, phaseBudget)
	defer cancel()
	parallel(call, func(ctx context.Context, id uint64) {
		if id == v.n.id {
			return
		}
		if data, err := v.n.cfg.request(ctx, id, fmt.Sprintf("/block/%d", height), nil); err == nil {
			records[id-1] = data
		}
	})
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.halted || v.n.chain.Height()+1 != height {
		return
	}
	for _, raw := range records {
		if len(raw) > 0 {
			if err := v.install(raw); err == nil || v.halted {
				return
			}
		}
	}
}

func (v *bftVoter) worker(ctx context.Context, period time.Duration, work func(context.Context, time.Time)) {
	tick := time.NewTicker(period)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			work(ctx, time.Now())
		}
	}
}
