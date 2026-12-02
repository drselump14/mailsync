package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"crypto/rand"
	"encoding/base64"
	"log/slog"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/daemon"
	"github.com/drselump14/mailsync/internal/index"
	"github.com/drselump14/mailsync/internal/secret"
	"github.com/drselump14/mailsync/internal/views"
)

func indexSources(cfg *config.Config) []index.Source {
	var out []index.Source
	for _, a := range cfg.Accounts {
		out = append(out, index.Source{Account: a.Name, Root: a.Maildir})
	}
	return out
}

// indexCmd: mailsync index [update|status|rebuild]
func indexCmd(ctx context.Context, cfgPath string, args []string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	sub := "update"
	if len(args) > 0 {
		sub = args[0]
	}
	if sub == "rebuild" {
		for _, suf := range []string{"", "-wal", "-shm"} {
			os.Remove(cfg.Index.Path + suf)
		}
		sub = "update"
	}
	x, err := index.Open(cfg.Index.Path)
	if err != nil {
		return err
	}
	defer x.Close()
	switch sub {
	case "update":
		last := time.Now()
		st, err := x.Update(ctx, indexSources(cfg), func(done, total int) {
			if time.Since(last) > time.Second || done == total {
				fmt.Fprintf(os.Stderr, "\rindexing %d/%d", done, total)
				last = time.Now()
			}
		})
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return err
		}
		if st.Added > 1000 {
			_ = x.Optimize()
		}
		fmt.Println("index:", st)
		return nil
	case "status":
		n, err := x.Count()
		if err != nil {
			return err
		}
		var size int64
		for _, suf := range []string{"", "-wal"} {
			if fi, err := os.Stat(cfg.Index.Path + suf); err == nil {
				size += fi.Size()
			}
		}
		fmt.Printf("%s: %d messages, %.1f MB\n", cfg.Index.Path, n, float64(size)/1e6)
		return nil
	}
	return fmt.Errorf("usage: mailsync index [update|status|rebuild]")
}

const searchHelp = `query syntax:
  words            all must match (any substring, any language)
  "a phrase"       exact text      -word   exclude      a OR b   either
  from: to: subject: body:         restrict a term to a field
  account:NAME folder:NAME         is:unread|read|flagged|replied|draft
  after:YYYY-MM-DD before:YYYY-MM-DD`

// searchCmd: mailsync search [--limit N] [--maildir DIR] [--prompt] query...
func searchCmd(ctx context.Context, cfgPath string, args []string) error {
	fs := flag.NewFlagSet("search", flag.ContinueOnError)
	limit := fs.Int("limit", 50, "max results (0 = all)")
	mdir := fs.String("maildir", "", "write results as a maildir of symlinks (for neomutt/mutt)")
	prompt := fs.Bool("prompt", false, "read the query from the terminal")
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: mailsync search [flags] query...\n")
		fs.PrintDefaults()
		fmt.Fprintln(os.Stderr, searchHelp)
	}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	query := strings.Join(fs.Args(), " ")
	if *prompt {
		tty, err := os.Open("/dev/tty")
		if err != nil {
			return err
		}
		fmt.Fprint(os.Stderr, "search: ")
		line, _ := bufio.NewReader(tty).ReadString('\n')
		tty.Close()
		query = strings.TrimSpace(line)
	}
	if strings.TrimSpace(query) == "" {
		fs.Usage()
		return fmt.Errorf("empty query")
	}
	x, err := index.Open(cfg.Index.Path)
	if err != nil {
		return err
	}
	defer x.Close()
	t0 := time.Now()
	rs, err := x.Search(ctx, query, *limit)
	if err != nil {
		return err
	}
	took := time.Since(t0)
	if *mdir != "" {
		return writeResults(*mdir, rs, query, took)
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	for _, r := range rs {
		fmt.Fprintf(tw, "%s\\t%s\\t%s\\t%s\\t%s\n", r.Date.Format("2006-01-02"), r.Account, clip(fromName(r.From), 22), clip(r.Subject, 60), clip(r.Snippet, 70))
	}
	tw.Flush()
	fmt.Fprintf(os.Stderr, "%d result(s) in %s\n", len(rs), took.Round(time.Microsecond))
	return nil
}

// writeResults replaces dir with a maildir of symlinks to the results.
func writeResults(dir string, rs []index.Result, query string, took time.Duration) error {
	dir, _ = filepath.Abs(dir)
	for _, sub := range []string{"cur", "new", "tmp"} {
		p := filepath.Join(dir, sub)
		os.MkdirAll(p, 0o700)
		ents, _ := os.ReadDir(p)
		for _, e := range ents {
			if e.Type()&os.ModeSymlink != 0 {
				os.Remove(filepath.Join(p, e.Name()))
			}
		}
	}
	for _, r := range rs {
		sub := "cur"
		if filepath.Base(filepath.Dir(r.Path)) == "new" {
			sub = "new"
		}
		_ = os.Symlink(r.Path, filepath.Join(dir, sub, filepath.Base(r.Path)))
	}
	fmt.Fprintf(os.Stderr, "%d result(s) for %q in %s\n", len(rs), query, took.Round(time.Microsecond))
	return nil
}

func fromName(s string) string {
	if i := strings.Index(s, " <"); i > 0 {
		return strings.Trim(s[:i], `"`)
	}
	return s
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// viewsCmd: mailsync views [sync|status]
func viewsCmd(cfgPath string, args []string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	sub := "sync"
	if len(args) > 0 {
		sub = args[0]
	}
	switch sub {
	case "sync":
		eng := daemon.NewViewsEngine(cfg, daemon.New(cfgPath, slog.Default()), nil)
		st, err := eng.Reconcile()
		fmt.Println("views:", st)
		return err
	case "status":
		for _, k := range views.All {
			dir := views.Dir(cfg.Views.Root, k)
			n, unread := 0, 0
			for _, sub := range []string{"new", "cur"} {
				ents, _ := os.ReadDir(filepath.Join(dir, sub))
				for _, e := range ents {
					n++
					if _, f, _ := strings.Cut(e.Name(), ":2,"); !strings.Contains(f, "S") {
						unread++
					}
				}
			}
			fmt.Printf("@%-8s %5d messages, %4d unread   %s\n", k, n, unread, dir)
		}
		return nil
	}
	return fmt.Errorf("usage: mailsync views [sync|status]")
}

// addressCmd: mailsync address <query>   (neomutt/mutt query_command format)
func addressCmd(ctx context.Context, cfgPath string, args []string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	x, err := index.Open(cfg.Index.Path)
	if err != nil {
		return err
	}
	defer x.Close()
	as, err := x.Addresses(ctx, strings.Join(args, " "), 30)
	if err != nil {
		return err
	}
	fmt.Printf("%d address(es) from the mailsync index\n", len(as))
	for _, a := range as {
		fmt.Printf("%s\t%s\t%d messages\n", a.Email, a.Name, a.Count)
	}
	return nil
}

// apiCmd: mailsync api token [--generate]
func apiCmd(args []string) error {
	if len(args) == 0 || args[0] != "token" {
		return fmt.Errorf("usage: mailsync api token [--generate]")
	}
	if len(args) > 1 && args[1] == "--generate" {
		b := make([]byte, 24)
		if _, err := rand.Read(b); err != nil {
			return err
		}
		tok := base64.RawURLEncoding.EncodeToString(b)
		if err := secret.Set("api:token", "mailsync API token", tok); err != nil {
			return err
		}
		fmt.Println("generated a new API token and stored it in the keychain (api:token).")
		fmt.Println("show it with `mailsync api token`; restart the daemon to use it.")
		return nil
	}
	tok, err := secret.Get("api:token")
	if err != nil {
		return fmt.Errorf("no API token stored; create one with `mailsync api token --generate`")
	}
	fmt.Println(tok)
	return nil
}
