package main

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode"
)

type options struct {
	resource, issuer, caFile, pin, issuerPin string
	insecure, noBrowser                      bool
	timeout                                  time.Duration
}

type proxy struct {
	resource, issuer, key string
	mcp, auth             *http.Client
}

// JumpServer publishes an exact resource URL and an issuer with no path.
// Require an explicit issuer before discovery can cross origins.
func parseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		strings.ContainsAny(raw, "\\?#") || strings.IndexFunc(raw, unicode.IsSpace) >= 0 ||
		strings.ContainsRune(u.Path, '\\') || strings.IndexFunc(u.Path, unicode.IsControl) >= 0 {
		return nil, errors.New("expected an absolute HTTPS URL without credentials, query or fragment")
	}
	return u, nil
}

func newProxy(o options) (*proxy, error) {
	u, err := parseURL(o.resource)
	if err != nil {
		return nil, err
	}
	origin := "https://" + u.Host
	if u.Path == "" || u.Path == "/" {
		o.resource = origin + "/koko/mcp"
	} else if strings.HasSuffix(u.Path, "/") {
		return nil, errors.New("the MCP endpoint must not end with a slash")
	}
	if o.issuer == "" {
		o.issuer = origin
	}
	site, err := parseURL(o.issuer)
	if err != nil || site.Path != "" {
		return nil, errors.New("--issuer must be the HTTPS site origin with no path or trailing slash")
	}
	if o.issuerPin != "" && o.issuer == origin {
		return nil, errors.New("--issuer-pin-sha256 requires a separate --issuer")
	}
	if o.insecure && (o.pin != "" || o.issuerPin != "" || o.caFile != "") {
		return nil, errors.New("--insecure cannot be combined with a CA or certificate pin")
	}
	if o.timeout <= 0 {
		return nil, errors.New("--timeout must be positive")
	}
	var roots *x509.CertPool
	var ca []byte
	if o.caFile != "" {
		ca, err = os.ReadFile(o.caFile)
		if err != nil {
			return nil, err
		}
		roots, err = x509.SystemCertPool()
		if err != nil {
			return nil, err
		}
		if !roots.AppendCertsFromPEM(ca) {
			return nil, errors.New("--ca-cert contains no PEM certificates")
		}
	}
	if o.pin != "" && normalizePin(o.pin) == "" || o.issuerPin != "" && normalizePin(o.issuerPin) == "" {
		return nil, errors.New("certificate fingerprint cannot be empty")
	}
	o.pin, o.issuerPin = normalizePin(o.pin), normalizePin(o.issuerPin)
	p := &proxy{resource: o.resource, issuer: o.issuer}
	p.mcp, err = httpsClient(roots, o.pin, o.insecure, o.timeout)
	if err != nil {
		return nil, err
	}
	if o.issuer == origin {
		o.issuerPin = o.pin
	}
	p.auth, err = httpsClient(roots, o.issuerPin, o.insecure, 20*time.Second)
	if err != nil {
		return nil, err
	}
	// Never load a credential acquired with a different trust policy.
	id := fmt.Sprintf("%s\x00%s\x00%t\x00%x\x00%s\x00%s", o.resource, o.issuer, o.insecure, sha256.Sum256(ca), o.pin, o.issuerPin)
	p.key = fmt.Sprintf("%x", sha256.Sum256([]byte(id)))
	return p, nil
}

func normalizePin(pin string) string {
	return strings.ToLower(strings.ReplaceAll(pin, ":", ""))
}

func httpsClient(roots *x509.CertPool, pin string, insecure bool, timeout time.Duration) (*http.Client, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
	if pin != "" {
		fingerprint, err := hex.DecodeString(pin)
		if err != nil || len(fingerprint) != sha256.Size {
			return nil, errors.New("certificate pin must be a SHA-256 fingerprint in hexadecimal")
		}
		// Trust only the administrator-supplied leaf, including on a private
		// deployment whose certificate is expired. A renewal needs a new pin.
		cfg.InsecureSkipVerify = true
		cfg.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 || sha256.Sum256(cs.PeerCertificates[0].Raw) != [sha256.Size]byte(fingerprint) {
				return errors.New("JumpServer certificate fingerprint mismatch")
			}
			return nil
		}
	} else if insecure {
		cfg.InsecureSkipVerify = true
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = cfg
	tr.MaxResponseHeaderBytes = 64 << 10
	return &http.Client{
		Transport: tr, Timeout: timeout,
		// Never redirect OAuth secrets, bearer tokens or MCP operations.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, nil
}
