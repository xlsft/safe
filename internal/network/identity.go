package network

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/xlsft/safe/internal/secret"
)

// Identity is local to one device. A ticket conveys only the pinned server
// certificate and a one-use activation secret. Device keys never travel.
type Identity struct{ Seed, Certificate []byte }

func NewIdentity() Identity {
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Now()
	template := &x509.Certificate{SerialNumber: big.NewInt(now.UnixNano()), DNSNames: []string{"safe.internal"}, NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(10, 0, 0), KeyUsage: x509.KeyUsageDigitalSignature}
	cert, err := x509.CreateCertificate(rand.Reader, template, template, pub, key)
	if err != nil {
		panic(err)
	}
	return Identity{key.Seed(), cert}
}
func (i Identity) ID() string {
	return hash(ed25519.NewKeyFromSeed(i.Seed).Public().(ed25519.PublicKey))
}
func (i Identity) pair() tls.Certificate {
	return tls.Certificate{Certificate: [][]byte{i.Certificate}, PrivateKey: ed25519.NewKeyFromSeed(i.Seed)}
}
func (i Identity) valid() bool {
	c, e := x509.ParseCertificate(i.Certificate)
	if e != nil || len(i.Seed) != ed25519.SeedSize {
		return false
	}
	key, ok := c.PublicKey.(ed25519.PublicKey)
	return ok && hash(key) == i.ID()
}
func identityFile(path string) (Identity, error) {
	b, e := secret.File(path, true)
	var i Identity
	if os.IsNotExist(e) {
		i = NewIdentity()
		e = secret.Atomic(path, []byte(encode(i)), true)
		return i, e
	}
	if e != nil || decode(string(b), &i) != nil || !i.valid() {
		return i, errors.New("invalid device identity")
	}
	return i, nil
}

type Profile struct {
	Network, Parent, URL string
	Certificate          []byte
}
type Ticket struct {
	Profile
	Role, Name, Secret string
}
type Client struct {
	Profile
	http    *http.Client
	peerIDs string
}

// CheckTicket verifies an out-of-band fingerprint before contacting a host.
// The ticket itself is still a secret even when the fingerprint is public.
func CheckTicket(ticket, pin string) error {
	var t Ticket
	if decode(ticket, &t) != nil {
		return denied
	}
	cert, e := x509.ParseCertificate(t.Certificate)
	if e != nil {
		return denied
	}
	pub, ok := cert.PublicKey.(ed25519.PublicKey)
	if !ok || hash(pub) != pin {
		return denied
	}
	return nil
}

func Connect(p Profile, id Identity) (*Client, error) {
	u, e := url.Parse(p.URL)
	if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || !id.valid() || !nameRE.MatchString(p.Network) || !nameRE.MatchString(p.Parent) {
		return nil, denied
	}
	root, e := x509.ParseCertificate(p.Certificate)
	if e != nil {
		return nil, denied
	}
	roots := x509.NewCertPool()
	roots.AddCert(root)
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, ServerName: "safe.internal", Certificates: []tls.Certificate{id.pair()}}
	tr := &http.Transport{TLSClientConfig: cfg, ForceAttemptHTTP2: true, IdleConnTimeout: 45 * time.Second, TLSHandshakeTimeout: 10 * time.Second}
	return &Client{
		Profile: p,
		http:    &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		peerIDs: hash(root.RawSubjectPublicKeyInfo) + ":" + id.ID(),
	}, nil
}
