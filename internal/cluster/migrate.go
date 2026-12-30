package cluster

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// Migrate copies a stopped Phase 2 lab to a new home. Retain every log
// entry, including any uncommitted suffix, as well as each vote and term.
func Migrate(old, dest string, pass []byte) error {
	cfg, err := readConfig(old)
	if err != nil {
		return err
	}
	if len(cfg.Certs[0]) != 0 {
		return errors.New("expected Phase 2 input")
	}
	genesis, err := cfg.Genesis.Open()
	if err != nil {
		return err
	}
	for id := uint64(1); id <= Count; id++ {
		file, err := os.OpenFile(filepath.Join(nodeDir(old, id), "raft.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
		if err != nil {
			return err
		}
		defer file.Close()
		if err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			return fmt.Errorf("stop voter %d before migrating: %w", id, err)
		}
	}
	if err = os.Mkdir(dest, 0700); err != nil {
		return err
	}
	w := Wallet(dest)
	w.Keys, err = cfg.provision(dest, 0, pass)
	if err != nil {
		return err
	}
	defer w.Keys.Close()
	if err = w.ImportWallets(Wallet(old).Home, false); err != nil {
		return err
	}
	addr, err := w.Resolve("alice")
	if err != nil || addr != cfg.Genesis.Treasury {
		return errors.New("wallet does not match genesis")
	}
	for id := uint64(1); id <= Count; id++ {
		src := nodeDir(old, id)
		state, _, err := restore(src, id, genesis.ID())
		if err != nil {
			return err
		}
		replica, err := cfg.Genesis.Open()
		if err != nil {
			return err
		}
		n := node{chain: replica}
		if err = n.apply(state.Entries[:state.Hard.GetCommit()-1]); err != nil {
			return err
		}
		keys, err := cfg.provision(dest, id, pass)
		if err != nil {
			return err
		}
		if err = keys.ImportLegacy(src, "validator.seed"); err != nil {
			return err
		}
		_, err = cfg.key(keys, id)
		keys.Close()
		if err != nil {
			return err
		}
		if err = state.save(nodeDir(dest, id)); err != nil {
			return err
		}
	}
	return cfg.finish(dest, pass)
}
