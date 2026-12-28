// Package identity says who a process is and checks who the others are. Every
// process has a certificate, signed by the authority of the system, that
// carries one role and one name. Both ends of every connection present theirs
// (mutual TLS). What each role may do is decided in package rpc.
package identity

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/mauricio04mh/drop-the-node/native/internal/config"
)

// Role is what a process is in the system, and with it what it may ask for.
type Role string

const (
	Listener Role = "listener" // searches and plays
	Uploader Role = "uploader" // and uploads
	Curator  Role = "curator"  // and withdraws
	Admin    Role = "admin"    // and looks at how the stores are doing
	Store    Role = "store"    // is one of the stores
)

// Identity is the role and the name in a certificate.
type Identity struct {
	Role Role
	Name string
}

func (i Identity) String() string { return string(i.Role) + "/" + i.Name }

var namePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// Parse reads an identity written as ROLE/NAME.
func Parse(s string) (Identity, error) {
	role, name, _ := strings.Cut(s, "/")
	i := Identity{Role(role), name}
	switch i.Role {
	case Listener, Uploader, Curator, Admin, Store:
	default:
		return Identity{}, fmt.Errorf("%q: the role must be listener, uploader, curator, admin or store", s)
	}
	if !namePattern.MatchString(name) {
		return Identity{}, fmt.Errorf("%q: the name must have only a-z, 0-9 and inner hyphens", s)
	}
	return i, nil
}

// The identity travels in the certificate as a URI: dtn://store/store-1.
func (i Identity) uri() *url.URL {
	return &url.URL{Scheme: "dtn", Host: string(i.Role), Path: "/" + i.Name}
}

func fromCertificate(c *x509.Certificate) (Identity, error) {
	if len(c.URIs) != 1 || c.URIs[0].Scheme != "dtn" {
		return Identity{}, errors.New("the certificate carries no dtn identity")
	}
	i, err := Parse(c.URIs[0].Host + c.URIs[0].Path)
	if err != nil {
		return Identity{}, fmt.Errorf("the certificate carries a wrong identity: %w", err)
	}
	return i, nil
}

// Of returns who is at the other end of a connection made with the
// configurations of this package, which have verified the certificate.
func Of(state tls.ConnectionState) (Identity, error) {
	if len(state.VerifiedChains) == 0 {
		return Identity{}, errors.New("the other end has no verified certificate")
	}
	return fromCertificate(state.VerifiedChains[0][0])
}

// Credentials are what a process proves its identity with and checks the
// others against. Nothing prints or logs the private key.
type Credentials struct {
	Identity
	Expires time.Time
	pool    *x509.CertPool
	cert    tls.Certificate
}

// New takes the certificate of the authority, and the certificate and private
// key of this process, all in PEM. It refuses what the other end would refuse
// anyway, so that a mistake shows up here and not as a store that is down.
func New(ca, cert, key []byte) (*Credentials, error) {
	c := &Credentials{pool: x509.NewCertPool()}
	if !c.pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("the authority's certificate cannot be read")
	}
	var err error
	if c.cert, err = tls.X509KeyPair(cert, key); err != nil {
		return nil, err
	}
	leaf := c.cert.Leaf
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: c.pool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return nil, err
	}
	if c.Identity, err = fromCertificate(leaf); err != nil {
		return nil, err
	}
	c.Expires = leaf.NotAfter
	return c, nil
}

// Load reads the credentials from the files of a configuration. There is no
// way to run without them: a process that fell back to plain connections
// would work, unprotected, and nobody would notice.
func Load(files config.TLS) (*Credentials, error) {
	fail := func(err error) (*Credentials, error) {
		return nil, &config.Error{Message: "DTN_TLS_CA, DTN_TLS_CERT and DTN_TLS_KEY: " + err.Error()}
	}
	if files.CA == "" {
		return fail(errors.New("every process needs a certificate, and they are not set"))
	}
	var pem [3][]byte
	for i, path := range []string{files.CA, files.Cert, files.Key} {
		var err error
		if pem[i], err = os.ReadFile(path); err != nil {
			return fail(err)
		}
	}
	c, err := New(pem[0], pem[1], pem[2])
	if err != nil {
		return fail(err)
	}
	return c, nil
}

func (c *Credentials) base() *tls.Config {
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{c.cert},
		// Every connection verifies the certificates again.
		SessionTicketsDisabled: true,
	}
}

// Server accepts whoever has a certificate of the authority.
func (c *Credentials) Server() *tls.Config {
	t := c.base()
	t.ClientAuth = tls.RequireAndVerifyClientCert
	t.ClientCAs = c.pool
	t.VerifyConnection = func(s tls.ConnectionState) error {
		_, err := Of(s)
		return err
	}
	return t
}

// Client accepts only the store called name. That its certificate has that
// host name is not enough by itself: the role must be store too.
func (c *Credentials) Client(name string) *tls.Config {
	t := c.base()
	t.RootCAs = c.pool
	t.ServerName = name
	t.VerifyConnection = func(s tls.ConnectionState) error {
		if who, err := Of(s); err != nil {
			return &UntrustedError{err.Error()}
		} else if want := (Identity{Store, name}); who != want {
			return &UntrustedError{fmt.Sprintf("it is %s, expected %s", who, want)}
		}
		return nil
	}
	return t
}

// UntrustedError is a certificate that is valid but not the expected one.
type UntrustedError struct{ Message string }

func (e *UntrustedError) Error() string { return e.Message }

// Untrusted tells an error about the certificate of the other end from one of
// the network.
func Untrusted(err error) bool {
	var chain *tls.CertificateVerificationError
	var who *UntrustedError
	return errors.As(err, &chain) || errors.As(err, &who)
}
