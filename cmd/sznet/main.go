// Command sznet runs the four-voter test network and its read-only explorer.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/vishwas37/Sovereign-Zero/internal/cluster"
	"github.com/vishwas37/Sovereign-Zero/internal/explorer"
	"github.com/vishwas37/Sovereign-Zero/internal/vault"
	"github.com/vishwas37/Sovereign-Zero/ledger"
)

const usage = `sznet [-home .sznet] [-pass-file FILE] [-observer] command
  enroll client|observer|ID [IP:PORT]      create local keys and public.json
  assemble DIRECTORY                      print a distributed roster as JSON
  join FILE FINGERPRINT                   pin a trusted distributed roster once
  queue FROM TO AMOUNT                    queue payment and exit before confirmation
  migrate NEW_HOME                        copy a stopped Phase 2 network
  passwd client|observer|1|2|3|4           rewrap keys (optional -new-pass-file FILE)
  init [IP:PORT IP:PORT IP:PORT IP:PORT]   create four private Raft voters
  init-bft [IP:PORT IP:PORT IP:PORT IP:PORT] create a new BFT network
  preflight                               compare BFT histories and check TLS pins
  sync                                    catch up returning BFT voters
  recover                                 finish a prepared BFT payment
  proof                                   export certified history to stdout
  check-proof TIP [FINGERPRINT]           verify proof against trusted roster and tip
  run ID                                  start voter 1..4
  explore [PORT]                          open a local observer (default 8787)
  explore-demo [PORT]                     browse the recorded sample offline
  status                                  query all voters
  verify                                  replay each history and compare
  pay FROM TO AMOUNT                      sign and submit a payment
  sign FROM TO AMOUNT                     write a signed payment to stdout
  submit                                  read a signed payment from stdin
  balance NAME_OR_ADDRESS                 read verified account history
  new NAME                                create a client wallet
  address NAME                            show a wallet address`

func run(home, passFile, newFile string, observer bool, args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	cmd, args := args[0], args[1:]
	if cmd == "explore" || cmd == "explore-demo" {
		port := uint64(8787)
		if len(args) == 1 {
			var err error
			port, err = strconv.ParseUint(args[0], 10, 16)
			if err != nil || port == 0 {
				return errors.New("expected port 1..65535")
			}
		} else if len(args) != 0 {
			return errors.New(usage)
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if cmd == "explore-demo" {
			return explorer.Serve(ctx, uint16(port), nil)
		}
		pass, err := vault.Password(passFile, false)
		if err != nil {
			return err
		}
		c, _, err := cluster.Client(home, true, pass)
		clear(pass)
		if err != nil {
			return err
		}
		return explorer.Serve(ctx, uint16(port), &c)
	}
	if cmd == "assemble" && len(args) == 1 {
		return assemble(args[0])
	}
	if cmd == "check-proof" && (len(args) == 1 || len(args) == 2) {
		c, err := cluster.Load(home)
		if err != nil {
			return err
		}
		if len(args) == 2 {
			if !c.Distributed() || args[1] != c.Fingerprint() {
				return errors.New("roster fingerprint mismatch")
			}
		} else if c.Distributed() {
			pass, err := vault.Password(passFile, false)
			if err != nil {
				return fmt.Errorf("provide the trusted roster fingerprint or observer passphrase: %w", err)
			}
			err = c.CheckObserverPin(home, pass)
			clear(pass)
			if err != nil {
				return fmt.Errorf("cannot verify observer pin, supply the trusted roster fingerprint for keyless verification: %w", err)
			}
		}
		height, err := c.CheckProof(os.Stdin, args[0])
		if err != nil {
			return err
		}
		fmt.Printf("Verified BFT proof height=%d tip=%s\n", height, args[0])
		return nil
	}
	if observer && cmd != "status" && cmd != "verify" && cmd != "proof" && cmd != "preflight" {
		return errors.New("observer only supports status, verify, preflight, proofs and the explorer")
	}
	pass, err := vault.Password(passFile, cmd == "init" || cmd == "init-bft" || cmd == "enroll" || cmd == "migrate")
	if err != nil {
		return err
	}
	defer clear(pass)
	if cmd == "enroll" {
		return enrollment(home, args, pass)
	}
	if cmd == "join" && len(args) == 2 {
		if err := cluster.Join(home, args[0], args[1], pass); err != nil {
			return err
		}
		fmt.Println("Pinned distributed roster", args[1])
		return nil
	}
	if cmd == "migrate" && len(args) == 1 {
		return cluster.Migrate(home, args[0], pass)
	}
	if cmd == "passwd" && len(args) == 1 {
		var id uint64
		switch args[0] {
		case "observer":
			id = cluster.Observer
		case "client":
		default:
			id, err = strconv.ParseUint(args[0], 10, 64)
			if err != nil || id < 1 || id > cluster.Count {
				return errors.New(usage)
			}
		}
		keys, err := cluster.Keys(home, id, pass)
		if err != nil {
			return err
		}
		defer keys.Close()
		next, err := vault.Password(newFile, true)
		if err != nil {
			return err
		}
		defer clear(next)
		return keys.Rewrap(next)
	}
	if cmd == "init" || cmd == "init-bft" {
		hosts := [cluster.Count]string{"127.0.0.1:18701", "127.0.0.1:18702", "127.0.0.1:18703", "127.0.0.1:18704"}
		if len(args) == cluster.Count {
			copy(hosts[:], args)
		} else if len(args) != 0 {
			return errors.New(usage)
		}
		initialize := cluster.Init
		if cmd == "init-bft" {
			initialize = cluster.InitBFT
		}
		if err := initialize(home, hosts, pass); err != nil {
			return err
		}
		fmt.Println("Created four voters and disposable wallets in", home)
		return nil
	}
	if cmd == "run" && len(args) == 1 {
		id, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return cluster.Run(ctx, home, id, pass)
	}
	c, w, err := cluster.Client(home, observer || cmd == "proof" || cmd == "preflight", pass)
	if err != nil {
		return err
	}
	defer w.Keys.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	switch {
	case cmd == "preflight" && len(args) == 0:
		return c.Preflight(ctx, os.Stdout)
	case cmd == "proof" && len(args) == 0:
		return c.ExportProof(ctx, os.Stdout)
	case cmd == "sync" && len(args) == 0:
		if err := c.SyncBFT(ctx); err != nil {
			return err
		}
		fmt.Println("All four BFT voters report the same tip")
		return nil
	case cmd == "recover" && len(args) == 0:
		n, err := c.Recover(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("Recovered height=%d tip=%s\n", n.Height(), n.Tip())
		return nil
	case (cmd == "verify" || cmd == "status") && len(args) == 0:
		var tip string
		count := 0
		for id := uint64(1); id <= cluster.Count; id++ {
			s, err := c.Inspect(ctx, id)
			if err != nil {
				fmt.Printf("node=%d unavailable %v\n", id, err)
				continue
			}
			count++
			if c.Distributed() {
				fmt.Printf("node=%d mode=distributed slot=%d coordinator=%d height=%d tip=%s queued=%t prepared=%t\n", id, s.Slot, s.Leader, s.Height, s.Tip, s.Queued, s.Prepared)
			} else if c.IsBFT() {
				fmt.Printf("node=%d mode=bft round=%d height=%d tip=%s prepared=%t\n", id, s.Term, s.Height, s.Tip, s.Prepared)
			} else {
				fmt.Printf("node=%d leader=%d term=%d height=%d tip=%s\n", id, s.Leader, s.Term, s.Height, s.Tip)
			}
			if cmd == "verify" {
				if _, err = c.Replay(ctx, s); err != nil {
					return err
				}
				if tip != "" && tip != s.Tip {
					return errors.New("tips differ, wait for replication and verify again")
				}
				tip = s.Tip
			}
		}
		if count == 0 {
			return errors.New("no reachable voters")
		}
		if cmd == "verify" {
			if count != cluster.Count {
				return errors.New("verify requires all four voters")
			}
			fmt.Println("Verified all four histories and matching tips")
		}
		return nil
	case (cmd == "new" || cmd == "address") && len(args) == 1:
		resolve := w.Resolve
		if cmd == "new" {
			resolve = w.NewWallet
		}
		addr, err := resolve(args[0])
		if err != nil {
			return err
		}
		fmt.Println(addr)
		return nil
	case cmd == "balance" && len(args) == 1:
		a, err := w.Resolve(args[0])
		if err != nil {
			return err
		}
		n, err := c.Read(ctx)
		if err != nil {
			return err
		}
		v := n.Lookup(a)
		fmt.Printf("%s %d SVRZ nonce %d at height %d\n", args[0], v.Balance, v.Nonce, n.Height())
		return nil
	case (cmd == "pay" || cmd == "sign" || cmd == "queue") && len(args) == 3:
		amt, err := strconv.ParseUint(args[2], 10, 64)
		if err != nil {
			return err
		}
		raw, err := c.Sign(ctx, w, args[0], args[1], amt)
		if err != nil {
			return err
		}
		if cmd == "queue" {
			height, err := c.Queue(ctx, raw)
			if err != nil {
				return err
			}
			fmt.Printf("Queued height=%d, settlement pending. Check status before signing again.\n", height)
			return nil
		}
		if cmd == "sign" {
			_, err = os.Stdout.Write(raw)
			return err
		}
		return submit(ctx, c, raw)
	case cmd == "submit" && len(args) == 0:
		raw, err := io.ReadAll(io.LimitReader(os.Stdin, ledger.MaxRecord+1))
		if err != nil {
			return err
		}
		return submit(ctx, c, raw)
	default:
		return errors.New(usage)
	}
}

func submit(ctx context.Context, c cluster.Config, data []byte) error {
	chain, err := c.Submit(ctx, data)
	if err != nil {
		return fmt.Errorf("payment unconfirmed, check status and balances before retrying: %w", err)
	}
	fmt.Printf("Committed height=%d tip=%s\n", chain.Height(), chain.Tip())
	return nil
}

func main() {
	home := flag.String("home", ".sznet", "network directory")
	passFile := flag.String("pass-file", "", "private passphrase file")
	newFile := flag.String("new-pass-file", "", "private replacement passphrase file")
	observer := flag.Bool("observer", false, "use read-only identity")
	flag.Usage = func() { fmt.Fprintln(os.Stderr, usage) }
	flag.Parse()
	if err := run(*home, *passFile, *newFile, *observer, flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, "sznet:", strings.TrimSpace(err.Error()))
		os.Exit(1)
	}
}
