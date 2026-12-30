package vault

import (
	"bytes"
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"
)

func TestEnvelope(t *testing.T) {
	home := t.TempDir()
	pass, next := []byte("temporary lab passphrase"), []byte("next private passphrase")
	key, err := Create(home, "client", pass)
	if err != nil {
		t.Fatal(err)
	}
	secret := make([]byte, 32)
	rand.Read(secret)
	if err = key.Put("alice.seed", secret); err != nil {
		t.Fatal(err)
	}
	if err = key.Put("alice.seed", secret); err == nil {
		t.Fatal("overwrote seed")
	}
	if err = key.Put("../invalid", secret); err == nil {
		t.Fatal("path accepted")
	}
	path := filepath.Join(home, "keys", "alice.seed")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, secret) {
		t.Fatal("plaintext on disk")
	}
	if err = os.WriteFile(filepath.Join(home, "keys", "bob.seed"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = key.Get("bob.seed"); err == nil {
		t.Fatal("accepted renamed ciphertext")
	}
	if _, err = Open(home, "node-1", pass); err == nil {
		t.Fatal("wrong scope")
	}
	if _, err = Open(home, "client", next); err == nil {
		t.Fatal("wrong password")
	}
	if err = key.Rewrap(next); err != nil {
		t.Fatal(err)
	}
	key.Close()
	if _, err = key.Get("alice.seed"); err == nil {
		t.Fatal("unlocked after close")
	}
	if _, err = Open(home, "client", pass); err == nil {
		t.Fatal("accepted previous password")
	}
	key, err = Open(home, "client", next)
	if err != nil {
		t.Fatal(err)
	}
	defer key.Close()
	got, err := key.Get("alice.seed")
	if err != nil || !bytes.Equal(secret, got) {
		t.Fatal("rotation failed")
	}
	raw[len(raw)-1] ^= 1
	for _, bad := range [][]byte{secret, raw, raw[:5]} {
		if err = os.WriteFile(path, bad, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err = key.Get("alice.seed"); err == nil {
			t.Fatal("accepted invalid ciphertext")
		}
	}
}

func TestPassFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret")
	for _, p := range []string{"short", "password one\npassword two", ""} {
		if err := os.WriteFile(path, []byte(p), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Password(path, false); err == nil {
			t.Fatal("accepted invalid passphrase")
		}
	}
	if err := os.WriteFile(path, []byte("long test phrase\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if p, err := Password(path, false); err != nil || string(p) != "long test phrase" {
		t.Fatal("passphrase read")
	}
	if err := os.Symlink(path, path+".link"); err != nil {
		t.Fatal(err)
	}
	if _, err := Password(path+".link", false); err == nil {
		t.Fatal("followed symlink")
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Password(path, false); err == nil {
		t.Fatal("public password file")
	}
}
