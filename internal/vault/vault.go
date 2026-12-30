// Package vault protects independent key directories. Files are private to
// the OS user and the directory and its ancestors must be trusted.
package vault

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/crypto/argon2"
	"golang.org/x/term"
)

const (
	header  = "SZK1"
	wrapper = "unlock.szk"
	saltLen = 16
)

type Keys struct {
	dir, scope string
	master     []byte
}

func (k *Keys) Close() {
	if k != nil {
		clear(k.master)
		k.master = nil
	}
}

func read(path string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() > limit {
		return nil, fmt.Errorf("%s must be a private regular file (chmod 600) within the size limit", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(b)) > limit {
		clear(b)
		return nil, errors.New("private file too large")
	}
	return b, err
}

func valid(p []byte) error {
	if len(p) < 12 || len(p) > 1024 || bytes.ContainsAny(p, "\r\n\x00") {
		return errors.New("use a single passphrase of 12 to 1024 bytes")
	}
	return nil
}

// Password leaves standard input available for signed transaction data.
func Password(path string, confirm bool) ([]byte, error) {
	var p []byte
	var err error
	if path != "" {
		p, err = read(path, 1026)
		p = bytes.TrimSuffix(bytes.TrimSuffix(p, []byte("\n")), []byte("\r"))
	} else {
		tty, e := os.OpenFile("/dev/tty", os.O_RDWR, 0)
		if e != nil {
			return nil, errors.New("no terminal, supply -pass-file with a private file")
		}
		defer tty.Close()
		ask := func(prompt string) ([]byte, error) {
			fmt.Fprint(tty, prompt)
			secret, e := term.ReadPassword(int(tty.Fd()))
			fmt.Fprintln(tty)
			return secret, e
		}
		if confirm {
			p, err = ask("New passphrase: ")
			if err == nil {
				other, e := ask("Confirm passphrase: ")
				if e != nil || !bytes.Equal(p, other) {
					err = errors.New("passphrases do not match")
				}
				clear(other)
			}
		} else {
			p, err = ask("Passphrase: ")
		}
	}
	if err == nil {
		err = valid(p)
	}
	if err != nil {
		clear(p)
		return nil, err
	}
	return p, nil
}

func aead(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(b)
}

// RFC 9106 second recommended profile. Parameters are fixed by the format
// version so a corrupt header cannot request unbounded work.
func derive(pass, salt []byte) (cipher.AEAD, error) {
	if err := valid(pass); err != nil {
		return nil, err
	}
	key := argon2.IDKey(pass, salt, 3, 64*1024, 4, 32)
	defer clear(key)
	return aead(key)
}

func write(path string, data []byte, replace bool) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".sealed-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if replace {
		err = os.Rename(f.Name(), path)
	} else {
		err = os.Link(f.Name(), path)
	}
	if err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (k *Keys) wrap(pass []byte, replace bool) error {
	if len(k.master) != 32 {
		return errors.New("keys locked")
	}
	salt := make([]byte, saltLen)
	rand.Read(salt)
	g, err := derive(pass, salt)
	if err != nil {
		return err
	}
	raw := g.Seal(append([]byte(header), salt...), nil, k.master, []byte(header+"/master/"+k.scope))
	return write(filepath.Join(k.dir, wrapper), raw, replace)
}

func Create(home, scope string, pass []byte) (*Keys, error) {
	dir := filepath.Join(home, "keys")
	if err := os.MkdirAll(home, 0700); err != nil {
		return nil, err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return nil, err
	}
	k := &Keys{dir, scope, make([]byte, 32)}
	rand.Read(k.master)
	if err := k.wrap(pass, false); err != nil {
		k.Close()
		return nil, err
	}
	return k, nil
}

func Open(home, scope string, pass []byte) (*Keys, error) {
	dir := filepath.Join(home, "keys")
	raw, err := read(filepath.Join(dir, wrapper), 256)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("missing encrypted keys, use migrate for an older chain")
	}
	if err != nil {
		return nil, err
	}
	if len(raw) != len(header)+saltLen+32+28 || string(raw[:len(header)]) != header {
		return nil, errors.New("invalid key envelope")
	}
	g, err := derive(pass, raw[len(header):len(header)+saltLen])
	if err != nil {
		return nil, err
	}
	key, err := g.Open(nil, nil, raw[len(header)+saltLen:], []byte(header+"/master/"+scope))
	if err != nil {
		return nil, errors.New("incorrect passphrase or damaged key envelope")
	}
	return &Keys{dir, scope, key}, nil
}

// Rewrap changes the passphrase without rewriting each encrypted seed.
// Old backups can still unlock the same master key.
func (k *Keys) Rewrap(pass []byte) error { return k.wrap(pass, true) }

func (k *Keys) file(name string) (string, cipher.AEAD, []byte, error) {
	if k == nil || len(k.master) != 32 || filepath.Base(name) != name || !filepath.IsLocal(name) || name == wrapper {
		return "", nil, nil, errors.New("keys locked or invalid name")
	}
	g, err := aead(k.master)
	return filepath.Join(k.dir, name), g, []byte(header + "/file/" + k.scope + "/" + name), err
}

func (k *Keys) Put(name string, seed []byte) error {
	path, g, aad, err := k.file(name)
	if err != nil {
		return err
	}
	if len(seed) != 32 {
		return errors.New("expected 32-byte ML-DSA seed")
	}
	return write(path, g.Seal([]byte(header), nil, seed, aad), false)
}

func (k *Keys) Get(name string) ([]byte, error) {
	path, g, aad, err := k.file(name)
	if err != nil {
		return nil, err
	}
	raw, err := read(path, 128)
	if err != nil {
		return nil, err
	}
	if len(raw) != len(header)+32+g.Overhead() || string(raw[:len(header)]) != header {
		return nil, errors.New("invalid encrypted seed")
	}
	return g.Open(nil, nil, raw[len(header):], aad)
}

// ImportLegacy is only used by explicit offline migration commands.
func (k *Keys) ImportLegacy(oldHome, name string) error {
	if filepath.Base(name) != name || !filepath.IsLocal(name) {
		return errors.New("invalid legacy name")
	}
	seed, err := read(filepath.Join(oldHome, "keys", name), 32)
	if err != nil {
		return err
	}
	defer clear(seed)
	return k.Put(name, seed)
}
