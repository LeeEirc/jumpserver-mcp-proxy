package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"
)

type callback struct{ net.Listener }

func newCallback() (*callback, error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	return &callback{ln}, nil
}

func (c *callback) URL() string { return "http://" + c.Addr().String() + "/callback" }

// An empty code is a valid response only when the user or server denied access.
func callbackCode(raw, state string) (string, bool) {
	q, err := url.ParseQuery(raw)
	if err != nil || state == "" || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
		return "", false
	}
	for _, values := range q {
		if len(values) != 1 {
			return "", false
		}
	}
	if q.Has("error") {
		return "", !q.Has("code") && q.Get("error") != ""
	}
	return q.Get("code"), q.Get("code") != ""
}

func (c *callback) Wait(ctx context.Context, state string) (string, error) {
	result := make(chan string, 1)
	var accepted atomic.Bool
	srv := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      5 * time.Second,
		MaxHeaderBytes:    8 << 10,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			code, valid := callbackCode(r.URL.RawQuery, state)
			if r.Method != http.MethodGet || r.Host != c.Addr().String() || r.URL.EscapedPath() != "/callback" ||
				!valid || !accepted.CompareAndSwap(false, true) {
				http.Error(w, "Invalid authorization callback.", http.StatusBadRequest)
				return
			}
			if code == "" {
				io.WriteString(w, "JumpServer authorization denied. You can close this tab.")
			} else {
				io.WriteString(w, "JumpServer authorization received. You can close this tab.")
			}
			result <- code
		}),
	}
	srv.SetKeepAlivesEnabled(false)
	defer srv.Close()
	stopped := make(chan error, 1)
	go func() { stopped <- srv.Serve(c.Listener) }()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case err := <-stopped:
		return "", err
	case code := <-result:
		// Finish writing the browser response before closing the loopback socket.
		drain, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		_ = srv.Shutdown(drain)
		if code == "" {
			return "", errors.New("JumpServer authorization denied")
		}
		return code, nil
	}
}
