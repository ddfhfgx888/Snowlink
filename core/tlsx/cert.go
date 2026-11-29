package tlsx

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"sync"
	"time"
)

// CertStore serves a certificate from PEM files and picks up renewals
// (certbot, acme.sh) without a restart.
type CertStore struct {
	certFile, keyFile string
	mu                sync.Mutex
	cert              *tls.Certificate
	mtime             time.Time
	checked           time.Time

	// dynamic source (ACME manager); see DynamicCert
	dyn      func(*tls.ClientHelloInfo) (*tls.Certificate, error)
	cur      func() *tls.Certificate
	fb       *CertStore
	name     string
	acmeALPN bool
}

// DynamicSource describes a certificate manager that issues and renews
// certificates itself (for example an ACME client).
type DynamicSource struct {
	// Name is the main domain; it is also the default SNI clients use.
	Name string
	// Get answers a handshake. It must also answer TLS-ALPN-01 challenge
	// handshakes (ALPN "acme-tls/1") when ACMEALPN is set.
	Get func(*tls.ClientHelloInfo) (*tls.Certificate, error)
	// Current returns the certificate for Name without a handshake, nil if
	// none has been issued yet.
	Current func() *tls.Certificate
	// Fallback serves handshakes while Get has nothing (before the first
	// issuance, or when it fails): manual certificate files or a temporary
	// self-signed certificate.
	Fallback *CertStore
	// ACMEALPN makes the TLS front accept "acme-tls/1" challenge handshakes.
	ACMEALPN bool
}

// DynamicCert wraps a certificate manager. Every handshake asks the manager,
// so a renewed certificate is used by the next connection while existing
// connections keep running.
func DynamicCert(src DynamicSource) *CertStore {
	return &CertStore{dyn: src.Get, cur: src.Current, fb: src.Fallback, name: src.Name, acmeALPN: src.ACMEALPN}
}

// ACMEALPN reports whether TLS-ALPN-01 challenge handshakes must be answered.
func (s *CertStore) ACMEALPN() bool { return s.acmeALPN }

// LoadCert reads a certificate chain and key.
func LoadCert(certFile, keyFile string) (*CertStore, error) {
	s := &CertStore{certFile: certFile, keyFile: keyFile}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

// StaticCert wraps an in-memory certificate.
func StaticCert(c tls.Certificate) *CertStore {
	if c.Leaf == nil && len(c.Certificate) > 0 {
		c.Leaf, _ = x509.ParseCertificate(c.Certificate[0])
	}
	return &CertStore{cert: &c}
}

func (s *CertStore) load() error {
	c, err := tls.LoadX509KeyPair(s.certFile, s.keyFile)
	if err != nil {
		return err
	}
	if c.Leaf == nil {
		if c.Leaf, err = x509.ParseCertificate(c.Certificate[0]); err != nil {
			return err
		}
	}
	if fi, err := os.Stat(s.certFile); err == nil {
		s.mtime = fi.ModTime()
	}
	s.cert = &c
	return nil
}

// Get returns the current certificate, reloading changed files at most once a minute.
func (s *CertStore) Get() *tls.Certificate {
	if s.dyn != nil {
		if s.cur != nil {
			if c := s.cur(); c != nil {
				return c
			}
		}
		if s.fb != nil {
			return s.fb.Get()
		}
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.certFile != "" && time.Since(s.checked) > time.Minute {
		s.checked = time.Now()
		if fi, err := os.Stat(s.certFile); err == nil && !fi.ModTime().Equal(s.mtime) {
			s.load() // on error keep serving the old one
		}
	}
	return s.cert
}

// GetCertificate is a tls.Config callback.
func (s *CertStore) GetCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	if s.dyn != nil {
		c, err := s.dyn(hello)
		if err == nil && c != nil && len(c.Certificate) > 0 {
			return c, nil
		}
		if s.fb != nil {
			return s.fb.Get(), nil
		}
		if err == nil {
			err = errors.New("tlsx: no certificate yet")
		}
		return nil, err
	}
	return s.Get(), nil
}

// SelfSigned reports whether the certificate is not issued by a CA, in which
// case clients must pin it.
func (s *CertStore) SelfSigned() bool {
	if s.dyn != nil {
		return false // CA-issued (a temporary fallback must not be pinned)
	}
	c := s.Get()
	if c == nil || c.Leaf == nil {
		return false
	}
	l := c.Leaf
	return len(c.Certificate) == 1 && string(l.RawIssuer) == string(l.RawSubject)
}

// Pin is the SHA-256 of the leaf's SubjectPublicKeyInfo.
func (s *CertStore) Pin() []byte {
	c := s.Get()
	if c == nil || c.Leaf == nil {
		return nil
	}
	l := c.Leaf
	h := sha256.Sum256(l.RawSubjectPublicKeyInfo)
	return h[:]
}

// Name is the first DNS name (or IP) of the certificate.
func (s *CertStore) Name() string {
	if s.name != "" {
		return s.name
	}
	var l *x509.Certificate
	if c := s.Get(); c != nil {
		l = c.Leaf
	}
	switch {
	case l == nil:
		return ""
	case len(l.DNSNames) > 0:
		return l.DNSNames[0]
	case len(l.IPAddresses) > 0:
		return l.IPAddresses[0].String()
	}
	return l.Subject.CommonName
}

// ErrCertMismatch means the server certificate failed verification
// (wrong pin, or not valid for the server name).
var ErrCertMismatch = errors.New("tlsx: server certificate not trusted")

// VerifyPin returns a VerifyPeerCertificate callback that accepts exactly
// the leaf whose SPKI hash is pin.
func VerifyPin(pin []byte) func([][]byte, [][]*x509.Certificate) error {
	return func(raw [][]byte, _ [][]*x509.Certificate) error {
		if len(raw) == 0 {
			return ErrCertMismatch
		}
		c, err := x509.ParseCertificate(raw[0])
		if err != nil {
			return ErrCertMismatch
		}
		h := sha256.Sum256(c.RawSubjectPublicKeyInfo)
		if subtle.ConstantTimeCompare(h[:], pin) != 1 {
			return ErrCertMismatch
		}
		return nil
	}
}

// GenerateSelfSigned creates an ECDSA P-256 certificate for name (DNS name
// or IP), valid for ten years. For servers without a domain; clients pin it.
func GenerateSelfSigned(name string) (certPEM, keyPEM []byte, err error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	sn, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	now := time.Now()
	tmpl := &x509.Certificate{SerialNumber: sn, Subject: pkix.Name{CommonName: name},
		NotBefore: now.Add(-24 * time.Hour), NotAfter: now.AddDate(10, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true}
	if ip := net.ParseIP(name); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{name}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return nil, nil, err
	}
	kb, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}), nil
}

// SelfSignedStore is GenerateSelfSigned as an in-memory store (tests, embedding).
func SelfSignedStore(name string) (*CertStore, error) {
	c, k, err := GenerateSelfSigned(name)
	if err != nil {
		return nil, err
	}
	kp, err := tls.X509KeyPair(c, k)
	if err != nil {
		return nil, err
	}
	return StaticCert(kp), nil
}
