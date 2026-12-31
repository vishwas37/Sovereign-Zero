package cluster

import (
	"bytes"
	"crypto/mldsa"
	"crypto/sha3"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"github.com/vishwas37/Sovereign-Zero/ledger"
)

// Each operator keeps a separate home. Only the public enrollment and
// resulting manifest travel between hosts.
type enrollment struct {
	Role        string
	Certificate []byte
	Host        string `json:",omitempty"`
	Validator   []byte `json:",omitempty"`
	Treasury    string `json:",omitempty"`
}

const rosterPin = "roster.szk"

func (c Config) Distributed() bool { return c.Genesis.Version == ledger.DistributedVersion }

func (c Config) fingerprint() [32]byte {
	// Config's exported fields have fixed order. No runtime state is exported.
	raw, _ := json.Marshal(c)
	return sha3.Sum256(raw)
}

func (c Config) Fingerprint() string {
	digest := c.fingerprint()
	return hex.EncodeToString(digest[:])
}

func publicRecord(c Config, id uint64) enrollment {
	e := enrollment{Role: role(id), Certificate: c.Certs[id]}
	if id == 0 {
		e.Treasury = c.Genesis.Treasury
	} else if id != Observer {
		e.Host = c.Hosts[id-1]
		e.Validator = c.Genesis.Validators[id-1]
	}
	return e
}

func writeOnce(path string, raw []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func Enroll(home string, id uint64, host string, pass []byte) error {
	if id > Observer {
		return errors.New("unknown role")
	}
	if id > 0 && id <= Count {
		ep, err := netip.ParseAddrPort(host)
		if err != nil || !validEndpoint(host, ep) {
			return errors.New("validator needs private or loopback IPv4:port")
		}
	} else if host != "" {
		return errors.New("only validators take an endpoint")
	}
	if err := os.Mkdir(home, 0700); err != nil {
		return err
	}
	var c Config
	keys, err := c.provision(home, id, pass)
	if err != nil {
		return err
	}
	defer keys.Close()
	if id == 0 {
		wallet := Wallet(home)
		wallet.Keys = keys
		c.Genesis.Treasury, err = wallet.NewWallet("alice")
		if err != nil {
			return err
		}
		if _, err = wallet.NewWallet("bob"); err != nil {
			return err
		}
	} else if id != Observer {
		k, err := mldsa.GenerateKey(mldsa.MLDSA87())
		if err != nil {
			return err
		}
		seed := k.Bytes()
		defer clear(seed)
		if err = keys.Put("validator.seed", seed); err != nil {
			return err
		}
		c.Genesis.Validators[id-1] = k.PublicKey().Bytes()
		c.Hosts[id-1] = host
	}
	data, err := json.Marshal(publicRecord(c, id))
	if err != nil {
		return err
	}
	return writeOnce(filepath.Join(home, "public.json"), append(data, '\n'))
}

func readPublic(path string, dst any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return err
	}
	if len(data) > limit || json.Unmarshal(data, dst) != nil {
		return errors.New("invalid setup file")
	}
	canonical, err := json.Marshal(dst)
	if err != nil || !bytes.Equal(bytes.TrimSpace(data), canonical) {
		return errors.New("expected canonical setup JSON")
	}
	return nil
}

func validateRoster(c *Config) error {
	if !c.Distributed() {
		return errors.New("expected distributed BFT manifest")
	}
	if err := checkHosts(c.Hosts); err != nil {
		return err
	}
	if _, err := c.Genesis.Open(); err != nil {
		return err
	}
	if err := c.parsePins(); err != nil {
		return err
	}
	now := time.Now()
	for _, cert := range c.pins {
		if now.Before(cert.NotBefore) || !now.Before(cert.NotAfter) || cert.CheckSignature(cert.SignatureAlgorithm, cert.RawTBSCertificate, cert.Signature) != nil {
			return errors.New("invalid enrollment certificate or clock")
		}
	}
	return nil
}

// Assemble is deterministic: all six operators can independently compare
// their result over a separate trusted channel before joining.
func Assemble(dir string) (Config, error) {
	c := Config{Genesis: ledger.Manifest{Version: ledger.DistributedVersion, Supply: ledger.Supply}}
	for id := uint64(0); id <= Observer; id++ {
		var e enrollment
		if err := readPublic(filepath.Join(dir, role(id)+".json"), &e); err != nil {
			return Config{}, err
		}
		if e.Role != role(id) {
			return Config{}, errors.New("enrollment role mismatch")
		}
		c.Certs[id] = e.Certificate
		switch id {
		case 0:
			c.Genesis.Treasury = e.Treasury
		case Observer:
		default:
			c.Hosts[id-1] = e.Host
			c.Genesis.Validators[id-1] = e.Validator
		}
		if !sameEnrollment(e, publicRecord(c, id)) {
			return Config{}, errors.New("unexpected enrollment fields")
		}
	}
	return c, validateRoster(&c)
}

func sameEnrollment(a, b enrollment) bool {
	return a.Role == b.Role && a.Host == b.Host && a.Treasury == b.Treasury &&
		bytes.Equal(a.Certificate, b.Certificate) && bytes.Equal(a.Validator, b.Validator)
}

func Join(home, path, expected string, pass []byte) error {
	var c Config
	if err := readPublic(path, &c); err != nil {
		return err
	}
	if err := validateRoster(&c); err != nil {
		return err
	}
	if c.Fingerprint() != expected {
		return errors.New("roster fingerprint mismatch")
	}
	var e enrollment
	if err := readPublic(filepath.Join(home, "public.json"), &e); err != nil {
		return err
	}
	var id uint64
	for id = 0; id <= Observer; id++ {
		if sameEnrollment(e, publicRecord(c, id)) {
			break
		}
	}
	if id > Observer {
		return errors.New("local enrollment does not match roster")
	}
	keys, err := Keys(home, id, pass)
	if err != nil {
		return err
	}
	defer keys.Close()
	if err = c.checkTLSKey(id, keys); err != nil {
		return err
	}
	if id == 0 {
		w := Wallet(home)
		w.Keys = keys
		if address, err := w.Resolve("alice"); err != nil || address != e.Treasury {
			return errors.New("local treasury mismatch")
		}
	} else if id != Observer {
		if _, err = c.key(keys, id); err != nil {
			return err
		}
	}
	network := filepath.Join(home, "network.json")
	state := filepath.Join(nodeDir(home, id), "bft.state")
	for _, file := range []string{network, state} {
		if _, err = os.Lstat(file); !os.IsNotExist(err) {
			return fmt.Errorf("refusing to replace %s", file)
		}
	}
	// Exclusive encrypted pin is a one-way join marker. Never recreate a
	// missing voting record on rejoin, even if network.json was deleted.
	pin := c.fingerprint()
	if err = keys.Put(rosterPin, pin[:]); err != nil {
		return fmt.Errorf("cannot pin roster (already joined?): %w", err)
	}
	if id > 0 && id <= Count {
		n, err := c.Genesis.Open()
		if err != nil {
			return err
		}
		d := bftDisk{Chain: n.ID(), ID: id}
		if err = d.save(nodeDir(home, id)); err != nil {
			return err
		}
	}
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return writeOnce(network, append(data, '\n'))
}
