package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/config"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc"
	"github.com/mauricio04mh/drop-the-node/native/internal/store"
)

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// stats prints two tables, the stores and their requests, or one JSON object
// per store.
func stats(lookup config.Lookup, out io.Writer, asJSON bool) (int, error) {
	answers, err := ask(lookup, "stats", func(ctx context.Context, conn *rpc.Conn, call rpc.Call) (store.Stats, error) {
		return conn.Stats(ctx, call)
	})
	if err != nil {
		return exitConfig, err
	}
	code := 0
	for _, a := range answers {
		if a.err != nil {
			code = exitUnavailable
		}
	}
	if asJSON {
		return code, statsJSON(answers, out)
	}

	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "STORE\tINC\tUPTIME\tOBJECTS\tMB\tIN FLIGHT\tBACKGROUND\tREJECTED\tCOPIED\tPENDING\tUNUSED\tEXTRA")
	for _, a := range answers {
		s := a.value
		if a.err != nil {
			fmt.Fprintf(w, "%s\tdoes not answer\n", a.store.Name)
			continue
		}
		fmt.Fprintf(w, "%s\t%d\t%v\t%d\t%.1f\t%d\t%d\t%d\t%d\t%d\t%d\t%d\n", s.Store, s.Incarnation, s.Uptime.Round(time.Second),
			s.Objects, float64(s.Bytes)/1e6, s.InFlight, s.InBackground, s.RejectedForeground+s.RejectedBackground,
			s.Repair.Copied, s.Repair.Pending, s.Repair.Unused, s.Repair.Extra)
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "STORE\tREQUEST\tCOUNT\tP50 ms\tP95 ms\tP99 ms\tRESULTS")
	for _, a := range answers {
		for _, call := range slices.Sorted(maps.Keys(a.value.Calls)) {
			c := a.value.Calls[call]
			var results []string
			for _, r := range slices.Sorted(maps.Keys(c.Results)) {
				results = append(results, fmt.Sprintf("%s=%d", r, c.Results[r]))
			}
			// The histogram only knows the limit of each bucket.
			fmt.Fprintf(w, "%s\t%s\t%d\t<=%g\t<=%g\t<=%g\t%s\n", a.store.Name, call, c.Latency.Count(),
				ms(c.Latency.Quantile(.5)), ms(c.Latency.Quantile(.95)), ms(c.Latency.Quantile(.99)), strings.Join(results, " "))
		}
	}
	return code, w.Flush()
}

func statsJSON(answers []answer[store.Stats], out io.Writer) error {
	enc := json.NewEncoder(out)
	for _, a := range answers {
		if a.err != nil {
			if err := enc.Encode(map[string]any{"store": a.store.Name, "error": a.err.Error()}); err != nil {
				return err
			}
			continue
		}
		s := a.value
		calls := map[string]any{}
		for name, c := range s.Calls {
			calls[name] = map[string]any{
				"results": c.Results, "count": c.Latency.Count(), "latency_buckets": c.Latency,
				"p50_ms": ms(c.Latency.Quantile(.5)), "p95_ms": ms(c.Latency.Quantile(.95)), "p99_ms": ms(c.Latency.Quantile(.99)),
			}
		}
		if err := enc.Encode(map[string]any{
			"store": s.Store, "incarnation": s.Incarnation, "uptime_s": s.Uptime.Seconds(),
			"objects": s.Objects, "bytes": s.Bytes, "in_flight": s.InFlight, "in_background": s.InBackground,
			"rejected_foreground": s.RejectedForeground, "rejected_background": s.RejectedBackground, "calls": calls,
			"repair": map[string]int64{
				"rounds": s.Repair.Rounds, "copied": s.Repair.Copied, "copied_bytes": s.Repair.CopiedBytes,
				"failed": s.Repair.Failed, "unused": s.Repair.Unused, "extra": s.Repair.Extra, "pending": s.Repair.Pending,
			},
		}); err != nil {
			return err
		}
	}
	return nil
}
