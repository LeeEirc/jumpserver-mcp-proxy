package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"
)

const codexClient = "codex-mcp-client"

type clientInfo struct {
	Name string `json:"name"`
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  struct {
		ProtocolVersion string     `json:"protocolVersion"`
		ClientInfo      clientInfo `json:"clientInfo"`
		Name            string     `json:"name"`
		URI             string     `json:"uri"`
		Meta            struct {
			Version    string     `json:"io.modelcontextprotocol/protocolVersion"`
			ClientInfo clientInfo `json:"io.modelcontextprotocol/clientInfo"`
		} `json:"_meta"`
	} `json:"params"`
}

func (call *rpcRequest) workBuddyProbe() bool {
	const prefix = "workbuddy-mcp-probe:"
	return strings.HasPrefix(call.Params.ClientInfo.Name, prefix) || strings.HasPrefix(call.Params.Meta.ClientInfo.Name, prefix)
}

// Koko is stateless and returns one JSON response per call. Serialize requests
// so that initialization and notifications cannot overtake each other.
func bridge(ctx context.Context, client *http.Client, endpoint string, in io.Reader, out io.Writer, login func(context.Context, bool) error) error {
	ctx, cancel := context.WithCancel(ctx)
	var auth sync.WaitGroup
	defer auth.Wait()
	defer cancel()
	if closer, ok := in.(io.Closer); ok {
		context.AfterFunc(ctx, func() { _ = closer.Close() })
	}
	// Read independently so login completion can invalidate the catalog
	// even while the client is idle. Only this loop writes to stdout.
	lines := make(chan []byte)
	scanner := bufio.NewScanner(in)
	scanner.Buffer(nil, (512<<10)+2)
	go func() {
		defer close(lines)
		for scanner.Scan() {
			select {
			case lines <- bytes.Clone(scanner.Bytes()):
			case <-ctx.Done():
				return
			}
		}
	}()
	var version string
	var ready <-chan error
	var probe, listed bool
	var waiting []byte
	var deadline <-chan time.Time
	catalogWait := 500 * time.Millisecond
	for {
		var line []byte
		var incoming bool
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-ready:
			if err != nil {
				return err
			}
			ready = nil
			if listed {
				if _, err := fmt.Fprintln(out, `{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}`); err != nil {
					return err
				}
			}
			if waiting == nil {
				continue
			}
			line, waiting, deadline = waiting, nil, nil
		case <-deadline:
			line, waiting, deadline = waiting, nil, nil
		case data, ok := <-lines:
			if !ok {
				return scanner.Err()
			}
			line = bytes.TrimSpace(data)
			incoming = true
		}
		if len(line) == 0 {
			continue
		}
		var call rpcRequest
		if json.Unmarshal(line, &call) != nil || call.JSONRPC != "2.0" || call.Method == "" {
			return errors.New("invalid MCP request on stdin")
		}
		if login != nil {
			// Codex uses the same client name for one-off probes and sessions.
			probe = call.workBuddyProbe()
			detach := probe || call.Params.ClientInfo.Name == codexClient || call.Params.Meta.ClientInfo.Name == codexClient
			start := login
			login = nil
			result := make(chan error, 1)
			ready = result
			auth.Go(func() { result <- start(ctx, detach) })
		}
		// Codex can cache an empty initial catalog even after a change
		// notification. Give discovery and listing separate, bounded waits.
		// Keep reading stdin so disconnects and tool calls are handled promptly.
		if ready != nil && incoming && waiting == nil && call.ID != nil && !listed {
			var wait time.Duration
			switch call.Method {
			case "initialize", "server/discover":
				wait, catalogWait = call.startupWait()
			case "tools/list":
				wait = catalogWait
				if call.Params.Meta.ClientInfo.Name == codexClient || call.workBuddyProbe() {
					_, wait = call.startupWait()
				}
			}
			if wait > 0 {
				waiting, deadline = line, time.After(wait)
				continue
			}
		}
		var body []byte
		var err error
		probeTimeout := ready != nil && probe && call.Method == "tools/list"
		switch {
		case probeTimeout:
			// A successful empty list would be cached across reconnects.
			err = errors.New("Finish JumpServer authorization in your browser, then reconnect WorkBuddy")
		case ready != nil:
			if call.ID == nil {
				continue
			}
			listed = listed || call.Method == "tools/list"
			body, err = call.pendingResponse()
		default:
			body, err = call.post(ctx, client, endpoint, version, line)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if call.ID == nil {
			// Notifications never carry a JSON-RPC response.
			continue
		}
		if err != nil {
			// A failed transport does not establish whether a tool ran. Never retry it.
			body, _ = json.Marshal(map[string]any{
				"jsonrpc": "2.0", "id": call.ID,
				"error": map[string]any{"code": -32000, "message": err.Error()},
			})
		} else if call.Method == "initialize" {
			var init struct {
				Result struct {
					Version string `json:"protocolVersion"`
				} `json:"result"`
			}
			if err := json.Unmarshal(body, &init); err != nil {
				return errors.New("invalid MCP initialization response")
			}
			version = init.Result.Version
		}
		if _, err := out.Write(append(body, '\n')); err != nil {
			return fmt.Errorf("write MCP response: %w", err)
		}
		if probeTimeout {
			return nil
		}
	}
}

func (call *rpcRequest) startupWait() (handshake, catalog time.Duration) {
	// WorkBuddy allows 30s per request, caches the first list and closes
	// STDIO immediately. It cannot receive a later list_changed notification.
	if call.workBuddyProbe() {
		return 25 * time.Second, 25 * time.Second
	}
	// Codex 0.174 falls back from discovery at 10s and allows 30s for
	// tools/list. Leave room for the authenticated request to reach Koko.
	if call.Params.Meta.ClientInfo.Name == codexClient {
		return 7 * time.Second, 24 * time.Second
	}
	if call.Params.ClientInfo.Name == codexClient {
		return 6 * time.Second, 6 * time.Second
	}
	// Prefer the upstream handshake on a cached login.
	return 500 * time.Millisecond, 0
}

// The local server advertises an empty catalog until consent. Never queue
// tool calls to run after approval, or send an unauthenticated POST.
func (call *rpcRequest) pendingResponse() ([]byte, error) {
	result := map[string]any{}
	info := map[string]string{"name": service, "version": version}
	modern := call.Method == "server/discover" || call.Params.Meta.Version >= "2026-07-28"
	if modern {
		result["resultType"] = "complete"
		result["_meta"] = map[string]any{"io.modelcontextprotocol/serverInfo": info}
	}
	switch call.Method {
	case "initialize", "server/discover":
		result["capabilities"] = map[string]any{
			"tools":        map[string]bool{"listChanged": true},
			"experimental": map[string]any{"codex/tool-catalog-cache": map[string]bool{"cacheable": false}},
		}
		result["instructions"] = "JumpServer tools require browser authorization. Use exact asset and account IDs. Never replay an operation with an unknown outcome."
		if call.Method == "initialize" {
			v := call.Params.ProtocolVersion
			switch v {
			case "2024-11-05", "2025-03-26", "2025-06-18":
			default:
				v = "2025-11-25"
			}
			result["protocolVersion"] = v
			result["serverInfo"] = info
		} else {
			result["supportedVersions"] = []string{"2026-07-28", "2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}
		}
	case "tools/list":
		result["tools"] = []any{}
	case "ping":
	default:
		return nil, errors.New("waiting for JumpServer browser authorization")
	}
	if modern && call.Method != "ping" {
		result["ttlMs"] = 0
		result["cacheScope"] = "private"
	}
	return json.Marshal(map[string]any{"jsonrpc": "2.0", "id": call.ID, "result": result})
}

func (call *rpcRequest) post(ctx context.Context, client *http.Client, endpoint, version string, line []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(line))
	if err != nil {
		return nil, err
	}
	req.GetBody = nil // Never replay a tool invocation on a redirected or retried request.
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if call.Params.Meta.Version != "" {
		version = call.Params.Meta.Version
	}
	if version != "" {
		req.Header.Set("Mcp-Protocol-Version", version)
	}
	if version >= "2026-07-28" {
		req.Header.Set("Mcp-Method", call.Method)
		switch call.Method {
		case "tools/call", "prompts/get":
			req.Header.Set("Mcp-Name", call.Params.Name)
		case "resources/read":
			req.Header.Set("Mcp-Name", call.Params.URI)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("JumpServer MCP request failed: %w", err)
	}
	defer resp.Body.Close()
	if call.ID == nil {
		return nil, nil
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, errors.New("JumpServer rejected the MCP token (HTTP 401); sign in again")
	}
	media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if media != "application/json" || (resp.StatusCode != 200 && resp.StatusCode != 400 && resp.StatusCode != 404) {
		return nil, fmt.Errorf("unexpected JumpServer MCP response (HTTP %d)", resp.StatusCode)
	}
	const maxResponse = 24 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(data) > maxResponse {
		return nil, errors.New("incomplete or oversized JumpServer MCP response")
	}
	// Preserve the original JSON, including large numeric IDs and tool metadata.
	var reply struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  json.RawMessage `json:"result"`
		Error   json.RawMessage `json:"error"`
	}
	if json.Unmarshal(data, &reply) != nil || reply.JSONRPC != "2.0" || !sameID(reply.ID, call.ID) ||
		(reply.Result == nil) == (reply.Error == nil) || (resp.StatusCode != 200 && reply.Error == nil) {
		return nil, fmt.Errorf("invalid JumpServer MCP response (HTTP %d)", resp.StatusCode)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, data); err != nil {
		return nil, err
	}
	return compact.Bytes(), nil
}

func sameID(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return true
	}
	// A server may use different escape sequences for the same string ID.
	var x, y string
	return len(a) > 0 && len(b) > 0 && a[0] == '"' && b[0] == '"' &&
		json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && x == y
}
