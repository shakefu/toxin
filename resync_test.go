package toxin

import (
	"context"
	"io"
	"net"
	"net/url"
	"sync"
	"testing"
	"time"

	"go.etcd.io/etcd/client/v3"

	"github.com/shakefu/toxin/internal/testutil"
)

// switchProxy is a TCP proxy to the test etcd that can be taken down,
// refusing connections and cutting the open ones, and brought back up on
// the same port.
type switchProxy struct {
	t      *testing.T
	addr   string // 127.0.0.1:port the configs dial
	target string // host:port of the real etcd

	mu    sync.Mutex
	ln    net.Listener
	conns map[net.Conn]struct{}
}

func newSwitchProxy(t *testing.T) *switchProxy {
	t.Helper()
	u, err := url.Parse(testutil.Etcd(t))
	if err != nil {
		t.Fatalf("parse etcd endpoint: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve a port: %v", err)
	}
	p := &switchProxy{t: t, addr: ln.Addr().String(), target: u.Host, conns: map[net.Conn]struct{}{}}
	_ = ln.Close() // down until up is called
	t.Cleanup(p.down)
	return p
}

// up starts accepting and forwarding connections.
func (p *switchProxy) up() {
	p.t.Helper()
	var ln net.Listener
	var err error
	deadline := time.Now().Add(5 * time.Second)
	for {
		ln, err = net.Listen("tcp", p.addr)
		if err == nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		p.t.Fatalf("proxy listen on %s: %v", p.addr, err)
	}
	p.mu.Lock()
	p.ln = ln
	p.mu.Unlock()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go p.forward(c)
		}
	}()
}

func (p *switchProxy) forward(c net.Conn) {
	u, err := net.Dial("tcp", p.target)
	if err != nil {
		_ = c.Close()
		return
	}
	p.mu.Lock()
	if p.ln == nil {
		p.mu.Unlock()
		_ = c.Close()
		_ = u.Close()
		return
	}
	p.conns[c], p.conns[u] = struct{}{}, struct{}{}
	p.mu.Unlock()
	go func() { _, _ = io.Copy(u, c); _ = u.Close() }()
	_, _ = io.Copy(c, u)
	_ = c.Close()
}

// down stops accepting and cuts every open connection.
func (p *switchProxy) down() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ln != nil {
		_ = p.ln.Close()
		p.ln = nil
	}
	for c := range p.conns {
		_ = c.Close()
	}
	p.conns = map[net.Conn]struct{}{}
}

// newProxiedConfig constructs a Config whose etcd is reached through p.
func newProxiedConfig(t *testing.T, p *switchProxy, opts ...Option) *Config {
	t.Helper()
	clearToxinEnv(t)
	t.Setenv("TOXIN_ETCD", "http://"+p.addr)
	c, err := New(opts...)
	if err != nil {
		t.Fatalf("toxin.New: %v", err)
	}
	return c
}

// waitBackground fails unless the config's background retries exit.
func waitBackground(t *testing.T, c *Config, within time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() { c.bg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(within):
		t.Fatalf("background retries still running %s after Close", within)
	}
}

// 20-api@Config.Load::SIDE-EFFECT: a load whose etcd read fails keeps
// retrying in the background; once etcd answers, the values it already
// held reach the cache and the OnChange callbacks, and Close stops the
// retries without leaking their goroutine.
func TestLoadRetriesInBackgroundUntilEtcdAnswers(t *testing.T) {
	raw := newRawClient(t)
	rawPut(t, raw, "/retry-load/app.key", `"held"`)
	p := newSwitchProxy(t)
	c := newProxiedConfig(t, p, WithPrefix("retry-load/"), WithInherit(false))
	r := newRecorder()
	defer c.OnChange(r.fn)()

	if _, err := c.Load(); err == nil {
		t.Fatal("Load with etcd down succeeded")
	}
	if _, ok := c.Lookup("app.key"); ok {
		t.Fatal("Lookup found a key while etcd was down")
	}
	if !c.loadPending() {
		t.Fatal("a failed etcd load scheduled no retry")
	}

	p.up()
	expectKeys(t, r.nextWithin(t, 90*time.Second, "the background load after etcd came up"), "app.key")
	if v, ok := c.Lookup("app.key"); !ok || v != "held" {
		t.Errorf("Lookup after the retry = %v, %v; want held, true", v, ok)
	}
	waitFor(t, 10*time.Second, "the retry to stop after success", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return !c.loadRetry.running && !c.loadRetry.pending
	})
	_ = c.Close()
	waitBackground(t, c, 5*time.Second)
}

// 20-api@Config.Close::SIDE-EFFECT: Close stops the background load
// retries while etcd stays down.
func TestCloseStopsLoadRetries(t *testing.T) {
	p := newSwitchProxy(t)
	c := newProxiedConfig(t, p, WithPrefix("retry-close/"), WithInherit(false))
	if _, err := c.Load(); err == nil {
		t.Fatal("Load with etcd down succeeded")
	}
	c.mu.Lock()
	running := c.loadRetry.running
	c.mu.Unlock()
	if !running {
		t.Fatal("a failed etcd load started no retry goroutine")
	}
	_ = c.Close()
	// An attempt in flight is bounded by the client's retry budget.
	waitBackground(t, c, 20*time.Second)
	c.mu.Lock()
	running = c.loadRetry.running
	c.mu.Unlock()
	if running {
		t.Error("retry still marked running after Close")
	}
	if _, err := c.Load(); err == nil {
		t.Fatal("Load with etcd down succeeded")
	}
	c.mu.Lock()
	running = c.loadRetry.running
	c.mu.Unlock()
	if running {
		t.Error("a load after Close started a retry")
	}
}

// 20-api@Config.Watch::SIDE-EFFECT: a watch that is re-created after its
// revision was compacted away resynchronizes the cache from a fresh dump,
// reporting the puts and deletes it missed through OnChange.
func TestWatchRecreationResynchronizesCache(t *testing.T) {
	raw := newRawClient(t)
	rawPut(t, raw, "/retry-watch/gone", `"old"`)
	rawPut(t, raw, "/retry-watch/kept", `"same"`)
	p := newSwitchProxy(t)
	p.up()
	c := newProxiedConfig(t, p, WithPrefix("retry-watch/"), WithInherit(false))
	t.Cleanup(func() { _ = c.Close() })
	if _, err := c.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	c.Watch()
	ensureWatching(t, raw, c, "retry-watch/")
	r := newRecorder()
	defer c.OnChange(r.fn)()

	// Take the watch's connection down, change the namespace, and compact
	// past the watch's revision, so resuming it fails and it is re-created
	// from the current revision.
	p.down()
	if _, _, err := raw.Delete(t.Context(), "/retry-watch/gone", false); err != nil {
		t.Fatalf("raw delete: %v", err)
	}
	rawPut(t, raw, "/retry-watch/added", `"new"`)
	compactNow(t)
	p.up()

	got := map[string]bool{}
	deadline := time.Now().Add(90 * time.Second)
	for !(got["gone"] && got["added"]) && time.Now().Before(deadline) {
		for _, k := range r.nextWithin(t, 90*time.Second, "the resynchronization after re-creation") {
			got[k] = true
		}
	}
	if got["kept"] {
		t.Error("resynchronization reported an unchanged key")
	}
	if _, ok := c.Lookup("gone"); ok {
		t.Error("Lookup found a key deleted while the watch was down")
	}
	if v, ok := c.Lookup("added"); !ok || v != "new" {
		t.Errorf("Lookup added = %v, %v; want new, true", v, ok)
	}
}

// compactNow compacts the test etcd to its current revision.
func compactNow(t *testing.T) {
	t.Helper()
	cli, err := clientv3.New(clientv3.Config{Endpoints: []string{testutil.Etcd(t)}, DialTimeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("clientv3.New: %v", err)
	}
	defer func() { _ = cli.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	resp, err := cli.Get(ctx, "/")
	if err != nil {
		t.Fatalf("get revision: %v", err)
	}
	if _, err := cli.Compact(ctx, resp.Header.Revision); err != nil {
		t.Fatalf("compact: %v", err)
	}
}
