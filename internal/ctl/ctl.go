// Package ctl defines the JSON-lines protocol spoken over the control socket.
package ctl

import (
	"encoding/json"
	"fmt"
	"net"
	"time"
)

type Request struct {
	Cmd    string `json:"cmd"`              // status|sync|pause|resume|renew|reload|ping
	Target string `json:"target,omitempty"` // account or account/folder
	Wait   bool   `json:"wait,omitempty"`   // sync: block until finished
}

type Status struct {
	Account    string    `json:"account"`
	State      string    `json:"state"` // idle|syncing|paused|error|needs-reauth
	Paused     bool      `json:"paused"`
	LastSync   time.Time `json:"last_sync,omitzero"`
	LastResult string    `json:"last_result,omitempty"`
	LastError  string    `json:"last_error,omitempty"`
	NextSync   time.Time `json:"next_sync,omitzero"`
	Watching   []string  `json:"watching,omitempty"`
}

type Response struct {
	OK     bool     `json:"ok"`
	Error  string   `json:"error,omitempty"`
	Msg    string   `json:"msg,omitempty"`
	Status []Status `json:"status,omitempty"`
}

// Call sends one request and waits for the response.
func Call(socket string, req Request, timeout time.Duration) (*Response, error) {
	conn, err := net.DialTimeout("unix", socket, 3*time.Second)
	if err != nil {
		return nil, fmt.Errorf("connect %s (is the daemon running?): %w", socket, err)
	}
	defer conn.Close()
	if timeout > 0 {
		_ = conn.SetDeadline(time.Now().Add(timeout))
	}
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return nil, err
	}
	var resp Response
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return nil, err
	}
	return &resp, nil
}
