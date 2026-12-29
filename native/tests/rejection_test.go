package tests

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/ids"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc"
	"github.com/mauricio04mh/drop-the-node/native/internal/store"
)

// stuck is an object whose bytes stop arriving after the first message.
type stuck struct {
	head io.Reader
	quit chan struct{}
}

func (s *stuck) Read(b []byte) (int, error) {
	if n, err := s.head.Read(b); err == nil {
		return n, nil
	}
	<-s.quit
	return 0, errors.New("the sender gave up")
}

// A store with every slot taken says so at once, instead of making the caller
// wait. The slots are taken by writes that do not advance, so the machine is
// idle and what is measured is the store, not the CPU it shares with the test.
func TestAFullStoreRefusesAtOnce(t *testing.T) {
	conns, names := disposable(t, nil)
	admin, _ := connectAs(t, "admin")
	full := names[0]
	data := bytes.Repeat([]byte("segment "), 4096) // 32 KiB, like one of audio
	id := ids.Of(data)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	call := rpc.Call{OpID: "e2e-refuse", Attempt: 1}
	if _, err := conns[full].Put(ctx, call, id, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}

	const requests = 500
	measure := func(want func(error) bool) (took []time.Duration) {
		for range requests {
			started := time.Now()
			_, err := conns[full].Get(ctx, call, id)
			took = append(took, time.Since(started))
			if !want(err) {
				t.Fatalf("a read of a store ended with %v", err)
			}
		}
		return took
	}
	served := measure(func(err error) bool { return err == nil })

	quit := make(chan struct{})
	release := sync.OnceFunc(func() { close(quit) })
	defer release()
	var writers sync.WaitGroup
	for i := range storeConcurrency {
		writers.Go(func() {
			head := bytes.Repeat([]byte{byte(i)}, store.ChunkBytes)
			_, err := conns[full].Put(ctx, call, ids.Of(head), &stuck{bytes.NewReader(head), quit})
			if err == nil {
				t.Error("an object that never arrived whole was accepted")
			}
		})
	}
	inFlight := func() int {
		st, err := admin[full].Stats(ctx, call)
		if err != nil {
			t.Fatal(err)
		}
		return st.InFlight
	}
	eventually(t, 10*time.Second, "every slot taken", func() bool { return inFlight() == storeConcurrency })
	refused := measure(dtnerr.IsSaturated)
	pinged := time.Now()
	if _, err := conns[full].Ping(ctx, call); err != nil {
		t.Errorf("a full store does not answer ping: %v", err)
	}
	ping := time.Since(pinged)
	release()
	writers.Wait()
	eventually(t, 10*time.Second, "the slots free again", func() bool { return inFlight() == 0 })
	again := measure(func(err error) bool { return err == nil })

	report(t, map[string]any{
		"case": t.Name(), "requests": requests, "ping_ms": quantile([]time.Duration{ping}, 1),
		"refused_ms_p50": quantile(refused, 0.5), "refused_ms_p95": quantile(refused, 0.95), "refused_ms_p99": quantile(refused, 0.99),
		"served_ms_p50": quantile(served, 0.5), "served_ms_p95": quantile(served, 0.95),
		"served_after_ms_p50": quantile(again, 0.5), "served_after_ms_p95": quantile(again, 0.95),
	})
	if p95 := quantile(refused, 0.95); p95 > 50 {
		t.Errorf("a refusal takes %v ms", p95)
	}
}
