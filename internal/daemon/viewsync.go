package daemon

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/drselump14/mailsync/internal/archive"
	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/views"
)

var viewsEvery = time.Second

// NewViewsEngine wires the views engine to archiving and (optionally) a
// sync trigger.
func NewViewsEngine(cfg *config.Config, d *Daemon, changed func(string, []string)) *views.Engine {
	return &views.Engine{
		Cfg:         cfg,
		Root:        cfg.Views.Root,
		StatePath:   filepath.Join(filepath.Dir(cfg.Index.Path), "views.json"),
		SendersPath: filepath.Join(filepath.Dir(cfg.Index.Path), "senders.json"),
		Log:         d.log.With("component", "views"),
		Archive: func(a *config.Account, path string) error {
			_, err := archive.ArchiveFile(cfg, a, path)
			return err
		},
		Changed: changed,
	}
}

// watchDirs: the folders whose changes require a reconcile.
func watchDirs(cfg *config.Config) []string {
	var dirs []string
	for _, k := range views.Kinds(cfg) {
		dirs = append(dirs, views.Dir(cfg.Views.Root, k))
	}
	for i := range cfg.Accounts {
		a := &cfg.Accounts[i]
		lay := cfg.General.Layout(a)
		for _, r := range []string{"INBOX", "[Gmail]/Starred", "[Gmail]/Sent Mail", "Sent Messages", "Sent", a.ArchiveFolder} {
			dirs = append(dirs, lay.MaildirPath(lay.Resolve(r, '/')))
		}
	}
	var out []string
	for _, d := range dirs {
		out = append(out, filepath.Join(d, "cur"), filepath.Join(d, "new"))
	}
	return out
}

func signature(dirs []string) string {
	b := make([]byte, 0, len(dirs)*8)
	for _, d := range dirs {
		if fi, err := os.Stat(d); err == nil {
			b = fi.ModTime().AppendFormat(b, time.RFC3339Nano)
		}
		b = append(b, '|')
	}
	return string(b)
}

// watchViews reconciles views whenever a view or source folder changes.
// workers is a startup snapshot (see watchArchiveTag for why).
func (d *Daemon) watchViews(ctx context.Context, cfg *config.Config, workers map[string]*worker) {
	eng := NewViewsEngine(cfg, d, func(acct string, folders []string) {
		if w := workers[acct]; w != nil {
			select {
			case w.reqs <- syncReq{folders: folders}:
			default:
			}
		}
	})
	dirs := append(watchDirs(cfg), eng.SendersPath) // overrides changed: reclassify
	last := ""
	t := time.NewTicker(viewsEvery)
	defer t.Stop()
	for {
		sig := signature(dirs)
		if sig != last {
			st, err := eng.Reconcile()
			if err != nil {
				d.log.Warn("views reconcile", "err", err)
			} else if st.Any() {
				d.log.Info("views updated", "stats", st.String())
			}
			last = signature(dirs) // include our own changes
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
