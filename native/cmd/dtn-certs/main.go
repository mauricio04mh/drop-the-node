// Command dtn-certs makes the certificates of a system:
//
//	dtn-certs DIR ROLE/NAME [ROLE/NAME ...]
//
// In DIR it keeps the authority (ca.crt and ca.key) and, for each identity,
// NAME.crt and NAME.key. It makes only what is missing, the authority
// included, and checks the rest. The roles are listener, uploader, curator,
// admin and store.
//
// ca.key signs identities: it stays in DIR and never goes to a node. To make
// every certificate useless, delete DIR and run this again.
package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/mauricio04mh/drop-the-node/native/internal/identity"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "dtn-certs:", err)
		os.Exit(2)
	}
}

func run(args []string, out io.Writer) error {
	if len(args) < 2 {
		return errors.New("usage: dtn-certs DIR ROLE/NAME [ROLE/NAME ...]")
	}
	dir := args[0]
	var all []identity.Identity
	for _, arg := range args[1:] {
		who, err := identity.Parse(arg)
		if err != nil {
			return err
		}
		if who.Name == "ca" {
			return errors.New("the name ca is taken by the authority")
		}
		all = append(all, who)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	authority, err := openAuthority(dir, out)
	if err != nil {
		return err
	}
	for _, who := range all {
		if err := ensure(dir, authority, who, out); err != nil {
			return err
		}
	}
	return nil
}

func openAuthority(dir string, out io.Writer) (*identity.Authority, error) {
	cert, key, err := read(dir, "ca")
	if err != nil {
		return nil, err
	}
	if cert != nil && key != nil {
		return identity.OpenAuthority(cert, key)
	}
	if cert != nil || key != nil {
		return nil, fmt.Errorf("%s has only half of the authority: delete the folder to start again", dir)
	}
	a, err := identity.NewAuthority()
	if err != nil {
		return nil, err
	}
	if key, err = a.KeyPEM(); err != nil {
		return nil, err
	}
	fmt.Fprintln(out, "made the authority in", dir)
	return a, write(dir, "ca", a.CertPEM, key)
}

func ensure(dir string, a *identity.Authority, who identity.Identity, out io.Writer) error {
	cert, key, err := read(dir, who.Name)
	if err != nil {
		return err
	}
	if cert != nil && key != nil {
		c, err := identity.New(a.CertPEM, cert, key)
		if err != nil {
			return fmt.Errorf("%s: %w; delete it to make another", filepath.Join(dir, who.Name+".crt"), err)
		}
		if c.Identity != who {
			return fmt.Errorf("%s is for %s, not for %s", filepath.Join(dir, who.Name+".crt"), c.Identity, who)
		}
		return nil
	}
	if cert, key, err = a.Issue(who); err != nil {
		return err
	}
	fmt.Fprintln(out, "made a certificate for", who)
	return write(dir, who.Name, cert, key)
}

// read returns nil for a file that does not exist.
func read(dir, name string) (cert, key []byte, err error) {
	var data [2][]byte
	for i, ext := range []string{".crt", ".key"} {
		b, err := os.ReadFile(filepath.Join(dir, name+ext))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, nil, err
		}
		data[i] = b
	}
	return data[0], data[1], nil
}

func write(dir, name string, cert, key []byte) error {
	// Removed first: writing keeps the permissions of a file that exists.
	path := filepath.Join(dir, name+".key")
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.WriteFile(path, key, 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, name+".crt"), cert, 0o644)
}
