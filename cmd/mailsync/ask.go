package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/drselump14/mailsync/internal/ask"
	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/index"
)

// perSearch is how many results each of the plan's searches contributes
// before merging.
const perSearch = 30

// askCmd: mailsync ask [flags] question...
func askCmd(ctx context.Context, cfgPath string, args []string) error {
	fs := flag.NewFlagSet("ask", flag.ContinueOnError)
	n := fs.Int("n", 15, "messages to list")
	mdir := fs.String("maildir", "", "write the results as a maildir of symlinks (for neomutt/mutt)")
	verbose := fs.Bool("v", false, "show the model's raw reply, each search's hit count and timings")
	model := fs.String("model", "", "model id at the endpoint (default: ask.model, else the endpoint's first model); skips ask.command")
	endpoint := fs.String("endpoint", "", "OpenAI-compatible base URL (default: ask.endpoint); skips ask.command")
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: mailsync ask [flags] question...\n\n"+
			"Finds mail from a question in any language: an LLM turns the question into\n"+
			"keyword searches (it sees only the question and your account names, never mail),\n"+
			"and the index runs them. Prints the messages, best first.\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}
	question := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if question == "" {
		fs.Usage()
		return fmt.Errorf("no question")
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	c := &ask.Client{Endpoint: cfg.Ask.Endpoint, Model: cfg.Ask.Model}
	if *endpoint != "" {
		c.Endpoint = *endpoint
	}
	if *model != "" {
		c.Model = *model
	}
	if c.APIKey, err = keyFrom(ctx, cfg.Ask.APIKeyCmd); err != nil {
		return fmt.Errorf("ask.api_key_cmd: %w", err)
	}
	var llm ask.LLM = c
	label := func() string { return c.Model }
	if cfg.Ask.Command != "" && *endpoint == "" && *model == "" {
		llm = &ask.Command{Cmd: cfg.Ask.Command}
		label = func() string { return cfg.Ask.Command }
	}
	logf := func(format string, a ...any) {
		if *verbose {
			fmt.Fprintf(os.Stderr, format+"\n", a...)
		}
	}

	x, err := index.Open(cfg.Index.Path)
	if err != nil {
		return err
	}
	defer x.Close()
	if m, err := loadEmbedder(cfg); err != nil {
		return err
	} else if m != nil {
		defer m.Close()
		x.Embedder = m
	}

	// 1. Question -> searches.
	t0 := time.Now()
	plan, raw, err := ask.Rewrite(ctx, llm, question, accountNames(cfg))
	if raw != "" {
		logf("model reply: %s", strings.Join(strings.Fields(raw), " "))
	}
	if err != nil {
		if ctx.Err() != nil || strings.Contains(err.Error(), "LLM endpoint") || strings.Contains(err.Error(), "LLM command") {
			return err
		}
		logf("unusable reply (%v); searching the question as typed", err)
		plan = ask.Plan{Queries: []string{question}, Sort: "relevance"}
	}
	logf("searches by %s (%s, %s):", label(), plan.Sort, time.Since(t0).Round(time.Millisecond))

	// 2. Searches -> messages.
	t1 := time.Now()
	var lists [][]index.Result
	for _, q := range plan.Queries {
		rs, err := x.SearchSorted(ctx, q, perSearch, plan.Newest())
		if err != nil {
			logf("  %-44s  error: %v", q, err)
			continue
		}
		logf("  %-44s  %d", q, len(rs))
		lists = append(lists, rs)
	}
	found := ask.Merge(lists, *n, plan.Newest())
	if len(found) == 0 && plan.Queries[0] != question {
		// The model's searches missed: the question itself still gets
		// meaning-based matches.
		if rs, err := x.SearchSorted(ctx, question, *n, false); err == nil {
			logf("  %-44s  %d (fallback: the question as typed)", question, len(rs))
			found = rs
		}
	}
	took := time.Since(t1)
	if *mdir != "" {
		return writeResults(*mdir, found, question, time.Since(t0))
	}
	if len(found) == 0 {
		fmt.Fprintln(os.Stderr, "No mail found.")
		return nil
	}
	if !*verbose {
		fmt.Fprintf(os.Stderr, "searched: %s\n", strings.Join(plan.Queries, "  |  "))
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	for _, r := range found {
		if r.Semantic {
			r.Snippet = "≈ " + r.Snippet
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.Date.Format("2006-01-02"), r.Account, clip(fromName(r.From), 22), clip(r.Subject, 60), clip(r.Snippet, 60))
	}
	tw.Flush()
	logf("%d message(s); search %s, total %s", len(found), took.Round(time.Millisecond), time.Since(t0).Round(time.Millisecond))
	return nil
}

// keyFrom runs a *_key_cmd and returns its trimmed output; "" = no key.
func keyFrom(ctx context.Context, cmd string) (string, error) {
	if strings.TrimSpace(cmd) == "" {
		return "", nil
	}
	out, err := exec.CommandContext(ctx, "sh", "-c", cmd).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func accountNames(cfg *config.Config) []string {
	var names []string
	for _, a := range cfg.Accounts {
		names = append(names, a.Name)
	}
	return names
}
