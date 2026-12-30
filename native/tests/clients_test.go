package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/client"
	storage "github.com/mauricio04mh/drop-the-node/native/internal/cluster"
	"github.com/mauricio04mh/drop-the-node/native/internal/config"
	"github.com/mauricio04mh/drop-the-node/native/internal/identity"
	"github.com/mauricio04mh/drop-the-node/native/internal/members"
)

// user is one more client of the system: the library behind dtn, with its own
// connections, detector and retry budget. Many of them fit in a test, which
// as many dtn processes would not.
type user struct {
	*client.Client
	stores   *storage.Cluster
	attempts *attempts
}

func newUser(t *testing.T, who string, history *client.History) user {
	t.Helper()
	cfg, err := config.LoadClient(os.LookupEnv)
	if err != nil {
		t.Fatal(err)
	}
	m, err := members.Load("../deploy/members.json")
	if err != nil {
		t.Fatal(err)
	}
	creds, err := identity.Load(credentials(t, who))
	if err != nil {
		t.Fatal(err)
	}
	a := &attempts{suspects: map[string]int{}, outcomes: map[string]int{}, wrote: make(chan struct{}, 1)}
	log := slog.New(a)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	stores, reachable, err := storage.Connect(ctx, cfg, m, creds, client.NewOpID(), log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stores.Close)
	if reachable != len(m.Stores) {
		t.Fatalf("only %d stores answer", reachable)
	}
	return user{client.New(stores, cfg, log, history), stores, a}
}

// attempts counts, from the log of a client, the requests it sent to read
// objects. The first attempt of each read is the work asked for; the rest is
// what retries and hedges add to it.
type attempts struct {
	mu         sync.Mutex
	first      int
	extra      int
	rejections []time.Duration // how long each "saturated" took to arrive
	suspects   map[string]int  // by reason
	outcomes   map[string]int  // of every request to read, how it ended
	wrote      chan struct{}   // a write has just ended
}

func (a *attempts) Enabled(context.Context, slog.Level) bool { return true }
func (a *attempts) WithAttrs([]slog.Attr) slog.Handler       { return a }
func (a *attempts) WithGroup(string) slog.Handler            { return a }

func (a *attempts) Handle(_ context.Context, r slog.Record) error {
	if r.Message != "attempt" && r.Message != "suspect" {
		return nil
	}
	v := map[string]slog.Value{}
	r.Attrs(func(at slog.Attr) bool { v[at.Key] = at.Value; return true })
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case r.Message == "suspect":
		a.suspects[v["reason"].String()]++
	case v["call"].String() == "put":
		select {
		case a.wrote <- struct{}{}:
		default:
		}
	case v["call"].String() == "get":
		if v["attempt"].Int64() == 1 {
			a.first++
		} else {
			a.extra++
		}
		a.outcomes[v["result"].String()]++
		if v["result"].String() == "Saturated" {
			a.rejections = append(a.rejections, time.Duration(v["ms"].Float64()*float64(time.Millisecond)))
		}
	}
	return nil
}

// quantile of a set of latencies, in milliseconds.
func quantile(d []time.Duration, q float64) float64 {
	if len(d) == 0 {
		return 0
	}
	s := slices.Sorted(slices.Values(d))
	return float64(s[min(len(s)-1, int(q*float64(len(s))))].Microseconds()) / 1000
}

// report shows a result and, if DTN_RESULTS names a file, adds it there.
func report(t *testing.T, result any) {
	t.Helper()
	line, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s", line)
	path := os.Getenv("DTN_RESULTS")
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
}

// safeBuffer collects the histories of clients that run at once.
type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuffer) lines() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Split(strings.TrimSpace(s.b.String()), "\n")
}
