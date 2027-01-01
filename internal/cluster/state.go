// Package cluster runs fixed four-voter Raft and BFT labs on a trusted network.
package cluster

import (
	"bytes"
	"crypto/mldsa"
	"crypto/sha3"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"

	"github.com/vishwas37/Sovereign-Zero/internal/vault"
	"github.com/vishwas37/Sovereign-Zero/ledger"
	"go.etcd.io/raft/v3"
	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"
)

const Count = ledger.Voters

type Config struct {
	Genesis ledger.Manifest
	Hosts   [Count]string
	Certs   [Count + 2][]byte
	pins    [Count + 2]*x509.Certificate
	clients [Count]*http.Client
	server  *tls.Config
	self    *x509.Certificate
	local   *bftVoter
}

func nodeDir(home string, id uint64) string { return filepath.Join(home, fmt.Sprintf("node-%d", id)) }
func Wallet(home string) ledger.Store       { return ledger.Store{Home: filepath.Join(home, "client")} }

func validEndpoint(h string, ep netip.AddrPort) bool {
	return ep.String() == h && ep.Addr().Is4() && (ep.Addr().IsLoopback() || ep.Addr().IsPrivate()) && ep.Port() != 0
}

func checkHosts(hosts [Count]string) error {
	seen := map[string]bool{}
	for _, h := range hosts {
		ep, err := netip.ParseAddrPort(h)
		if err != nil || !validEndpoint(h, ep) || seen[h] {
			return fmt.Errorf("need four distinct private or loopback IPv4 endpoints, got %q", h)
		}
		seen[h] = true
	}
	return nil
}

func Init(home string, hosts [Count]string, pass []byte) error {
	return initNetwork(home, hosts, pass, ledger.NetworkVersion)
}

func InitBFT(home string, hosts [Count]string, pass []byte) error {
	return initNetwork(home, hosts, pass, ledger.BFTVersion)
}

func (c Config) IsBFT() bool { return ledger.IsBFT(c.Genesis.Version) }

func initNetwork(home string, hosts [Count]string, pass []byte, version string) error {
	if err := checkHosts(hosts); err != nil {
		return err
	}
	if err := os.Mkdir(home, 0700); err != nil {
		return err
	}
	cfg := Config{Hosts: hosts}
	w := Wallet(home)
	var err error
	w.Keys, err = cfg.provision(home, 0, pass)
	if err != nil {
		return err
	}
	defer w.Keys.Close()
	a, err := w.NewWallet("alice")
	if err != nil {
		return err
	}
	if _, err = w.NewWallet("bob"); err != nil {
		return err
	}
	cfg.Genesis = ledger.Manifest{Version: version, Treasury: a, Supply: ledger.Supply}
	for i := range Count {
		keys, err := cfg.provision(home, uint64(i+1), pass)
		if err != nil {
			return err
		}
		k, err := mldsa.GenerateKey(mldsa.MLDSA87())
		if err != nil {
			return err
		}
		cfg.Genesis.Validators[i] = k.PublicKey().Bytes()
		seed := k.Bytes()
		err = keys.Put("validator.seed", seed)
		keys.Close()
		clear(seed)
		if err != nil {
			return err
		}
	}
	n, err := cfg.Genesis.Open()
	if err != nil {
		return err
	}
	for id := uint64(1); id <= Count; id++ {
		if cfg.IsBFT() {
			s := bftDisk{Chain: n.ID(), ID: id}
			if err := s.save(nodeDir(home, id)); err != nil {
				return err
			}
			continue
		}
		s := disk{Chain: n.ID(), ID: id, Hard: &pb.HardState{Term: proto.Uint64(1), Commit: proto.Uint64(1)}}
		if err = s.save(nodeDir(home, id)); err != nil {
			return err
		}
	}
	return cfg.finish(home, pass)
}

func (cfg *Config) finish(home string, pass []byte) error {
	observer, err := cfg.provision(home, Observer, pass)
	if err != nil {
		return err
	}
	observer.Close()
	if err = cfg.parsePins(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(home, "network.json"), append(data, '\n'), 0600)
}

func Load(home string) (Config, error) {
	c, err := readConfig(home)
	if err != nil {
		return c, err
	}
	err = c.parsePins()
	return c, err
}
func readConfig(home string) (Config, error) {
	var c Config
	data, err := readSetup(filepath.Join(home, "network.json"))
	if err != nil {
		return c, err
	}
	if err = decode(data, &c); err != nil {
		return c, err
	}
	if _, err = c.Genesis.Open(); err != nil {
		return c, err
	}
	return c, checkHosts(c.Hosts)
}

func (c Config) key(keys *vault.Keys, id uint64) (*mldsa.PrivateKey, error) {
	data, err := keys.Get("validator.seed")
	if err != nil {
		return nil, err
	}
	defer clear(data)
	k, err := mldsa.NewPrivateKey(mldsa.MLDSA87(), data)
	if err != nil || !bytes.Equal(k.PublicKey().Bytes(), c.Genesis.Validators[id-1]) {
		return nil, errors.New("validator seed mismatch")
	}
	return k, nil
}

// This small lab rewrites one atomic image instead of compacting its log.
// Index 1 is the fixed membership snapshot. Never bootstrap a missing voter
// file on restart: forgetting a vote can break the quorum invariant.
type disk struct {
	Chain   string
	ID      uint64
	Hard    *pb.HardState
	Entries []*pb.Entry
}

func (s *disk) save(dir string) error {
	return saveImage(dir, "raft", s)
}

func saveImage(dir, kind string, s any) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	sum := sha3.Sum384(data)
	f, err := os.CreateTemp(dir, "."+kind+"-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(append(sum[:], data...)); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(dir, kind+".state")); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func restore(dir string, id uint64, chain string) (*disk, *raft.MemoryStorage, error) {
	data, err := readState(filepath.Join(dir, "raft.state"))
	if err != nil {
		return nil, nil, err
	}
	bad := errors.New("invalid, corrupt or mismatched Raft state")
	var s disk
	if len(data) < 48 {
		return nil, nil, bad
	}
	sum := sha3.Sum384(data[48:])
	if !bytes.Equal(data[:48], sum[:]) || json.Unmarshal(data[48:], &s) != nil || s.ID != id || s.Chain != chain || s.Hard.GetCommit() < 1 || s.Hard.GetCommit() > uint64(len(s.Entries))+1 || s.Hard.GetVote() > Count || s.Hard.GetTerm() < 1 {
		return nil, nil, bad
	}
	term := uint64(1)
	for i, e := range s.Entries {
		if e.GetIndex() != uint64(i+2) || e.GetTerm() < term || e.GetTerm() > s.Hard.GetTerm() || e.GetType() != pb.EntryNormal {
			return nil, nil, bad
		}
		term = e.GetTerm()
	}
	ms := raft.NewMemoryStorage()
	snap := &pb.Snapshot{Metadata: &pb.SnapshotMetadata{Index: proto.Uint64(1), Term: proto.Uint64(1), ConfState: &pb.ConfState{Voters: []uint64{1, 2, 3, 4}}}}
	if err = ms.ApplySnapshot(snap); err != nil {
		return nil, nil, err
	}
	if err = ms.Append(s.Entries); err != nil {
		return nil, nil, err
	}
	return &s, ms, ms.SetHardState(s.Hard)
}

func (s *disk) persist(dir string, ms *raft.MemoryStorage, r raft.Ready) error {
	if !raft.IsEmptySnap(r.Snapshot) {
		return errors.New("unexpected snapshot")
	}
	if len(r.Entries) == 0 && raft.IsEmptyHardState(r.HardState) {
		return nil
	}
	if len(r.Entries) > 0 {
		first := r.Entries[0].GetIndex()
		if first <= s.Hard.GetCommit() || first > uint64(len(s.Entries))+2 {
			return errors.New("invalid log replacement")
		}
		s.Entries = append(s.Entries[:first-2], r.Entries...)
	}
	if !raft.IsEmptyHardState(r.HardState) {
		s.Hard = r.HardState
	}
	if err := s.save(dir); err != nil {
		return err
	}
	if err := ms.Append(r.Entries); err != nil {
		return err
	}
	return ms.SetHardState(s.Hard)
}
