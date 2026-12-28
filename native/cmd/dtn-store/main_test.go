package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/identity"
	"github.com/mauricio04mh/drop-the-node/native/internal/ids"
	"github.com/mauricio04mh/drop-the-node/native/internal/members"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc"
	"github.com/mauricio04mh/drop-the-node/native/internal/store"
	"github.com/mauricio04mh/drop-the-node/native/internal/testcerts"
)

// These tests run the real program as a process, because what they check is
// what survives it.

var binary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "dtn-store")
	if err != nil {
		panic(err)
	}
	binary = filepath.Join(dir, "dtn-store")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "%s", out)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

var params = rpc.Params{NumStores: 2, Replicas: 1}

type system struct {
	t       *testing.T
	members members.Members
	file    string
	dirs    map[string]string
}

func newSystem(t *testing.T) *system {
	s := &system{t: t, file: filepath.Join(t.TempDir(), "members.json"), dirs: map[string]string{}}
	for _, name := range []string{"store-1", "store-2"} {
		lis, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer lis.Close()
		s.members.Stores = append(s.members.Stores, members.Store{Name: name, Address: lis.Addr().String()})
		s.dirs[name] = t.TempDir()
	}
	raw, _ := json.Marshal(s.members)
	if err := os.WriteFile(s.file, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *system) start(name string, extra ...string) (*exec.Cmd, *bytes.Buffer) {
	s.t.Helper()
	cmd := exec.Command(binary)
	cmd.Env = append([]string{
		"DTN_STORE_NAME=" + name, "DTN_DATA_DIR=" + s.dirs[name], "DTN_MEMBERS_FILE=" + s.file,
		"DTN_NUM_STORES=2", "DTN_REPLICAS=1",
	}, append(setting(testcerts.Env(s.t, identity.Store, name)), extra...)...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	return cmd, &out
}

func setting(env map[string]string) (out []string) {
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	return out
}

func (s *system) connect(name string) *rpc.Conn {
	s.t.Helper()
	addr, _ := s.members.Address(name)
	c, err := rpc.Dial(name, addr, params, testcerts.For(s.t, identity.Uploader, "ana"))
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { c.Close() })
	return c
}

func (s *system) waitUp(c *rpc.Conn) store.PingInfo {
	s.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		info, err := c.Handshake(ctx, rpc.Call{OpID: "wait"})
		cancel()
		if err == nil {
			return info
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("%s did not start: %v", c.Name(), err)
		}
	}
}

func TestWhatWasConfirmedSurvivesAKill(t *testing.T) {
	s := newSystem(t)
	c := s.connect("store-1")
	cmd, _ := s.start("store-1")
	s.waitUp(c)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	data := []byte("a segment")
	if _, err := c.Put(ctx, rpc.Call{OpID: "op"}, ids.Of(data), bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	cmd.Process.Kill()
	cmd.Wait()

	s.start("store-1")
	if info := s.waitUp(c); info.Incarnation != 2 || info.Objects != 1 {
		t.Fatalf("after the restart: %+v", info)
	}
	if got, err := c.Get(ctx, rpc.Call{OpID: "op"}, ids.Of(data)); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestSIGTERMStopsItCleanly(t *testing.T) {
	s := newSystem(t)
	cmd, out := s.start("store-1")
	s.waitUp(s.connect("store-1"))
	cmd.Process.Signal(syscall.SIGTERM)
	if err := cmd.Wait(); err != nil || !strings.Contains(out.String(), `"event":"stopped"`) {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestItRefusesAConfigurationItCannotHonour(t *testing.T) {
	s := newSystem(t)
	s.start("store-2")
	s.waitUp(s.connect("store-2"))
	for what, c := range map[string]struct {
		name, setting, message string
	}{
		"another N than a running store": {"store-1", "DTN_REPLICAS=2", "its N is 1, expected 2"},
		"S unlike the member file":       {"store-1", "DTN_NUM_STORES=3", "lists 2 stores"},
		"a name that is not a member":    {"store-1", "DTN_STORE_NAME=store-9", "store-9 is not in"},
		"no certificate":                 {"store-1", "DTN_TLS_CA= DTN_TLS_CERT= DTN_TLS_KEY=", "needs a certificate"},
		"a certificate of another store": {"store-1", strings.Join(setting(testcerts.Env(t, identity.Store, "store-2")), " "), "is for store/store-2"},
		"a certificate of a client":      {"store-1", strings.Join(setting(testcerts.Env(t, identity.Uploader, "store-1")), " "), "is for uploader/store-1"},
	} {
		cmd, out := s.start(c.name, append(strings.Fields(c.setting), "DTN_DATA_DIR="+t.TempDir())...)
		cmd.Wait()
		if code := cmd.ProcessState.ExitCode(); code != 2 || !strings.Contains(out.String(), c.message) {
			t.Errorf("%s: exit code %d\n%s", what, code, out)
		}
	}
}
