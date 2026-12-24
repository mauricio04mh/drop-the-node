package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
)

const exitNotFound = 3

// trace prints the lines of one operation, from the logs of any number of
// processes. They are ordered by the clock of each one, so between nodes the
// order is only as good as their clocks; "attempt" says for certain which
// request of the client each line of a store belongs to.
func trace(op string, in io.Reader, out io.Writer) (int, error) {
	type line struct {
		at     time.Time
		fields map[string]any
	}
	var lines []line
	r := bufio.NewReader(in)
	for {
		raw, err := r.ReadBytes('\n')
		var fields map[string]any
		// Whatever is not a line of ours, such as a panic, is skipped.
		if json.Unmarshal(raw, &fields) == nil && fields["op_id"] == op {
			at, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(fields["time"]))
			lines = append(lines, line{at, fields})
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return exitConfig, err
		}
	}
	if len(lines) == 0 {
		return exitNotFound, fmt.Errorf("no line of operation %s", op)
	}
	slices.SortStableFunc(lines, func(a, b line) int { return a.at.Compare(b.at) })

	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "MS\tPROCESS\tEVENT\tATTEMPT\tDETAIL")
	for _, l := range lines {
		take := func(key string) string {
			v, ok := l.fields[key]
			delete(l.fields, key)
			if !ok {
				return ""
			}
			return short(v)
		}
		process := "client"
		if node := take("node"); node != "" {
			process = node + "#" + take("incarnation")
		}
		event, attempt := take("event"), take("attempt")
		for _, k := range []string{"time", "level", "op_id"} {
			delete(l.fields, k)
		}
		var detail []string
		for _, k := range slices.Sorted(maps.Keys(l.fields)) {
			detail = append(detail, k+"="+short(l.fields[k]))
		}
		fmt.Fprintf(w, "%.1f\t%s\t%s\t%s\t%s\n", ms(l.at.Sub(lines[0].at)), process, event, attempt, strings.Join(detail, " "))
	}
	return 0, w.Flush()
}

// short writes a value in one line, and only the beginning of an identifier.
func short(v any) string {
	s, ok := v.(string)
	if !ok {
		b, _ := json.Marshal(v)
		return string(b)
	}
	if len(s) == 64 && !strings.ContainsAny(s, " /") {
		return s[:10] + "…"
	}
	return s
}
