// Package tests runs against real nodes. It needs Docker and takes the
// cluster of deploy/cluster.sh, killing and restarting its nodes, so it only
// runs when asked: make e2e.
package tests

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/ids"
	"github.com/mauricio04mh/drop-the-node/native/internal/members"
	"github.com/mauricio04mh/drop-the-node/native/internal/placement"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc"
	"github.com/mauricio04mh/drop-the-node/native/internal/store"
)

const replicas = 3

func cluster(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("../deploy/cluster.sh", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("cluster.sh %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func connectAll(t *testing.T) (map[string]*rpc.Conn, []string) {
	t.Helper()
	m, err := members.Load("../deploy/members.json")
	if err != nil {
		t.Fatal(err)
	}
	conns := map[string]*rpc.Conn{}
	for _, s := range m.Stores {
		c, err := rpc.Dial(s.Name, s.Address, rpc.Params{NumStores: len(m.Stores), Replicas: replicas})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		conns[s.Name] = c
	}
	return conns, m.Names()
}

// An object is written to its three nodes, one of them dies, and another one
// serves it; the whole path can be followed in the logs by its op_id.
func TestAnObjectOutlivesTheNodeThatServedIt(t *testing.T) {
	if os.Getenv("DTN_E2E") == "" {
		t.Skip("needs the nodes of deploy/cluster.sh; run make e2e")
	}
	cluster(t, "up")
	conns, names := connectAll(t)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()

	op := fmt.Sprintf("e2e-%d", time.Now().UnixNano())
	data := bytes.Repeat([]byte(op), 2000)
	id := ids.Of(data)
	home := placement.Order(id, names)[:replicas]
	for _, name := range home {
		if stored, err := conns[name].Put(ctx, rpc.Call{OpID: op, Attempt: 1}, id, bytes.NewReader(data)); err != nil || stored != store.StoredNew {
			t.Fatalf("put in %s: %v, %v", name, stored, err)
		}
	}
	victim, survivor := home[0], home[1]
	before, err := conns[victim].Handshake(ctx, rpc.Call{OpID: op, Attempt: 1})
	if err != nil {
		t.Fatal(err)
	}

	cluster(t, "kill", victim)
	t.Cleanup(func() { exec.Command("../deploy/cluster.sh", "start", victim).Run() })
	short, cancelShort := context.WithTimeout(ctx, 2*time.Second)
	defer cancelShort()
	if _, err := conns[victim].Get(short, rpc.Call{OpID: op, Attempt: 1}, id); dtnerr.ClassOf(err) != dtnerr.ClassUnavailable {
		t.Fatalf("a dead node answered: %v", err)
	}
	if got, err := conns[survivor].Get(ctx, rpc.Call{OpID: op, Attempt: 2}, id); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("%s does not serve the object: %v", survivor, err)
	}

	// The node comes back with its disk, as a new process of the same store.
	cluster(t, "start", victim)
	for {
		one, cancel := context.WithTimeout(ctx, time.Second)
		after, err := conns[victim].Handshake(one, rpc.Call{OpID: op, Attempt: 1})
		cancel()
		if err == nil {
			if after.Incarnation != before.Incarnation+1 {
				t.Errorf("incarnation %d, then %d", before.Incarnation, after.Incarnation)
			}
			break
		}
		if ctx.Err() != nil {
			t.Fatalf("%s did not come back: %v", victim, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if got, err := conns[victim].Get(ctx, rpc.Call{OpID: op, Attempt: 3}, id); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("%s came back without the object: %v", victim, err)
	}

	log := cluster(t, "logs", op)
	for _, name := range home {
		if !strings.Contains(log, fmt.Sprintf(`"node":%q`, name)) {
			t.Errorf("%s is not in the log of the operation", name)
		}
	}
	t.Logf("log of %s:\n%s", op, log)
}
