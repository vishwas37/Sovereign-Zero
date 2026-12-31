package ledger

import (
	"bytes"
	"crypto/mldsa"
	"encoding/json"
	"errors"
)

const (
	DistributedVersion = "sovereign-zero/bft/v2"
	BFTVersion         = "sovereign-zero/bft/v1"
	Quorum             = 3
	Prepare            = "prepare"
	Commit             = "commit"
	MaxCertificate     = 96 << 10
)

// A certificate contains one canonical candidate and exactly three endorsements.
// Proofs can differ across observers. Only the candidate determines the next tip.
type Certificate struct {
	Block []byte
	Round uint64
	Votes []Vote
}
type Vote struct {
	Voter     uint64
	Signature []byte
}
type statement struct {
	Chain                string
	Height, Round, Voter uint64
	Hash                 string
}

func (n *Network) statement(id, round uint64, raw []byte, phase string) (statement, error) {
	if !IsBFT(n.version) || (phase != Prepare && phase != Commit) || round == 0 || id < 1 || id > Voters {
		return statement{}, errors.New("invalid BFT vote context")
	}
	return statement{n.ID(), n.Height() + 1, round, id, digest(raw)}, nil
}

// Endorse is for the durable voter state machine only. The caller must
// persist the promise, choice or prepared proof before releasing a vote.
func (n *Network) Endorse(key *mldsa.PrivateKey, id, round uint64, raw []byte, phase string) (Vote, error) {
	s, err := n.statement(id, round, raw, phase)
	if err != nil {
		return Vote{}, err
	}
	if !key.PublicKey().Equal(n.keys[id-1]) {
		return Vote{}, errors.New("wrong voter")
	}
	sig, err := sign(key, s, n.version+"/"+phase)
	return Vote{id, sig}, err
}
func (n *Network) CheckVote(v Vote, round uint64, raw []byte, phase string) error {
	s, err := n.statement(v.Voter, round, raw, phase)
	if err != nil {
		return err
	}
	return verify(n.keys[v.Voter-1], s, v.Signature, n.version+"/"+phase)
}

// CheckCertificate validates the candidate at the next height without advancing.
func (n *Network) CheckCertificate(c Certificate, phase string) error {
	if len(c.Votes) != Quorum {
		return errors.New("need three votes")
	}
	if err := n.CheckCandidate(c.Block); err != nil {
		return err
	}
	seen := map[uint64]bool{}
	for _, v := range c.Votes {
		if seen[v.Voter] {
			return errors.New("repeated voter")
		}
		if err := n.CheckVote(v, c.Round, c.Block, phase); err != nil {
			return err
		}
		seen[v.Voter] = true
	}
	return nil
}

// DecodeCertificate enforces a single bounded wire format, including for
// exported proofs. Decoding alone establishes no trust.
func DecodeCertificate(data []byte) (Certificate, error) {
	var c Certificate
	if len(data) > MaxCertificate || json.Unmarshal(data, &c) != nil {
		return c, errors.New("invalid certificate")
	}
	raw, err := json.Marshal(c)
	if err != nil || !bytes.Equal(raw, data) {
		return c, errors.New("noncanonical certificate")
	}
	return c, nil
}

func IsBFT(version string) bool { return version == BFTVersion || version == DistributedVersion }
