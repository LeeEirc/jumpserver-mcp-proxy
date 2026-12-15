package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"
	"github.com/zalando/go-keyring"
)

const service = "jms-mcp-proxy"
const loginTimeout = 5 * time.Minute

var errAuthorizationRequired = errors.New("JumpServer authorization required. Reconnect to open the browser")

type session struct {
	ClientID string
	Access   string
	Refresh  string
	Expiry   time.Time
}

// Hold the same lock across read, token rotation and keyring write, even
// when two desktop clients start separate copies of the proxy.
func (p *proxy) withSession(ctx context.Context, fn func(*session) error) error {
	dir, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	dir = filepath.Join(dir, service)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	lock := flock.New(filepath.Join(dir, p.key+".lock"))
	defer lock.Close()
	wait, cancel := context.WithTimeout(ctx, loginTimeout)
	defer cancel()
	if ok, err := lock.TryLockContext(wait, 100*time.Millisecond); err != nil || !ok {
		return fmt.Errorf("cannot lock JumpServer credentials (another login in progress?): %w", err)
	}
	var s session
	data, err := keyring.Get(service, p.key)
	if err == nil {
		if json.Unmarshal([]byte(data), &s) != nil || s.ClientID == "" {
			return errors.New("invalid JumpServer keyring entry")
		}
	} else if !errors.Is(err, keyring.ErrNotFound) {
		return fmt.Errorf("read system keyring: %w", err)
	}
	return fn(&s)
}

func (p *proxy) save(s session) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err = keyring.Set(service, p.key, string(data)); err != nil {
		return fmt.Errorf("save to system keyring: %w", err)
	}
	return nil
}

func (p *proxy) login(ctx context.Context, open func(string) error, force bool) error {
	ctx, cancel := context.WithTimeout(ctx, loginTimeout)
	defer cancel()
	return p.withSession(ctx, func(s *session) error {
		// Check after acquiring the lock: another client may just have finished
		// the same browser flow. Never prompt on network or discovery errors.
		if !force {
			if err := p.restore(ctx, s); !errors.Is(err, errAuthorizationRequired) {
				return err
			}
		}
		m, err := p.discover(ctx)
		if err != nil {
			return err
		}
		if s.ClientID == "" {
			s.ClientID, err = p.register(ctx, m.Register)
			if err != nil {
				return err
			}
			if err = p.save(*s); err != nil {
				return err
			}
		}
		return p.authorize(ctx, m, s, open)
	})
}

func (p *proxy) logout(ctx context.Context, forget bool) error {
	return p.withSession(ctx, func(s *session) error {
		if s.ClientID == "" {
			return nil
		}
		var revokeErr error
		if s.Refresh != "" || s.Access != "" {
			m, err := p.discover(ctx)
			switch {
			case err != nil:
				revokeErr = err
			case m.Revoke == "":
				revokeErr = errors.New("issuer has no revocation endpoint")
			default:
				token, hint := s.Refresh, "refresh_token"
				if token == "" {
					token, hint = s.Access, "access_token"
				}
				form := url.Values{"client_id": {s.ClientID}, "token": {token}, "token_type_hint": {hint}}
				revokeErr = request(ctx, p.auth, m.Revoke, formType, strings.NewReader(form.Encode()), nil)
			}
		}
		if forget {
			if err := keyring.Delete(service, p.key); err != nil {
				return fmt.Errorf("delete registration from system keyring: %w", err)
			}
		} else if err := p.save(session{ClientID: s.ClientID}); err != nil {
			return err
		}
		if revokeErr != nil {
			return fmt.Errorf("local tokens removed; revoke authorization in JumpServer: %w", revokeErr)
		}
		return nil
	})
}

func (s *session) hasValidAccess() bool {
	return s.Access != "" && time.Until(s.Expiry) > 10*time.Second
}

func (p *proxy) restore(ctx context.Context, s *session) error {
	if s.hasValidAccess() {
		return nil
	}
	if s.Refresh == "" {
		return errAuthorizationRequired
	}
	m, err := p.discover(ctx)
	if err != nil {
		return err
	}
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {s.Refresh}}
	if err = p.exchange(ctx, m.Token, s, form); err != nil {
		return fmt.Errorf("OAuth refresh failed: %w", err)
	}
	return nil
}

func (p *proxy) accessToken(ctx context.Context) (string, error) {
	var access string
	err := p.withSession(ctx, func(s *session) error {
		if err := p.restore(ctx, s); err != nil {
			return err
		}
		access = s.Access
		return nil
	})
	return access, err
}

type bearerTransport struct{ p *proxy }

func (t bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.String() != t.p.resource || req.Method != http.MethodPost {
		return nil, errors.New("refusing to send a token outside the configured MCP endpoint")
	}
	token, err := t.p.accessToken(req.Context())
	if err != nil {
		return nil, err
	}
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+token)
	return t.p.mcp.Transport.RoundTrip(req)
}

func (p *proxy) client() *http.Client {
	client := *p.mcp
	client.Transport = bearerTransport{p}
	return &client
}
