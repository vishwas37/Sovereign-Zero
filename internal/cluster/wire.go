package cluster

import (
	"bytes"
	"context"
	"crypto/mldsa"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/vishwas37/Sovereign-Zero/ledger"
	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"
)

const limit = 512 << 10

type packet struct {
	Sender    uint64
	Data      []byte
	Signature []byte
}

func seal(k *mldsa.PrivateKey, id uint64, chain, kind string, data []byte) ([]byte, error) {
	ctx := ledger.NetworkVersion + "/" + kind + "/" + chain
	sig, err := k.Sign(rand.Reader, data, &mldsa.Options{Context: ctx})
	if err != nil {
		return nil, err
	}
	return json.Marshal(packet{id, data, sig})
}

func (c Config) open(chain, kind string, raw []byte) (packet, error) {
	var p packet
	if decode(raw, &p) != nil || p.Sender < 1 || p.Sender > Count {
		return packet{}, errors.New("invalid packet")
	}
	key, err := mldsa.NewPublicKey(mldsa.MLDSA87(), c.Genesis.Validators[p.Sender-1])
	if err != nil {
		return packet{}, err
	}
	ctx := ledger.NetworkVersion + "/" + kind + "/" + chain
	return p, mldsa.Verify(key, p.Data, p.Signature, &mldsa.Options{Context: ctx})
}

func (c Config) incoming(chain string, id uint64, raw []byte) (*pb.Message, error) {
	p, err := c.open(chain, "peer", raw)
	if err != nil {
		return nil, err
	}
	m := new(pb.Message)
	if proto.Unmarshal(p.Data, m) != nil || m.GetFrom() != p.Sender || m.GetFrom() == id || m.GetTo() != id || m.Snapshot != nil || len(m.Responses) > 0 {
		return nil, errors.New("unexpected peer message")
	}
	switch m.GetType() {
	case pb.MsgApp, pb.MsgAppResp, pb.MsgVote, pb.MsgVoteResp, pb.MsgPreVote, pb.MsgPreVoteResp, pb.MsgHeartbeat, pb.MsgHeartbeatResp:
	default:
		return nil, errors.New("unsupported Raft message")
	}
	for _, e := range m.Entries {
		if e.GetType() != pb.EntryNormal || len(e.Data) > ledger.MaxRecord {
			return nil, errors.New("invalid log entry")
		}
	}
	return m, nil
}

// Never forward peer data or signed transactions to proxies or redirects.
func (c Config) request(ctx context.Context, id uint64, path string, data []byte) ([]byte, error) {
	if id < 1 || id > Count || c.clients[id-1] == nil {
		return nil, errors.New("TLS identity required")
	}
	now := time.Now()
	if !certificateCurrent(c.self, now) || !certificateCurrent(c.pins[id], now) {
		return nil, errors.New("TLS certificate outside validity window")
	}
	host, client := c.Hosts[id-1], c.clients[id-1]
	method := http.MethodGet
	if data != nil {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://"+host+path, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(body) > limit {
		return nil, errors.New("invalid response size")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %.160q", resp.StatusCode, body)
	}
	return body, nil
}

// One bounded worker per destination keeps a stalled voter off the Raft loop.
func (n *node) send(ctx context.Context, to uint64, q <-chan []byte) {
	for {
		select {
		case <-ctx.Done():
			return
		case data := <-q:
			raw, err := seal(n.key, n.id, n.chain.ID(), "peer", data)
			if err == nil {
				call, cancel := context.WithTimeout(ctx, 350*time.Millisecond)
				_, err = n.cfg.request(call, to, "/raft", raw)
				cancel()
			}
			if err != nil {
				select {
				case n.failed <- to:
				default:
				}
			}
		}
	}
}

func (n *node) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /raft", func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
		if err != nil {
			http.Error(w, "invalid size", 413)
			return
		}
		m, err := n.cfg.incoming(n.chain.ID(), n.id, raw)
		if err != nil || int(m.GetFrom()) != n.cfg.authorize(r) {
			http.Error(w, "invalid peer packet", 403)
			return
		}
		select {
		case n.inbox <- m:
			w.WriteHeader(204)
		default:
			http.Error(w, "busy", 503)
		}
	})
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		s := n.view.Load().Status
		s.Challenge = r.URL.Query().Get("challenge")
		if len(s.Challenge) > 64 {
			http.Error(w, "invalid challenge", 400)
			return
		}
		data, _ := json.Marshal(s)
		raw, err := seal(n.key, n.id, s.Chain, "status", data)
		if err != nil {
			http.Error(w, "cannot sign", 500)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Write(raw)
	})
	mux.HandleFunc("GET /block/{height}", n.block)
	mux.HandleFunc("POST /submit", func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, ledger.MaxRecord))
		if err != nil {
			http.Error(w, "invalid size", 413)
			return
		}
		tx, err := ledger.DecodeTransfer(raw)
		if err != nil {
			http.Error(w, "invalid transfer", 400)
			return
		}
		p := proposal{tx: tx, done: make(chan result, 1)}
		select {
		case n.payments <- p:
		default:
			http.Error(w, "busy", 503)
			return
		}
		timer := time.NewTimer(4 * time.Second)
		defer timer.Stop()
		select {
		case res := <-p.done:
			if res.err != nil {
				http.Error(w, res.err.Error(), 409)
				return
			}
			w.Write(res.data)
		case <-timer.C:
			http.Error(w, "outcome unknown, verify before retry", 504)
		case <-r.Context().Done():
		}
	})
	slots := make(chan struct{}, 32)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.cfg.authorize(r) < 0 {
			http.Error(w, "credential not authorized", 403)
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
			mux.ServeHTTP(w, r)
		default:
			http.Error(w, "busy", 503)
		}
	})
}
