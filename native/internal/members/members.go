// Package members reads the member file: the logical name and address of
// every store. The set of stores is static configuration, the same file for
// every process; S is the number of stores it lists.
//
//	{"stores": [{"name": "store-1", "address": "10.77.0.11:7400"}, ...]}
package members

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"regexp"
	"strconv"
)

// Store is one member: its logical name and where it listens.
type Store struct {
	Name    string `json:"name"`
	Address string `json:"address"`
}

// Members is the validated member list.
type Members struct {
	Stores []Store `json:"stores"`
}

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// Load reads and validates a member file.
func Load(path string) (Members, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Members{}, err
	}
	var m Members
	if err := json.Unmarshal(raw, &m); err != nil {
		return Members{}, fmt.Errorf("members: %s: %v", path, err)
	}
	if err := m.Validate(); err != nil {
		return Members{}, fmt.Errorf("members: %s: %v", path, err)
	}
	return m, nil
}

// Validate checks that there is at least one store, that names are valid and
// unique, and that every address is host:port with a literal IP: addresses
// are fixed, with no name resolution in between.
func (m Members) Validate() error {
	if len(m.Stores) == 0 {
		return fmt.Errorf("no stores")
	}
	names, addrs := map[string]bool{}, map[string]bool{}
	for _, s := range m.Stores {
		if !namePattern.MatchString(s.Name) {
			return fmt.Errorf("invalid store name %q", s.Name)
		}
		if names[s.Name] {
			return fmt.Errorf("store %q listed twice", s.Name)
		}
		names[s.Name] = true
		host, port, err := net.SplitHostPort(s.Address)
		if err != nil {
			return fmt.Errorf("store %s: invalid address %q", s.Name, s.Address)
		}
		if net.ParseIP(host) == nil {
			return fmt.Errorf("store %s: address %q must be an IP, not a name", s.Name, s.Address)
		}
		if p, err := strconv.Atoi(port); err != nil || p < 1 || p > 65535 {
			return fmt.Errorf("store %s: invalid port in %q", s.Name, s.Address)
		}
		if addrs[s.Address] {
			return fmt.Errorf("address %s listed twice", s.Address)
		}
		addrs[s.Address] = true
	}
	return nil
}

// Names returns the logical names, in file order.
func (m Members) Names() []string {
	out := make([]string, len(m.Stores))
	for i, s := range m.Stores {
		out[i] = s.Name
	}
	return out
}

// Address returns the address of a store, or false if it is not a member.
func (m Members) Address(name string) (string, bool) {
	for _, s := range m.Stores {
		if s.Name == name {
			return s.Address, true
		}
	}
	return "", false
}
