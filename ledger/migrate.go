package ledger

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/vishwas37/Sovereign-Zero/internal/vault"
)

// ImportWallets imports only Phase 1/2 seed files into a new encrypted
// directory. The caller must stop writers first.
func (s Store) ImportWallets(old string, local bool) error {
	files, err := os.ReadDir(filepath.Join(old, "keys"))
	if err != nil {
		return err
	}
	for _, f := range files {
		name, ok := strings.CutSuffix(f.Name(), ".seed")
		if !ok || !walletName.MatchString(name) || (!local && name == "producer") {
			return fmt.Errorf("unexpected legacy file %q", f.Name())
		}
		if err = s.Keys.ImportLegacy(old, f.Name()); err != nil {
			return err
		}
		if _, err = s.key(name); err != nil {
			return err
		}
	}
	return nil
}

func Migrate(old, dest string, pass []byte) error {
	src := Store{Home: old}
	original, err := src.Replay()
	if err != nil {
		return err
	}
	if err = os.Mkdir(dest, 0700); err != nil {
		return err
	}
	keys, err := vault.Create(dest, "local", pass)
	if err != nil {
		return err
	}
	defer keys.Close()
	dst := Store{Home: dest, Keys: keys}
	if err = dst.ImportWallets(old, true); err != nil {
		return err
	}
	k, err := dst.key("producer")
	if err != nil {
		return err
	}
	g, err := src.ReadBlock(0)
	if err != nil {
		return err
	}
	a, err := dst.Resolve("alice")
	if err != nil || a != g.Header.Genesis.Treasury || !bytes.Equal(k.PublicKey().Bytes(), g.Header.Genesis.Producer) {
		return errors.New("legacy keys do not match genesis")
	}
	if err = os.Mkdir(filepath.Join(dest, "blocks"), 0700); err != nil {
		return err
	}
	for i := uint64(0); i <= original.Height(); i++ {
		data, err := read(src.blockPath(i))
		if err != nil {
			return err
		}
		if err = publish(dst.blockPath(i), data); err != nil {
			return err
		}
	}
	c, err := dst.Replay()
	if err != nil {
		return err
	}
	return c.CheckTip(original.Tip())
}
