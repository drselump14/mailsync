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
	llm, label, err := askLLM(ctx, cfg, *endpoint, *model)
	if err != nil {
		return err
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
	useContexts(cfg, x)

	t0 := time.Now()
	f, err := ask.Find(ctx, llm, x, question, accountNames(cfg), *n, time.Now())
	if f.Raw != "" {
		logf("model reply: %s", strings.Join(strings.Fields(f.Raw), " "))
	}
	if err != nil {
		return err
	}
	logf("searches by %s (%s, %s):", label, f.Plan.Sort, f.LLMTook.Round(time.Millisecond))
	for i, q := range f.Searches {
		if f.Hits[i] < 0 {
			logf("  %-56s  error", q)
		} else {
			logf("  %-56s  %6d matches  weight %.1f", q, f.Hits[i], f.Weights[i])
		}
	}
	logf("  %-56s  %6d", "(only their notes match)", f.About)
	logf("  %-56s  %6d", "(similar in meaning)", f.Similar)
	if f.Fallback {
		logf("  (unusable reply: searched the question as typed)")
	}
	found := f.Results
	if *mdir != "" {
		return writeResults(*mdir, found, question, time.Since(t0))
	}
	if len(found) == 0 {
		fmt.Fprintln(os.Stderr, "No mail found.")
		return nil
	}
	if !*verbose {
		fmt.Fprintf(os.Stderr, "searched: %s\n", strings.Join(f.Searches, "  |  "))
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	for i, r := range found {
		if i == f.Core && i > 0 {
			tw.Flush()
			fmt.Println("── weaker matches ──")
		}
		if r.Semantic {
			r.Snippet = "≈ " + r.Snippet
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.When().Format("2006-01-02"), r.Account, clip(fromName(r.From), 22), clip(r.Title(), 60), clip(r.Snippet, 60))
	}
	tw.Flush()
	logf("%d message(s), %d best; total %s", len(found), f.Core, time.Since(t0).Round(time.Millisecond))
	return nil
}

// askLLM is the LLM that writes the searches: ask.command, or the
// OpenAI-compatible endpoint (always, when endpoint or model is given).
// label names it for logs.
func askLLM(ctx context.Context, cfg *config.Config, endpoint, model string) (llm ask.LLM, label string, err error) {
	if cfg.Ask.Command != "" && endpoint == "" && model == "" {
		return &ask.Command{Cmd: cfg.Ask.Command}, cfg.Ask.Command, nil
	}
	ep, mdl := cfg.Ask.Endpoint, cfg.Ask.Model
	if endpoint != "" {
		ep = endpoint
	}
	if model != "" {
		mdl = model
	}
	key, err := keyFrom(ctx, cfg.Ask.APIKeyCmd)
	if err != nil {
		return nil, "", fmt.Errorf("ask.api_key_cmd: %w", err)
	}
	if ask.IsGeminiEndpoint(ep) {
		c := &ask.GeminiClient{Endpoint: ep, Model: mdl, APIKey: key}
		_ = c.ResolveModel(ctx)
		return c, c.Model, nil
	}
	c := &ask.Client{Endpoint: ep, Model: mdl, APIKey: key}
	label = c.Model
	if label == "" {
		label = c.Endpoint
	}
	return c, label, nil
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
