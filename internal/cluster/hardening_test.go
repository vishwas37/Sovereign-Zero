package cluster

import (
	"bytes"
	"context"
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

func TestStrictRoundEnvelope(t *testing.T) {
	l := newVersionedLab(t, ledger.DistributedVersion)
	v := l.voters[0]
	now := time.Unix(400, 0)
	raw, err := json.Marshal(begin{1, 100, payment(t, l, 10)})
	mustOK(t, err)
	for _, extra := range []string{`"Round":100`, `"round":100`, `"other":null`} {
		body := append([]byte("{"+extra+","), raw[1:]...)
		if _, err := v.post(1, "/bft/begin", body, now); err == nil {
			t.Fatal("ambiguous request accepted")
		}
	}
	l.restart(t, 0)
	v = l.voters[0]
	if v.d.Round != 0 || v.d.Pending != nil {
		t.Fatal("rejected request left a durable promise")
	}
	_, err = v.post(1, "/bft/begin", raw, now)
	mustOK(t, err)
}

func TestStrictSetupAndProof(t *testing.T) {
	l := newVersionedLab(t, ledger.DistributedVersion)
	n := l.voters[0].n.chain
	raw, err := json.Marshal(proof{Chain: n.ID()})
	mustOK(t, err)
	_, err = l.cfg.CheckProof(bytes.NewReader(raw), n.Tip())
	mustOK(t, err)
	duplicate := append([]byte(`{"Records":null,`), raw[1:]...)
	if _, err = l.cfg.CheckProof(bytes.NewReader(duplicate), n.Tip()); err == nil {
		t.Fatal("ambiguous proof")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "network.json")
	for i := range Count {
		l.cfg.Hosts[i] = "127.0.0.1:800" + role(uint64(i + 1))[5:]
	}
	raw, err = json.Marshal(l.cfg)
	mustOK(t, err)
	mustOK(t, os.WriteFile(path, raw, 0600))
	_, err = readConfig(dir)
	mustOK(t, err)
	for _, data := range [][]byte{
		append([]byte(`{"Hosts":null,`), raw[1:]...),
		bytes.Replace(raw, []byte(`"Hosts":[`), []byte(`"Hosts":["127.0.0.1:1234",`), 1),
		append(raw, bytes.Repeat([]byte(" "), limit)...),
	} {
		mustOK(t, os.WriteFile(path, data, 0600))
		if _, err := readConfig(dir); err == nil {
			t.Fatal("invalid network configuration")
		}
	}
}

func TestRegularNetworkFiles(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	mustOK(t, os.WriteFile(target, []byte("state"), 0600))
	link := filepath.Join(dir, "link")
	mustOK(t, os.Symlink(target, link))
	for _, path := range []string{link, dir} {
		if _, err := readState(path); err == nil {
			t.Fatal("accepted linked or non-regular voter state")
		}
		if _, err := readSetup(path); err == nil {
			t.Fatal("accepted linked or non-regular public enrollment")
		}
		if f, err := regularFile(path, os.O_CREATE|os.O_RDWR); err == nil {
			f.Close()
			t.Fatal("accepted invalid lock file")
		}
	}
}

func TestEnrollmentCertificateRoles(t *testing.T) {
	leaf := &x509.Certificate{DNSNames: []string{"observer.sz.invalid"}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	if !validCertificateRole(leaf, Observer) {
		t.Fatal("observer rejected")
	}
	leaf.ExtKeyUsage = append(leaf.ExtKeyUsage, x509.ExtKeyUsageServerAuth)
	if validCertificateRole(leaf, Observer) {
		t.Fatal("server identity accepted for observer")
	}
	leaf.DNSNames[0] = "node-1.sz.invalid"
	if !validCertificateRole(leaf, 1) {
		t.Fatal("validator rejected")
	}
	leaf.DNSNames[0] = "*.sz.invalid"
	if validCertificateRole(leaf, 1) {
		t.Fatal("wildcard role accepted")
	}
}

func roleRequest(c Config, id uint64, method, path string, body []byte) *http.Request {
	r := httptest.NewRequest(method, "https://test"+path, bytes.NewReader(body))
	cert := c.pins[id]
	r.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{cert}}, PeerCertificates: []*x509.Certificate{cert}}
	return r
}

func TestCertificateWindowOnReusedConnection(t *testing.T) {
	c := Config{}
	now := time.Now()
	c.self = &x509.Certificate{NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour)}
	c.pins[0] = &x509.Certificate{Raw: []byte{1}, NotAfter: now.Add(time.Hour)}
	r := roleRequest(c, 0, "GET", "/status", nil)
	if c.authorize(r) != 0 {
		t.Fatal("valid connection rejected")
	}
	c.pins[0].NotAfter = now
	if c.authorize(r) >= 0 {
		t.Fatal("expired peer")
	}
	c.pins[0].NotAfter = now.Add(time.Hour)
	c.self.NotAfter = now
	if c.authorize(r) >= 0 {
		t.Fatal("expired server")
	}
	if certificateCurrent(c.self, now) || certificateCurrent(c.self, now.Add(-2*time.Hour)) {
		t.Fatal("incorrect validity boundaries")
	}
}

func TestBFTAdmission(t *testing.T) {
	l := newVersionedLab(t, ledger.DistributedVersion)
	v := l.voters[0]
	c := &v.n.cfg
	for i := range c.pins {
		c.pins[i] = &x509.Certificate{Raw: []byte{byte(i)}, NotAfter: time.Now().Add(time.Hour)}
	}
	c.self = c.pins[1]
	check := func(r *http.Request, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		v.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("got %d, want %d", w.Code, want)
		}
	}
	v.active[Observer].Store(maxRequestsPerRole)
	check(roleRequest(*c, Observer, "GET", "/status", nil), 503)
	check(roleRequest(*c, 2, "GET", "/status", nil), 200)
	if v.active[Observer].Load() != maxRequestsPerRole || v.active[2].Load() != 0 {
		t.Fatal("request counters leaked")
	}
	check(roleRequest(*c, 0, "GET", "/status", []byte("unexpected")), 403)
	check(roleRequest(*c, 0, "POST", "/bft/queue", make([]byte, ledger.MaxCertificate+1)), 413)
	raw, err := json.Marshal(queued{1, v.n.chain.Tip(), payment(t, l, 42)})
	mustOK(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	check(roleRequest(*c, 0, "POST", "/bft/queue", raw).WithContext(ctx), 409)
	if v.d.Pending != nil {
		t.Fatal("cancelled request mutated queue")
	}
	check(roleRequest(*c, 0, "POST", "/bft/queue", raw), 200)
}
