// Command dtn-store runs one store: it serves a data directory on the address
// the member file gives to its name. Its configuration is the DTN_* variables
// (package config); its log goes to standard output, one JSON line per event.
//
// It exits with 0 after SIGTERM or SIGINT, with 2 if the configuration does
// not allow it to run, and with 1 on any other failure.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"google.golang.org/grpc"

	"github.com/mauricio04mh/drop-the-node/native/internal/config"
	"github.com/mauricio04mh/drop-the-node/native/internal/identity"
	"github.com/mauricio04mh/drop-the-node/native/internal/logs"
	"github.com/mauricio04mh/drop-the-node/native/internal/members"
	"github.com/mauricio04mh/drop-the-node/native/internal/repair"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc"
	"github.com/mauricio04mh/drop-the-node/native/internal/store"
)

const (
	// checkTimeout bounds the comparison with the other stores at startup.
	checkTimeout = 2 * time.Second
	// drainTimeout is how long requests in progress may take after SIGTERM.
	drainTimeout = 5 * time.Second
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	err := run(ctx, os.LookupEnv, os.Stdout)
	if err == nil {
		return
	}
	fmt.Fprintln(os.Stderr, "dtn-store:", err)
	var badConfig *config.Error
	var mismatch *rpc.MismatchError
	if errors.As(err, &badConfig) || errors.As(err, &mismatch) {
		os.Exit(2)
	}
	os.Exit(1)
}

func run(ctx context.Context, lookup config.Lookup, out io.Writer) error {
	cfg, err := config.LoadStore(lookup)
	if err != nil {
		return err
	}
	creds, err := identity.Load(cfg.TLS)
	if err != nil {
		return err
	}
	m, err := members.Load(cfg.MembersFile)
	if err != nil {
		return &config.Error{Message: err.Error()}
	}
	if err := cfg.CheckMembers(m); err != nil {
		return err
	}
	address, ok := m.Address(cfg.Name)
	if !ok {
		return &config.Error{Message: fmt.Sprintf("DTN_STORE_NAME=%s is not in %s", cfg.Name, cfg.MembersFile)}
	}
	if want := (identity.Identity{Role: identity.Store, Name: cfg.Name}); creds.Identity != want {
		return &config.Error{Message: fmt.Sprintf("DTN_TLS_CERT is for %s, not for %s", creds.Identity, want)}
	}
	log := logs.New(out)
	params := rpc.Params{NumStores: cfg.NumStores, Replicas: cfg.Replicas}

	st, err := store.Open(store.Config{
		Name: cfg.Name, Dir: cfg.DataDir, NumStores: cfg.NumStores, Replicas: cfg.Replicas,
		MaxInFlight: cfg.Concurrency, MaxBackground: cfg.BackgroundConcurrency,
		MaxObjectBytes: cfg.MaxUploadBytes, Logger: log,
	})
	if err != nil {
		return err
	}
	defer st.Close()
	log = log.With("node", cfg.Name, "incarnation", st.Incarnation())
	log.Info("starting", "address", address, "pid", os.Getpid(), "start_id", st.StartID(), "certificate_expires", creds.Expires, "config", cfg.Values())

	if err := checkOthers(ctx, m, cfg.Name, params, creds, st.StartID(), log); err != nil {
		return err
	}
	repairer, err := repair.New(st, m, params, creds, repair.Config{
		Interval: cfg.RepairInterval, ProbeInterval: cfg.ProbeInterval, StoreLost: cfg.StoreLost, Grace: cfg.GCGrace,
		Timeout: cfg.Timeout, MinWriteRate: cfg.MinWriteMBps * 1e6, Parallel: cfg.BackgroundConcurrency,
	}, log)
	if err != nil {
		return err
	}
	defer repairer.Close()
	lis, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	server := rpc.NewServer(st, params, creds, log)
	served := make(chan error, 1)
	go func() { served <- server.Serve(lis) }()
	log.Info("serving", "address", address)

	background, stopBackground := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() { scrub(background, st, cfg.ScrubInterval, log) })
	wg.Go(func() { repairer.Run(background) })
	defer func() { stopBackground(); wg.Wait() }()

	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	log.Info("stopping")
	drain(server)
	log.Info("stopped")
	return nil
}

// checkOthers compares name, S, N and protocol with every store that answers.
// If one disagrees this store does not start: with another S or N it would
// place objects elsewhere. A store that does not answer cannot be compared;
// it will do the same check when it starts.
func checkOthers(ctx context.Context, m members.Members, self string, params rpc.Params, creds *identity.Credentials, startID string, log *slog.Logger) error {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	call := rpc.Call{OpID: fmt.Sprintf("start-%s-%s", self, startID), Attempt: 1, Priority: store.Background}
	errs := make([]error, len(m.Stores))
	var wg sync.WaitGroup
	for i, other := range m.Stores {
		if other.Name == self {
			continue
		}
		wg.Go(func() {
			conn, err := rpc.Dial(other.Name, other.Address, params, creds)
			if err != nil {
				errs[i] = err
				return
			}
			defer conn.Close()
			info, err := conn.Handshake(ctx, call)
			var mismatch *rpc.MismatchError
			switch {
			case errors.As(err, &mismatch) && mismatch.Untrusted:
				// It is not a member, and that says nothing about this store.
				log.Warn("peer is not trusted", "peer", other.Name, "error", mismatch.Message)
			case mismatch != nil:
				errs[i] = err
			case err != nil:
				log.Info("peer did not answer", "peer", other.Name, "error", err.Error())
			default:
				log.Info("peer matches", "peer", other.Name, "peer_incarnation", info.Incarnation, "peer_start_id", info.StartID)
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// scrub checks every object's hash from time to time, so damage is found
// before somebody needs the copy.
func scrub(ctx context.Context, st *store.Store, every time.Duration, log *slog.Logger) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			damaged, ok := st.Scrub(ctx)
			log.Info("scrub", "ran", ok, "damaged", len(damaged))
		}
	}
}

// drain lets requests in progress finish, for a limited time.
func drain(server *grpc.Server) {
	done := make(chan struct{})
	go func() { server.GracefulStop(); close(done) }()
	select {
	case <-done:
	case <-time.After(drainTimeout):
		server.Stop()
		<-done
	}
}
