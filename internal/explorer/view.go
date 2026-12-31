// Package explorer projects authenticated test-network observations into
// public ledger summaries. It has no wallet or submission operations.
package explorer

import (
	"context"
	"crypto/sha3"
	"encoding/hex"
	"encoding/json"
	"sync"
	"time"

	"github.com/vishwas37/Sovereign-Zero/internal/cluster"
	"github.com/vishwas37/Sovereign-Zero/ledger"
)

type source interface {
	Inspect(context.Context, uint64) (cluster.Status, error)
	ReplayWith(context.Context, cluster.Status, func(ledger.NetworkHeader, string)) (*ledger.Network, error)
}

type voter struct {
	ID     uint64 `json:"id"`
	Online bool   `json:"online"`
	Height uint64 `json:"height"`
	Tip    string `json:"tip"`
	Leader uint64 `json:"leader"`
	Term   uint64 `json:"term"`
}
type block struct {
	Height   uint64 `json:"height"`
	Hash     string `json:"hash"`
	Previous string `json:"previous"`
	Unix     int64  `json:"unix"`
	Author   uint64 `json:"author"`
	Transfer string `json:"transfer"`
	From     string `json:"from"`
	To       string `json:"to"`
	Amount   uint64 `json:"amount"`
	Nonce    uint64 `json:"nonce"`
}
type history struct {
	Chain    string  `json:"chain"`
	Treasury string  `json:"treasury"`
	Supply   uint64  `json:"supply"`
	Tip      string  `json:"tip"`
	Blocks   []block `json:"blocks"`
}
type snapshot struct {
	Consensus string               `json:"consensus"`
	Mode      string               `json:"mode"`
	Observed  time.Time            `json:"observed"`
	Verified  time.Time            `json:"verified"`
	Warning   string               `json:"warning"`
	Voters    [cluster.Count]voter `json:"voters"`
	History   *history             `json:"history"`
}

// Only the polling goroutine writes snapshots. Published histories are immutable.
func poll(ctx context.Context, c source, m ledger.Manifest, last snapshot) snapshot {
	v := snapshot{Mode: "live", History: last.History, Verified: last.Verified}
	v.Consensus = "raft"
	if m.Version == ledger.DistributedVersion {
		v.Consensus = "distributed"
	} else if m.Version == ledger.BFTVersion {
		v.Consensus = "bft"
	}
	var reports [cluster.Count]cluster.Status
	var wg sync.WaitGroup
	for i := range reports {
		wg.Go(func() {
			id := uint64(i + 1)
			v.Voters[i].ID = id
			if s, err := c.Inspect(ctx, id); err == nil && s.ID == id {
				reports[i] = s
				if m.Version == ledger.DistributedVersion {
					s.Term = s.Slot
				}
				v.Voters[i] = voter{id, true, s.Height, s.Tip, s.Leader, s.Term}
			}
		})
	}
	wg.Wait()
	v.Observed = time.Now().UTC()
	v.Warning = "Fewer than three voters agree on a chain tip."
	for _, s := range reports {
		if s.ID == 0 {
			continue
		}
		votes := 0
		for _, other := range reports {
			if other.ID != 0 && other.Height == s.Height && other.Tip == s.Tip && other.Chain == s.Chain {
				votes++
			}
		}
		if votes <= cluster.Count/2 {
			continue
		}
		if prev := last.History; prev != nil {
			if s.Height < uint64(len(prev.Blocks)) || (s.Height == uint64(len(prev.Blocks)) && s.Tip != prev.Tip) {
				v.Warning = "Voters reported an older or conflicting history."
				return v
			}
			if s.Height == uint64(len(prev.Blocks)) && s.Tip == prev.Tip {
				v.Warning = ""
				v.Verified = v.Observed
				return v
			}
		}
		next := history{Chain: s.Chain, Treasury: m.Treasury, Supply: m.Supply, Tip: s.Tip, Blocks: []block{}}
		// The transfer fingerprint indexes canonical signed JSON, independently of block hashes.
		_, err := c.ReplayWith(ctx, s, func(h ledger.NetworkHeader, hash string) {
			tx := h.Transfer
			raw, _ := json.Marshal(tx)
			id := sha3.Sum384(raw)
			next.Blocks = append(next.Blocks, block{
				Height: h.Height, Hash: hash, Previous: h.Previous,
				Unix: h.Unix, Author: h.Author, Transfer: hex.EncodeToString(id[:]),
				From: tx.Sender(), To: tx.Payment.To, Amount: tx.Payment.Amount, Nonce: tx.Payment.Nonce,
			})
		})
		if err != nil || uint64(len(next.Blocks)) != s.Height {
			v.Warning = "Could not verify the reported history."
			continue // another matching voter may still serve it
		}
		if prev := last.History; prev != nil && len(prev.Blocks) > 0 && next.Blocks[len(prev.Blocks)-1].Hash != prev.Tip {
			v.Warning = "The new history does not extend the last verified tip."
			return v
		}
		v.History = &next
		v.Warning = ""
		v.Verified = v.Observed
		return v
	}
	return v
}
