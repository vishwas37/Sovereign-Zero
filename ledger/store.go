package ledger

import (
	"bytes"
	"crypto/mldsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/vishwas37/Sovereign-Zero/internal/vault"
)

const MaxRecord = 32 * 1024

var walletName = regexp.MustCompile("^[a-z][a-z0-9_-]{0,31}$")

// Store assumes a trusted local filesystem with hard links. Keys are
// deliberately separate from the public history and are not needed to replay.
type Store struct {
	Home string
	Keys *vault.Keys
}

func (s Store) blockPath(n uint64) string {
	return filepath.Join(s.Home, "blocks", fmt.Sprintf("%020d.json", n))
}

// publish links a complete, synced file into an unused name. Concurrent
// producers cannot overwrite a block, even if they start at the same tip.
func publish(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".pending-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Link(f.Name(), path); err != nil {
		return fmt.Errorf("cannot publish %s: %w", path, err)
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	if err = d.Sync(); err != nil {
		return fmt.Errorf("published but durability uncertain, verify before retrying: %w", err)
	}
	return nil
}
func read(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > MaxRecord {
		return nil, fmt.Errorf("invalid file %s", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, MaxRecord+1))
}

func (s Store) keyPath(name string) (string, error) {
	if !walletName.MatchString(name) {
		return "", errors.New("use a short lowercase wallet name")
	}
	return filepath.Join(s.Home, "keys", name+".seed"), nil
}
func (s Store) create(name string) (*mldsa.PrivateKey, error) {
	path, err := s.keyPath(name)
	if err != nil {
		return nil, err
	}
	key, err := mldsa.GenerateKey(params)
	if err != nil {
		return nil, err
	}
	seed := key.Bytes()
	defer clear(seed)
	if err = s.Keys.Put(filepath.Base(path), seed); err != nil {
		return nil, err
	}
	return key, nil
}
func (s Store) key(name string) (*mldsa.PrivateKey, error) {
	path, err := s.keyPath(name)
	if err != nil {
		return nil, err
	}
	seed, err := s.Keys.Get(filepath.Base(path))
	if err != nil {
		return nil, err
	}
	defer clear(seed)
	return mldsa.NewPrivateKey(params, seed)
}
func (s Store) NewWallet(name string) (string, error) {
	if name == "producer" {
		return "", errors.New("reserved key name")
	}
	k, err := s.create(name)
	if err != nil {
		return "", err
	}
	return address(k.PublicKey().Bytes()), nil
}
func (s Store) Resolve(name string) (string, error) {
	if ValidAddress(name) {
		return name, nil
	}
	if name == "producer" {
		return "", errors.New("reserved key name")
	}
	k, err := s.key(name)
	if err != nil {
		return "", err
	}
	return address(k.PublicKey().Bytes()), nil
}
func (s *Store) Init(pass []byte) (*Chain, error) {
	if err := os.Mkdir(s.Home, 0700); err != nil {
		return nil, fmt.Errorf("choose a new data directory: %w", err)
	}
	if err := os.Mkdir(filepath.Join(s.Home, "blocks"), 0700); err != nil {
		return nil, err
	}
	keys, err := vault.Create(s.Home, "local", pass)
	if err != nil {
		return nil, err
	}
	s.Keys = keys
	k, err := s.create("producer")
	if err != nil {
		return nil, err
	}
	treasury, err := s.NewWallet("alice")
	if err != nil {
		return nil, err
	}
	if _, err = s.NewWallet("bob"); err != nil {
		return nil, err
	}
	g := &Genesis{Protocol: Protocol, Producer: k.PublicKey().Bytes(), Treasury: treasury, Supply: Supply}
	return s.commit(&Chain{}, Header{Unix: time.Now().Unix(), Genesis: g}, k)
}

// Reject noncanonical representations, including duplicate fields, unknown
// fields, alternative number encodings and concatenated JSON objects.
func decode(data []byte, out any) error {
	if len(data) > MaxRecord {
		return errors.New("record too large")
	}
	if err := json.Unmarshal(data, out); err != nil {
		return err
	}
	canonical, err := json.Marshal(out)
	if err != nil {
		return err
	}
	if !bytes.Equal(data, append(canonical, '\n')) {
		return errors.New("expected one canonical JSON line")
	}
	return nil
}
func DecodeTransfer(data []byte) (Transfer, error) {
	var tx Transfer
	err := decode(data, &tx)
	return tx, err
}
func (s Store) ReadBlock(height uint64) (Block, error) {
	var b Block
	raw, err := read(s.blockPath(height))
	if err != nil {
		return b, err
	}
	return b, decode(raw, &b)
}
func (s Store) Replay() (*Chain, error) {
	dir := filepath.Join(s.Home, "blocks")
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	c := new(Chain)
	var n uint64
	for _, file := range files {
		if file.Name()[0] == '.' {
			continue
		}
		if file.Name() != filepath.Base(s.blockPath(n)) {
			return nil, fmt.Errorf("missing or unexpected block at height %d", n)
		}
		b, err := s.ReadBlock(n)
		if err == nil {
			err = c.apply(b)
		}
		if err != nil {
			return nil, fmt.Errorf("block %d: %w", n, err)
		}
		n++
	}
	if n == 0 {
		return nil, errors.New("no genesis block")
	}
	return c, nil
}
func (s Store) Sign(name, to string, amount uint64) (Transfer, error) {
	if name == "producer" {
		return Transfer{}, errors.New("reserved key name")
	}
	c, err := s.Replay()
	if err != nil {
		return Transfer{}, err
	}
	return s.SignAt(c, name, to, amount)
}

// SignAt signs against an explicitly replayed chain without accessing node keys.
func (s Store) SignAt(c *Chain, name, to string, amount uint64) (Transfer, error) {
	if name == "producer" || c == nil {
		return Transfer{}, errors.New("invalid wallet or chain")
	}
	key, err := s.key(name)
	if err != nil {
		return Transfer{}, err
	}
	dest, err := s.Resolve(to)
	if err != nil {
		return Transfer{}, err
	}
	pk := key.PublicKey().Bytes()
	p := Payment{Chain: c.id, Key: pk, To: dest, Amount: amount, Nonce: c.Lookup(address(pk)).Nonce + 1}
	if _, err = c.check(p); err != nil {
		return Transfer{}, err
	}
	sig, err := sign(key, p, transferDomain)
	return Transfer{Payment: p, Signature: sig}, err
}
func (s Store) commit(c *Chain, h Header, k *mldsa.PrivateKey) (*Chain, error) {
	sig, err := sign(k, h, blockDomain)
	if err != nil {
		return nil, err
	}
	b := Block{Header: h, Signature: sig}
	if err = c.apply(b); err != nil {
		return nil, err
	}
	data, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	if err = publish(s.blockPath(h.Height), append(data, '\n')); err != nil {
		return nil, err
	}
	return c, nil
}
func (s Store) Submit(tx Transfer) (*Chain, error) {
	c, err := s.Replay()
	if err != nil {
		return nil, err
	}
	if err = c.validate(tx); err != nil {
		return nil, err
	}
	k, err := s.key("producer")
	if err != nil {
		return nil, err
	}
	h := Header{Height: c.height + 1, Previous: c.tip, Unix: time.Now().Unix(), Transfer: &tx}
	return s.commit(c, h, k)
}
