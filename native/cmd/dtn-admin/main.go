// Command dtn-admin looks at the stores from outside. For now it has one
// order, "status", which asks every store in the member file who it is.
//
// It exits with 0 if every store answers and matches, with 4 if any does not
// answer, and with 2 if any does not match or the configuration is wrong.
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
	"github.com/mauricio04mh/drop-the-node/native/internal/members"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc"
	"github.com/mauricio04mh/drop-the-node/native/internal/store"
)

const (
	exitConfig      = 2
	exitUnavailable = 4
)

func main() {
	if len(os.Args) != 2 || os.Args[1] != "status" {
		fmt.Fprintln(os.Stderr, "usage: dtn-admin status")
		os.Exit(exitConfig)
	}
	code, err := status(os.LookupEnv, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "dtn-admin:", err)
	}
	os.Exit(code)
}

func status(lookup config.Lookup, out io.Writer) (int, error) {
	cfg, err := config.LoadClient(lookup)
	if err != nil {
		return exitConfig, err
	}
	m, err := members.Load(cfg.MembersFile)
	if err != nil {
		return exitConfig, err
	}
	if err := cfg.CheckMembers(m); err != nil {
		return exitConfig, err
	}
	type answer struct {
		info store.PingInfo
		took time.Duration
		err  error
	}
	answers := make([]answer, len(m.Stores))
	ctx, cancel := context.WithTimeout(context.Background(), cfg.TimeoutMax)
	defer cancel()
	var wg sync.WaitGroup
	for i, s := range m.Stores {
		wg.Go(func() {
			a := &answers[i]
			conn, err := rpc.Dial(s.Name, s.Address, rpc.Params{NumStores: cfg.NumStores, Replicas: cfg.Replicas})
			if err != nil {
				a.err = err
				return
			}
			defer conn.Close()
			begin := time.Now()
			a.info, a.err = conn.Handshake(ctx, rpc.Call{OpID: fmt.Sprintf("status-%d", os.Getpid()), Attempt: 1})
			a.took = time.Since(begin)
		})
	}
	wg.Wait()

	code := 0
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "STORE\tADDRESS\tSTATE\tINCARNATION\tOBJECTS\tTIME")
	for i, s := range m.Stores {
		a := answers[i]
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
				a.info.Incarnation, a.info.Objects, float64(a.took.Microseconds())/1000)
		}
	}
	return code, w.Flush()
}
