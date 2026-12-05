package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/drselump14/mailsync/internal/ask"
	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/index"
	"github.com/drselump14/mailsync/internal/msginfo"
)

// perSearch is how many results each of the plan's searches contributes
// before merging.
const perSearch = 30

// askCmd: mailsync ask [flags] question...
func askCmd(ctx context.Context, cfgPath string, args []string) error {
	fs := flag.NewFlagSet("ask", flag.ContinueOnError)
	n := fs.Int("n", 8, "messages given to the model")
	bodyBytes := fs.Int("body", 2000, "bytes of each message body given to the model")
	verbose := fs.Bool("v", false, "show the searches, the messages found and timings")
	model := fs.String("model", "", "model id (default: ask.model, else the endpoint's first model)")
	endpoint := fs.String("endpoint", "", "OpenAI-compatible base URL (default: ask.endpoint)")
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: mailsync ask [flags] question...\n\n"+
			"Answers a question from your mail with a local LLM: it turns the question into\n"+
			"searches, runs them on the index, and answers from the messages found, citing them.\n\n")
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
	plan, err := ask.Rewrite(ctx, c, question)
	if err != nil {
		if ctx.Err() != nil || strings.Contains(err.Error(), "LLM endpoint") {
			return err // no LLM: nothing to answer with either
		}
		logf("rewrite failed (%v); searching the question as typed", err)
		plan = ask.Plan{Queries: []string{question}, Sort: "relevance"}
	}
	logf("model %s · searches (%s, %s):", c.Model, plan.Sort, time.Since(t0).Round(time.Millisecond))

	// 2. Searches -> messages.
	t1 := time.Now()
	var lists [][]index.Result
	for _, q := range plan.Queries {
		rs, err := x.SearchSorted(ctx, q, perSearch, plan.Newest())
		if err != nil {
			logf("  %-40s  error: %v", q, err)
			continue
		}
		logf("  %-40s  %d", q, len(rs))
		lists = append(lists, rs)
	}
	found := ask.Merge(lists, *n, plan.Newest())
	if len(found) == 0 && len(plan.Queries) > 0 && plan.Queries[0] != question {
		// The model's searches missed: the question itself still gets
		// meaning-based matches.
		if rs, err := x.SearchSorted(ctx, question, *n, false); err == nil {
			logf("  %-40s  %d (fallback: the question as typed)", question, len(rs))
			found = rs
		}
	}
	if len(found) == 0 {
		fmt.Println("No mail found for that question.")
		return nil
	}
	docs := make([]ask.Doc, 0, len(found))
	for i, r := range found {
		d := ask.Doc{N: i + 1, Date: r.Date, From: fromName(r.From), Subject: r.Subject, Body: r.Snippet}
		if data, err := os.ReadFile(r.Path); err == nil {
			d.Body = msginfo.Extract(data, *bodyBytes).Body
		}
		docs = append(docs, d)
	}
	logf("%d message(s) in %s", len(docs), time.Since(t1).Round(time.Millisecond))
	if *verbose {
		printSources(found)
		fmt.Fprintln(os.Stderr)
	}

	// 3. Messages -> answer.
	t2 := time.Now()
	text, err := c.Stream(ctx, ask.Prompt(question, time.Now(), docs), 1024, os.Stdout)
	if err != nil {
		return err
	}
	if !strings.HasSuffix(text, "\n") {
		fmt.Println()
	}
	logf("(answered in %s)", time.Since(t2).Round(time.Millisecond))
	if !*verbose {
		fmt.Println()
		printSources(cited(found, text))
	}
	return nil
}

// cited keeps the results the answer refers to as [n]; all of them when it
// cites none.
func cited(rs []index.Result, answer string) []index.Result {
	var out []index.Result
	for i := range rs {
		if strings.Contains(answer, fmt.Sprintf("[%d]", i+1)) {
			out = append(out, rs[i])
		} else {
			out = append(out, index.Result{}) // keep numbering
		}
	}
	for _, r := range out {
		if r.Path != "" {
			return out
		}
	}
	return rs
}

func printSources(rs []index.Result) {
	for i, r := range rs {
		if r.Path == "" {
			continue
		}
		fmt.Fprintf(os.Stderr, "[%d] %s  %-14s  %-22s  %s\n", i+1, r.Date.Format("2006-01-02"), r.Account, clip(fromName(r.From), 22), clip(r.Subject, 60))
	}
}
