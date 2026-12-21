package members

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func write(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "members.json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadValidFile(t *testing.T) {
	m, err := Load(write(t, `{"stores":[{"name":"store-1","address":"10.77.0.11:7400"},{"name":"store-2","address":"10.77.0.12:7400"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(m.Names(), []string{"store-1", "store-2"}) {
		t.Fatalf("names %v", m.Names())
	}
	if a, ok := m.Address("store-2"); !ok || a != "10.77.0.12:7400" {
		t.Fatalf("address %q %v", a, ok)
	}
}

func TestRejectsInvalidFiles(t *testing.T) {
	cases := map[string]string{
		"no stores":      `{"stores":[]}`,
		"duplicate name": `{"stores":[{"name":"s","address":"10.0.0.1:1"},{"name":"s","address":"10.0.0.2:1"}]}`,
		"host name":      `{"stores":[{"name":"s","address":"store-1:7400"}]}`,
		"bad port":       `{"stores":[{"name":"s","address":"10.0.0.1:0"}]}`,
		"bad name":       `{"stores":[{"name":"Store 1","address":"10.0.0.1:1"}]}`,
		"same address":   `{"stores":[{"name":"a","address":"10.0.0.1:1"},{"name":"b","address":"10.0.0.1:1"}]}`,
		"not json":       `stores`,
	}
	for name, content := range cases {
		if _, err := Load(write(t, content)); err == nil || !strings.Contains(err.Error(), "members") {
			t.Errorf("%s: got %v", name, err)
		}
	}
}
