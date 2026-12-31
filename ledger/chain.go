// Package ledger implements the local, single-producer Sovereign Zero chain.
package ledger

import (
	"crypto/mldsa"
	"crypto/rand"
	"crypto/sha3"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
)

const (
	Supply         uint64 = 1_000_000
	Protocol              = "sovereign-zero/local/v1"
	transferDomain        = Protocol + "/transfer"
	blockDomain           = Protocol + "/block"
)

var params = mldsa.MLDSA87()

// Only fixed structs with ordered fields, byte strings, integers and ASCII
// identifiers enter the signing format. Any format change needs a new version.
type Genesis struct {
	Protocol string `json:"protocol"`
	Producer []byte `json:"producer"`
	Treasury string `json:"treasury"`
	Supply   uint64 `json:"supply"`
}
type Payment struct {
	Chain  string `json:"chain"`
	Key    []byte `json:"sender_key"`
	To     string `json:"to"`
	Amount uint64 `json:"amount"`
	Nonce  uint64 `json:"nonce"`
}
type Transfer struct {
	Payment   Payment `json:"payment"`
	Signature []byte  `json:"signature"`
}

// Sender returns the account derived from the payment public key.
func (t Transfer) Sender() string { return address(t.Payment.Key) }

type Header struct {
	Height   uint64    `json:"height"`
	Previous string    `json:"previous"`
	Unix     int64     `json:"unix"`
	Genesis  *Genesis  `json:"genesis,omitempty"`
	Transfer *Transfer `json:"transfer,omitempty"`
}
type Block struct {
	Header    Header `json:"header"`
	Signature []byte `json:"signature"`
}
type Account struct{ Balance, Nonce uint64 }

type Chain struct {
	height   uint64
	tip, id  string
	last     int64
	producer *mldsa.PublicKey
	accounts map[string]Account
}

func (c *Chain) Tip() string                   { return c.tip }
func (c *Chain) ID() string                    { return c.id }
func (c *Chain) Height() uint64                { return c.height }
func (c *Chain) Lookup(address string) Account { return c.accounts[address] }

func digest(data []byte) string {
	h := sha3.Sum384(data)
	return hex.EncodeToString(h[:])
}
func address(key []byte) string { return "sz1" + digest(key) }
func ValidAddress(s string) bool {
	if len(s) != 99 || !strings.HasPrefix(s, "sz1") || s != strings.ToLower(s) {
		return false
	}
	_, err := hex.DecodeString(s[3:])
	return err == nil
}

func verify(key *mldsa.PublicKey, v any, sig []byte, domain string) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err = mldsa.Verify(key, data, sig, &mldsa.Options{Context: domain}); err != nil {
		return errors.New("invalid " + domain + " signature")
	}
	return nil
}
func sign(key *mldsa.PrivateKey, v any, domain string) ([]byte, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return key.Sign(rand.Reader, data, &mldsa.Options{Context: domain})
}

func (c *Chain) check(p Payment) (*mldsa.PublicKey, error) {
	if c.id == "" || p.Chain != c.id {
		return nil, errors.New("wrong chain")
	}
	key, err := mldsa.NewPublicKey(params, p.Key)
	if err != nil {
		return nil, errors.New("invalid sender key")
	}
	from := address(p.Key)
	if !ValidAddress(p.To) || p.To == from {
		return nil, errors.New("invalid or self recipient")
	}
	a := c.accounts[from]
	if a.Nonce == math.MaxUint64 || p.Nonce != a.Nonce+1 {
		return nil, errors.New("unexpected sender nonce")
	}
	if p.Amount == 0 || p.Amount > a.Balance {
		return nil, errors.New("amount must be positive and within the available balance")
	}
	if c.accounts[p.To].Balance > Supply-p.Amount {
		return nil, errors.New("balance would exceed supply")
	}
	return key, nil
}

func (c *Chain) validate(tx Transfer) error {
	key, err := c.check(tx.Payment)
	if err != nil {
		return err
	}
	return verify(key, tx.Payment, tx.Signature, transferDomain)
}

// apply is shared by block creation and replay. No balance changes occur
// until the producer and the sender have both been authenticated.
func (c *Chain) apply(b Block) error {
	h := b.Header
	if h.Unix <= 0 || h.Unix < c.last {
		return errors.New("invalid block time")
	}
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	hash := digest(data)
	if c.producer == nil {
		g := h.Genesis
		if h.Height != 0 || h.Previous != "" || h.Transfer != nil || g == nil || g.Protocol != Protocol || g.Supply != Supply || !ValidAddress(g.Treasury) {
			return errors.New("invalid genesis")
		}
		pk, err := mldsa.NewPublicKey(params, g.Producer)
		if err != nil {
			return errors.New("invalid producer key")
		}
		if err = verify(pk, h, b.Signature, blockDomain); err != nil {
			return err
		}
		c.producer = pk
		c.id = hash
		c.accounts = map[string]Account{g.Treasury: {Balance: Supply}}
	} else {
		if h.Genesis != nil || h.Transfer == nil || h.Height != c.height+1 || h.Previous != c.tip {
			return errors.New("unexpected height, parent or block type")
		}
		if err = verify(c.producer, h, b.Signature, blockDomain); err != nil {
			return err
		}
		if err = c.validate(*h.Transfer); err != nil {
			return err
		}
		c.move(h.Transfer.Payment)
	}
	c.tip, c.last, c.height = hash, h.Unix, h.Height
	return nil
}

// CheckTip compares the complete replay against a checkpoint kept elsewhere.
func (c *Chain) CheckTip(expected string) error {
	if expected == "" || expected != c.tip {
		return fmt.Errorf("checkpoint mismatch at height %d", c.height)
	}
	return nil
}

// move applies an already validated payment in either chain format.
func (c *Chain) move(p Payment) {
	from := address(p.Key)
	a, z := c.accounts[from], c.accounts[p.To]
	a.Balance -= p.Amount
	a.Nonce++
	z.Balance += p.Amount
	c.accounts[from], c.accounts[p.To] = a, z
}
