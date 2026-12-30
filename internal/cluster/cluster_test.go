package cluster

import (
	"context"
	"crypto/mldsa"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vishwas37/Sovereign-Zero/internal/vault"
	"github.com/vishwas37/Sovereign-Zero/ledger"
	"go.etcd.io/raft/v3"
	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"
)

var testPass = []byte("temporary test credentials")

type lab struct {
	wallet    ledger.Store
	voter     *vault.Keys
	home, dir string
	cfg       Config
	key       *mldsa.PrivateKey
	chain     *ledger.Network
}

func setup(t *testing.T) lab {
	t.Helper()
	home := filepath.Join(t.TempDir(), "net")
	hosts := [Count]string{"127.0.0.1:18701", "127.0.0.1:18702", "127.0.0.1:18703", "127.0.0.1:18704"}
	if err := Init(home, hosts, testPass); err != nil {
		t.Fatal(err)
	}
	cfg, w, err := Client(home, false, testPass)
	if err != nil {
		t.Fatal(err)
	}
	n, err := cfg.Genesis.Open()
	if err != nil {
		t.Fatal(err)
	}
	dir := nodeDir(home, 1)
	t.Cleanup(w.Keys.Close)
	voter, err := Keys(home, 1, testPass)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(voter.Close)
	key, err := cfg.key(voter, 1)
	if err != nil {
		t.Fatal(err)
	}
	return lab{w, voter, home, dir, cfg, key, n}
}

func TestMembership(t *testing.T) {
	l := setup(t)
	g := l.cfg.Genesis
	g.Validators[2] = g.Validators[1]
	if _, err := g.Open(); err == nil {
		t.Fatal("repeated validator")
	}
	if err := Init(l.home, l.cfg.Hosts, testPass); err == nil {
		t.Fatal("overwrote existing cluster")
	}
	if _, err := l.cfg.key(l.voter, 2); err == nil {
		t.Fatal("wrong voter key")
	}
	for _, addr := range []string{"0.0.0.0:1090", "example.org:80", "8.8.8.8:80", "127.0.0.1:18702", "127.0.0.1:0"} {
		h := l.cfg.Hosts
		h[0] = addr
		if checkHosts(h) == nil {
			t.Fatal(addr)
		}
	}
}

func TestPeerPackets(t *testing.T) {
	l := setup(t)
	makePacket := func(typ pb.MessageType, from uint64) []byte {
		m := &pb.Message{Type: typ.Enum(), From: proto.Uint64(from), To: proto.Uint64(2), Term: proto.Uint64(3)}
		raw, err := proto.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		data, err := seal(l.key, 1, l.chain.ID(), "peer", raw)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	good := makePacket(pb.MsgVote, 1)
	if _, err := l.cfg.incoming(l.chain.ID(), 2, good); err != nil {
		t.Fatal(err)
	}
	var p packet
	if err := json.Unmarshal(good, &p); err != nil {
		t.Fatal(err)
	}
	p.Data[0] ^= 1
	changed, _ := json.Marshal(p)
	for _, tc := range []struct {
		name  string
		id    uint64
		chain string
		data  []byte
	}{
		{"incorrect recipient", 3, l.chain.ID(), good},
		{"foreign chain", 2, "other", good},
		{"changed message", 2, l.chain.ID(), changed},
		{"sender mismatch", 2, l.chain.ID(), makePacket(pb.MsgVote, 3)},
		{"local event", 2, l.chain.ID(), makePacket(pb.MsgHup, 1)},
		{"forwarded proposal", 2, l.chain.ID(), makePacket(pb.MsgProp, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := l.cfg.incoming(tc.chain, tc.id, tc.data); err == nil {
				t.Fatal("accepted packet")
			}
		})
	}
}

func TestHistory(t *testing.T) {
	l := setup(t)
	tx, err := l.wallet.SignAt(l.chain.Chain, "alice", "bob", 20)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = l.chain.Propose(2, l.key, tx); err == nil {
		t.Fatal("mismatched signer")
	}
	data, err := l.chain.Propose(1, l.key, tx)
	if err != nil {
		t.Fatal(err)
	}
	var b ledger.NetworkBlock
	if err = json.Unmarshal(data, &b); err != nil {
		t.Fatal(err)
	}
	b.Signature[0] ^= 1
	other, _ := json.Marshal(b)
	for _, bad := range [][]byte{other, append([]byte(" "), data...), data[1:]} {
		if l.chain.Apply(bad) == nil || l.chain.Height() != 0 {
			t.Fatal("accepted invalid block")
		}
	}
	if err = l.chain.Apply(data); err != nil {
		t.Fatal(err)
	}
	if l.chain.Apply(data) == nil || l.chain.Height() != 1 || l.chain.Lookup(tx.Payment.To).Balance != 20 {
		t.Fatal("bad replay")
	}
	if _, err = l.chain.Propose(1, l.key, tx); err == nil {
		t.Fatal("accepted spent nonce")
	}
	foreign := setup(t)
	if _, err = foreign.chain.Propose(1, foreign.key, tx); err == nil {
		t.Fatal("cross-chain transfer")
	}
}

func TestDiskRecovery(t *testing.T) {
	l := setup(t)
	d, m, err := restore(l.dir, 1, l.chain.ID())
	if err != nil {
		t.Fatal(err)
	}
	entry := &pb.Entry{Term: proto.Uint64(2), Index: proto.Uint64(2)}
	ready := raft.Ready{Entries: []*pb.Entry{entry}, HardState: &pb.HardState{Term: proto.Uint64(2), Vote: proto.Uint64(3), Commit: proto.Uint64(2)}}
	if err = d.persist(l.dir, m, ready); err != nil {
		t.Fatal(err)
	}
	d, m, err = restore(l.dir, 1, l.chain.ID())
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Entries) != 1 || d.Hard.GetCommit() != 2 || d.Hard.GetVote() != 3 {
		t.Fatal("lost state")
	}
	if d.persist(l.dir, m, ready) == nil {
		t.Fatal("replaced committed entry")
	}
	if _, _, err = restore(l.dir, 2, l.chain.ID()); err == nil {
		t.Fatal("swapped identity")
	}
	path := filepath.Join(l.dir, "raft.state")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-1] ^= 1
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err = restore(l.dir, 1, l.chain.ID()); err == nil {
		t.Fatal("corrupt state")
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, _, err = restore(l.dir, 1, l.chain.ID()); err == nil {
		t.Fatal("missing state")
	}
}

func TestStaleStatus(t *testing.T) {
	l := setup(t)
	s := Status{ID: 1, Challenge: "old", Chain: l.chain.ID(), Tip: l.chain.Tip()}
	raw, _ := json.Marshal(s)
	signed, err := seal(l.key, 1, l.chain.ID(), "status", raw)
	if err != nil {
		t.Fatal(err)
	}
	srv := serveTest(t, l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(signed) }))
	defer srv.Close()
	l.cfg.Hosts[0] = srv.Listener.Addr().String()
	if _, err = l.cfg.Inspect(context.Background(), 1); err == nil || !strings.Contains(err.Error(), "invalid status") {
		t.Fatal("old signed status accepted")
	}
}
