package cluster

import (
	"bytes"
	"context"
	"crypto/mldsa"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/vishwas37/Sovereign-Zero/ledger"
	"go.etcd.io/raft/v3"
	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"
)

type Status struct {
	ID, Leader, Term, Height uint64
	Chain, Tip, Challenge    string
	Queued                   bool   `json:",omitempty"`
	Slot                     uint64 `json:",omitempty"`
	Prepared                 bool   `json:",omitempty"`
}
type view struct {
	Status
	blocks [][]byte
}
type result struct {
	data []byte
	err  error
}
type proposal struct {
	tx   ledger.Transfer
	done chan result
}

type node struct {
	id       uint64
	cfg      Config
	key      *mldsa.PrivateKey
	dir      string
	chain    *ledger.Network
	rn       *raft.RawNode
	log      *disk
	mem      *raft.MemoryStorage
	blocks   [][]byte
	view     atomic.Pointer[view]
	inbox    chan *pb.Message
	payments chan proposal
	failed   chan uint64
	queues   [Count + 1]chan []byte
	pending  *proposal
	wanted   []byte
}

func (n *node) block(w http.ResponseWriter, r *http.Request) {
	h, err := strconv.ParseUint(r.PathValue("height"), 10, 64)
	v := n.view.Load()
	if err != nil || h == 0 || h > v.Height {
		http.NotFound(w, r)
		return
	}
	w.Write(v.blocks[h-1])
}
func (n *node) publish() {
	st := n.rn.BasicStatus()
	// Committed blocks are immutable. Only the event loop extends this slice.
	n.view.Store(&view{Status: Status{ID: n.id, Leader: st.Lead, Term: st.GetTerm(), Height: n.chain.Height(), Chain: n.chain.ID(), Tip: n.chain.Tip()}, blocks: n.blocks})
}

func (n *node) apply(entries []*pb.Entry) error {
	for _, e := range entries {
		if e.GetType() != pb.EntryNormal {
			return errors.New("unexpected membership change")
		}
		if len(e.Data) == 0 {
			continue
		} // Leader election barrier, not a ledger block.
		if err := n.chain.Apply(e.Data); err != nil {
			return fmt.Errorf("committed index %d: %w", e.GetIndex(), err)
		}
		n.blocks = append(n.blocks, e.Data)
	}
	return nil
}

func (n *node) propose(p proposal) {
	st := n.rn.BasicStatus()
	// Only sign against a fully committed prefix, including this term's no-op.
	if st.RaftState != raft.StateLeader || n.pending != nil || st.Applied != uint64(len(n.log.Entries))+1 || st.Applied != st.GetCommit() {
		p.done <- result{err: errors.New("leader unavailable or busy")}
		return
	}
	raw, err := n.chain.Propose(n.id, n.key, p.tx)
	if err == nil {
		err = n.rn.Propose(raw)
	}
	if err != nil {
		p.done <- result{err: err}
		return
	}
	n.pending = &p
	n.wanted = raw
}

func (n *node) flush() error {
	for n.rn.HasReady() {
		r := n.rn.Ready()
		if err := n.log.persist(n.dir, n.mem, r); err != nil {
			return err
		}
		if err := n.apply(r.CommittedEntries); err != nil {
			return err
		}
		for _, m := range r.Messages {
			raw, err := proto.Marshal(m)
			if err != nil {
				return err
			}
			to := m.GetTo()
			if to < 1 || to > Count || to == n.id {
				return errors.New("invalid Raft destination")
			}
			select {
			case n.queues[to] <- raw:
			default:
				select {
				case n.failed <- to:
				default:
				}
			}
		}
		n.rn.Advance(r)
		n.publish()
		if n.pending != nil {
			if len(n.blocks) > 0 && bytes.Equal(n.blocks[len(n.blocks)-1], n.wanted) {
				n.pending.done <- result{data: n.wanted}
				n.pending = nil
			} else if n.rn.BasicStatus().RaftState != raft.StateLeader {
				n.pending.done <- result{err: errors.New("leadership changed, verify before retry")}
				n.pending = nil
			}
		}
	}
	return nil
}

func Run(ctx context.Context, home string, id uint64, pass []byte) error {
	if id < 1 || id > Count {
		return errors.New("choose a voter from 1 to 4")
	}
	cfg, err := Load(home)
	if err != nil {
		return err
	}
	dir := nodeDir(home, id)
	lock, err := os.OpenFile(filepath.Join(dir, "raft.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("voter directory locked: %w", err)
	}
	n := &node{id: id, cfg: cfg, dir: dir, inbox: make(chan *pb.Message, 64), payments: make(chan proposal, 8), failed: make(chan uint64, 16)}
	keys, err := Keys(home, id, pass)
	clear(pass)
	if err != nil {
		return err
	}
	if err = n.cfg.connect(id, keys); err != nil {
		keys.Close()
		return err
	}
	n.key, err = cfg.key(keys, id)
	keys.Close()
	if err != nil {
		return err
	}
	if n.chain, err = cfg.Genesis.Open(); err != nil {
		return err
	}
	if cfg.IsBFT() {
		return runBFT(ctx, n)
	}
	n.log, n.mem, err = restore(dir, id, n.chain.ID())
	if err != nil {
		return err
	}
	committed := n.log.Hard.GetCommit()
	if err = n.apply(n.log.Entries[:committed-1]); err != nil {
		return err
	}
	n.rn, err = raft.NewRawNode(&raft.Config{
		ID: id, Storage: n.mem, Applied: committed, ElectionTick: 12, HeartbeatTick: 2,
		MaxSizePerMsg: 96 << 10, MaxInflightMsgs: 16, MaxUncommittedEntriesSize: 128 << 10,
		PreVote: true, CheckQuorum: true, DisableProposalForwarding: true,
	})
	if err != nil {
		return err
	}
	n.publish()
	ln, err := net.Listen("tcp4", cfg.Hosts[id-1])
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	for to := uint64(1); to <= Count; to++ {
		if to != id {
			n.queues[to] = make(chan []byte, 16)
			go n.send(ctx, to, n.queues[to])
		}
	}
	server := &http.Server{TLSConfig: n.cfg.server, Handler: n.handler(), ReadHeaderTimeout: 2 * time.Second, ReadTimeout: 3 * time.Second, WriteTimeout: 6 * time.Second, IdleTimeout: 10 * time.Second, MaxHeaderBytes: 8192}
	defer server.Close()
	stopped := make(chan error, 1)
	go func() { stopped <- server.ServeTLS(ln, "", "") }()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		if err = n.flush(); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case err = <-stopped:
			return err
		case <-tick.C:
			n.rn.Tick()
		case m := <-n.inbox:
			if err = n.rn.Step(m); err != nil {
				return err
			}
		case p := <-n.payments:
			n.propose(p)
		case to := <-n.failed:
			n.rn.ReportUnreachable(to)
		}
	}
}
