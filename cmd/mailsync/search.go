package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"mime"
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
	"github.com/drselump14/mailsync/internal/embed"
	"github.com/drselump14/mailsync/internal/embedclient"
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

// loadEmbedder returns the embedder for search queries (embedd, else the
// local model), or nil when semantic search is off or unavailable.
func loadEmbedder(cfg *config.Config) (embedclient.Embedder, error) {
	return embedclient.ForQuery(cfg)
}

// useContexts makes searches of x read the notes on mail, if there are
// any. They only add results, so a damaged file just means going without.
func useContexts(cfg *config.Config, x *index.Index) {
	c, err := index.OpenContexts(cfg.Index.Contexts)
	if err != nil {
		isearchLog(cfg, "contexts off: %v", err)
		return
	}
	x.Contexts = c
}

// embedPending computes missing vectors, with terminal progress.
func embedPending(ctx context.Context, cfg *config.Config, x *index.Index) error {
	m, err := embedclient.ForIndexing(cfg)
	if errors.Is(err, embedclient.ErrUnavailable) {
		fmt.Fprintln(os.Stderr, "semantic:", err, "- vectors not updated")
		return nil
	}
	if err != nil || m == nil {
		return err
	}
	defer m.Close()
	if v := x.VecVersion(); v != "" && v != m.Version() {
		fmt.Fprintf(os.Stderr, "semantic: embedder changed (%s -> %s), re-embedding all mail\n", v, m.Version())
	}
	last := time.Now()
	n, err := x.EmbedPending(ctx, m, func(done, total int) {
		if time.Since(last) > time.Second || done == total {
			fmt.Fprintf(os.Stderr, "\rembedding %d/%d", done, total)
			last = time.Now()
		}
	})
	if n > 0 {
		fmt.Fprintln(os.Stderr)
		fmt.Printf("semantic: %d message(s) embedded\n", n)
	}
	return err
}

// indexCmd: mailsync index [update|status|rebuild|model]
func indexCmd(ctx context.Context, cfgPath string, args []string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	sub := "update"
	if len(args) > 0 {
		sub = args[0]
	}
	if sub == "model" {
		fmt.Printf("downloading %s (pinned, checksum-verified) to %s\n", embed.DefaultRepo, cfg.Index.Model)
		last := time.Now()
		err := embed.Fetch(ctx, cfg.Index.Model, func(file string, done, total int64) {
			if time.Since(last) > 500*time.Millisecond || done == total {
				fmt.Fprintf(os.Stderr, "\r%s %.0f/%.0f MB", file, float64(done)/1e6, float64(total)/1e6)
				last = time.Now()
			}
		})
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return err
		}
		fmt.Println("model installed; run `mailsync index` (or let the daemon) embed your mail")
		return nil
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
		return embedPending(ctx, cfg, x)
	case "status":
		n, err := x.Count()
		if err != nil {
			return err
		}
		switch {
		case !cfg.Index.SemanticOn():
			fmt.Println("semantic search: off (index.semantic: false)")
		case cfg.Index.Embedd == "" && !embed.Installed(cfg.Index.Model):
			fmt.Println("semantic search: model not installed (mailsync index model)")
		default:
			nv, _ := x.VecCount()
			fmt.Printf("semantic search: on, %d/%d messages embedded\n", nv, n)
			stored := x.VecVersion()
			if cfg.Index.Embedd != "" {
				cur := "not running"
				if c, err := embedclient.Dial(cfg.Index.Embedd); err == nil {
					cur = c.Version()
					c.Close()
				}
				fmt.Printf("  embedd %s: %s\n", cfg.Index.Embedd, cur)
				if cur != "not running" && stored != "" && stored != cur {
					fmt.Println("  vectors are from another version; the next index pass re-embeds them")
				}
			}
			if stored != "" {
				fmt.Printf("  vectors: %s\n", stored)
			}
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
	return fmt.Errorf("usage: mailsync index [update|status|rebuild|model]")
}

const searchHelp = `query syntax:
  words            all must match (any substring, any language)
  "a phrase"       exact text      -word   exclude      a OR b   either
  from: to: subject: body:         restrict a term to a field
  account:NAME folder:NAME         is:unread|read|flagged|replied|draft
  after:YYYY-MM-DD before:YYYY-MM-DD   when it was sent
  event:YYYY-MM-DD[..YYYY-MM-DD]       invitations to events on those days, soonest first`

// searchCmd: mailsync search [--limit N] [--maildir DIR] [--prompt] query...
func searchCmd(ctx context.Context, cfgPath string, args []string) error {
	fs := flag.NewFlagSet("search", flag.ContinueOnError)
	limit := fs.Int("limit", 50, "max results (0 = all)")
	mdir := fs.String("maildir", "", "write results as a maildir of symlinks (for neomutt/mutt)")
	prompt := fs.Bool("prompt", false, "read the query from the terminal")
	mode := fs.String("mode", "hybrid", "hybrid (keywords + meaning, local model) or keyword")
	interactive := fs.Bool("i", false, "interactive (vim-style query line, live results + preview; a kitty overlay when run inside kitty)")
	pane := fs.String("pane", "overlay", "with -i in kitty: overlay (on top of neomutt), vsplit, hsplit or none")
	inner := fs.Bool("inner", false, "internal: run the interactive UI here")
	fromMutt := fs.Bool("mutt", false, "with -i: called from a neomutt macro (normally detected)")
	sortBy := fs.String("sort", "relevance", "relevance or date (newest first)")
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
	if *interactive {
		dir := *mdir
		if dir == "" {
			dir = stateFile(cfg, "search-results")
		}
		return isearch(ctx, cfg, cfgPath, isearchOpts{maildir: dir, pane: *pane, query: query, inner: *inner, fromMutt: *fromMutt})
	}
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
	switch *sortBy {
	case "relevance":
	case "date", "newest":
		x.NewestFirst = true
	default:
		return fmt.Errorf("--sort: relevance or date")
	}
	switch *mode {
	case "hybrid":
		m, err := loadEmbedder(cfg)
		if err != nil {
			return err
		}
		if m != nil {
			defer m.Close()
			x.Embedder = m
		}
		useContexts(cfg, x)
	case "keyword":
	default:
		return fmt.Errorf("--mode: hybrid or keyword")
	}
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
		if r.Semantic {
			r.Snippet = "≈ " + r.Snippet
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.When().Format("2006-01-02"), r.Account, clip(fromName(r.From), 22), clip(r.Title(), 60), clip(r.Snippet, 70))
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
		s = strings.Trim(s[:i], `"`)
	}
	if strings.Contains(s, "=?") { // a quoted encoded word, left by the parser
		if d, err := new(mime.WordDecoder).DecodeHeader(s); err == nil {
			return d
		}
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
		for _, k := range views.Kinds(cfg) {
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
