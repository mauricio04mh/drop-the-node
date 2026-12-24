// Command dtn-admin looks at the stores from outside:
//
//	dtn-admin status               who every store in the member file is
//	dtn-admin stats [--json]       how every store is doing since it started
//	dtn-admin trace OP_ID [FILE]   the log lines of one operation, put in order
//
// status and stats exit with 0 if every store answers and matches, with 4 if
// any does not answer, and with 2 if any does not match or the configuration
// is wrong. stats needs a certificate with the role admin. trace reads the logs of nodes and clients, all together, from FILE
// or standard input, and exits with 3 if none is of that operation.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/config"
	"github.com/mauricio04mh/drop-the-node/native/internal/identity"
	"github.com/mauricio04mh/drop-the-node/native/internal/members"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc"
	"github.com/mauricio04mh/drop-the-node/native/internal/store"
)

const (
	exitConfig      = 2
	exitUnavailable = 4
)

func main() {
	code, err := run(os.Args[1:], os.LookupEnv, os.Stdin, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "dtn-admin:", err)
	}
	os.Exit(code)
}

func run(args []string, lookup config.Lookup, in io.Reader, out io.Writer) (int, error) {
	switch {
	case len(args) == 1 && args[0] == "status":
		return status(lookup, out)
	case len(args) == 1 && args[0] == "stats":
		return stats(lookup, out, false)
	case len(args) == 2 && args[0] == "stats" && args[1] == "--json":
		return stats(lookup, out, true)
	case len(args) == 2 && args[0] == "trace":
		return trace(args[1], in, out)
	case len(args) == 3 && args[0] == "trace":
		f, err := os.Open(args[2])
		if err != nil {
			return exitConfig, err
		}
		defer f.Close()
		return trace(args[1], f, out)
	}
	return exitConfig, errors.New("usage: dtn-admin status | stats [--json] | trace OP_ID [FILE]")
}

type answer[T any] struct {
	store members.Store
	value T
	took  time.Duration
	err   error
}

// ask sends one request to every store at once.
func ask[T any](lookup config.Lookup, op string, do func(context.Context, *rpc.Conn, rpc.Call) (T, error)) ([]answer[T], error) {
	cfg, err := config.LoadClient(lookup)
	if err != nil {
		return nil, err
	}
	creds, err := identity.Load(cfg.TLS)
	if err != nil {
		return nil, err
	}
	m, err := members.Load(cfg.MembersFile)
	if err != nil {
		return nil, err
	}
	if err := cfg.CheckMembers(m); err != nil {
		return nil, err
	}
	answers := make([]answer[T], len(m.Stores))
	ctx, cancel := context.WithTimeout(context.Background(), cfg.TimeoutMax)
	defer cancel()
	var wg sync.WaitGroup
	for i, s := range m.Stores {
		wg.Go(func() {
			a := &answers[i]
			a.store = s
			conn, err := rpc.Dial(s.Name, s.Address, rpc.Params{NumStores: cfg.NumStores, Replicas: cfg.Replicas}, creds)
			if err != nil {
				a.err = err
				return
			}
			defer conn.Close()
			begin := time.Now()
			a.value, a.err = do(ctx, conn, rpc.Call{OpID: fmt.Sprintf("%s-%d", op, os.Getpid()), Attempt: 1})
			a.took = time.Since(begin)
		})
	}
	wg.Wait()
	return answers, nil
}

func status(lookup config.Lookup, out io.Writer) (int, error) {
	answers, err := ask(lookup, "status", func(ctx context.Context, conn *rpc.Conn, call rpc.Call) (store.PingInfo, error) {
		return conn.Handshake(ctx, call)
	})
	if err != nil {
		return exitConfig, err
	}
	code := 0
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "STORE\tADDRESS\tSTATE\tINCARNATION\tOBJECTS\tTIME")
	for _, a := range answers {
		s := a.store
		var mismatch *rpc.MismatchError
		switch {
		case errors.As(a.err, &mismatch):
			code = exitConfig
			fmt.Fprintf(w, "%s\t%s\tmismatch: %s\t\t\t\n", s.Name, s.Address, mismatch.Message)
		case a.err != nil:
			if code == 0 {
				code = exitUnavailable
			}
			fmt.Fprintf(w, "%s\t%s\tdoes not answer\t\t\t\n", s.Name, s.Address)
		default:
			fmt.Fprintf(w, "%s\t%s\tup\t%d\t%d\t%.1f ms\n", s.Name, s.Address,
				a.value.Incarnation, a.value.Objects, float64(a.took.Microseconds())/1000)
		}
	}
	return code, w.Flush()
}
