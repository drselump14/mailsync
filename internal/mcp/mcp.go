// Package mcp is a small Model Context Protocol server over stdio: JSON-RPC
// 2.0, one message a line, tools only.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
)

// versions are the protocol versions spoken, newest first.
var versions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

// Tool is one tool an AI can call.
type Tool struct {
	Name        string         `json:"name"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations,omitempty"`
	// Call does it. The result is given as JSON; an error as its text.
	Call func(ctx context.Context, args json.RawMessage) (any, error) `json:"-"`
}

type Server struct {
	Name, Version string
	Instructions  string
	Tools         []Tool
}

type request struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// Serve answers requests from r on w, one at a time, until r ends.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	in := bufio.NewReader(r)
	enc := json.NewEncoder(w) // a line each
	enc.SetEscapeHTML(false)
	for ctx.Err() == nil {
		line, err := in.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 {
			if resp := s.handle(ctx, line); resp != nil {
				if err := enc.Encode(resp); err != nil {
					return err
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) handle(ctx context.Context, line []byte) *response {
	var q request
	if err := json.Unmarshal(line, &q); err != nil {
		return &response{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error"}}
	}
	if len(q.ID) == 0 || q.Method == "" {
		return nil // a notification, or an answer to nothing we asked
	}
	res, e := s.call(ctx, q)
	return &response{JSONRPC: "2.0", ID: q.ID, Result: res, Error: e}
}

func (s *Server) call(ctx context.Context, q request) (any, *rpcError) {
	switch q.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(q.Params, &p)
		if !slices.Contains(versions, p.ProtocolVersion) {
			p.ProtocolVersion = versions[0]
		}
		return map[string]any{"protocolVersion": p.ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]string{"name": s.Name, "version": s.Version}, "instructions": s.Instructions}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": s.Tools}, nil
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(q.Params, &p); err != nil {
			return nil, &rpcError{-32602, "bad params"}
		}
		i := slices.IndexFunc(s.Tools, func(t Tool) bool { return t.Name == p.Name })
		if i < 0 {
			return nil, &rpcError{-32602, "unknown tool"}
		}
		if len(p.Arguments) == 0 || string(p.Arguments) == "null" {
			p.Arguments = json.RawMessage("{}")
		}
		text, failed := "", false
		if v, err := s.Tools[i].Call(ctx, p.Arguments); err != nil {
			text, failed = err.Error(), true
		} else {
			var b bytes.Buffer
			enc := json.NewEncoder(&b)
			enc.SetEscapeHTML(false)
			if err := enc.Encode(v); err != nil {
				return nil, &rpcError{-32603, "internal error"}
			}
			text = string(bytes.TrimSpace(b.Bytes()))
		}
		return map[string]any{"content": []map[string]string{{"type": "text", "text": text}}, "isError": failed}, nil
	}
	return nil, &rpcError{-32601, "method not found"}
}
