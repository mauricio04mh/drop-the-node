package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mauricio04mh/drop-the-node/native/internal/config"
	"github.com/mauricio04mh/drop-the-node/native/internal/identity"
)

func TestItMakesOnlyWhatIsMissing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "certs")
	var first strings.Builder
	if err := run([]string{dir, "store/store-1", "listener/ana"}, &first); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(first.String(), "made"); n != 3 {
		t.Errorf("printed %q", first.String())
	}
	path := func(name string) string { return filepath.Join(dir, name) }
	c, err := identity.Load(config.TLS{CA: path("ca.crt"), Cert: path("store-1.crt"), Key: path("store-1.key")})
	if err != nil || c.Identity != (identity.Identity{Role: identity.Store, Name: "store-1"}) {
		t.Fatalf("%+v, %v", c, err)
	}
	for _, name := range []string{"ca.key", "store-1.key", "ana.key"} {
		if info, err := os.Stat(path(name)); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v, %v", name, info, err)
		}
	}

	before, _ := os.ReadFile(path("store-1.crt"))
	var again strings.Builder
	if err := run([]string{dir, "store/store-1", "curator/eva"}, &again); err != nil || again.String() != "made a certificate for curator/eva\n" {
		t.Errorf("%v, printed %q", err, again.String())
	}
	if after, _ := os.ReadFile(path("store-1.crt")); string(after) != string(before) {
		t.Error("it replaced a certificate that was fine")
	}
}

func TestItRefusesWhatItCannotDo(t *testing.T) {
	dir := t.TempDir()
	if err := run([]string{dir, "listener/ana"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	for args, want := range map[string]string{
		"curator/ana": "is for listener/ana", "boss/ana": "the role must be", "listener/": "the name must", "listener/Ana": "the name must",
		"listener/ca": "taken", "listener/../x": "the name must",
	} {
		if err := run([]string{dir, args}, io.Discard); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", args, err)
		}
	}
	// Making another authority silently would cut off every certificate.
	os.Remove(filepath.Join(dir, "ca.key"))
	if err := run([]string{dir, "listener/eva"}, io.Discard); err == nil || !strings.Contains(err.Error(), "half") {
		t.Errorf("without the key of the authority: %v", err)
	}
}
