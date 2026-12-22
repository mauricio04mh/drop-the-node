// Command dtn-node is the first process of a node: it keeps its store running.
// It starts dtn-store, waits for it to end and starts it again, waiting longer
// each time it ends soon. Its log goes to standard output with the store's.
//
// If the store ends with 2, its configuration does not allow it to run, and
// starting it again would not change that: dtn-node ends with 2 too. After
// SIGTERM or SIGINT it stops the store and ends with 0. If dtn-node dies, its
// store dies with it.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/config"
	"github.com/mauricio04mh/drop-the-node/native/internal/logs"
)

const (
	badConfig = 2
	// stopTimeout is how long the store may take to stop: more than it gives
	// its own requests.
	stopTimeout = 8 * time.Second
)

func main() {
	// Pdeathsig follows the thread that starts the child, not the process.
	runtime.LockOSThread()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	cfg, err := config.LoadSupervisor(os.LookupEnv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "dtn-node:", err)
		os.Exit(badConfig)
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "dtn-node:", err)
		os.Exit(1)
	}
	log := logs.New(os.Stdout).With("node", os.Getenv("DTN_STORE_NAME"), "process", "supervisor")
	log.Info("supervisor starting", "pid", os.Getpid(), "config", cfg.Values())
	os.Exit(supervise(ctx, cfg, filepath.Join(filepath.Dir(self), "dtn-store"), os.Stdout, log))
}

// supervise runs program until ctx ends or its configuration is wrong, and
// returns the exit code of the node.
func supervise(ctx context.Context, cfg config.Supervisor, program string, out io.Writer, log *slog.Logger) int {
	wait := cfg.RestartFirst
	for starts := 1; ; starts++ {
		cmd := exec.CommandContext(ctx, program)
		cmd.Stdout, cmd.Stderr = out, out
		cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
		cmd.WaitDelay = stopTimeout // then SIGKILL
		started := time.Now()
		err := cmd.Start()
		if err == nil {
			log.Info("store started", "pid", cmd.Process.Pid, "starts", starts)
			err = cmd.Wait()
		}
		ran := time.Since(started)
		if ctx.Err() != nil {
			log.Info("supervisor stopped", "store", cause(cmd, err))
			return 0
		}
		log.Warn("store ended", "cause", cause(cmd, err), "ran_s", ran.Seconds())
		if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == badConfig {
			log.Error("giving up: the configuration does not allow the store to run")
			return badConfig
		}
		if ran >= cfg.RestartMax {
			wait = cfg.RestartFirst // it was fine: this is not a crash loop
		}
		log.Info("restarting", "wait_ms", wait.Milliseconds())
		select {
		case <-ctx.Done():
			log.Info("supervisor stopped", "store", "not running")
			return 0
		case <-time.After(wait):
		}
		wait = min(2*wait, cfg.RestartMax)
	}
}

// cause says how a process ended: "exit status 1", "signal: killed"...
func cause(cmd *exec.Cmd, err error) string {
	if cmd.ProcessState != nil {
		return cmd.ProcessState.String()
	}
	return err.Error() // it did not start
}
