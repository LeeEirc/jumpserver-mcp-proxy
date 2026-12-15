package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const scope = "agent:access"

type metadata struct {
	Issuer    string `json:"issuer"`
	Authorize string `json:"authorization_endpoint"`
	Token     string `json:"token_endpoint"`
	Register  string `json:"registration_endpoint"`
	Revoke    string `json:"revocation_endpoint"`
}

func request(ctx context.Context, client *http.Client, endpoint, contentType string, body io.Reader, result any) error {
	method := http.MethodGet
	if body != nil {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		// Never print login HTML, credentials or the server's raw error body.
		if res.StatusCode == http.StatusBadRequest && contentType == formType {
			var failure struct {
				Error string `json:"error"`
			}
			if json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&failure) == nil && failure.Error == "invalid_grant" {
				return errAuthorizationRequired
			}
		}
		return fmt.Errorf("%s %s: HTTP %d", method, req.URL.Path, res.StatusCode)
	}
	if result == nil {
		return nil
	}
	const limit = 64 << 10
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(data) > limit || json.Unmarshal(data, result) != nil {
		return fmt.Errorf("invalid JSON from %s", req.URL.Path)
	}
	return nil
}

func (p *proxy) discover(ctx context.Context) (metadata, error) {
	var resource struct {
		Resource string   `json:"resource"`
		Servers  []string `json:"authorization_servers"`
	}
	var m metadata
	// This is also the URL Koko advertises in its WWW-Authenticate challenge.
	if err := request(ctx, p.mcp, p.resource+"/.well-known/oauth-protected-resource", "", nil, &resource); err != nil {
		return m, fmt.Errorf("MCP discovery: %w", err)
	}
	if resource.Resource != p.resource {
		return m, errors.New("resource mismatch: use the exact MCP_PUBLIC_URL configured in JumpServer")
	}
	if len(resource.Servers) != 1 || resource.Servers[0] != p.issuer {
		return m, errors.New("authorization server mismatch: verify SITE_URL and specify its HTTPS origin with --issuer")
	}
	if err := request(ctx, p.auth, p.issuer+"/.well-known/oauth-authorization-server", "", nil, &m); err != nil {
		return m, fmt.Errorf("OAuth discovery: %w", err)
	}
	if m.Issuer != p.issuer || m.Authorize == "" || m.Token == "" {
		return m, errors.New("missing OAuth endpoints or unexpected issuer")
	}
	for _, ep := range []string{m.Authorize, m.Token, m.Register, m.Revoke} {
		if ep == "" {
			continue
		}
		u, err := parseURL(ep)
		if err != nil || "https://"+u.Host != p.issuer || u.Path == "" {
			return m, errors.New("OAuth endpoints must use the configured JumpServer issuer")
		}
	}
	return m, nil
}

func (p *proxy) register(ctx context.Context, endpoint string) (string, error) {
	if endpoint == "" {
		return "", errors.New("new client registration is disabled: ask the administrator to enable MCP DCR")
	}
	// Core permits a new ephemeral port on this same IP and path at each login.
	data, _ := json.Marshal(map[string]any{
		"client_name":                "JumpServer MCP Proxy",
		"redirect_uris":              []string{"http://127.0.0.1/callback"},
		"token_endpoint_auth_method": "none", "scope": scope,
		"grant_types":    []string{"authorization_code", "refresh_token"},
		"response_types": []string{"code"},
	})
	var response struct {
		ID string `json:"client_id"`
	}
	if err := request(ctx, p.auth, endpoint, "application/json", bytes.NewReader(data), &response); err != nil {
		return "", fmt.Errorf("OAuth registration: %w", err)
	}
	if response.ID == "" {
		return "", errors.New("missing OAuth client ID")
	}
	return response.ID, nil
}

func (p *proxy) authorize(ctx context.Context, m metadata, s *session, open func(string) error) error {
	cb, err := newCallback()
	if err != nil {
		return err
	}
	defer cb.Close()
	state := rand.Text()
	var random [32]byte
	rand.Read(random[:])
	verifier := base64.RawURLEncoding.EncodeToString(random[:])
	digest := sha256.Sum256([]byte(verifier))
	params := url.Values{
		"client_id": {s.ClientID}, "response_type": {"code"}, "redirect_uri": {cb.URL()},
		"resource": {p.resource}, "scope": {scope}, "state": {state},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(digest[:])}, "code_challenge_method": {"S256"},
	}
	if err := open(m.Authorize + "?" + params.Encode()); err != nil {
		return err
	}
	code, err := cb.Wait(ctx, state)
	if err != nil {
		return err
	}
	return p.exchange(ctx, m.Token, s, url.Values{
		"grant_type": {"authorization_code"}, "code": {code},
		"redirect_uri": {cb.URL()}, "code_verifier": {verifier},
	})
}

const formType = "application/x-www-form-urlencoded"

func (p *proxy) exchange(ctx context.Context, endpoint string, s *session, form url.Values) error {
	form.Set("client_id", s.ClientID)
	form.Set("resource", p.resource)
	var token struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Type    string `json:"token_type"`
		Expires int64  `json:"expires_in"`
	}
	now := time.Now()
	if err := request(ctx, p.auth, endpoint, formType, strings.NewReader(form.Encode()), &token); err != nil {
		return err
	}
	if !strings.EqualFold(token.Type, "Bearer") || token.Access == "" || strings.ContainsAny(token.Access, "\r\n") || token.Expires <= 0 || token.Expires > 7*24*60*60 {
		return errors.New("invalid JumpServer OAuth token response")
	}
	if token.Refresh != "" || form.Get("grant_type") == "authorization_code" {
		s.Refresh = token.Refresh
	}
	s.Access = token.Access
	s.Expiry = now.Add(time.Duration(token.Expires) * time.Second)
	return p.save(*s)
}
