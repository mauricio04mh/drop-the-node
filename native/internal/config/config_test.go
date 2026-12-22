package config

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/members"
)

func storeEnv(extra map[string]string) Lookup {
	env := map[string]string{"DTN_STORE_NAME": "store-1"}
	for k, v := range extra {
		env[k] = v
	}
	return Map(env)
}

func TestStoreDefaultsMatchTheDocumentedParameters(t *testing.T) {
	c, err := LoadStore(storeEnv(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.NumStores != 5 || c.Replicas != 3 || c.MembersFile != "members.json" || c.DataDir != "./data" {
		t.Fatalf("cluster defaults %+v", c)
	}
	if c.Concurrency != 8 || c.BackgroundConcurrency != 2 {
		t.Fatalf("concurrency %d/%d", c.Concurrency, c.BackgroundConcurrency)
	}
	if c.RepairInterval != 30*time.Second || c.ProbeInterval != 5*time.Second || c.StoreLost != time.Minute ||
		c.ScrubInterval != time.Hour || c.GCGrace != 24*time.Hour {
		t.Fatalf("intervals %+v", c)
	}
	if c.TimeoutMin != 200*time.Millisecond || c.TimeoutMax != 2*time.Second || c.MinWriteMBps != 10 {
		t.Fatalf("detector %+v", c)
	}
}

func TestClientDefaultsMatchTheDocumentedParameters(t *testing.T) {
	c, err := LoadClient(Map(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.HedgeDelay != nil || c.HedgeMin != 20*time.Millisecond || c.RetryBudget != 0.2 {
		t.Fatalf("hedging %+v", c)
	}
	if c.UploadTimeout != 10*time.Minute || c.SearchTimeout != 2*time.Second || c.WithdrawTimeout != 30*time.Second {
		t.Fatalf("timeouts %+v", c)
	}
	if c.UploadParallelism != 8 || c.SegmentSeconds != 2 || c.AudioBitrate != "128k" || c.MaxUploadBytes != 209_715_200 {
		t.Fatalf("upload %+v", c)
	}
	if c.Buffer != 16*time.Second || c.Preroll != 4*time.Second || c.Resume != 500*time.Millisecond ||
		c.ReadAttempt != 5*time.Second || c.RetryFirst != 100*time.Millisecond || c.RetryMax != 2*time.Second {
		t.Fatalf("playback %+v", c)
	}
	if c.HistoryFile != "logs/history.jsonl" || c.LogFile != "logs/dtn.log" {
		t.Fatalf("files %+v", c)
	}
}

func TestSupervisorDefaults(t *testing.T) {
	c, err := LoadSupervisor(Map(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.RestartFirst != 100*time.Millisecond || c.RestartMax != 10*time.Second {
		t.Fatalf("%+v", c)
	}
}

func TestReadsValuesFromTheEnvironment(t *testing.T) {
	c, err := LoadClient(Map(map[string]string{
		"DTN_NUM_STORES":     "3",
		"DTN_REPLICAS":       "2",
		"DTN_HEDGE_DELAY_MS": "0",
		"DTN_MIN_WRITE_MBPS": "2.5",
		"DTN_RESUME_SECONDS": " 1 ",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.NumStores != 3 || c.Replicas != 2 || c.MinWriteMBps != 2.5 || c.Resume != time.Second {
		t.Fatalf("%+v", c)
	}
	if c.HedgeDelay == nil || *c.HedgeDelay != 0 {
		t.Fatalf("hedge delay %v", c.HedgeDelay)
	}
}

func TestEmptyVariablesKeepTheDefault(t *testing.T) {
	c, err := LoadStore(storeEnv(map[string]string{"DTN_REPLICAS": "", "DTN_NUM_STORES": "  "}))
	if err != nil {
		t.Fatal(err)
	}
	if c.NumStores != 5 || c.Replicas != 3 {
		t.Fatalf("%+v", c)
	}
}

func TestStoreRejectsBadValues(t *testing.T) {
	cases := []map[string]string{
		{"DTN_REPLICAS": "6"}, // more replicas than stores
		{"DTN_REPLICAS": "0"},
		{"DTN_NUM_STORES": "five"},
		{"DTN_NUM_STORES": "5.0"},
		{"DTN_TIMEOUT_MIN_MS": "3000"}, // above the maximum
		{"DTN_GC_GRACE_SECONDS": "-1"},
		{"DTN_MIN_WRITE_MBPS": "0"},
		{"DTN_MIN_WRITE_MBPS": "NaN"},
		{"DTN_STORE_LOST_SECONDS": "inf"},
		{"DTN_PROBE_INTERVAL_SECONDS": "0"},
		{"DTN_BACKGROUND_CONCURRENCY": "8"}, // would leave no room for reads
		{"DTN_BACKGROUND_CONCURRENCY": "0"},
		{"DTN_STORE_NAME": " "},
		{"DTN_TLS_CERT": "store-1.pem"}, // without its key and CA
	}
	for _, env := range cases {
		_, err := LoadStore(storeEnv(env))
		var cfgErr *Error
		if !errors.As(err, &cfgErr) {
			t.Errorf("%v: got %v, want a configuration error", env, err)
		}
	}
}

func TestClientRejectsBadValues(t *testing.T) {
	cases := []map[string]string{
		{"DTN_UPLOAD_PARALLELISM": "0"},
		{"DTN_UPLOAD_PARALLELISM": "many"},
		{"DTN_SEARCH_TIMEOUT_MS": "-1"},
		{"DTN_AUDIO_BITRATE": "loud"},
		{"DTN_MAX_UPLOAD_BYTES": "1.5"},
		{"DTN_HEDGE_DELAY_MS": "-5"},
		{"DTN_RETRY_BUDGET": "-0.1"},
		{"DTN_RETRY_FIRST_MS": "3000"},
		{"DTN_RESUME_SECONDS": "20"},
		{"DTN_PREROLL_SECONDS": "20"},
		{"DTN_READ_ATTEMPT_SECONDS": "0"},
	}
	for _, env := range cases {
		_, err := LoadClient(Map(env))
		var cfgErr *Error
		if !errors.As(err, &cfgErr) {
			t.Errorf("%v: got %v, want a configuration error", env, err)
		}
	}
}

func TestSupervisorRejectsBadValues(t *testing.T) {
	for _, env := range []map[string]string{
		{"DTN_RESTART_FIRST_MS": "0"},
		{"DTN_RESTART_FIRST_MS": "20000"}, // above the maximum
	} {
		if _, err := LoadSupervisor(Map(env)); err == nil {
			t.Errorf("%v accepted", env)
		}
	}
}

func TestErrorNamesTheVariable(t *testing.T) {
	_, err := LoadStore(storeEnv(map[string]string{"DTN_STORE_CONCURRENCY": "lots"}))
	if err == nil || !strings.Contains(err.Error(), `DTN_STORE_CONCURRENCY="lots"`) {
		t.Fatalf("got %v", err)
	}
}

func TestValuesRecordWhatIsInEffect(t *testing.T) {
	c, err := LoadStore(storeEnv(map[string]string{"DTN_REPLICAS": "2"}))
	if err != nil {
		t.Fatal(err)
	}
	v := c.Values()
	if v["DTN_REPLICAS"] != "2" || v["DTN_NUM_STORES"] != "5" || v["DTN_STORE_NAME"] != "store-1" {
		t.Fatalf("%v", v)
	}
	v["DTN_REPLICAS"] = "9"
	if c.Values()["DTN_REPLICAS"] != "2" {
		t.Fatal("Values returned the internal map")
	}
}

func TestMemberFileMustListSStores(t *testing.T) {
	c := Cluster{NumStores: 5, MembersFile: "members.json"}
	four := members.Members{Stores: []members.Store{{Name: "a"}, {Name: "b"}, {Name: "c"}, {Name: "d"}}}
	if err := c.CheckMembers(four); err == nil || !strings.Contains(err.Error(), "lists 4") {
		t.Fatalf("got %v", err)
	}
	five := members.Members{Stores: append(four.Stores, members.Store{Name: "e"})}
	if err := c.CheckMembers(five); err != nil {
		t.Fatal(err)
	}
}
