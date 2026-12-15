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
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  struct {
		Name string `json:"name"`
		URI  string `json:"uri"`
		Meta struct {
			Version string `json:"io.modelcontextprotocol/protocolVersion"`
		} `json:"_meta"`
	} `json:"params"`
}

// Koko is stateless and returns one JSON response per call. Serialize requests
// so that initialization and notifications cannot overtake each other.
func bridge(ctx context.Context, client *http.Client, endpoint string, in io.Reader, out io.Writer) error {
	if closer, ok := in.(io.Closer); ok {
		stop := context.AfterFunc(ctx, func() { _ = closer.Close() })
		defer stop()
	}
	var version string
	scanner := bufio.NewScanner(in)
	scanner.Buffer(nil, (512<<10)+2) // Koko's POST limit plus CRLF.
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var call rpcRequest
		if json.Unmarshal(line, &call) != nil || call.JSONRPC != "2.0" || call.Method == "" {
			return errors.New("invalid MCP request on stdin")
		}
		body, err := call.post(ctx, client, endpoint, version, line)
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
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return scanner.Err()
}

func (call *rpcRequest) post(ctx context.Context, client *http.Client, endpoint, version string, line []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bytes.Clone(line)))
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
