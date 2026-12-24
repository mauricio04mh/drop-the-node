package identity

import (
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"net/url"
	"time"
)

// validity is short enough to matter and long enough for the whole project.
// There is no revocation: making everything again is how a certificate ends
// early.
const validity = 365 * 24 * time.Hour

// Authority signs the certificates of one system. Its key never goes to a
// node: whoever has it can be anyone.
type Authority struct {
	CertPEM []byte
	cert    *x509.Certificate
	key     crypto.Signer
}

// NewAuthority makes an authority with a new key.
func NewAuthority() (*Authority, error) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	t := template("drop-the-node authority")
	t.IsCA, t.BasicConstraintsValid = true, true
	t.MaxPathLenZero = true // it signs processes, not other authorities
	t.KeyUsage = x509.KeyUsageCertSign
	der, err := x509.CreateCertificate(rand.Reader, t, t, pub, key)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &Authority{CertPEM: encode("CERTIFICATE", der), cert: cert, key: key}, nil
}

// OpenAuthority reads an authority made before.
func OpenAuthority(certPEM, keyPEM []byte) (*Authority, error) {
	c, k := decode("CERTIFICATE", certPEM), decode("PRIVATE KEY", keyPEM)
	if c == nil || k == nil {
		return nil, errors.New("not a certificate and a private key in PEM")
	}
	cert, err := x509.ParseCertificate(c)
	if err != nil {
		return nil, err
	}
	parsed, err := x509.ParsePKCS8PrivateKey(k)
	if err != nil {
		return nil, err
	}
	key, ok := parsed.(ed25519.PrivateKey)
	if !ok || !key.Public().(ed25519.PublicKey).Equal(cert.PublicKey) {
		return nil, errors.New("the private key is not the one of the certificate")
	}
	return &Authority{CertPEM: certPEM, cert: cert, key: key}, nil
}

// KeyPEM is the private key of the authority.
func (a *Authority) KeyPEM() ([]byte, error) { return encodeKey(a.key) }

// Issue makes a key and signs a certificate for who. Only a store gets a host
// name and may be at the server's end of a connection.
func (a *Authority) Issue(who Identity) (certPEM, keyPEM []byte, err error) {
	if _, err := Parse(who.String()); err != nil {
		return nil, nil, err
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	t := template(who.String())
	t.URIs = []*url.URL{who.uri()}
	t.KeyUsage = x509.KeyUsageDigitalSignature
	t.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	if who.Role == Store {
		t.ExtKeyUsage = append(t.ExtKeyUsage, x509.ExtKeyUsageServerAuth)
		t.DNSNames = []string{who.Name}
	}
	if t.NotAfter.After(a.cert.NotAfter) {
		t.NotAfter = a.cert.NotAfter
	}
	der, err := x509.CreateCertificate(rand.Reader, t, a.cert, pub, a.key)
	if err != nil {
		return nil, nil, err
	}
	if keyPEM, err = encodeKey(key); err != nil {
		return nil, nil, err
	}
	return encode("CERTIFICATE", der), keyPEM, nil
}

func template(name string) *x509.Certificate {
	now := time.Now()
	return &x509.Certificate{
		Subject:   pkix.Name{CommonName: name},
		NotBefore: now.Add(-time.Hour), // clocks differ
		NotAfter:  now.Add(validity),
	}
}

func encode(kind string, der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der})
}

func encodeKey(key crypto.Signer) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	return encode("PRIVATE KEY", der), nil
}

func decode(kind string, data []byte) []byte {
	if b, _ := pem.Decode(data); b != nil && b.Type == kind {
		return b.Bytes
	}
	return nil
}
