package ledger

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
func fixture(t *testing.T) Store {
	t.Helper()
	s := Store{Home: filepath.Join(t.TempDir(), "data")}
	must(s.Init([]byte("local test credentials")))
	return s
}
func pay(s Store, from, to string, n uint64) *Chain {
	return must(s.Submit(must(s.Sign(from, to, n))))
}
func TestRestartAndConservation(t *testing.T) {
	s := fixture(t)
	a, b := must(s.Resolve("alice")), must(s.Resolve("bob"))
	c := must(s.Replay())
	if c.Height() != 0 || c.ID() != c.Tip() || c.Lookup(a).Balance != Supply {
		t.Fatal("bad genesis")
	}
	pay(s, "alice", b, 250)
	tip := pay(s, "bob", "alice", 40).Tip()
	if err := os.RemoveAll(filepath.Join(s.Home, "keys")); err != nil {
		t.Fatal(err)
	}
	reopened := must((Store{Home: s.Home}).Replay())
	if reopened.CheckTip(tip) != nil || reopened.Height() != 2 || reopened.Lookup(a) != (Account{Supply - 210, 1}) || reopened.Lookup(b) != (Account{210, 1}) {
		t.Fatal("keyless replay mismatch")
	}
}
func TestBadTransfers(t *testing.T) {
	s := fixture(t)
	for _, tc := range []struct {
		from, to string
		amount   uint64
	}{
		{"alice", "alice", 1}, {"alice", "bob", 0}, {"bob", "alice", 1}, {"alice", "bob", Supply + 1},
		{"alice", "bob", math.MaxUint64}, {"alice", "../bob", 5}, {"producer", "bob", 1},
	} {
		if _, err := s.Sign(tc.from, tc.to, tc.amount); err == nil {
			t.Fatalf("accepted %+v", tc)
		}
	}
}
func TestSignedFields(t *testing.T) {
	s := fixture(t)
	dest := must(s.NewWallet("carol"))
	tip := must(s.Replay()).Tip()
	cases := map[string]func(*Transfer){
		"signature":         func(tx *Transfer) { tx.Signature[1] ^= 1 },
		"missing signature": func(tx *Transfer) { tx.Signature = nil },
		"amount":            func(tx *Transfer) { tx.Payment.Amount++ },
		"recipient":         func(tx *Transfer) { tx.Payment.To = dest },
		"nonce":             func(tx *Transfer) { tx.Payment.Nonce++ },
		"sender key":        func(tx *Transfer) { tx.Payment.Key = nil },
		"chain":             func(tx *Transfer) { tx.Payment.Chain = "other" },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			tx := must(s.Sign("alice", "bob", 7))
			change(&tx)
			if _, err := s.Submit(tx); err == nil {
				t.Fatal("accepted modified transfer")
			}
			if must(s.Replay()).Tip() != tip {
				t.Fatal("rejection mutated tip")
			}
		})
	}
}
func TestReplayAndChainBinding(t *testing.T) {
	s, other := fixture(t), fixture(t)
	tx := must(s.Sign("alice", "bob", 9))
	if _, err := other.Submit(tx); err == nil || !strings.Contains(err.Error(), "wrong chain") {
		t.Fatal("missing chain check")
	}
	must(s.Submit(tx))
	if _, err := s.Submit(tx); err == nil || !strings.Contains(err.Error(), "nonce") {
		t.Fatal("accepted replay")
	}
}
func TestCorruptBlock(t *testing.T) {
	for name, change := range map[string]func(*Block){
		"signature":      func(b *Block) { b.Signature[0] ^= 1 },
		"parent":         func(b *Block) { b.Header.Previous = "other" },
		"height":         func(b *Block) { b.Header.Height++ },
		"time":           func(b *Block) { b.Header.Unix++ },
		"signed content": func(b *Block) { b.Header.Transfer.Payment.Amount++ },
	} {
		t.Run(name, func(t *testing.T) {
			s := fixture(t)
			pay(s, "alice", "bob", 1)
			b := must(s.ReadBlock(1))
			change(&b)
			if err := os.WriteFile(s.blockPath(1), append(must(json.Marshal(b)), '\n'), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Replay(); err == nil {
				t.Fatal("corruption passed")
			}
		})
	}
}
func TestProducerCannotAuthorizeSender(t *testing.T) {
	s := fixture(t)
	tx := must(s.Sign("alice", "bob", 1))
	tx.Payment.Amount = 5
	c := must(s.Replay())
	_, err := s.commit(c, Header{Height: 1, Previous: c.Tip(), Unix: c.last, Transfer: &tx}, must(s.key("producer")))
	if err == nil {
		t.Fatal("accepted altered amount")
	}
}
func TestTruncationAndGap(t *testing.T) {
	s := fixture(t)
	pay(s, "alice", "bob", 1)
	tip := pay(s, "alice", "bob", 2).Tip()
	if err := os.Remove(s.blockPath(2)); err != nil {
		t.Fatal(err)
	}
	if must(s.Replay()).CheckTip(tip) == nil {
		t.Fatal("checkpoint accepted truncated chain")
	}
	pay(s, "alice", "bob", 2)
	if err := os.Remove(s.blockPath(1)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Replay(); err == nil {
		t.Fatal("accepted gap")
	}
}
func TestConcurrentSubmission(t *testing.T) {
	s := fixture(t)
	tx := must(s.Sign("alice", "bob", Supply))
	results := make(chan error, 2)
	for range 2 {
		go func() { _, err := s.Submit(tx); results <- err }()
	}
	one, two := <-results, <-results
	if (one == nil) == (two == nil) {
		t.Fatalf("expected exactly one commit, got %v and %v", one, two)
	}
	c := must(s.Replay())
	if c.Height() != 1 || c.Lookup(must(s.Resolve("bob"))).Balance != Supply {
		t.Fatal("bad concurrent result")
	}
}
func TestCanonicalInput(t *testing.T) {
	s := fixture(t)
	tx := must(s.Sign("alice", "bob", 9))
	line := string(must(json.Marshal(tx))) + "\n"
	for _, bad := range []string{line + line, " " + line, `{"extra":1,` + line[1:], `{"signature":"",` + line[1:], strings.Repeat(" ", MaxRecord+1)} {
		if _, err := DecodeTransfer([]byte(bad)); err == nil {
			t.Fatal("accepted noncanonical input")
		}
	}
	must(s.Submit(must(DecodeTransfer([]byte(line)))))
}
func TestWalletFiles(t *testing.T) {
	s := fixture(t)
	if _, err := s.NewWallet("alice"); err == nil {
		t.Fatal("overwrote key")
	}
	if _, err := s.Init([]byte("local test credentials")); err == nil {
		t.Fatal("overwrote chain")
	}
	if _, err := s.NewWallet("../outside"); err == nil {
		t.Fatal("unsafe name")
	}
	path := must(s.keyPath("alice"))
	if must(os.Stat(path)).Mode().Perm() != 0600 {
		t.Fatal("expected private seed permissions")
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Sign("alice", "bob", 1); err == nil {
		t.Fatal("accepted broad permissions")
	}
}
