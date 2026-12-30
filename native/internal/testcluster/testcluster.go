// Package testcluster runs a whole set of stores inside a test: real stores
// on temporary directories, behind real gRPC servers on loopback, which a
// test can stop, restart, freeze, slow down or fill up.
package testcluster

import (
	"context"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/mauricio04mh/drop-the-node/native/internal/config"
	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/identity"
	"github.com/mauricio04mh/drop-the-node/native/internal/members"
	"github.com/mauricio04mh/drop-the-node/native/internal/objects"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc"
	"github.com/mauricio04mh/drop-the-node/native/internal/store"
	"github.com/mauricio04mh/drop-the-node/native/internal/testcerts"
)

const (
	NumStores = 5
	Replicas  = 3
)

// Cluster is NumStores running stores, store-1 to store-5.
type Cluster struct {
	t       *testing.T
	Members members.Members
	nodes   map[string]*node
}

type node struct {
	name, dir, address string
	store              *store.Store
	server             *grpc.Server
	faults             *faults
}

// New starts every store; the test stops them when it ends.
func New(t *testing.T) *Cluster {
	t.Helper()
	c := &Cluster{t: t, nodes: map[string]*node{}}
	for _, name := range []string{"store-1", "store-2", "store-3", "store-4", "store-5"} {
		n := &node{name: name, dir: t.TempDir(), address: "127.0.0.1:0", faults: &faults{calls: map[string]int{}}}
		c.nodes[name] = n
		c.Start(name)
		c.Members.Stores = append(c.Members.Stores, members.Store{Name: name, Address: n.address})
	}
	t.Cleanup(func() {
		for _, n := range c.nodes {
			c.Stop(n.name)
		}
	})
	return c
}

// Config is a client configuration for this cluster: the defaults, except
// for what env sets.
func (c *Cluster) Config(env map[string]string) config.Client {
	c.t.Helper()
	cfg, err := config.LoadClient(config.Map(env))
	if err != nil {
		c.t.Fatal(err)
	}
	return cfg
}

// Start runs a stopped store again, on the same address with the same disk.
func (c *Cluster) Start(name string) {
	c.t.Helper()
	n := c.nodes[name]
	st, err := store.Open(store.Config{
		Name: name, Dir: n.dir, NumStores: NumStores, Replicas: Replicas, MaxInFlight: 64, MaxBackground: 2,
		Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		c.t.Fatal(err)
	}
	lis, err := net.Listen("tcp", n.address)
	if err != nil {
		c.t.Fatal(err)
	}
	n.address, n.store = lis.Addr().String(), st
	n.server = rpc.NewServer(&backend{st, n.faults}, rpc.Params{NumStores: NumStores, Replicas: Replicas},
		testcerts.For(c.t, identity.Store, name), slog.New(slog.DiscardHandler))
	go n.server.Serve(lis)
}

// Stop ends stores at once: their connections break.
func (c *Cluster) Stop(names ...string) {
	for _, name := range names {
		if n := c.nodes[name]; n.server != nil {
			n.server.Stop()
			n.store.Close()
			n.server = nil
		}
	}
}

// LoseDisk restarts a store with an empty disk, on the same address.
func (c *Cluster) LoseDisk(name string) {
	c.t.Helper()
	c.Stop(name)
	c.nodes[name].dir = c.t.TempDir()
	c.Start(name)
}

// Freeze makes a store accept requests and never answer, like a process
// stopped with SIGSTOP or a node behind a partition.
func (c *Cluster) Freeze(name string) { c.Delay(name, time.Hour) }

// Delay makes a store wait before processing each request; 0 undoes it.
func (c *Cluster) Delay(name string, d time.Duration) {
	c.nodes[name].faults.set(func(f *faults) { f.delay = d })
}

// Saturate makes a store reject its next n requests as saturated.
func (c *Cluster) Saturate(name string, n int) {
	c.nodes[name].faults.set(func(f *faults) { f.saturated = n })
}

// Calls is how many requests of one kind ("get", "put"...) a store received.
func (c *Cluster) Calls(name, call string) int {
	f := c.nodes[name].faults
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[call]
}

// Corrupt flips a byte of a stored copy, as a failing disk would.
func (c *Cluster) Corrupt(name, id string) {
	c.t.Helper()
	path := filepath.Join(c.nodes[name].dir, "objects", id)
	data, err := os.ReadFile(path)
	if err != nil {
		c.t.Fatal(err)
	}
	data[0] ^= 0xff
	if err := os.WriteFile(path, data, 0o644); err != nil {
		c.t.Fatal(err)
	}
}

// Store is the running store called name.
func (c *Cluster) Store(name string) *store.Store { return c.nodes[name].store }

// Holders lists, sorted, the stores with a copy of id on disk, up or not.
func (c *Cluster) Holders(id string) []string {
	var out []string
	for name, n := range c.nodes {
		if _, err := os.Stat(filepath.Join(n.dir, "objects", id)); err == nil {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// Objects counts the objects of every store together.
func (c *Cluster) Objects() int {
	total := 0
	for _, n := range c.nodes {
		files, err := os.ReadDir(filepath.Join(n.dir, "objects"))
		if err != nil {
			c.t.Fatal(err)
		}
		total += len(files)
	}
	return total
}

type faults struct {
	mu        sync.Mutex
	delay     time.Duration
	saturated int
	calls     map[string]int
}

func (f *faults) set(change func(*faults)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

func (f *faults) apply(ctx context.Context, call string) error {
	f.mu.Lock()
	f.calls[call]++
	delay, reject := f.delay, f.saturated > 0
	if reject {
		f.saturated--
	}
	f.mu.Unlock()
	if reject {
		return dtnerr.Saturated("saturated by the test")
	}
	if delay > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
	return nil
}

// backend is the store with the faults in front.
type backend struct {
	*store.Store
	faults *faults
}

func (b *backend) PutFrom(ctx context.Context, p store.Priority, opID, id string, src io.Reader, may func(store.Kind) error) (store.Stored, error) {
	if err := b.faults.apply(ctx, "put"); err != nil {
		return "", err
	}
	return b.Store.PutFrom(ctx, p, opID, id, src, may)
}

func (b *backend) GetTo(ctx context.Context, p store.Priority, opID, id string, w io.Writer) error {
	if err := b.faults.apply(ctx, "get"); err != nil {
		return err
	}
	return b.Store.GetTo(ctx, p, opID, id, w)
}

func (b *backend) Search(ctx context.Context, p store.Priority, opID, query string) (store.SearchResult, error) {
	if err := b.faults.apply(ctx, "search"); err != nil {
		return store.SearchResult{}, err
	}
	return b.Store.Search(ctx, p, opID, query)
}

func (b *backend) Survey(ctx context.Context, p store.Priority, opID string) (store.Survey, error) {
	if err := b.faults.apply(ctx, "survey"); err != nil {
		return store.Survey{}, err
	}
	return b.Store.Survey(ctx, p, opID)
}

func (b *backend) Tombstones(ctx context.Context, p store.Priority, opID, trackID, original string) ([]objects.Tombstone, error) {
	if err := b.faults.apply(ctx, "tombstones"); err != nil {
		return nil, err
	}
	return b.Store.Tombstones(ctx, p, opID, trackID, original)
}

func (b *backend) Ping(ctx context.Context, opID string) (store.PingInfo, error) {
	if err := b.faults.apply(ctx, "ping"); err != nil {
		return store.PingInfo{}, err
	}
	return b.Store.Ping(ctx, opID)
}
