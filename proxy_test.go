package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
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
		io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`)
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
	browser := make(chan error, 1)
	err = p.login(ctx, func(link string) error {
		u, err := url.Parse(link)
		if err != nil {
			return err
		}
		q := u.Query()
		if q.Get("resource") != resource || q.Get("scope") != "agent:access" || q.Get("code_challenge_method") != "S256" {
			t.Error("bad authorization URL")
		}
		authorization <- q
		go func() {
			req, err := http.NewRequestWithContext(ctx, "GET", q.Get("redirect_uri")+"?code=approved&state="+q.Get("state"), nil)
			if err == nil {
				var res *http.Response
				res, err = http.DefaultClient.Do(req)
				if err == nil {
					res.Body.Close()
				}
			}
			browser <- err
		}()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-browser; err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	input := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if err := bridge(ctx, p.client(), resource, input, &out); err != nil || !strings.Contains(out.String(), `"tools":[]`) || refreshed.Load() != 1 {
		t.Fatalf("bridge: %v %s", err, out.String())
	}
	if err := p.logout(ctx, false); err != nil || revoked.Load() != 1 {
		t.Fatalf("logout: %v", err)
	}
	if _, err := p.accessToken(ctx); err == nil {
		t.Error("token available after logout")
	}
}
