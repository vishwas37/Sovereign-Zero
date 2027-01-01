package cluster

import (
	"bytes"
	"context"
	"crypto/sha3"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vishwas37/Sovereign-Zero/ledger"
)

// The v1 wallet or v2 scheduled validator relays a quorum of signed reports.
// Every voter checks the complete proof.
type begin struct {
	Height, Round uint64
	Transaction   []byte
}
type report struct {
	Height, Round uint64
	Prepared      *ledger.Certificate
}
type response struct {
	Report    []byte
	Candidate []byte
}
type proposalProof struct {
	Round   uint64
	Reports [][]byte
	Block   []byte
}

// Persist the promise before reporting, the prepare flag before signing,
// and the highest prepared certificate before releasing a commit vote.
type bftDisk struct {
	Chain    string
	ID       uint64
	Records  [][]byte
	Round    uint64
	Voted    bool
	Prepared *ledger.Certificate
	Pending  []byte `json:",omitempty"`
}

func (d *bftDisk) save(dir string) error { return saveImage(dir, "bft", d) }

type bftVoter struct {
	mu     sync.Mutex
	n      *node
	d      bftDisk
	halted bool
	active [Count + 2]atomic.Int32
}

func restoreBFT(n *node) (*bftVoter, error) {
	data, err := readState(filepath.Join(n.dir, "bft.state"))
	if err != nil {
		return nil, err
	}
	v := &bftVoter{n: n}
	d := &v.d
	bad := errors.New("invalid or mismatched BFT state")
	if len(data) < 48 {
		return nil, bad
	}
	sum := sha3.Sum384(data[48:])
	if !bytes.Equal(sum[:], data[:48]) || decode(data[48:], d) != nil || d.Chain != n.chain.ID() || d.ID != n.id || (d.Round == 0 && d.Voted) {
		return nil, bad
	}
	for _, raw := range d.Records {
		if err = n.chain.Apply(raw); err != nil {
			return nil, err
		}
	}
	if d.Pending != nil && (!n.cfg.Distributed() || validatePayment(n.chain, d.Pending) != nil) {
		return nil, bad
	}
	if d.Prepared != nil && (d.Prepared.Round > d.Round || n.chain.CheckCertificate(*d.Prepared, ledger.Prepare) != nil) {
		return nil, bad
	}
	return v, nil
}

func (v *bftVoter) persist() error {
	if err := v.d.save(v.n.dir); err != nil {
		// A failed directory sync leaves the durable outcome uncertain.
		v.halted = true
		return err
	}
	return nil
}

func (v *bftVoter) start(b begin) (response, error) {
	n := v.n
	if b.Height != n.chain.Height()+1 || b.Round <= v.d.Round {
		return response{}, errors.New("stale height or round")
	}
	if n.cfg.Distributed() {
		if err := validatePayment(n.chain, b.Transaction); err != nil {
			return response{}, err
		}
		if v.d.Pending == nil {
			v.d.Pending = b.Transaction
		}
	}
	v.d.Round = b.Round
	v.d.Voted = false
	if err := v.persist(); err != nil {
		return response{}, err
	}
	body, err := json.Marshal(report{b.Height, b.Round, v.d.Prepared})
	if err != nil {
		return response{}, err
	}
	proof, err := seal(n.key, n.id, n.chain.ID(), "bft-view", body)
	if err != nil {
		return response{}, err
	}
	// An invalid or missing new transaction cannot block a prepared recovery.
	var candidate []byte
	if tx, err := ledger.DecodeTransfer(b.Transaction); err == nil {
		candidate, _ = n.chain.Propose(n.id, n.key, tx)
	}
	return response{proof, candidate}, nil
}

func (c Config) checkReport(n *ledger.Network, round uint64, raw []byte) (uint64, *ledger.Certificate, error) {
	if len(raw) > 96<<10 {
		return 0, nil, errors.New("oversized view report")
	}
	p, err := c.open(n.ID(), "bft-view", raw)
	if err != nil {
		return 0, nil, err
	}
	var r report
	if decode(p.Data, &r) != nil || r.Round != round || r.Height != n.Height()+1 || round == 0 {
		return 0, nil, errors.New("wrong view")
	}
	if r.Prepared != nil {
		if r.Prepared.Round >= round {
			return 0, nil, errors.New("impossible prepared round")
		}
		if err = n.CheckCertificate(*r.Prepared, ledger.Prepare); err != nil {
			return 0, nil, err
		}
	}
	return p.Sender, r.Prepared, nil
}

// The highest prepared certificate in a quorum of fresh promises controls
// the proposal. An unsupported claim to a high round has no weight.
func (c Config) required(n *ledger.Network, round uint64, reports [][]byte) ([]byte, error) {
	if len(reports) != ledger.Quorum {
		return nil, errors.New("need three view reports")
	}
	seen := map[uint64]bool{}
	var best ledger.Certificate
	for _, raw := range reports {
		id, prepared, err := c.checkReport(n, round, raw)
		if err != nil {
			return nil, err
		}
		if seen[id] {
			return nil, errors.New("duplicate report")
		}
		seen[id] = true
		if prepared != nil && prepared.Round > best.Round {
			best = *prepared
		}
	}
	return best.Block, nil
}

func (v *bftVoter) prepare(p proposalProof) (ledger.Vote, error) {
	n := v.n
	if p.Round == 0 || v.d.Round != p.Round || v.d.Voted || (v.d.Prepared != nil && v.d.Prepared.Round == p.Round) {
		return ledger.Vote{}, errors.New("round closed")
	}
	required, err := n.cfg.required(n.chain, p.Round, p.Reports)
	if err != nil {
		return ledger.Vote{}, err
	}
	if required != nil && !bytes.Equal(required, p.Block) {
		return ledger.Vote{}, errors.New("must carry forward the prepared block")
	}
	if err = n.chain.CheckCandidate(p.Block); err != nil {
		return ledger.Vote{}, err
	}
	v.d.Voted = true
	if err = v.persist(); err != nil {
		return ledger.Vote{}, err
	}
	return n.chain.Endorse(n.key, n.id, p.Round, p.Block, ledger.Prepare)
}
func (v *bftVoter) commit(q ledger.Certificate) (ledger.Vote, error) {
	n := v.n
	if q.Round != v.d.Round || (v.d.Prepared != nil && v.d.Prepared.Round >= q.Round) {
		return ledger.Vote{}, errors.New("round closed")
	}
	if err := n.chain.CheckCertificate(q, ledger.Prepare); err != nil {
		return ledger.Vote{}, err
	}
	v.d.Prepared = &q
	if err := v.persist(); err != nil {
		return ledger.Vote{}, err
	}
	return n.chain.Endorse(n.key, n.id, q.Round, q.Block, ledger.Commit)
}
func (v *bftVoter) install(raw []byte) error {
	if err := v.n.chain.Apply(raw); err != nil {
		return err
	}
	v.d.Records = append(v.d.Records, raw)
	v.d.Round = 0
	v.d.Voted = false
	v.d.Prepared = nil
	v.d.Pending = nil
	return v.persist()
}

// Decode each round exactly once. The scheduler and the state machine
// must use the same typed value, including for a coordinator's local vote.
func (v *bftVoter) post(id uint64, path string, raw []byte, now time.Time) ([]byte, error) {
	distributed := v.n.cfg.Distributed()
	allowed := func(round uint64) bool {
		if !distributed {
			return id == 0
		}
		return round == slot(now) && id == coordinator(round)
	}
	var result any
	var err error
	switch path {
	case "/bft/queue":
		var q queued
		if !distributed || id != 0 || decode(raw, &q) != nil {
			return nil, errors.New("invalid queue request")
		}
		result, err = true, v.enqueue(q)
	case "/bft/begin":
		var b begin
		if decode(raw, &b) != nil || !allowed(b.Round) {
			return nil, errors.New("invalid round request")
		}
		result, err = v.start(b)
	case "/bft/prepare":
		var p proposalProof
		if decode(raw, &p) != nil || !allowed(p.Round) {
			return nil, errors.New("invalid proposal")
		}
		result, err = v.prepare(p)
	case "/bft/commit":
		q, parseErr := ledger.DecodeCertificate(raw)
		if parseErr != nil || !allowed(q.Round) {
			return nil, errors.New("invalid prepare certificate")
		}
		result, err = v.commit(q)
	case "/bft/install":
		if id != 0 && (!distributed || id > Count) {
			return nil, errors.New("invalid installer")
		}
		result, err = true, v.install(raw)
	default:
		return nil, errors.New("invalid BFT request")
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(result)
}

// Leave room for the remaining identities during slow reads and disk syncs.
const maxRequestsPerRole = 8

func (v *bftVoter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n := v.n
	role := n.cfg.authorize(r)
	if role < 0 {
		http.Error(w, "forbidden", 403)
		return
	}
	active := &v.active[role]
	defer active.Add(-1)
	if active.Add(1) > maxRequestsPerRole {
		http.Error(w, "busy", http.StatusServiceUnavailable)
		return
	}
	var raw []byte
	if r.Method == http.MethodPost {
		maxBody := int64(ledger.MaxCertificate)
		if r.URL.Path == "/bft/prepare" {
			maxBody = limit // Three signed reports can each contain a prepared proof.
		}
		var err error
		raw, err = io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			http.Error(w, "invalid size", 413)
			return
		}
	} else if r.Method != http.MethodGet {
		http.Error(w, "forbidden", 403)
		return
	}
	data, err := v.process(r, raw, uint64(role))
	if err != nil {
		http.Error(w, "rejected", 409)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

func (v *bftVoter) process(r *http.Request, raw []byte, id uint64) ([]byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	if v.halted {
		return nil, errors.New("voter halted")
	}
	if r.Method == http.MethodPost {
		return v.post(id, r.URL.Path, raw, time.Now())
	}
	n := v.n
	if r.URL.Path == "/status" {
		s := Status{ID: n.id, Chain: n.chain.ID(), Tip: n.chain.Tip(), Height: n.chain.Height(), Term: v.d.Round, Prepared: v.d.Prepared != nil, Challenge: r.URL.Query().Get("challenge")}
		if n.cfg.Distributed() {
			s.Slot = slot(time.Now())
			s.Leader = coordinator(s.Slot)
			s.Queued = v.d.Pending != nil
		}
		if len(s.Challenge) > 64 {
			return nil, errors.New("invalid challenge")
		}
		data, _ := json.Marshal(s)
		return seal(n.key, n.id, s.Chain, "status", data)
	}
	if len(r.URL.Path) > 7 && r.URL.Path[:7] == "/block/" {
		h, err := strconv.ParseUint(r.URL.Path[7:], 10, 64)
		if err == nil && h > 0 && h <= n.chain.Height() {
			return v.d.Records[h-1], nil
		}
	}
	return nil, errors.New("invalid route")
}

func runBFT(ctx context.Context, n *node) error {
	v, err := restoreBFT(n)
	if err != nil {
		return fmt.Errorf("restore BFT voter: %w", err)
	}
	ln, err := net.Listen("tcp4", n.cfg.Hosts[n.id-1])
	if err != nil {
		return err
	}
	server := &http.Server{TLSConfig: n.cfg.server, Handler: v, ReadHeaderTimeout: 2 * time.Second, ReadTimeout: 4 * time.Second, WriteTimeout: 6 * time.Second, IdleTimeout: 10 * time.Second, MaxHeaderBytes: 8192}
	stopped := make(chan error, 1)
	go func() { stopped <- server.ServeTLS(ln, "", "") }()
	ctx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	if n.cfg.Distributed() {
		workers.Go(func() { v.worker(ctx, 100*time.Millisecond, v.drive) })
		workers.Go(func() { v.worker(ctx, time.Second, func(ctx context.Context, _ time.Time) { v.catchUp(ctx) }) })
	}
	defer func() {
		cancel()
		server.Close()
		workers.Wait()
		v.mu.Lock()
		v.halted = true
		v.mu.Unlock()
	}()
	select {
	case <-ctx.Done():
		return nil
	case err := <-stopped:
		return err
	}
}
