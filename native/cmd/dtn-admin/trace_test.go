package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestTraceOrdersTheLinesOfOneOperation(t *testing.T) {
	in := `{"time":"2026-01-01T00:00:00.005Z","level":"INFO","event":"response","node":"store-1","incarnation":2,"op_id":"a","attempt":1,"call":"get","result":"ok"}
panic: not ours
{"time":"2026-01-01T00:00:00.001Z","level":"INFO","event":"operation","op_id":"a","operation":"play"}
{"time":"2026-01-01T00:00:00.002Z","level":"INFO","event":"other","op_id":"b"}
{"time":"2026-01-01T00:00:00.002Z","level":"INFO","event":"request","node":"store-1","incarnation":2,"op_id":"a","attempt":1,"call":"get"}`
	var out bytes.Buffer
	if code, err := trace("a", strings.NewReader(in), &out); code != 0 || err != nil {
		t.Fatal(code, err)
	}
	var got [][]string
	for l := range strings.Lines(out.String()) {
		got = append(got, strings.Fields(l))
	}
	if len(got) != 4 || got[1][1] != "client" || got[2][1] != "store-1#2" || got[2][2] != "request" || got[3][0] != "4.0" || got[3][2] != "response" {
		t.Errorf("%s", out.String())
	}
	if code, err := trace("c", strings.NewReader(in), &out); code != exitNotFound || err == nil {
		t.Error(code, err)
	}
}
