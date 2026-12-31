package cluster

import (
	"bytes"
	"crypto/mldsa"
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/vishwas37/Sovereign-Zero/internal/vault"
	"github.com/vishwas37/Sovereign-Zero/ledger"
)

type bftLab struct {
	voters [Count]*bftVoter
	cfg    Config
	wallet ledger.Store
}

func mustOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newBFTLab(t *testing.T) *bftLab {
	return newVersionedLab(t, ledger.BFTVersion)
}
func newVersionedLab(t *testing.T, version string) *bftLab {
	t.Helper()
	l := &bftLab{}
	l.wallet = Wallet(t.TempDir())
	keys, err := vault.Create(l.wallet.Home, "client", testPass)
	mustOK(t, err)
	t.Cleanup(keys.Close)
	l.wallet.Keys = keys
	treasury, err := l.wallet.NewWallet("alice")
	mustOK(t, err)
	_, err = l.wallet.NewWallet("bob")
	mustOK(t, err)
	l.cfg.Genesis = ledger.Manifest{Version: version, Treasury: treasury, Supply: ledger.Supply}
	for i := range Count {
		k, err := mldsa.GenerateKey(mldsa.MLDSA87())
		mustOK(t, err)
		l.cfg.Genesis.Validators[i] = k.PublicKey().Bytes()
		l.voters[i] = &bftVoter{n: &node{key: k, id: uint64(i + 1), dir: t.TempDir()}}
	}
	for _, v := range l.voters {
		v.n.cfg = l.cfg
		v.n.chain, err = l.cfg.Genesis.Open()
		mustOK(t, err)
		v.d = bftDisk{ID: v.n.id, Chain: v.n.chain.ID()}
		mustOK(t, v.persist())
	}
	return l
}
func (l *bftLab) round(t *testing.T, r, amount uint64) proposalProof {
	t.Helper()
	n := l.voters[0].n.chain
	tx, err := l.wallet.SignAt(n.Chain, "alice", "bob", amount)
	mustOK(t, err)
	raw, err := json.Marshal(tx)
	mustOK(t, err)
	p := proposalProof{Round: r}
	for i, v := range l.voters {
		reply, err := v.start(begin{n.Height() + 1, r, append(raw, '\n')})
		mustOK(t, err)
		if i < ledger.Quorum {
			p.Reports = append(p.Reports, reply.Report)
		}
		if i == 0 {
			p.Block = reply.Candidate
		}
	}
	return p
}
func (l *bftLab) prepare(t *testing.T, p proposalProof) ledger.Certificate {
	t.Helper()
	qc := ledger.Certificate{Block: p.Block, Round: p.Round}
	for _, v := range l.voters[:3] {
		vote, err := v.prepare(p)
		mustOK(t, err)
		qc.Votes = append(qc.Votes, vote)
	}
	return qc
}
func (l *bftLab) restart(t *testing.T, i int) {
	t.Helper()
	n := l.voters[i].n
	var err error
	n.chain, err = l.cfg.Genesis.Open()
	mustOK(t, err)
	l.voters[i], err = restoreBFT(n)
	mustOK(t, err)
}

func TestBFTEquivocation(t *testing.T) {
	l := newBFTLab(t)
	a := l.round(t, 1, 12)
	b := a
	tx, err := l.wallet.SignAt(l.voters[0].n.chain.Chain, "alice", "bob", 27)
	mustOK(t, err)
	faulty := l.voters[3].n
	b.Block, err = faulty.chain.Propose(4, faulty.key, tx)
	mustOK(t, err)
	// Voter 4 equivocates while the coordinator shows two different payments.
	left := ledger.Certificate{Round: 1, Block: a.Block}
	right := ledger.Certificate{Round: 1, Block: b.Block}
	for i, v := range l.voters[:3] {
		p, q := a, &left
		if i == 2 {
			p, q = b, &right
		}
		vote, err := v.prepare(p)
		mustOK(t, err)
		q.Votes = append(q.Votes, vote)
	}
	for _, q := range []*ledger.Certificate{&left, &right} {
		vote, err := faulty.chain.Endorse(faulty.key, 4, 1, q.Block, ledger.Prepare)
		mustOK(t, err)
		q.Votes = append(q.Votes, vote)
	}
	l.restart(t, 0)
	if _, err = l.voters[0].prepare(b); err == nil {
		t.Fatal("double prepare after restart")
	}
	if _, err = l.voters[2].commit(right); err == nil {
		t.Fatal("accepted minority certificate")
	}
	mustOK(t, faulty.chain.CheckCertificate(left, ledger.Prepare))
	// The voter that prepared the losing candidate can still follow the proof.
	for _, v := range l.voters[:3] {
		if _, err := v.commit(left); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBFTPreparedRecovery(t *testing.T) {
	l := newBFTLab(t)
	p := l.round(t, 1, 250)
	q := l.prepare(t, p)
	// A commit certificate could be withheld. Restart before installing it.
	for i := range 3 {
		_, err := l.voters[i].commit(q)
		mustOK(t, err)
		l.restart(t, i)
	}
	next := l.round(t, 2, 100)
	if _, err := l.voters[0].commit(q); err == nil {
		t.Fatal("voted in old round after promise")
	}
	if _, err := l.voters[0].prepare(next); err == nil {
		t.Fatal("lost the prepared lock")
	}
	if _, err := l.cfg.required(l.voters[0].n.chain, 2, p.Reports); err == nil {
		t.Fatal("old promises replayed")
	}
	next.Block = p.Block
	second := l.prepare(t, next)
	final := ledger.Certificate{Round: 2, Block: p.Block}
	for _, v := range l.voters[:3] {
		vote, err := v.commit(second)
		mustOK(t, err)
		final.Votes = append(final.Votes, vote)
	}
	raw, err := json.Marshal(final)
	mustOK(t, err)
	for i, v := range l.voters {
		mustOK(t, v.install(raw))
		l.restart(t, i)
		n := l.voters[i].n.chain
		if n.Height() != 1 || n.Lookup(l.cfg.Genesis.Treasury).Balance != ledger.Supply-250 {
			t.Fatal("incorrect recovered history")
		}
		if err := n.Apply(raw); err == nil {
			t.Fatal("accepted replay")
		}
	}
}

func TestBFTProofBinding(t *testing.T) {
	l := newBFTLab(t)
	p := l.round(t, 1, 5)
	v := l.voters[0]
	duplicate := [][]byte{p.Reports[0], p.Reports[1], p.Reports[0]}
	if _, err := l.cfg.required(v.n.chain, 1, duplicate); err == nil {
		t.Fatal("duplicate promises")
	}
	q := l.prepare(t, p)
	raw, err := json.Marshal(q)
	mustOK(t, err)
	for _, bad := range [][]byte{p.Block, raw, nil} {
		if v.n.chain.Apply(bad) == nil {
			t.Fatal("missing final votes accepted")
		}
	}
	final := ledger.Certificate{Round: 1, Block: p.Block}
	for _, v := range l.voters {
		vote, err := v.commit(q)
		mustOK(t, err)
		final.Votes = append(final.Votes, vote)
	}
	for name, votes := range map[string][]ledger.Vote{
		"minority":    final.Votes[:2],
		"duplicate":   {final.Votes[0], final.Votes[0], final.Votes[1]},
		"wrong phase": q.Votes,
		"extra":       final.Votes,
	} {
		if v.n.chain.CheckCertificate(ledger.Certificate{Block: p.Block, Round: 1, Votes: votes}, ledger.Commit) == nil {
			t.Fatal(name)
		}
	}
	var tip string
	for i := range 2 {
		n, err := l.cfg.Genesis.Open()
		mustOK(t, err)
		c := ledger.Certificate{Block: p.Block, Round: 1, Votes: final.Votes[i : i+3]}
		raw, err := json.Marshal(c)
		mustOK(t, err)
		c.Round++
		if n.CheckCertificate(c, ledger.Commit) == nil {
			t.Fatal("wrong round")
		}
		mustOK(t, n.Apply(raw))
		if tip != "" && tip != n.Tip() {
			t.Fatal("signer subset changed tip")
		}
		tip = n.Tip()
	}
	g := l.cfg.Genesis
	g.Version = ledger.NetworkVersion
	raft, err := g.Open()
	mustOK(t, err)
	if raft.ID() == v.n.chain.ID() || raft.Apply(p.Block) == nil {
		t.Fatal("protocol confusion")
	}
	if _, err = l.cfg.CheckProof(bytes.NewReader([]byte("{}")), tip); err == nil {
		t.Fatal("empty proof")
	}
}

func TestBFTDurability(t *testing.T) {
	l := newBFTLab(t)
	v := l.voters[0]
	path := filepath.Join(v.n.dir, "bft.state")
	data, err := os.ReadFile(path)
	mustOK(t, err)
	data[0] ^= 1
	mustOK(t, os.WriteFile(path, data, 0600))
	if _, err = restoreBFT(v.n); err == nil {
		t.Fatal("corrupt state")
	}
	mustOK(t, os.Remove(path))
	if _, err = restoreBFT(v.n); err == nil {
		t.Fatal("missing state")
	}
	v.n.dir = filepath.Join(v.n.dir, "missing")
	if _, err = v.start(begin{Height: 1, Round: 2}); err == nil || !v.halted {
		t.Fatal("continued after storage failure")
	}
}

// Run the real TLS coordinator against four voters. Interrupt distribution
// after exactly one persisted lock, then recover without the wallet seed.
func TestBFTRelayRecovery(t *testing.T) {
	home := filepath.Join(t.TempDir(), "net")
	mustOK(t, InitBFT(home, [Count]string{"127.0.0.1:19001", "127.0.0.1:19002", "127.0.0.1:19003", "127.0.0.1:19004"}, testPass))
	c, w, err := Client(home, false, testPass)
	mustOK(t, err)
	defer w.Keys.Close()
	obs, _, err := Client(home, true, testPass)
	mustOK(t, err)
	ctx := t.Context()
	for i := range Count {
		id := uint64(i + 1)
		n := &node{id: id, cfg: c, dir: nodeDir(home, id)}
		keys, err := Keys(home, id, testPass)
		mustOK(t, err)
		mustOK(t, n.cfg.connect(id, keys))
		n.key, err = c.key(keys, id)
		keys.Close()
		mustOK(t, err)
		n.chain, err = c.Genesis.Open()
		mustOK(t, err)
		voter, err := restoreBFT(n)
		mustOK(t, err)
		srv := httptest.NewUnstartedServer(voter)
		srv.TLS = n.cfg.server
		srv.StartTLS()
		t.Cleanup(srv.Close)
		c.Hosts[i] = srv.Listener.Addr().String()
		obs.Hosts[i] = c.Hosts[i]
	}
	if _, err := obs.request(ctx, 1, "/bft/begin", []byte(`{"Height":1,"Round":100}`)); err == nil {
		t.Fatal("observer opened a round")
	}
	if _, err := c.request(ctx, 1, "/submit", []byte("{}")); err == nil {
		t.Fatal("Raft route enabled")
	}
	tx, err := c.Sign(ctx, w, "alice", "bob", 88)
	mustOK(t, err)
	other, err := c.Sign(ctx, w, "alice", "bob", 99)
	mustOK(t, err)
	n, err := c.Genesis.Open()
	mustOK(t, err)
	p, err := c.proposeBFT(ctx, n, tx, 1)
	mustOK(t, err)
	q, err := c.votes(ctx, n, p, ledger.Prepare, p)
	mustOK(t, err)
	raw, err := json.Marshal(q)
	mustOK(t, err)
	_, err = c.request(ctx, 4, "/bft/commit", raw)
	mustOK(t, err)
	if err = obs.Preflight(ctx, io.Discard); err == nil {
		t.Fatal("ignored unfinished payment")
	}
	if _, err = c.submitBFT(ctx, other); err == nil {
		t.Fatal("replaced prepared payment")
	}
	recovered, err := c.Recover(ctx)
	mustOK(t, err)
	if recovered.Height() != 1 || recovered.Lookup(c.Genesis.Treasury).Balance != ledger.Supply-88 {
		t.Fatal("wrong payment recovered")
	}
	mustOK(t, obs.Preflight(ctx, io.Discard))
}
