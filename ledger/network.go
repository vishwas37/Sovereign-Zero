package ledger

import (
	"bytes"
	"crypto/mldsa"
	"encoding/json"
	"errors"
	"time"
)

const NetworkVersion = "sovereign-zero/raft/v1"
const Voters = 4

// Manifest is the trusted height-zero record. Peer addresses are deliberately
// outside the chain identity so operators can move hosts without changing keys.
type Manifest struct {
	Version    string
	Validators [Voters][]byte
	Treasury   string
	Supply     uint64
}

type Network struct {
	*Chain
	keys [Voters]*mldsa.PublicKey
}

func (m Manifest) Open() (*Network, error) {
	if m.Version != NetworkVersion || m.Supply != Supply || !ValidAddress(m.Treasury) {
		return nil, errors.New("invalid network genesis")
	}
	n := &Network{Chain: &Chain{accounts: map[string]Account{m.Treasury: {Balance: Supply}}}}
	seen := map[string]bool{}
	for i, k := range m.Validators {
		pk, err := mldsa.NewPublicKey(params, k)
		if err != nil || seen[string(k)] || address(k) == m.Treasury {
			return nil, errors.New("invalid or repeated validator")
		}
		n.keys[i] = pk
		seen[string(k)] = true
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	n.id = digest(raw)
	n.tip = n.id
	return n, nil
}

// NetworkHeader is signed once by the leader before replication. Every
// replica hashes the same bytes, including the randomized signature.
type NetworkHeader struct {
	Height   uint64
	Previous string
	Unix     int64
	Author   uint64
	Transfer Transfer
}
type NetworkBlock struct {
	Header    NetworkHeader
	Signature []byte
}

func (n *Network) Propose(id uint64, key *mldsa.PrivateKey, tx Transfer) ([]byte, error) {
	if id < 1 || id > Voters || !key.PublicKey().Equal(n.keys[id-1]) {
		return nil, errors.New("wrong validator key")
	}
	if err := n.validate(tx); err != nil {
		return nil, err
	}
	h := NetworkHeader{n.height + 1, n.tip, max(time.Now().Unix(), n.last), id, tx}
	sig, err := sign(key, h, NetworkVersion+"/block")
	if err != nil {
		return nil, err
	}
	return json.Marshal(NetworkBlock{h, sig})
}

// Apply verifies a block, independently of how it arrived. The caller must
// establish commitment through Raft or a trusted tip before relying on it.
func (n *Network) Apply(raw []byte) error {
	var b NetworkBlock
	if len(raw) > MaxRecord || json.Unmarshal(raw, &b) != nil {
		return errors.New("invalid network block")
	}
	data, err := json.Marshal(b)
	if err != nil || !bytes.Equal(raw, data) {
		return errors.New("noncanonical network block")
	}
	h := b.Header
	if h.Author < 1 || h.Author > Voters || h.Height != n.height+1 || h.Previous != n.tip || h.Unix <= 0 || h.Unix < n.last {
		return errors.New("invalid network header")
	}
	if err := verify(n.keys[h.Author-1], h, b.Signature, NetworkVersion+"/block"); err != nil {
		return err
	}
	if err := n.validate(h.Transfer); err != nil {
		return err
	}
	n.move(h.Transfer.Payment)
	n.height, n.last, n.tip = h.Height, h.Unix, digest(raw)
	return nil
}
