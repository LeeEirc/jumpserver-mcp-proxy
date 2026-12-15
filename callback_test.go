package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestCallback(t *testing.T) {
	c, err := newCallback()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	var code string
	go func() {
		var err error
		code, err = c.Wait(ctx, "nonce")
		done <- err
	}()
	for _, req := range []struct {
		query, host string
		status      int
	}{
		{"state=nonce&code=secret", "other.host", 400},
		{"state=wrong&code=secret", "", 400},
		{"state=nonce&code=secret&code=second", "", 400},
		{"state=nonce&code=secret&error=denied", "", 400},
		{"state=nonce&code=secret", "", 200},
	} {
		r, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL()+"?"+req.query, nil)
		if err != nil {
			t.Fatal(err)
		}
		if req.host != "" {
			r.Host = req.host
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != req.status || strings.Contains(string(body), "secret") {
			t.Fatalf("unexpected callback response: %d, %q, %v", resp.StatusCode, body, err)
		}
	}
	if err := <-done; err != nil || code != "secret" {
		t.Fatalf("callback: %q, %v", code, err)
	}
}
