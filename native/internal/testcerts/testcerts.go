// Package testcerts gives tests the certificates of a system of their own.
package testcerts

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/mauricio04mh/drop-the-node/native/internal/identity"
)

var authority = sync.OnceValues(identity.NewAuthority)

func issue(t testing.TB, a *identity.Authority, who identity.Identity) (ca, cert, key []byte) {
	t.Helper()
	cert, key, err := a.Issue(who)
	if err != nil {
		t.Fatal(err)
	}
	return a.CertPEM, cert, key
}

func shared(t testing.TB) *identity.Authority {
	t.Helper()
	a, err := authority()
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func another(t testing.TB) *identity.Authority {
	t.Helper()
	a, err := identity.NewAuthority()
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// For returns credentials for a role and a name.
func For(t testing.TB, role identity.Role, name string) *identity.Credentials {
	t.Helper()
	return credentials(t, shared(t), role, name)
}

// Other is For in another system: its authority is unknown to the first.
func Other(t testing.TB, role identity.Role, name string) *identity.Credentials {
	t.Helper()
	return credentials(t, another(t), role, name)
}

func credentials(t testing.TB, a *identity.Authority, role identity.Role, name string) *identity.Credentials {
	t.Helper()
	c, err := identity.New(issue(t, a, identity.Identity{Role: role, Name: name}))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Env writes what For would return to files, and gives the variables that
// name them.
func Env(t testing.TB, role identity.Role, name string) map[string]string {
	t.Helper()
	return env(t, shared(t), role, name)
}

// OtherEnv is Env in another system.
func OtherEnv(t testing.TB, role identity.Role, name string) map[string]string {
	t.Helper()
	return env(t, another(t), role, name)
}

func env(t testing.TB, a *identity.Authority, role identity.Role, name string) map[string]string {
	t.Helper()
	dir, out := t.TempDir(), map[string]string{}
	ca, cert, key := issue(t, a, identity.Identity{Role: role, Name: name})
	for variable, data := range map[string][]byte{"DTN_TLS_CA": ca, "DTN_TLS_CERT": cert, "DTN_TLS_KEY": key} {
		out[variable] = filepath.Join(dir, variable)
		if err := os.WriteFile(out[variable], data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return out
}
