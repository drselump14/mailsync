package daemon

import (
	"context"
	"fmt"
	"os/exec"
	"strings"

	"github.com/drselump14/mailsync/internal/api"
	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/ctl"
)

// startAPI serves the HTTP API for the daemon's lifetime (it survives
// config reloads: handlers read the current config and workers).
func (d *Daemon) startAPI(ctx context.Context, cfg *config.Config) {
	token := ""
	if cfg.API.TokenCmd != "" {
		out, err := exec.CommandContext(ctx, "sh", "-c", cfg.API.TokenCmd).Output()
		if err != nil {
			d.log.Warn("api: token_cmd failed", "err", err)
		}
		token = strings.TrimSpace(string(out))
	}
	if token == "" && !api.Loopback(cfg.API.Listen) {
		d.log.Error("api: refusing to listen on a non-loopback address without a token; run `mailsync api token --generate`",
			"listen", cfg.API.Listen)
		return
	}
	srv := &api.Server{
		Config: func() *config.Config { d.mu.Lock(); defer d.mu.Unlock(); return d.cfg },
		Token:  token,
		CORS:   cfg.API.CORS,
		Log:    d.log.With("component", "api"),
		Status: func() []ctl.Status {
			d.mu.Lock()
			defer d.mu.Unlock()
			var out []ctl.Status
			for _, a := range d.cfg.Accounts {
				if w := d.workers[a.Name]; w != nil {
					out = append(out, w.status())
				}
			}
			return out
		},
		Sync: func(target string) error {
			resp := d.dispatch(ctx, ctl.Request{Cmd: "sync", Target: target})
			if !resp.OK {
				return fmt.Errorf("%s", resp.Error)
			}
			return nil
		},
	}
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		d.log.Info("api listening", "addr", cfg.API.Listen, "auth", token != "")
		if err := srv.Serve(ctx, cfg.API.Listen); err != nil {
			d.log.Error("api stopped", "err", err)
		}
	}()
}
