// sz is the local Sovereign Zero command-line node.
package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"github.com/vishwas37/Sovereign-Zero/internal/vault"
	"github.com/vishwas37/Sovereign-Zero/ledger"
)

const help = `SOVEREIGN ZERO   /   0.3.0   /   LOCAL TEST CHAIN

Usage  sz [-home DIR] [-pass-file FILE] COMMAND
  migrate NEW_HOME             Import a stopped legacy chain
  passwd                       Change passphrase (optional -new-pass-file FILE)

  demo                         Run a disposable two-wallet chain
  init                         Create a chain, producer, alice and bob
  new NAME                     Generate another wallet
  address NAME                 Print a public address
  balance NAME_OR_ADDRESS      Show balance and last nonce
  pay FROM TO AMOUNT           Sign and commit an integer transfer
  sign FROM TO AMOUNT          Write a signed transfer to standard output
  submit                       Read one signed transfer from standard input
  block HEIGHT                 Print a block as JSON
  status                       Replay and show chain ID, height and tip
  verify [EXPECTED_TIP]        Check history and an optional trusted tip

SVRZ has no monetary value. Use disposable keys and keep the passphrase safe.
`

func show(c *ledger.Chain) {
	fmt.Printf("Chain ID  %s\nHeight    %d\nTip       %s\n", c.ID(), c.Height(), c.Tip())
}
func balance(s ledger.Store, c *ledger.Chain, name string) error {
	addr, err := s.Resolve(name)
	if err != nil {
		return err
	}
	a := c.Lookup(addr)
	fmt.Printf("%s  %d SVRZ  nonce %d\n", name, a.Balance, a.Nonce)
	return nil
}
func demo() error {
	dir, err := os.MkdirTemp("", "sz-demo-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	s := ledger.Store{Home: filepath.Join(dir, "chain")}
	secret := []byte(rand.Text())
	defer clear(secret)
	c, err := s.Init(secret)
	defer s.Keys.Close()
	if err != nil {
		return err
	}
	fmt.Println("SOVEREIGN ZERO  /  LOCAL DEMO  /  ML-DSA-87")
	fmt.Printf("0  Genesis       alice receives %d test SVRZ\n", ledger.Supply)
	for _, p := range []struct {
		from, to string
		amount   uint64
	}{{"alice", "bob", 250}, {"bob", "alice", 40}} {
		tx, err := s.Sign(p.from, p.to, p.amount)
		if err != nil {
			return err
		}
		c, err = s.Submit(tx)
		if err != nil {
			return err
		}
		fmt.Printf("%d  %-5s -> %-5s  %d SVRZ\n", c.Height(), p.from, p.to, p.amount)
	}
	restored, err := s.Replay()
	if err != nil {
		return err
	}
	if err = restored.CheckTip(c.Tip()); err != nil {
		return err
	}
	fmt.Println("Verified all three blocks from disk")
	for _, name := range []string{"alice", "bob"} {
		if err = balance(s, restored, name); err != nil {
			return err
		}
	}
	return nil
}
func run(s ledger.Store, passFile, newFile string, args []string) error {
	if len(args) == 0 {
		fmt.Print(help)
		return nil
	}
	cmd, a := args[0], args[1:]
	var pass []byte
	var err error
	switch cmd {
	case "demo", "status", "verify", "block":
	default:
		pass, err = vault.Password(passFile, cmd == "init" || cmd == "migrate")
		if err != nil {
			return err
		}
		defer clear(pass)
		if cmd != "init" && cmd != "migrate" {
			s.Keys, err = vault.Open(s.Home, "local", pass)
			if err != nil {
				return err
			}
			defer s.Keys.Close()
		}
	}
	switch {
	case cmd == "demo" && len(a) == 0:
		return demo()
	case cmd == "migrate" && len(a) == 1:
		return ledger.Migrate(s.Home, a[0], pass)
	case cmd == "passwd" && len(a) == 0:
		next, err := vault.Password(newFile, true)
		if err != nil {
			return err
		}
		defer clear(next)
		return s.Keys.Rewrap(next)
	case cmd == "init" && len(a) == 0:
		c, err := s.Init(pass)
		defer s.Keys.Close()
		if err != nil {
			return err
		}
		fmt.Printf("Created %s with %d test SVRZ in alice. Keep keys/ private.\n", s.Home, ledger.Supply)
		show(c)
	case (cmd == "new" || cmd == "address") && len(a) == 1:
		op := s.Resolve
		if cmd == "new" {
			op = s.NewWallet
		}
		addr, err := op(a[0])
		if err != nil {
			return err
		}
		fmt.Println(addr)
	case (cmd == "status" && len(a) == 0) || (cmd == "verify" && len(a) <= 1) || (cmd == "balance" && len(a) == 1):
		c, err := s.Replay()
		if err != nil {
			return err
		}
		if cmd == "balance" {
			return balance(s, c, a[0])
		}
		if len(a) > 0 {
			if err = c.CheckTip(a[0]); err != nil {
				return err
			}
			fmt.Println("Trusted tip matched")
		}
		if cmd == "verify" {
			fmt.Printf("Verified %d blocks\n", c.Height()+1)
		}
		show(c)
	case cmd == "block" && len(a) == 1:
		n, err := strconv.ParseUint(a[0], 10, 64)
		if err != nil {
			return errors.New("invalid height")
		}
		b, err := s.ReadBlock(n)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(b)
	case (cmd == "sign" || cmd == "pay") && len(a) == 3:
		amount, err := strconv.ParseUint(a[2], 10, 64)
		if err != nil || amount == 0 {
			return errors.New("use a positive whole number of SVRZ")
		}
		tx, err := s.Sign(a[0], a[1], amount)
		if err != nil {
			return err
		}
		if cmd == "sign" {
			return json.NewEncoder(os.Stdout).Encode(tx)
		}
		c, err := s.Submit(tx)
		if err != nil {
			return err
		}
		show(c)
	case cmd == "submit" && len(a) == 0:
		data, err := io.ReadAll(io.LimitReader(os.Stdin, ledger.MaxRecord+1))
		if err != nil {
			return err
		}
		tx, err := ledger.DecodeTransfer(data)
		if err != nil {
			return err
		}
		c, err := s.Submit(tx)
		if err != nil {
			return err
		}
		show(c)
	default:
		return errors.New("invalid command or argument count, see sz -help")
	}
	return nil
}
func main() {
	home := flag.String("home", ".sovereign-zero", "private data directory")
	passFile := flag.String("pass-file", "", "private passphrase file")
	newFile := flag.String("new-pass-file", "", "private replacement passphrase file")
	flag.Usage = func() { fmt.Print(help) }
	flag.Parse()
	if *home == "" {
		fmt.Fprintln(os.Stderr, "empty data directory")
		os.Exit(2)
	}
	if err := run(ledger.Store{Home: *home}, *passFile, *newFile, flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, "sz:", err)
		os.Exit(1)
	}
}
