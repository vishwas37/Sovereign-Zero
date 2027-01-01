package cluster

import (
	"bytes"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/vishwas37/Sovereign-Zero/internal/vault"
	"github.com/vishwas37/Sovereign-Zero/ledger"
)

const Observer = Count + 1
const tlsSeed = "transport.szk"

func role(id uint64) string {
	switch id {
	case 0:
		return "client"
	case Observer:
		return "observer"
	default:
		return fmt.Sprintf("node-%d", id)
	}
}

func Keys(home string, id uint64, pass []byte) (*vault.Keys, error) {
	if id > Observer {
		return nil, errors.New("invalid role")
	}
	return vault.Open(filepath.Join(home, role(id)), role(id), pass)
}

// Pin exact, independently generated certificates in the trusted network
// file. No CA signing key exists after setup. Consensus keys never sign TLS.
func (c *Config) provision(home string, id uint64, pass []byte) (*vault.Keys, error) {
	keys, err := vault.Create(filepath.Join(home, role(id)), role(id), pass)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			keys.Close()
		}
	}()
	k, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		return nil, err
	}
	seed := k.Bytes()
	defer clear(seed)
	if err = keys.Put(tlsSeed, seed); err != nil {
		return nil, err
	}
	name := role(id) + ".sz.invalid"
	now := time.Now()
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(int64(id) + 1), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: now.Add(-5 * time.Minute), NotAfter: now.AddDate(1, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	if id > 0 && id <= Count {
		leaf.ExtKeyUsage = append(leaf.ExtKeyUsage, x509.ExtKeyUsageServerAuth)
	}
	c.Certs[id], err = x509.CreateCertificate(rand.Reader, leaf, leaf, k.PublicKey(), k)
	return keys, err
}

func certificateCurrent(cert *x509.Certificate, now time.Time) bool {
	return cert != nil && !now.Before(cert.NotBefore) && now.Before(cert.NotAfter)
}

// Each enrollment has one exact role, with server use reserved for voters.
func validCertificateRole(leaf *x509.Certificate, id uint64) bool {
	if id > Observer || leaf.IsCA || leaf.KeyUsage != x509.KeyUsageDigitalSignature ||
		len(leaf.DNSNames) != 1 || leaf.DNSNames[0] != role(id)+".sz.invalid" ||
		len(leaf.UnknownExtKeyUsage) != 0 || len(leaf.UnhandledCriticalExtensions) != 0 {
		return false
	}
	wantServer := id >= 1 && id <= Count
	client, server := false, false
	for _, usage := range leaf.ExtKeyUsage {
		switch usage {
		case x509.ExtKeyUsageClientAuth:
			if client {
				return false
			}
			client = true
		case x509.ExtKeyUsageServerAuth:
			if server {
				return false
			}
			server = true
		default:
			return false
		}
	}
	return client && server == wantServer
}

func (c *Config) parsePins() error {
	seen := map[string]bool{}
	for _, v := range c.Genesis.Validators {
		seen[string(v)] = true
	}
	for i, der := range c.Certs {
		if len(der) == 0 {
			return errors.New("missing TLS pins, use migrate for Phase 2")
		}
		leaf, err := x509.ParseCertificate(der)
		if err != nil {
			return err
		}
		pk, ok := leaf.PublicKey.(*mldsa.PublicKey)
		if !ok || pk.Parameters() != mldsa.MLDSA87() || seen[string(pk.Bytes())] || leaf.SignatureAlgorithm != x509.MLDSA87 || !validCertificateRole(leaf, uint64(i)) {
			return errors.New("invalid or repeated TLS identity")
		}
		seen[string(pk.Bytes())] = true
		c.pins[i] = leaf
	}
	return nil
}

func (c Config) identity(leaf *x509.Certificate) int {
	for i, p := range c.pins {
		if p != nil && p.Equal(leaf) {
			return i
		}
	}
	return -1
}

func (c Config) tlsKey(id uint64, keys *vault.Keys) (*mldsa.PrivateKey, error) {
	if id > Observer || c.pins[id] == nil {
		return nil, errors.New("missing TLS identity")
	}
	seed, err := keys.Get(tlsSeed)
	if err != nil {
		return nil, err
	}
	defer clear(seed)
	key, err := mldsa.NewPrivateKey(mldsa.MLDSA87(), seed)
	if err != nil || !key.PublicKey().Equal(c.pins[id].PublicKey) {
		return nil, errors.New("TLS seed mismatch")
	}
	return key, nil
}
func (c Config) checkTLSKey(id uint64, keys *vault.Keys) error {
	_, err := c.tlsKey(id, keys)
	return err
}

func (c Config) checkRoster(keys *vault.Keys) error {
	pin, err := keys.Get(rosterPin)
	if c.Distributed() || !errors.Is(err, os.ErrNotExist) {
		expected := c.fingerprint()
		if err != nil || !c.Distributed() || !bytes.Equal(pin, expected[:]) {
			return errors.New("network does not match pinned roster")
		}
	}
	return nil
}

// CheckObserverPin validates the local join record without opening a network
// connection. Expired transport credentials do not invalidate historical proofs.
func (c Config) CheckObserverPin(home string, pass []byte) error {
	keys, err := Keys(home, Observer, pass)
	if err != nil {
		return err
	}
	defer keys.Close()
	return c.checkRoster(keys)
}

func (c *Config) connect(id uint64, keys *vault.Keys) error {
	if err := c.checkRoster(keys); err != nil {
		return err
	}
	key, err := c.tlsKey(id, keys)
	if err != nil {
		return err
	}
	if !certificateCurrent(c.pins[id], time.Now()) {
		return errors.New("local TLS certificate outside validity window")
	}
	c.self = c.pins[id]
	c.server = nil
	pair := tls.Certificate{Certificate: [][]byte{c.Certs[id]}, PrivateKey: key, Leaf: c.pins[id]}
	base := &tls.Config{MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13,
		CurvePreferences: []tls.CurveID{tls.SecP384r1MLKEM1024}, Certificates: []tls.Certificate{pair},
		SessionTicketsDisabled: true}
	if id > 0 && id <= Count {
		srv := base.Clone()
		srv.ClientAuth = tls.RequireAndVerifyClientCert
		srv.ClientCAs = x509.NewCertPool()
		for i, p := range c.pins {
			if uint64(i) != id {
				srv.ClientCAs.AddCert(p)
			}
		}
		srv.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) != 1 || c.identity(cs.PeerCertificates[0]) < 0 || cs.PeerCertificates[0].Equal(c.pins[id]) {
				return errors.New("unknown client certificate")
			}
			return nil
		}
		c.server = srv
	}
	for i := 1; i <= Count; i++ {
		cfg := base.Clone()
		target := c.pins[i]
		cfg.RootCAs = x509.NewCertPool()
		cfg.RootCAs.AddCert(target)
		cfg.ServerName = role(uint64(i)) + ".sz.invalid"
		cfg.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) != 1 || !target.Equal(cs.PeerCertificates[0]) {
				return errors.New("unexpected server certificate")
			}
			return nil
		}
		c.clients[i-1] = &http.Client{
			Transport:     &http.Transport{TLSClientConfig: cfg, DisableCompression: true, MaxConnsPerHost: 8, IdleConnTimeout: 15 * time.Second, MaxResponseHeaderBytes: 8192},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Timeout: 6 * time.Second,
		}
	}
	return nil
}

func Client(home string, observer bool, pass []byte) (Config, ledger.Store, error) {
	c, err := Load(home)
	if err != nil {
		return c, ledger.Store{}, err
	}
	id := uint64(0)
	if observer {
		id = Observer
	}
	keys, err := Keys(home, id, pass)
	if err != nil {
		return c, ledger.Store{}, err
	}
	if err = c.connect(id, keys); err != nil {
		keys.Close()
		return c, ledger.Store{}, err
	}
	w := Wallet(home)
	if observer {
		keys.Close()
	} else {
		w.Keys = keys
	}
	return c, w, nil
}

func (c Config) authorize(r *http.Request) int {
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.PeerCertificates) != 1 {
		return -1
	}
	// A keep-alive connection can outlive its original TLS handshake.
	id := c.identity(r.TLS.PeerCertificates[0])
	now := time.Now()
	if id < 0 || !certificateCurrent(c.self, now) || !certificateCurrent(c.pins[id], now) {
		return -1
	}
	if r.Method == http.MethodGet {
		if r.ContentLength != 0 || len(r.TransferEncoding) != 0 ||
			(r.URL.Path != "/status" && !strings.HasPrefix(r.URL.Path, "/block/")) {
			return -1
		}
		if c.Distributed() || id == 0 || id == Observer {
			return id
		}
		return -1
	}
	if r.Method != http.MethodPost {
		return -1
	}
	voter := id >= 1 && id <= Count
	if c.IsBFT() {
		switch r.URL.Path {
		case "/bft/queue":
			if c.Distributed() && id == 0 {
				return id
			}
		case "/bft/install":
			if id == 0 || (c.Distributed() && voter) {
				return id
			}
		case "/bft/begin", "/bft/prepare", "/bft/commit":
			if (c.Distributed() && voter) || (!c.Distributed() && id == 0) {
				return id
			}
		}
		return -1
	}
	if (r.URL.Path == "/raft" && voter) || (r.URL.Path == "/submit" && id == 0) {
		return id
	}
	return -1
}
