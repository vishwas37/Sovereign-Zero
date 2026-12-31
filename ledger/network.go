package ledger

import (
	"bytes"
	"crypto/mldsa"
	"encoding/json"
	"errors"
	"maps"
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
	keys    [Voters]*mldsa.PublicKey
	version string
}

func (m Manifest) Open() (*Network, error) {
	if (m.Version != NetworkVersion && !IsBFT(m.Version)) || m.Supply != Supply || !ValidAddress(m.Treasury) {
		return nil, errors.New("invalid network genesis")
	}
	n := &Network{version: m.Version, Chain: &Chain{accounts: map[string]Account{m.Treasury: {Balance: Supply}}}}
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

// NetworkHeader identifies the validator that authored a candidate. Every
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
	sig, err := sign(key, h, n.version+"/block")
	if err != nil {
		return nil, err
	}
	return json.Marshal(NetworkBlock{h, sig})
}

// CheckCandidate verifies authorship, payment and linkage without committing.
func (n *Network) CheckCandidate(raw []byte) error {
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
	if err := verify(n.keys[h.Author-1], h, b.Signature, n.version+"/block"); err != nil {
		return err
	}
	if err := n.validate(h.Transfer); err != nil {
		return err
	}
	return nil
}

// Apply enforces the genesis-selected protocol. Raft requires a separately
// trusted tip. BFT histories must carry a commit certificate at every height.
func (n *Network) Apply(data []byte) error {
	_, err := n.ApplyRecord(data)
	return err
}

func (n *Network) ApplyRecord(data []byte) (NetworkHeader, error) {
	raw := data
	if IsBFT(n.version) {
		c, err := DecodeCertificate(data)
		if err != nil {
			return NetworkHeader{}, err
		}
		if err = n.CheckCertificate(c, Commit); err != nil {
			return NetworkHeader{}, err
		}
		raw = c.Block
	} else if err := n.CheckCandidate(raw); err != nil {
		return NetworkHeader{}, err
	}
	var b NetworkBlock
	if err := json.Unmarshal(raw, &b); err != nil {
		return NetworkHeader{}, err
	}
	h := b.Header
	n.move(h.Transfer.Payment)
	n.height, n.last, n.tip = h.Height, h.Unix, digest(raw)
	return h, nil
}

// Snapshot isolates a coordinator from concurrent changes to its local voter.
func (n *Network) Snapshot() *Network {
	copyNetwork := *n
	state := *n.Chain
	state.accounts = maps.Clone(n.accounts)
	copyNetwork.Chain = &state
	return &copyNetwork
}

func (n *Network) CheckTransfer(tx Transfer) error { return n.validate(tx) }
