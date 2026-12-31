package explorer

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/vishwas37/Sovereign-Zero/internal/cluster"
)

//go:embed web/*
var assets embed.FS

type handler struct {
	host string
	data atomic.Pointer[[]byte]
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.Host != h.host || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != "http://"+h.host) || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		http.Error(w, "local access only", 403)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, "read only", 405)
		return
	}
	switch r.URL.Path {
	case "/snapshot.json":
		data := h.data.Load()
		if data == nil {
			http.Error(w, "waiting for initial observation", 503)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(*data)
	case "/", "/index.html", "/style.css", "/app.js", "/zero.svg":
		path := r.URL.Path
		if path == "/" {
			path = "/index.html"
		}
		http.ServeFileFS(w, r, assets, "web"+path)
	default:
		http.NotFound(w, r)
	}
}

func (h *handler) monitor(ctx context.Context, c cluster.Config) {
	var prev snapshot
	for ctx.Err() == nil {
		deadline, cancel := context.WithTimeout(ctx, 20*time.Second)
		prev = poll(deadline, c, c.Genesis, prev)
		cancel()
		data, err := json.Marshal(prev)
		if err == nil {
			h.data.Store(&data)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
}

// Serve binds exclusively to IPv4 loopback. A nil client selects the bundled
// recording; a live observer can never fall back to it.
func Serve(ctx context.Context, port uint16, c *cluster.Config) error {
	l, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return err
	}
	defer l.Close()
	h := &handler{host: l.Addr().String()}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if c == nil {
		data, err := assets.ReadFile("web/snapshot.json")
		if err != nil {
			return err
		}
		h.data.Store(&data)
	} else {
		go h.monitor(ctx, *c)
	}
	server := &http.Server{Handler: h, ReadTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 15 * time.Second, MaxHeaderBytes: 8192}
	fmt.Printf("Sovereign Zero explorer at http://%s/\n", h.host)
	go func() { <-ctx.Done(); server.Close() }()
	err = server.Serve(l)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
