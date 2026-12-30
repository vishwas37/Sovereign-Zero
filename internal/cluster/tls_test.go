package cluster

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"
)

func serveTest(t *testing.T, l lab, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	cfg := l.cfg
	if err := cfg.connect(1, l.voter); err != nil {
		t.Fatal(err)
	}
	srv.TLS = cfg.server
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func TestTLSHandshake(t *testing.T) {
	l := setup(t)
	srv := serveTest(t, l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	client := l.cfg.clients[0]
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	cs := resp.TLS
	if cs == nil || cs.Version != tls.VersionTLS13 || cs.CurveID != tls.SecP384r1MLKEM1024 || len(cs.VerifiedChains) == 0 || cs.PeerCertificates[0].SignatureAlgorithm != x509.MLDSA87 {
		t.Fatal("unexpected TLS parameters")
	}
	t.Logf("TLS 1.3, %s, %s, %s", cs.CurveID, cs.PeerCertificates[0].SignatureAlgorithm, tls.CipherSuiteName(cs.CipherSuite))
	if r, err := l.cfg.clients[1].Get(srv.URL); err == nil {
		r.Body.Close()
		t.Fatal("accepted wrong server")
	}
	for _, tc := range []struct {
		name   string
		change func(*tls.Config)
	}{
		{"no certificate", func(c *tls.Config) { c.Certificates = nil }},
		{"classical only", func(c *tls.Config) { c.CurvePreferences = []tls.CurveID{tls.CurveP384} }},
		{"old protocol", func(c *tls.Config) {
			c.MinVersion = tls.VersionTLS12
			c.MaxVersion = tls.VersionTLS12
			c.CurvePreferences = []tls.CurveID{tls.CurveP384}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := client.Transport.(*http.Transport).Clone()
			tc.change(tr.TLSClientConfig)
			other := &http.Client{Transport: tr, Timeout: client.Timeout}
			if r, err := other.Get(srv.URL); err == nil {
				r.Body.Close()
				t.Fatal("accepted unauthorized handshake")
			}
		})
	}
	if r, err := client.Get(strings.Replace(srv.URL, "https:", "http:", 1)); err == nil {
		r.Body.Close()
		if r.StatusCode != 400 {
			t.Fatal("accepted plaintext")
		}
	}
}

func TestRoleBoundaries(t *testing.T) {
	l := setup(t)
	n := node{cfg: l.cfg, chain: l.chain, key: l.key, id: 1, inbox: make(chan *pb.Message, 2)}
	n.view.Store(&view{Status: Status{ID: 1, Chain: l.chain.ID(), Tip: l.chain.Tip()}})
	srv := serveTest(t, l, n.handler())
	observer, _, err := Client(l.home, true, testPass)
	if err != nil {
		t.Fatal(err)
	}
	observer.Hosts[0] = srv.Listener.Addr().String()
	if _, err := observer.Inspect(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	peer := l.cfg
	keys, err := Keys(l.home, 2, testPass)
	if err != nil {
		t.Fatal(err)
	}
	defer keys.Close()
	if err = peer.connect(2, keys); err != nil {
		t.Fatal(err)
	}
	check := func(c Config, path string, raw []byte, want int) {
		t.Helper()
		r, err := c.clients[0].Post(srv.URL+path, "application/json", strings.NewReader(string(raw)))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		io.Copy(io.Discard, r.Body)
		if r.StatusCode != want {
			t.Fatalf("got %d for %s, want %d", r.StatusCode, path, want)
		}
	}
	check(observer, "/submit", nil, 403)
	check(l.cfg, "/raft", nil, 403)
	check(peer, "/submit", nil, 403)
	for _, id := range []uint64{3, 2} {
		k, err := Keys(l.home, id, testPass)
		if err != nil {
			t.Fatal(err)
		}
		signer, err := l.cfg.key(k, id)
		k.Close()
		if err != nil {
			t.Fatal(err)
		}
		m := &pb.Message{Type: pb.MsgVote.Enum(), From: proto.Uint64(id), To: proto.Uint64(1), Term: proto.Uint64(3)}
		data, err := proto.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		p, err := seal(signer, id, l.chain.ID(), "peer", data)
		if err != nil {
			t.Fatal(err)
		}
		want := 403
		if id == 2 {
			want = 204
		}
		check(peer, "/raft", p, want)
	}
	if len(n.inbox) != 1 {
		t.Fatal("expected one authorized packet")
	}
}
