package cluster

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/vishwas37/Sovereign-Zero/ledger"
)

// Bound each peer independently. Distributed phases also have a slot budget.
func parallel(ctx context.Context, fn func(context.Context, uint64)) {
	var wg sync.WaitGroup
	for id := uint64(1); id <= Count; id++ {
		wg.Go(func() {
			call, cancel := context.WithTimeout(ctx, 4*time.Second)
			defer cancel()
			fn(call, id)
		})
	}
	wg.Wait()
}
func (c Config) exchange(ctx context.Context, path string, msg any) ([Count][]byte, error) {
	var replies [Count][]byte
	raw, err := json.Marshal(msg)
	if err != nil {
		return replies, err
	}
	if len(raw) > limit {
		return replies, errors.New("BFT message too large")
	}
	if c.local != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, phaseBudget)
		defer cancel()
	}
	parallel(ctx, func(ctx context.Context, id uint64) {
		var data []byte
		var err error
		if c.local != nil && c.local.n.id == id {
			data, err = c.local.localStep("/bft/"+path, raw)
		} else {
			data, err = c.request(ctx, id, "/bft/"+path, raw)
		}
		if err == nil {
			replies[id-1] = data
		}
	})
	return replies, nil
}

type replica struct {
	chain   *ledger.Network
	records [][]byte
}

func (c Config) certified(ctx context.Context, id uint64) (replica, error) {
	s, err := c.Inspect(ctx, id)
	if err != nil {
		return replica{}, err
	}
	chain, err := c.Genesis.Open()
	if err != nil {
		return replica{}, err
	}
	r := replica{chain: chain}
	for i := uint64(1); i <= s.Height; i++ {
		data, err := c.request(ctx, id, fmt.Sprintf("/block/%d", i), nil)
		if err != nil {
			return replica{}, err
		}
		if err = chain.Apply(data); err != nil {
			return replica{}, err
		}
		r.records = append(r.records, data)
	}
	return r, chain.CheckTip(s.Tip)
}

// Fresh authenticated reads intersect any three installation acknowledgements.
// Never select a claimed height before replaying its certificate chain.
func (c Config) latest(ctx context.Context, repair bool) (replica, error) {
	if !c.IsBFT() {
		return replica{}, errors.New("requires a BFT network")
	}
	var all [Count]replica
	parallel(ctx, func(ctx context.Context, id uint64) {
		if r, err := c.certified(ctx, id); err == nil {
			all[id-1] = r
		}
	})
	var best replica
	good := 0
	for _, r := range all {
		if r.chain == nil {
			continue
		}
		good++
		if best.chain == nil || r.chain.Height() > best.chain.Height() {
			best = r
		}
	}
	if good < ledger.Quorum {
		return replica{}, errors.New("need three verified voter histories")
	}
	for _, r := range all {
		if r.chain == nil || r.chain.Height() == 0 {
			continue
		}
		prefix, err := ledger.DecodeCertificate(best.records[r.chain.Height()-1])
		other, otherErr := ledger.DecodeCertificate(r.records[r.chain.Height()-1])
		if err != nil || otherErr != nil || !bytes.Equal(prefix.Block, other.Block) {
			return replica{}, errors.New("conflicting certified histories")
		}
	}
	if repair {
		parallel(ctx, func(ctx context.Context, id uint64) {
			r := all[id-1]
			if r.chain == nil {
				return
			}
			for _, data := range best.records[len(r.records):] {
				if _, err := c.request(ctx, id, "/bft/install", data); err != nil {
					return
				}
			}
		})
	}
	return best, nil
}

func (c Config) Read(ctx context.Context) (*ledger.Network, error) {
	if c.IsBFT() {
		r, err := c.latest(ctx, false)
		return r.chain, err
	}
	s, err := c.Leader(ctx)
	if err != nil {
		return nil, err
	}
	return c.Replay(ctx, s)
}

// SyncBFT is an explicit, wallet-authorized catch-up, with a strict four-way check.
func (c Config) SyncBFT(ctx context.Context) error {
	r, err := c.latest(ctx, true)
	if err != nil {
		return err
	}
	for id := uint64(1); id <= Count; id++ {
		s, err := c.Inspect(ctx, id)
		if err != nil || s.Height != r.chain.Height() || s.Tip != r.chain.Tip() {
			return errors.New("all four voters must be online and caught up")
		}
	}
	return nil
}

func matches(block, tx []byte) bool {
	var b ledger.NetworkBlock
	if json.Unmarshal(block, &b) != nil {
		return false
	}
	data, err := json.Marshal(b.Header.Transfer)
	return err == nil && bytes.Equal(append(data, '\n'), tx)
}

func (c Config) proposeBFT(ctx context.Context, n *ledger.Network, tx []byte, round uint64) (proposalProof, error) {
	p := proposalProof{Round: round}
	replies, err := c.exchange(ctx, "begin", begin{n.Height() + 1, round, tx})
	if err != nil {
		return p, err
	}
	var highest uint64
	for i := range Count {
		// Rotate the preferred author. Any valid offer for the exact transaction works.
		slot := (i + int(n.Height()%Count)) % Count
		var reply response
		if json.Unmarshal(replies[slot], &reply) != nil {
			continue
		}
		id, prepared, err := c.checkReport(n, round, reply.Report)
		if err != nil || id != uint64(slot+1) {
			continue
		}
		// Include the highest valid prepared proof even if it arrived fourth.
		if prepared != nil && prepared.Round > highest {
			highest = prepared.Round
			p.Reports = append([][]byte{reply.Report}, p.Reports...)
		} else {
			p.Reports = append(p.Reports, reply.Report)
		}
		if p.Block == nil && matches(reply.Candidate, tx) && n.CheckCandidate(reply.Candidate) == nil {
			p.Block = reply.Candidate
		}
	}
	p.Reports = p.Reports[:min(len(p.Reports), ledger.Quorum)]
	required, err := c.required(n, round, p.Reports)
	if err != nil {
		return p, err
	}
	if required != nil {
		if !c.Distributed() && tx != nil && !matches(required, tx) {
			return p, errors.New("a different payment is prepared, run recover before signing again")
		}
		p.Block = required
	}
	if p.Block == nil {
		return p, errors.New("no valid proposal or prepared payment")
	}
	return p, nil
}

func (c Config) votes(ctx context.Context, n *ledger.Network, p proposalProof, phase string, msg any) (ledger.Certificate, error) {
	qc := ledger.Certificate{Block: p.Block, Round: p.Round}
	replies, err := c.exchange(ctx, phase, msg)
	if err != nil {
		return qc, err
	}
	for i, raw := range replies {
		var v ledger.Vote
		if json.Unmarshal(raw, &v) != nil || v.Voter != uint64(i+1) || n.CheckVote(v, p.Round, p.Block, phase) != nil {
			continue
		}
		qc.Votes = append(qc.Votes, v)
		if len(qc.Votes) == ledger.Quorum {
			return qc, nil
		}
	}
	return qc, fmt.Errorf("insufficient %s votes", phase)
}

func (c Config) submitBFT(ctx context.Context, tx []byte) (*ledger.Network, error) {
	if c.Distributed() {
		return c.submitDistributed(ctx, tx)
	}
	if tx != nil {
		if _, err := ledger.DecodeTransfer(tx); err != nil {
			return nil, err
		}
	}
	r, err := c.latest(ctx, true)
	if err != nil {
		return nil, err
	}
	n := r.chain
	if err := c.coordinate(ctx, n, tx, uint64(time.Now().UnixMilli())); err != nil {
		return nil, err
	}
	return n, nil
}

func (c Config) coordinate(ctx context.Context, n *ledger.Network, tx []byte, round uint64) error {
	p, err := c.proposeBFT(ctx, n, tx, round)
	if err != nil {
		return err
	}
	prepared, err := c.votes(ctx, n, p, ledger.Prepare, p)
	if err != nil {
		return err
	}
	final, err := c.votes(ctx, n, p, ledger.Commit, prepared)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(final)
	if err != nil {
		return err
	}
	if err = n.Apply(raw); err != nil {
		return err
	}
	replies, err := c.exchange(ctx, "install", final)
	if err != nil {
		return err
	}
	installed := 0
	for _, raw := range replies {
		if string(raw) == "true" {
			installed++
		}
	}
	if installed < ledger.Quorum {
		return errors.New("commit certificate formed, installation uncertain, check status and recover")
	}
	return nil
}

func (c Config) Recover(ctx context.Context) (*ledger.Network, error) {
	if c.Distributed() {
		return nil, errors.New("distributed validators recover automatically")
	}
	return c.submitBFT(ctx, nil)
}

// Proofs contain public records only. Trust the manifest and expected tip
// independently of the file, otherwise a valid prefix could be substituted.
type proof struct {
	Chain   string
	Records [][]byte
}

const proofLimit = 16 << 20

func (c Config) ExportProof(ctx context.Context, out io.Writer) error {
	r, err := c.latest(ctx, false)
	if err != nil {
		return err
	}
	data, err := json.Marshal(proof{r.chain.ID(), r.records})
	if err != nil {
		return err
	}
	if len(data)+1 > proofLimit {
		return errors.New("proof exceeds 16 MiB lab limit")
	}
	_, err = out.Write(append(data, '\n'))
	return err
}
func (c Config) CheckProof(in io.Reader, tip string) (uint64, error) {
	if !c.IsBFT() {
		return 0, errors.New("requires a BFT manifest")
	}
	data, err := io.ReadAll(io.LimitReader(in, proofLimit+1))
	if err != nil {
		return 0, err
	}
	n, err := c.Genesis.Open()
	if err != nil {
		return 0, err
	}
	var p proof
	if len(data) > proofLimit || json.Unmarshal(data, &p) != nil || p.Chain != n.ID() {
		return 0, errors.New("invalid proof or wrong chain")
	}
	for i, raw := range p.Records {
		if err = n.Apply(raw); err != nil {
			return 0, fmt.Errorf("block %d: %w", i+1, err)
		}
	}
	if tip == "" || tip != n.Tip() {
		return 0, errors.New("proof does not match checkpoint")
	}
	return n.Height(), nil
}

// Preflight checks a quiet rehearsal network. This is a point-in-time
// operational check, not evidence of operator independence or key custody.
func (c Config) Preflight(ctx context.Context, out io.Writer) error {
	if !c.IsBFT() {
		return errors.New("preflight requires a BFT network")
	}
	now := time.Now()
	var expiry time.Time
	for i, cert := range c.pins {
		if cert == nil || now.Before(cert.NotBefore) || !now.Before(cert.NotAfter) {
			return fmt.Errorf("invalid TLS validity window for %s", role(uint64(i)))
		}
		if expiry.IsZero() || cert.NotAfter.Before(expiry) {
			expiry = cert.NotAfter
		}
	}
	var reference Status
	for id := uint64(1); id <= Count; id++ {
		s, err := c.Inspect(ctx, id)
		if err != nil {
			return fmt.Errorf("voter %d: %w", id, err)
		}
		if c.Distributed() {
			current := slot(time.Now())
			if s.Slot < current-1 || s.Slot > current+1 || s.Term > current+1 {
				return fmt.Errorf("voter %d clock or promise out of range", id)
			}
		}
		if s.Prepared || s.Queued {
			return fmt.Errorf("voter %d has an unresolved payment", id)
		}
		if _, err = c.Replay(ctx, s); err != nil {
			return fmt.Errorf("voter %d: %w", id, err)
		}
		if id > 1 && (s.Height != reference.Height || s.Tip != reference.Tip) {
			return errors.New("histories differ, stop submitting and sync")
		}
		reference = s
	}
	if c.Distributed() {
		if _, err := fmt.Fprintf(out, "Distributed roster=%s, coordinator slot=%s\n", c.Fingerprint(), slotDuration); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(out, "Private BFT rehearsal passed: 4 matching histories, quorum 3, earliest TLS expiry %s\nchain=%s height=%d tip=%s\n", expiry.UTC().Format(time.RFC3339), reference.Chain, reference.Height, reference.Tip)
	return err
}
