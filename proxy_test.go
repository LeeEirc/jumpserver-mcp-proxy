package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zalando/go-keyring"
)

func TestTLSOptions(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := "https://" + r.Host
		if r.URL.Path == "/.well-known/oauth-authorization-server" {
			json.NewEncoder(w).Encode(metadata{Issuer: origin, Authorize: origin + "/auth", Token: origin + "/token"})
			return
		}
		fmt.Fprintf(w, `{"resource":"%s/koko/mcp","authorization_servers":["%s"]}`, origin, origin)
	}))
	defer srv.Close()
	cert := srv.Certificate().Raw
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}), 0600); err != nil {
		t.Fatal(err)
	}
	pin := fmt.Sprintf("%x", sha256.Sum256(cert))
	for _, tc := range []struct {
		args []string
		ok   bool
	}{
		{nil, false}, {[]string{"--insecure"}, true}, {[]string{"-k"}, true},
		{[]string{"--ca-cert", ca}, true}, {[]string{"--pin-sha256", pin}, true},
		{[]string{"--pin-sha256", strings.Repeat("0", 64)}, false},
		{[]string{"--insecure", "--pin-sha256", pin}, false},
	} {
		err := run(t.Context(), append([]string{"check", "--url", srv.URL + "/koko/mcp"}, tc.args...))
		if (err == nil) != tc.ok {
			t.Errorf("options %v: %v", tc.args, err)
		}
	}
	for _, args := range [][]string{{"check", "-k", srv.URL}, {"check", srv.URL + "/", "-k"}} {
		if err := run(t.Context(), args); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPrivateJumpServer(t *testing.T) {
	keyring.MockInit()
	defer keyring.MockRestore()
	for _, name := range []string{"HOME", "XDG_CONFIG_HOME", "AppData"} {
		t.Setenv(name, t.TempDir())
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	authorization := make(chan url.Values, 1)
	var refreshed, revoked atomic.Int32
	mux := http.NewServeMux()
	server := httptest.NewTLSServer(mux)
	defer server.Close()
	issuer := server.URL
	resource := issuer + "/koko/mcp"
	mux.HandleFunc("/koko/mcp/.well-known/oauth-protected-resource", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"resource":"%s","authorization_servers":["%s"]}`, resource, issuer)
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(metadata{issuer, issuer + "/authorize", issuer + "/token", issuer + "/register", issuer + "/revoke"})
	})
	mux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		var reg struct {
			URIs []string `json:"redirect_uris"`
			Auth string   `json:"token_endpoint_auth_method"`
		}
		if json.NewDecoder(r.Body).Decode(&reg) != nil || len(reg.URIs) != 1 || reg.URIs[0] != "http://127.0.0.1/callback" || reg.Auth != "none" {
			t.Error("bad registration")
		}
		w.WriteHeader(201)
		io.WriteString(w, `{"client_id":"local"}`)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("client_id") != "local" || r.FormValue("resource") != resource || r.Header.Get("Authorization") != "" {
			t.Error("bad token binding")
		}
		if r.FormValue("grant_type") == "authorization_code" {
			hash := sha256.Sum256([]byte(r.FormValue("code_verifier")))
			q := <-authorization
			if r.FormValue("code") != "approved" || r.FormValue("redirect_uri") != q.Get("redirect_uri") || base64.RawURLEncoding.EncodeToString(hash[:]) != q.Get("code_challenge") {
				t.Error("bad PKCE exchange")
			}
			io.WriteString(w, `{"access_token":"short","token_type":"Bearer","refresh_token":"original","expires_in":1}`)
			return
		}
		if r.FormValue("refresh_token") == "expired" {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		if r.FormValue("grant_type") != "refresh_token" || r.FormValue("refresh_token") != "original" {
			t.Error("bad refresh")
		}
		refreshed.Add(1)
		io.WriteString(w, `{"access_token":"fresh","token_type":"Bearer","refresh_token":"rotated","expires_in":300}`)
	})
	mux.HandleFunc("/koko/mcp", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fresh" {
			t.Error("missing bearer")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"search_assets","inputSchema":{"type":"object"}}]}}`)
	})
	mux.HandleFunc("/revoke", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("token") != "rotated" {
			t.Error("wrong revocation token")
		}
		revoked.Add(1)
	})
	p, err := newProxy(options{resource: resource, insecure: true, timeout: 4 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	client, stdio := net.Pipe()
	defer client.Close()
	client.SetDeadline(time.Now().Add(7 * time.Second))
	browser := make(chan url.Values, 1)
	open := func(link string) error {
		u, err := url.Parse(link)
		if err != nil {
			return err
		}
		q := u.Query()
		if q.Get("resource") != resource || q.Get("scope") != "agent:access" || q.Get("code_challenge_method") != "S256" {
			t.Error("bad authorization URL")
		}
		browser <- q
		return nil
	}
	done := make(chan error, 1)
	go func() {
		done <- bridge(ctx, p.client(), p.resource, stdio, stdio, func(ctx context.Context, _ bool) error {
			return p.login(ctx, open, false)
		})
	}()
	reader := bufio.NewReader(client)
	expect := func(request, want string) {
		t.Helper()
		if request != "" {
			if _, err := fmt.Fprintln(client, request); err != nil {
				t.Fatal(err)
			}
		}
		line, err := reader.ReadString('\n')
		if err != nil || !strings.Contains(line, want) {
			t.Fatalf("want %s, got %s (%v)", want, line, err)
		}
	}
	const list = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	expect(`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`, `"listChanged":true`)
	expect(list, `"tools":[]`)
	expect(`{"jsonrpc":"2.0","id":2,"method":"tools/call"}`, `"error"`)
	var q url.Values
	select {
	case q = <-browser:
	case err := <-done:
		t.Fatalf("unexpected exit: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	authorization <- q
	req, err := http.NewRequestWithContext(ctx, "GET", q.Get("redirect_uri")+"?code=approved&state="+q.Get("state"), nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	expect("", "notifications/tools/list_changed")
	expect(list, "search_assets")
	prompt := errors.New("browser opened")
	reconnect := func() error {
		return p.login(ctx, func(string) error { return prompt }, false)
	}
	if err := reconnect(); err != nil || refreshed.Load() != 1 {
		t.Fatalf("second client: %v, refreshes: %d", err, refreshed.Load())
	}
	client.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := p.logout(ctx, false); err != nil || revoked.Load() != 1 {
		t.Fatalf("logout: %v", err)
	}
	if _, err := p.accessToken(ctx); err == nil {
		t.Error("token available after logout")
	}
	if err := p.save(session{ClientID: "local", Refresh: "expired"}); err != nil {
		t.Fatal(err)
	}
	if err := reconnect(); !errors.Is(err, prompt) {
		t.Fatalf("expected browser after expired grant, got %v", err)
	}
}
