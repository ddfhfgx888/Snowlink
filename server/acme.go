package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caddyserver/certmagic"
	"github.com/libdns/cloudflare"
	"github.com/mholt/acmez/v3/acme"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"snowlink.local/core/tlsx"
)

// ACMEConfig turns on automatic certificate issuance and renewal (RFC 8555)
// from free public CAs. The certificate is served on every TCP and QUIC
// listener; renewals are picked up by the next handshake without a restart.
type ACMEConfig struct {
	// Domains to put in the certificate; they must resolve to this server
	// (not needed for the DNS challenge). The first one is the default SNI.
	Domains []string `json:"domains"`
	// Contact address registered with the CA (expiry notices). Required for
	// ZeroSSL without explicit EAB credentials.
	Email string `json:"email,omitempty"`
	// CAs tried in order until one issues: "letsencrypt", "zerossl", or an
	// ACME directory URL. Default ["letsencrypt", "zerossl"].
	CA []string `json:"ca,omitempty"`
	// Staging uses the Let's Encrypt staging CA (untrusted test
	// certificates, generous rate limits). ZeroSSL has no staging CA and is
	// skipped while this is on.
	Staging bool `json:"staging,omitempty"`
	// Challenge types: "tls-alpn" (port 443), "http" (port 80), "dns"
	// (no inbound port needed). Default: ["dns"] when dns is configured,
	// otherwise ["tls-alpn", "http"].
	Challenges []string `json:"challenges,omitempty"`
	// Local ports for challenges when the public 80/443 are forwarded
	// (DNAT) to other ports. 0 = 80 and 443. The TLS-ALPN challenge is
	// answered by the snowlink listener itself when it owns that port.
	HTTPPort    int `json:"http_port,omitempty"`
	TLSALPNPort int `json:"tls_alpn_port,omitempty"`
	// DNS challenge provider.
	DNS *ACMEDNS `json:"dns,omitempty"`
	// Directory for account keys and certificates (dirs 0700, files 0600).
	// Default $STATE_DIRECTORY/acme (systemd StateDirectory), else
	// /var/lib/snowlink/acme.
	Storage string `json:"storage,omitempty"`
	// External Account Binding, for CAs that need it (ZeroSSL, Google, a
	// private CA). Names of environment variables, never the values: keep
	// credentials out of config files. Without them ZeroSSL credentials are
	// requested from ZeroSSL with Email.
	EABKeyIDEnv   string `json:"eab_kid_env,omitempty"`
	EABHMACKeyEnv string `json:"eab_hmac_env,omitempty"`
	// CARoot is a PEM file of extra roots to trust for the ACME directory
	// (a private CA or the Pebble test CA). Empty = system roots.
	CARoot string `json:"ca_root,omitempty"`
	// KeyType of the certificate key: "p256" (default), "p384", "rsa2048".
	KeyType string `json:"key_type,omitempty"`
}

// ACMEDNS configures the DNS-01 challenge.
type ACMEDNS struct {
	Provider string `json:"provider"` // "cloudflare"
	// Cloudflare API token with Zone:DNS:Edit on the zone. Read from the
	// environment variable APITokenEnv (default CF_API_TOKEN) or from the
	// file APITokenFile (relative to the config file; e.g. a systemd
	// credential). Never put the token itself in the config.
	APITokenEnv  string `json:"api_token_env,omitempty"`
	APITokenFile string `json:"api_token_file,omitempty"`
	// Resolvers used to check propagation ("1.1.1.1:53"); empty = the
	// zone's authoritative servers via the system resolver.
	Resolvers []string `json:"resolvers,omitempty"`
	// Seconds to wait for the TXT record to become visible (default 120).
	PropagationTimeout int `json:"propagation_timeout,omitempty"`
}

// acmeRenewInterval overrides certmagic's renewal check interval (tests).
var acmeRenewInterval time.Duration

const zeroSSLEABURL = "https://api.zerossl.com/acme/eab-credentials-email"

func (a *ACMEConfig) validate(cfgDir string) error {
	if len(a.Domains) == 0 {
		return errors.New("config: tls.acme.domains is empty")
	}
	if len(a.Challenges) == 0 {
		if a.DNS != nil {
			a.Challenges = []string{"dns"}
		} else {
			a.Challenges = []string{"tls-alpn", "http"}
		}
	}
	for i, d := range a.Domains {
		d = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(d), "."))
		if d == "" || net.ParseIP(d) != nil || !strings.Contains(d, ".") || strings.ContainsAny(d, " /:") {
			return fmt.Errorf("config: tls.acme.domains: %q is not a domain name", a.Domains[i])
		}
		if strings.HasPrefix(d, "*.") && !a.wantsChallenge("dns") {
			return fmt.Errorf("config: tls.acme: wildcard %q needs the dns challenge", d)
		}
		a.Domains[i] = d
	}
	if len(a.CA) == 0 {
		a.CA = []string{"letsencrypt", "zerossl"}
	}
	for _, c := range a.CA {
		switch strings.ToLower(c) {
		case "letsencrypt", "le", "zerossl":
		default:
			if u, err := url.Parse(c); err != nil || u.Scheme != "https" || u.Host == "" {
				return fmt.Errorf("config: tls.acme.ca: %q is not letsencrypt, zerossl or an https directory URL", c)
			}
		}
	}
	for _, c := range a.Challenges {
		switch c {
		case "tls-alpn", "http":
		case "dns":
			if a.DNS == nil {
				return errors.New("config: tls.acme: challenge dns needs tls.acme.dns")
			}
		default:
			return fmt.Errorf("config: tls.acme.challenges: unknown %q (tls-alpn, http, dns)", c)
		}
	}
	if a.DNS != nil {
		if strings.ToLower(a.DNS.Provider) != "cloudflare" {
			return fmt.Errorf("config: tls.acme.dns.provider %q unsupported (cloudflare)", a.DNS.Provider)
		}
		if a.DNS.APITokenFile != "" && !filepath.IsAbs(a.DNS.APITokenFile) {
			a.DNS.APITokenFile = filepath.Join(cfgDir, a.DNS.APITokenFile)
		}
	}
	if a.CARoot != "" && !filepath.IsAbs(a.CARoot) {
		a.CARoot = filepath.Join(cfgDir, a.CARoot)
	}
	switch a.KeyType {
	case "", "p256", "p384", "rsa2048":
	default:
		return fmt.Errorf("config: tls.acme.key_type %q (p256, p384, rsa2048)", a.KeyType)
	}
	if a.Storage == "" {
		if d := os.Getenv("STATE_DIRECTORY"); d != "" {
			a.Storage = filepath.Join(strings.Split(d, ":")[0], "acme")
		} else {
			a.Storage = "/var/lib/snowlink/acme"
		}
	} else if !filepath.IsAbs(a.Storage) {
		a.Storage = filepath.Join(cfgDir, a.Storage)
	}
	return nil
}

func (a *ACMEConfig) wantsChallenge(c string) bool {
	for _, x := range a.Challenges {
		if x == c {
			return true
		}
	}
	return false
}

// acmeManager owns the certmagic state. Nothing touches the network before
// start, so `check` and `uri` stay offline.
type acmeManager struct {
	cfg   *ACMEConfig
	magic *certmagic.Config
	cache *certmagic.Cache
	log   *zap.Logger

	mu       sync.Mutex
	started  atomic.Bool
	cancel   context.CancelFunc
	stopOnce sync.Once
}

func newACMEManager(a *ACMEConfig, level string) (*acmeManager, error) {
	lvl := zapcore.InfoLevel
	switch level {
	case "debug":
		lvl = zapcore.DebugLevel
	case "warn":
		lvl = zapcore.WarnLevel
	case "error":
		lvl = zapcore.ErrorLevel
	}
	enc := zap.NewProductionEncoderConfig()
	enc.TimeKey = ""
	logger := zap.New(zapcore.NewCore(zapcore.NewConsoleEncoder(enc), zapcore.Lock(os.Stderr), lvl)).Named("acme")

	return &acmeManager{cfg: a, log: logger}, nil
}

// build creates the cache (its maintenance goroutine starts here) and the
// certmagic config.
func (m *acmeManager) build() {
	a := m.cfg
	logger := m.log
	var magic *certmagic.Config
	m.cache = certmagic.NewCache(certmagic.CacheOptions{
		GetConfigForCert:   func(certmagic.Certificate) (*certmagic.Config, error) { return magic, nil },
		Capacity:           64,
		RenewCheckInterval: acmeRenewInterval,
		Logger:             logger,
	})
	keyType := certmagic.P256
	switch a.KeyType {
	case "p384":
		keyType = certmagic.P384
	case "rsa2048":
		keyType = certmagic.RSA2048
	}
	magic = certmagic.New(m.cache, certmagic.Config{
		Storage:           &certmagic.FileStorage{Path: a.Storage},
		DefaultServerName: a.Domains[0],
		KeySource:         certmagic.StandardKeyGenerator{KeyType: keyType},
		OCSP:              certmagic.OCSPConfig{DisableStapling: true}, // fewer outbound requests; LE ended OCSP in 2025
		Logger:            logger,
	})
	m.magic = magic
}

// issuers builds the CA list; it reads credentials from the environment, so
// it runs at start, not at config load.
func (m *acmeManager) issuers() ([]certmagic.Issuer, error) {
	a := m.cfg
	var roots *x509.CertPool
	if a.CARoot != "" {
		pem, err := os.ReadFile(a.CARoot)
		if err != nil {
			return nil, fmt.Errorf("acme: ca_root: %w", err)
		}
		roots = x509.NewCertPool()
		if !roots.AppendCertsFromPEM(pem) {
			return nil, errors.New("acme: ca_root: no PEM certificates")
		}
	}
	var dns *certmagic.DNS01Solver
	if a.wantsChallenge("dns") {
		tok, err := a.DNS.token()
		if err != nil {
			return nil, err
		}
		timeout := 120 * time.Second
		if a.DNS.PropagationTimeout > 0 {
			timeout = time.Duration(a.DNS.PropagationTimeout) * time.Second
		}
		dns = &certmagic.DNS01Solver{DNSManager: certmagic.DNSManager{
			DNSProvider:        &cloudflare.Provider{APIToken: tok},
			Resolvers:          a.DNS.Resolvers,
			PropagationTimeout: timeout,
			Logger:             m.log,
		}}
	}
	var eab *acme.EAB
	if a.EABKeyIDEnv != "" || a.EABHMACKeyEnv != "" {
		kid, hmac := os.Getenv(a.EABKeyIDEnv), os.Getenv(a.EABHMACKeyEnv)
		if kid == "" || hmac == "" {
			return nil, fmt.Errorf("acme: environment variables %s and %s must both be set", a.EABKeyIDEnv, a.EABHMACKeyEnv)
		}
		eab = &acme.EAB{KeyID: kid, MACKey: hmac}
	}
	var out []certmagic.Issuer
	for _, c := range a.CA {
		dir, needEAB := "", false
		switch strings.ToLower(c) {
		case "letsencrypt", "le":
			dir = certmagic.LetsEncryptProductionCA
			if a.Staging {
				dir = certmagic.LetsEncryptStagingCA
			}
		case "zerossl":
			if a.Staging {
				m.log.Warn("staging is on: skipping ZeroSSL (it has no staging CA)")
				continue
			}
			dir, needEAB = certmagic.ZeroSSLProductionCA, true
		default:
			dir = c
		}
		iss := certmagic.NewACMEIssuer(m.magic, certmagic.ACMEIssuer{
			CA:                      dir,
			Email:                   a.Email,
			Agreed:                  true,
			DisableHTTPChallenge:    !a.wantsChallenge("http"),
			DisableTLSALPNChallenge: !a.wantsChallenge("tls-alpn"),
			AltHTTPPort:             a.HTTPPort,
			AltTLSALPNPort:          a.TLSALPNPort,
			TrustedRoots:            roots,
			CertObtainTimeout:       5 * time.Minute,
			Logger:                  m.log,
		})
		if dns != nil { // never a typed nil: certmagic would try to use it
			iss.DNS01Solver = dns
		}
		switch {
		case eab != nil && (needEAB || !strings.Contains(dir, "letsencrypt.org")):
			e := *eab
			iss.ExternalAccount = &e
		case needEAB:
			if a.Email == "" {
				m.log.Warn("zerossl needs tls.acme.email (or eab_kid_env/eab_hmac_env); skipping it")
				continue
			}
			// fetch EAB credentials only when an account is actually registered
			iss.NewAccountFunc = func(ctx context.Context, iss *certmagic.ACMEIssuer, acct acme.Account) (acme.Account, error) {
				e, err := zeroSSLEAB(ctx, a.Email)
				if err != nil {
					return acct, err
				}
				iss.ExternalAccount = e
				return acct, nil
			}
		}
		out = append(out, iss)
	}
	if len(out) == 0 {
		return nil, errors.New("acme: no usable CA")
	}
	return out, nil
}

func (d *ACMEDNS) token() (string, error) {
	if d.APITokenFile != "" {
		b, err := os.ReadFile(d.APITokenFile)
		if err != nil {
			return "", fmt.Errorf("acme: dns api_token_file: %w", err)
		}
		if t := strings.TrimSpace(string(b)); t != "" {
			return t, nil
		}
		return "", errors.New("acme: dns api_token_file is empty")
	}
	env := d.APITokenEnv
	if env == "" {
		env = "CF_API_TOKEN"
	}
	if t := strings.TrimSpace(os.Getenv(env)); t != "" {
		return t, nil
	}
	return "", fmt.Errorf("acme: dns challenge: environment variable %s is not set", env)
}

// zeroSSLEAB asks ZeroSSL for EAB credentials tied to email (the same public
// endpoint Caddy and acme.sh use).
func zeroSSLEAB(ctx context.Context, email string) (*acme.EAB, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, zeroSSLEABURL,
		strings.NewReader(url.Values{"email": {email}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("zerossl eab: %w", err)
	}
	defer resp.Body.Close()
	var r struct {
		Success bool   `json:"success"`
		KID     string `json:"eab_kid"`
		HMAC    string `json:"eab_hmac_key"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&r); err != nil {
		return nil, fmt.Errorf("zerossl eab: status %d: %w", resp.StatusCode, err)
	}
	if !r.Success || r.KID == "" || r.HMAC == "" {
		return nil, fmt.Errorf("zerossl eab: request refused (status %d)", resp.StatusCode)
	}
	return &acme.EAB{KeyID: r.KID, MACKey: r.HMAC}, nil
}

// start loads stored certificates, then obtains or renews in the background
// (retrying with backoff); the maintenance loop renews ahead of expiry.
func (m *acmeManager) start() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.started.Load() {
		return nil
	}
	m.build()
	iss, err := m.issuers()
	if err != nil {
		m.cache.Stop()
		return err
	}
	m.magic.Issuers = iss
	if err := os.MkdirAll(m.cfg.Storage, 0o700); err != nil {
		m.cache.Stop()
		return fmt.Errorf("acme: storage: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := m.magic.ManageAsync(ctx, m.cfg.Domains); err != nil {
		cancel()
		m.cache.Stop()
		return fmt.Errorf("acme: %w", err)
	}
	m.cancel = cancel
	m.started.Store(true)
	return nil
}

func (m *acmeManager) stop() {
	m.stopOnce.Do(func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.cancel != nil {
			m.cancel()
		}
		if m.cache != nil {
			m.cache.Stop()
		}
		m.log.Sync()
	})
}

// current returns the managed certificate for the main domain, if any.
func (m *acmeManager) current() *tls.Certificate {
	if !m.started.Load() {
		return nil
	}
	for _, c := range m.cache.AllMatchingCertificates(m.cfg.Domains[0]) {
		if len(c.Certificate.Certificate) > 0 && c.Leaf != nil && time.Now().Before(c.Leaf.NotAfter) {
			cc := c.Certificate
			return &cc
		}
	}
	return nil
}

// store builds the TLS front's certificate source. fallback serves until the
// first certificate is issued: the manual tls.cert/key when given, otherwise
// a temporary self-signed certificate for the main domain.
func (m *acmeManager) store(fallback *tlsx.CertStore) (*tlsx.CertStore, error) {
	if fallback == nil {
		fb, err := tlsx.SelfSignedStore(m.cfg.Domains[0])
		if err != nil {
			return nil, err
		}
		fallback = fb
	}
	return tlsx.DynamicCert(tlsx.DynamicSource{
		Name: m.cfg.Domains[0],
		Get: func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if !m.started.Load() {
				return nil, errors.New("acme not started")
			}
			return m.magic.GetCertificate(h)
		},
		Current:  m.current,
		Fallback: fallback,
		ACMEALPN: m.cfg.wantsChallenge("tls-alpn"),
	}), nil
}
