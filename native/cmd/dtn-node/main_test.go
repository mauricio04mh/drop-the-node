package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/config"
	"github.com/mauricio04mh/drop-the-node/native/internal/logs"
)

// script writes a stand-in for dtn-store that adds a line to runs each time.
func script(t *testing.T, body string) (program, runs string) {
	t.Helper()
	dir := t.TempDir()
	program, runs = filepath.Join(dir, "dtn-store"), filepath.Join(dir, "runs")
	if err := os.WriteFile(program, []byte(fmt.Sprintf("#!/bin/sh\necho $$ >> %s\n%s\n", runs, body)), 0o755); err != nil {
		t.Fatal(err)
	}
	return program, runs
}

func pids(path string) []string {
	raw, _ := os.ReadFile(path)
	return strings.Fields(string(raw))
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for limit := time.Now().Add(10 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(limit) {
			t.Fatalf("never: %s", what)
		}
	}
}

func TestItRestartsWaitingLongerEachTime(t *testing.T) {
	program, runs := script(t, "exit 1")
	ctx, cancel := context.WithCancel(t.Context())
	var out bytes.Buffer
	done := make(chan int)
	go func() {
		cfg := config.Supervisor{RestartFirst: 50 * time.Millisecond, RestartMax: 200 * time.Millisecond}
		done <- supervise(ctx, cfg, program, os.Stderr, logs.New(&out))
	}()
	waitFor(t, "five starts", func() bool { return len(pids(runs)) >= 5 })
	cancel()
	if code := <-done; code != 0 {
		t.Errorf("exit code %d", code)
	}
	at := 0
	for _, want := range []string{`"wait_ms":50`, `"wait_ms":100`, `"wait_ms":200`, `"wait_ms":200`} {
		i := strings.Index(out.String()[at:], want)
		if i < 0 {
			t.Fatalf("no %s in its place:\n%s", want, out.String())
		}
		at += i + len(want)
	}
}

func TestAStoreThatRanWellRestartsAtOnce(t *testing.T) {
	program, runs := script(t, "sleep 0.1; exit 1")
	ctx, cancel := context.WithCancel(t.Context())
	var out bytes.Buffer
	done := make(chan int)
	go func() {
		cfg := config.Supervisor{RestartFirst: 10 * time.Millisecond, RestartMax: 50 * time.Millisecond}
		done <- supervise(ctx, cfg, program, os.Stderr, logs.New(&out))
	}()
	waitFor(t, "four starts", func() bool { return len(pids(runs)) >= 4 })
	cancel()
	<-done
	if n := strings.Count(out.String(), `"wait_ms":10}`); n < 3 {
		t.Errorf("the wait grew:\n%s", out.String())
	}
}

func TestItDoesNotInsistOnAWrongConfiguration(t *testing.T) {
	program, runs := script(t, "exit 2")
	code := supervise(t.Context(), config.Supervisor{RestartFirst: 1, RestartMax: 1}, program, os.Stderr, slog.New(slog.DiscardHandler))
	if code != 2 || len(pids(runs)) != 1 {
		t.Errorf("exit code %d after %d starts", code, len(pids(runs)))
	}
}

// The real program: the store it starts is killed, comes back, and dies with
// its supervisor.
func TestTheStoreComesBackAndDiesWithItsSupervisor(t *testing.T) {
	program, runs := script(t, "exec sleep 60")
	node := filepath.Join(filepath.Dir(program), "dtn-node")
	if out, err := exec.Command("go", "build", "-o", node, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	cmd := exec.Command(node)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	waitFor(t, "the first start", func() bool { return len(pids(runs)) == 1 })
	kill(t, pids(runs)[0])
	waitFor(t, "a second start", func() bool { return len(pids(runs)) == 2 })
	cmd.Process.Kill()
	waitFor(t, "the end of the store", func() bool {
		raw, err := os.ReadFile("/proc/" + pids(runs)[1] + "/stat")
		return err != nil || strings.Contains(string(raw), ") Z ")
	})
}

func kill(t *testing.T, pid string) {
	t.Helper()
	n, err := strconv.Atoi(pid)
	if err == nil {
		err = syscall.Kill(n, syscall.SIGKILL)
	}
	if err != nil {
		t.Fatal(err)
	}
}
