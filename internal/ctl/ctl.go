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
	Since  uint64 `json:"since,omitempty"`  // events: return events with Seq > Since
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
	// Live progress while State == "syncing".
	Progress *Progress `json:"progress,omitempty"`
	Started  time.Time `json:"started,omitzero"`
}

// Progress mirrors syncer.Progress on the wire.
type Progress struct {
	Phase       string `json:"phase"`
	Mode        string `json:"mode,omitempty"`
	Folder      string `json:"folder,omitempty"`
	FolderIndex int    `json:"folder_index,omitempty"`
	FolderCount int    `json:"folder_count,omitempty"`
	Done        int    `json:"done,omitempty"`
	Total       int    `json:"total,omitempty"`
}

// Event is one daemon log line (level >= INFO), for `ctl events` / the TUI.
type Event struct {
	Seq     uint64    `json:"seq"`
	Time    time.Time `json:"time"`
	Level   string    `json:"level"`
	Account string    `json:"account,omitempty"`
	Msg     string    `json:"msg"`
}

type Response struct {
	OK     bool     `json:"ok"`
	Error  string   `json:"error,omitempty"`
	Msg    string   `json:"msg,omitempty"`
	Status []Status `json:"status,omitempty"`
	Events []Event  `json:"events,omitempty"`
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
