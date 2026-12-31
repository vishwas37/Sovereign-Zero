package explorer

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vishwas37/Sovereign-Zero/internal/cluster"
	"github.com/vishwas37/Sovereign-Zero/ledger"
)

type fakeSource struct {
	reports [cluster.Count]cluster.Status
	hashes  []string
	fail    bool
	calls   int
}

func (f *fakeSource) Inspect(_ context.Context, id uint64) (cluster.Status, error) {
	s := f.reports[id-1]
	if s.ID == 0 {
		return s, errors.New("unreachable")
	}
	return s, nil
}
func (f *fakeSource) ReplayWith(_ context.Context, s cluster.Status, visit func(ledger.NetworkHeader, string)) (*ledger.Network, error) {
	f.calls++
	for i, hash := range f.hashes {
		visit(ledger.NetworkHeader{Height: uint64(i + 1)}, hash)
	}
	if f.fail {
		return nil, errors.New("tip mismatch")
	}
	return nil, nil
}
func sample(n int, hashes ...string) *fakeSource {
	f := &fakeSource{hashes: hashes}
	for i := range n {
		f.reports[i] = cluster.Status{ID: uint64(i + 1), Height: uint64(len(hashes)), Chain: "genesis", Tip: hashes[len(hashes)-1], Challenge: "private challenge"}
	}
	return f
}
func TestQuorumAndCache(t *testing.T) {
	f := sample(3, "a")
	f.reports[3] = cluster.Status{ID: 4, Height: 1, Chain: "genesis", Tip: "b"}
	v := poll(t.Context(), f, ledger.Manifest{}, snapshot{})
	if v.Warning != "" || v.History == nil || v.History.Tip != "a" || v.Voters[3].Tip != "b" {
		t.Fatal("failed to identify majority")
	}
	again := poll(t.Context(), f, ledger.Manifest{}, v)
	if again.History != v.History || f.calls != 1 {
		t.Fatal("unchanged verified tip replayed")
	}
	f.reports[2].Tip = "b"
	split := poll(t.Context(), f, ledger.Manifest{}, again)
	if split.Warning == "" || split.History != v.History || split.Verified != again.Verified {
		t.Fatal("split vote accepted")
	}
	if x := poll(t.Context(), f, ledger.Manifest{}, snapshot{}); x.History != nil || x.Warning == "" {
		t.Fatal("initial split vote disclosed history")
	}
}
func TestFailedReplayAndRollback(t *testing.T) {
	v := poll(t.Context(), sample(4, "a", "b"), ledger.Manifest{}, snapshot{})
	invalid := sample(4, "a", "b", "c")
	invalid.fail = true
	for _, bad := range []*fakeSource{invalid, sample(2, "a", "b", "c"), sample(4, "a"), sample(4, "a", "x"), sample(4, "a", "x", "y")} {
		next := poll(t.Context(), bad, ledger.Manifest{}, v)
		if next.Warning == "" || next.History != v.History || next.Verified != v.Verified {
			t.Fatal("lost last good history")
		}
	}
	ok := poll(t.Context(), sample(3, "a", "b", "c"), ledger.Manifest{}, v)
	if ok.Warning != "" || ok.History.Tip != "c" {
		t.Fatal("did not recover")
	}
}
func TestReadOnlyRoutes(t *testing.T) {
	h := &handler{host: "127.0.0.1:8787"}
	for _, tt := range []struct {
		method, path, host, origin string
		code                       int
	}{
		{"GET", "/", "", "", 200}, {"GET", "/app.js", "", "", 200}, {"GET", "/style.css", "", "", 200},
		{"POST", "/snapshot.json", "", "", 405}, {"GET", "/submit", "", "", 404},
		{"GET", "/snapshot.json", "", "", 503}, {"GET", "/network.json", "", "", 404},
		{"GET", "/snapshot.json", "example.com", "", 403}, {"GET", "/", "", "https://other.example", 403},
	} {
		r := httptest.NewRequest(tt.method, "http://"+h.host+tt.path, nil)
		if tt.host != "" {
			r.Host = tt.host
		}
		r.Header.Set("Origin", tt.origin)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tt.code || w.Header().Get("Content-Security-Policy") == "" || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%v got %d", tt, w.Code)
		}
	}
	data, _ := json.Marshal(poll(t.Context(), sample(4, "a"), ledger.Manifest{}, snapshot{}))
	h.data.Store(&data)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "http://"+h.host+"/snapshot.json", nil))
	if w.Code != 200 || w.Body.String() != string(data) {
		t.Fatal("snapshot unavailable")
	}
	for _, private := range []string{"challenge", "sender_key", "signature", "certificate", "hosts", "password"} {
		if strings.Contains(w.Body.String(), private) {
			t.Fatal(private)
		}
	}
}
func TestRecording(t *testing.T) {
	data, err := assets.ReadFile("web/snapshot.json")
	if err != nil {
		t.Fatal(err)
	}
	var v snapshot
	if err = json.Unmarshal(data, &v); err != nil || v.Mode != "demo" || v.Warning != "" || v.History == nil {
		t.Fatal("bad demo")
	}
	h := v.History
	balances := map[string]uint64{h.Treasury: h.Supply}
	nonces := map[string]uint64{}
	tip := h.Chain
	authors := map[uint64]bool{}
	for i, b := range h.Blocks {
		if b.Height != uint64(i+1) || b.Previous != tip || b.Amount == 0 || b.Amount > balances[b.From] || b.Nonce != nonces[b.From]+1 || !ledger.ValidAddress(b.To) {
			t.Fatal("inconsistent demo", i)
		}
		balances[b.From] -= b.Amount
		balances[b.To] += b.Amount
		nonces[b.From]++
		authors[b.Author] = true
		tip = b.Hash
	}
	if tip != h.Tip || len(h.Blocks) != 24 || len(balances) != 8 || len(authors) < 2 || h.Supply != ledger.Supply {
		t.Fatal("incomplete recording")
	}
}
