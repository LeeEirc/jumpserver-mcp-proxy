package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBridge(t *testing.T) {
	const init = `{"jsonrpc":"2.0","id":0,"method":"initialize"}`
	const ready = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	const call = `{"jsonrpc":"2.0","id":9007199254740993,"method":"tools/call","params":{"name":"search_assets"}}`
	const hello = `{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-11-25"}}`
	const result = `{"jsonrpc":"2.0","id":9007199254740993,"result":{"structuredContent":{"count":0}}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != "POST" || r.Header.Get("Accept") != "application/json, text/event-stream" {
			t.Error("unexpected transport")
		}
		if string(body) != init && r.Header.Get("Mcp-Protocol-Version") != "2025-11-25" {
			t.Error("missing negotiated version")
		}
		w.Header().Set("Content-Type", "application/json")
		switch string(body) {
		case init:
			io.WriteString(w, hello)
		case ready:
			w.WriteHeader(http.StatusAccepted)
		case call:
			io.WriteString(w, strings.Replace(result, ",", ",\n", 1))
		default:
			t.Error("unexpected request")
		}
	}))
	defer server.Close()
	var out bytes.Buffer
	in := strings.NewReader(init + "\n" + ready + "\n" + call + "\n")
	if err := bridge(t.Context(), server.Client(), server.URL, in, &out, nil); err != nil {
		t.Fatal(err)
	}
	if out.String() != hello+"\n"+result+"\n" {
		t.Fatalf("unexpected stdout: %s", &out)
	}
}

func TestBridgeHTTPFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "private details", http.StatusBadGateway)
	}))
	defer server.Close()
	var out bytes.Buffer
	in := strings.NewReader(`{"jsonrpc":"2.0","id":"abc","method":"tools/list"}`)
	if err := bridge(t.Context(), server.Client(), server.URL, in, &out, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"id":"abc"`) || !strings.Contains(out.String(), "502") || strings.Contains(out.String(), "private") {
		t.Fatalf("unexpected error: %s", &out)
	}
}

func TestPendingDiscovery(t *testing.T) {
	call := rpcRequest{Method: "server/discover", ID: []byte("0")}
	body, err := call.pendingResponse()
	if err != nil || !bytes.Contains(body, []byte(`"resultType":"complete"`)) ||
		!bytes.Contains(body, []byte(`"io.modelcontextprotocol/serverInfo"`)) {
		t.Fatalf("invalid discovery response: %s (%v)", body, err)
	}
}
