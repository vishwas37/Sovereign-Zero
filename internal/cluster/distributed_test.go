package cluster

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vishwas37/Sovereign-Zero/ledger"
)

func payment(t *testing.T, l *bftLab, amount uint64) []byte {
	t.Helper()
	tx, err := l.wallet.SignAt(l.voters[0].n.chain.Chain, "alice", "bob", amount)
	mustOK(t, err)
	data, err := json.Marshal(tx)
	mustOK(t, err)
	return append(data, '\n')
}

func TestDistributedQueueRestart(t *testing.T) {
	l := newVersionedLab(t, ledger.DistributedVersion)
	v := l.voters[0]
	q := queued{1, v.n.chain.Tip(), payment(t, l, 50)}
	mustOK(t, v.enqueue(q))
	l.restart(t, 0)
	v = l.voters[0]
	mustOK(t, v.enqueue(q))
	for _, bad := range []queued{{1, q.Previous, payment(t, l, 75)}, {2, q.Previous, q.Transaction}, {1, "bad", q.Transaction}, {1, q.Previous, []byte("bad")}} {
		if v.enqueue(bad) == nil {
			t.Fatal("accepted invalid or competing queue entry")
		}
	}
	if !bytes.Equal(v.d.Pending, q.Transaction) || v.n.chain.Height() != 0 {
		t.Fatal("queue changed or settled prematurely")
	}
	v.d.Pending[1] ^= 1
	mustOK(t, v.persist())
	if _, err := restoreBFT(v.n); err == nil {
		t.Fatal("restored invalid pending payment")
	}
}

func TestDistributedRotation(t *testing.T) {
	l := newVersionedLab(t, ledger.DistributedVersion)
	v := l.voters[0]
	now := time.Unix(400, 0)
	if slot(now) != 100 || coordinator(slot(now)) != 1 || coordinator(slot(now.Add(slotDuration))) != 2 {
		t.Fatal("bad rotation")
	}
	raw := payment(t, l, 30)
	for _, bad := range []struct{ sender, round uint64 }{{1, 99}, {1, 101}, {2, 100}, {0, 100}, {Observer, 100}} {
		body, _ := json.Marshal(begin{1, bad.round, raw})
		if _, err := v.post(bad.sender, "/bft/begin", body, now); err == nil {
			t.Fatal("accepted out-of-slot request")
		}
	}
	if v.d.Round != 0 || v.d.Pending != nil {
		t.Fatal("invalid request changed durable state")
	}
	body, _ := json.Marshal(begin{1, 100, raw})
	_, err := v.post(1, "/bft/begin", body, now)
	mustOK(t, err)
	l.restart(t, 0)
	if _, err = l.voters[0].post(1, "/bft/begin", body, now); err == nil {
		t.Fatal("promised the same round twice")
	}
}

// Coordinator 1 disappears after collecting a prepare certificate and
// forwarding it to only two validators. Coordinator 2 must carry it forward
// even when offered another valid payment for the same nonce.
func TestDistributedInterruptedRound(t *testing.T) {
	l := newVersionedLab(t, ledger.DistributedVersion)
	p := l.round(t, 100, 50)
	qc := l.prepare(t, p)
	for _, i := range []int{0, 1} {
		_, err := l.voters[i].commit(qc)
		mustOK(t, err)
		l.restart(t, i)
	}
	now := time.Unix(404, 0)
	raw := payment(t, l, 70)
	next := proposalProof{Round: 101}
	survivors := l.voters[1:]
	for _, v := range survivors {
		msg, _ := json.Marshal(begin{1, 101, raw})
		data, err := v.post(2, "/bft/begin", msg, now)
		mustOK(t, err)
		var reply response
		mustOK(t, json.Unmarshal(data, &reply))
		next.Reports = append(next.Reports, reply.Report)
		next.Block = reply.Candidate
	}
	if _, err := survivors[0].prepare(next); err == nil {
		t.Fatal("discarded prepared transaction")
	}
	next.Block = p.Block
	q := ledger.Certificate{Block: p.Block, Round: 101}
	for _, v := range survivors {
		vote, err := v.prepare(next)
		mustOK(t, err)
		q.Votes = append(q.Votes, vote)
	}
	final := ledger.Certificate{Block: p.Block, Round: 101}
	for _, v := range survivors {
		vote, err := v.commit(q)
		mustOK(t, err)
		final.Votes = append(final.Votes, vote)
	}
	record, _ := json.Marshal(final)
	for i, v := range l.voters {
		mustOK(t, v.install(record))
		l.restart(t, i)
		recovered := l.voters[i]
		if recovered.d.Pending != nil || recovered.d.Prepared != nil || recovered.n.chain.Height() != 1 ||
			recovered.n.chain.Lookup(l.cfg.Genesis.Treasury).Balance != ledger.Supply-50 {
			t.Fatal("incorrect settlement")
		}
		if recovered.install(record) == nil {
			t.Fatal("settled payment twice")
		}
	}
}

func TestDistributedRoleBoundaries(t *testing.T) {
	c := Config{Genesis: ledger.Manifest{Version: ledger.DistributedVersion}}
	for i := range c.pins {
		c.pins[i] = &x509.Certificate{Raw: []byte{byte(i)}, NotAfter: time.Now().Add(time.Hour)}
	}
	c.self = c.pins[1]
	for i, cert := range c.pins {
		voter := i > 0 && i <= Count
		for path, allowed := range map[string]bool{"queue": i == 0, "begin": voter, "prepare": voter, "commit": voter, "install": voter || i == 0, "other": false} {
			r := httptest.NewRequest(http.MethodPost, "https://test/bft/"+path, nil)
			r.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{cert}}, PeerCertificates: []*x509.Certificate{cert}}
			if (c.authorize(r) == i) != allowed {
				t.Errorf("unexpected role %d for %s", i, path)
			}
		}
	}
}

func TestDistributedRoster(t *testing.T) {
	dir := t.TempDir()
	for id := uint64(0); id <= Observer; id++ {
		home := filepath.Join(dir, role(id))
		host := ""
		if id > 0 && id <= Count {
			host = "127.0.0.1:700" + role(id)[5:]
		}
		mustOK(t, Enroll(home, id, host, testPass))
		data, err := os.ReadFile(filepath.Join(home, "public.json"))
		mustOK(t, err)
		mustOK(t, os.WriteFile(home+".json", data, 0600))
	}
	c, err := Assemble(dir)
	mustOK(t, err)
	raw, err := json.Marshal(c)
	mustOK(t, err)
	path := filepath.Join(dir, "roster.json")
	mustOK(t, os.WriteFile(path, raw, 0600))
	home := filepath.Join(dir, "node-1")
	if Join(home, path, "untrusted", testPass) == nil {
		t.Fatal("accepted untrusted pin")
	}
	mustOK(t, Join(home, path, c.Fingerprint(), testPass))
	keys, err := Keys(home, 1, testPass)
	mustOK(t, err)
	defer keys.Close()
	mustOK(t, c.connect(1, keys))
	downgrade := c
	downgrade.Genesis.Version = ledger.BFTVersion
	if downgrade.connect(1, keys) == nil {
		t.Fatal("accepted downgraded protocol on pinned home")
	}
	c.Hosts[1] = "127.0.0.1:1234"
	if c.connect(1, keys) == nil {
		t.Fatal("accepted changed roster")
	}
	mustOK(t, os.Remove(filepath.Join(home, "network.json")))
	mustOK(t, os.Remove(filepath.Join(home, "node-1", "bft.state")))
	original, err := Assemble(dir)
	mustOK(t, err)
	if Join(home, path, original.Fingerprint(), testPass) == nil {
		t.Fatal("reinitialised missing state")
	}
	original.Hosts[0] = original.Hosts[1]
	if validateRoster(&original) == nil {
		t.Fatal("duplicate endpoint")
	}
	original.Hosts[0] = "203.0.113.4:1234"
	if validateRoster(&original) == nil {
		t.Fatal("public endpoint")
	}
}
