package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestServe(t *testing.T) {
	s := &Server{Name: "x", Version: "1", Tools: []Tool{{Name: "echo", InputSchema: map[string]any{"type": "object"},
		Call: func(_ context.Context, a json.RawMessage) (any, error) {
			if string(a) == "{}" {
				return nil, errors.New("no args")
			}
			return a, nil
		}}}}
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":"a","method":"tools/list"}`,
		`not json`, ``,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"echo","arguments":{"a":"<b>"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"echo"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"nope"}}`,
		`{"jsonrpc":"2.0","id":5,"method":"resources/list"}`}, "\n")
	var out bytes.Buffer
	if err := s.Serve(context.Background(), strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	for i, want := range []string{`"protocolVersion":"2024-11-05"`, `"id":"a","result":{"tools":[{"name":"echo"`, `-32700`,
		`"text":"{\"a\":\"<b>\"}"`, `"isError":true`, `"unknown tool"`, `-32601`} {
		if len(lines) != 7 || !strings.Contains(lines[i], want) {
			t.Fatalf("line %d: want %s in\n%s", i, want, out.String())
		}
	}
}
