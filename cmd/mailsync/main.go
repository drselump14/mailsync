// Command mailsync mirrors IMAP folders into Maildir, offlineimap-style, with
// a long-running daemon controllable over a unix socket and OAuth2 via oama.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"go.yaml.in/yaml/v3"
	"golang.org/x/term"

	"github.com/drselump14/mailsync/internal/archive"
	"github.com/drselump14/mailsync/internal/auth"
	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/ctl"
	"github.com/drselump14/mailsync/internal/daemon"
	"github.com/drselump14/mailsync/internal/hooks"
	"github.com/drselump14/mailsync/internal/imapd"
	"github.com/drselump14/mailsync/internal/layout"
	"github.com/drselump14/mailsync/internal/maildir"
	"github.com/drselump14/mailsync/internal/oauth"
	"github.com/drselump14/mailsync/internal/secret"
	"github.com/drselump14/mailsync/internal/status"
	"github.com/drselump14/mailsync/internal/syncer"
	"github.com/drselump14/mailsync/internal/tui"
)

const usage = `mailsync — IMAP -> Maildir sync

Usage:
  mailsync [-c config] [-v] <command> [args]

Commands:
  daemon                        run in foreground: periodic sync + IDLE + ctl socket
  sync [account[/folder]...]    one-shot sync without the daemon
  progress                      live view of the daemon: sync progress, events
  ctl status [account]          daemon status
  ctl events                    recent daemon events
  ctl sync [-w] [account[/folder]]
                                trigger sync now (-w: wait for result)
  ctl pause|resume [account]    pause/resume syncing
  ctl renew [account]           force oama token renewal, then sync
  ctl reload                    re-read config file
  act STEP <msgid>              do a step on an Inbox mail as tui would: accept (the
                                summary's suggestion), archive, todo, read, unsubscribe, spam, event
  archive [--id <msgid>]        archive message(s) piped from the mail client
                                (Gmail: drop INBOX label; else move to archive_folder)
  rules test [FILE...]          show which on_new_mail rules match (stdin: piped message)
  plugin otp [--no-clipboard] [--no-notify]
                                built-in plugin: copy + notify a one-time code
  plugin event [--window TYPE] [--title T] [--calendar C] [--yes]
                                built-in plugin: qkal's add screen in a kitty window, filled in
  mcp                           MCP server (stdio) for an AI: unread mail without private
                                details, archive, events and mail you confirm
  auth <account>                authorize the account's OAuth2 (opens browser)
  oauth <cmd> ...               built-in oama: access|renew|show|authorize|printenv|template
  imapd check <account>         ask the Elixir IMAP service (imapd/) if the account works
  imapd accounts | credential <account> [--renew]
                                for the Elixir IMAP service (imapd/): JSON on stdout;
                                credential prints a secret
  token <account>               check that a token can be obtained (not printed)
  search [flags] query...       full-text search (see mailsync search -h; -i = interactive)
  show [--highlight q] FILE     print a message readably
  read [-n] [-y] query...       mark everything a query matches read (e.g. folder:archive)
  tui [-u]                      mail reader: list + message, important first, archive, mark read
  compose [MAILTO|ADDRESS]      write a new mail here; opens mailto: links (kitty, linkroute)
  triage [-a] | important|bulk|forget ADDR|-  INBOX split: important vs bulk (newsletters, notifications)
  newsletters [-i] | unsubscribe ADDR...  senders you can unsubscribe from; unsubscribe (one-click)
  ask [flags] question...       find mail from a question in any language (LLM writes the searches)
  index [update|status|rebuild|model] maintain the search index
  views [sync|status]           cross-account maildir views (@Inbox @Unread @Flagged @Sent)
  address <query>               address completion (mutt/neomutt query_command)
  inbox [--unread] [-i] [--json|--alfred|--count]
                                list INBOX mail across accounts (terminal, widgets, Alfred)
  open <message-id>             open a message in neomutt
  api token [--generate]        show / create the HTTP API token (keychain)
  folders <account>             list server folders with message counts
  plan <account>                read-only: what the next sync would do per folder
  config [show]                 print the effective config (secrets redacted)
  secret set|delete|status ...  store IMAP passwords / OAuth client id+secret in the keychain
  completion zsh                print the zsh completion script
  postsync                      run the post-sync pipeline now (notmuch, commands)
  postsync check                check notmuch + notifier setup
  postsync test-notify          send a test notification
  verify-condstore <acct/folder>
                                read-only: check incremental (CONDSTORE) flag
                                sync gives the same result as a full fetch

Config: ` + "%s" + `
`

func main() {
	cfgPath := flag.String("c", config.DefaultPath(), "config file")
	verbose := flag.Bool("v", false, "debug logging")
	flag.Usage = func() { fmt.Fprintf(os.Stderr, usage, config.DefaultPath()) }
	flag.Parse()

	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	args := flag.Args()
	if len(args) == 0 {
		flag.Usage()
		os.Exit(2)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	var err error
	switch args[0] {
	case "daemon":
		err = daemon.New(*cfgPath, log).Run(ctx)
	case "sync":
		err = oneShot(ctx, *cfgPath, log, args[1:])
	case "ctl":
		err = ctlCmd(*cfgPath, args[1:])
	case "progress":
		var cfg *config.Config
		if cfg, err = config.Load(*cfgPath); err == nil {
			err = tui.Run(cfg.General.Socket)
		}
	case "postsync", "notmuch":
		err = notmuchCmd(ctx, *cfgPath, log, args[1:])
	case "verify-condstore":
		err = verifyCondstore(ctx, *cfgPath, args[1:])
	case "folders":
		err = foldersCmd(ctx, *cfgPath, args[1:])
	case "api":
		err = apiCmd(args[1:])
	case "inbox":
		err = inboxCmd(*cfgPath, args[1:])
	case "open":
		err = openCmd(*cfgPath, args[1:])
	case "address":
		err = addressCmd(ctx, *cfgPath, args[1:])
	case "views":
		err = viewsCmd(*cfgPath, args[1:])
	case "search":
		err = searchCmd(ctx, *cfgPath, args[1:])
	case "ask":
		err = askCmd(ctx, *cfgPath, args[1:])
	case "read":
		err = readCmd(ctx, *cfgPath, args[1:])
	case "tui":
		err = mailCmd(*cfgPath, args[1:])
	case "triage":
		err = triageCmd(ctx, *cfgPath, args[1:])
	case "newsletters":
		err = newslettersCmd(ctx, *cfgPath, args[1:])
	case "show":
		err = showCmd(args[1:])
	case "index":
		err = indexCmd(ctx, *cfgPath, args[1:])
	case "__complete":
		completeCmd(*cfgPath, args[1:])
		return
	case "completion":
		err = completionCmd(args[1:])
	case "secret":
		err = secretCmd(ctx, *cfgPath, args[1:])
	case "config":
		err = configCmd(*cfgPath, args[1:])
	case "plan":
		err = planCmd(ctx, *cfgPath, args[1:])
	case "rules":
		err = rulesCmd(*cfgPath, args[1:])
	case "plugin":
		err = pluginCmd(ctx, *cfgPath, log, args[1:])
	case "mcp":
		err = mcpCmd(ctx, *cfgPath, args[1:])
	case "compose":
		err = composeCmd(ctx, *cfgPath, args[1:])
	case "review":
		err = reviewCmd(ctx, *cfgPath, args[1:])
	case "act":
		err = actCmd(*cfgPath, args[1:])
	case "archive":
		err = archiveCmd(ctx, *cfgPath, log, *verbose, args[1:])
	case "oauth":
		err = oauthCmd(ctx, *cfgPath, args[1:])
	case "auth", "token":
		err = authCmd(ctx, *cfgPath, args[0], args[1:])
	case "imapd":
		err = imapdCmd(ctx, *cfgPath, os.Stdout, args[1:])
	case "help", "-h", "--help":
		flag.Usage()
	default:
		flag.Usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func oneShot(ctx context.Context, cfgPath string, log *slog.Logger, targets []string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	// account -> folders (nil = all)
	plan := map[string][]string{}
	var order []string
	add := func(acct string, folder string) {
		if _, ok := plan[acct]; !ok {
			order = append(order, acct)
			plan[acct] = nil
		}
		if folder != "" {
			plan[acct] = append(plan[acct], folder)
		}
	}
	if len(targets) == 0 {
		for _, a := range cfg.Accounts {
			add(a.Name, "")
		}
	}
	for _, t := range targets {
		name, folder, _ := strings.Cut(t, "/")
		if _, ok := cfg.Account(name); !ok {
			return fmt.Errorf("unknown account %q", name)
		}
		add(name, folder)
	}
	var failed bool
	var changes []hooks.Change
	nm := hooks.New(cfg.Notmuch, cfg.Postsync, cfg.General.StateDir, log.With("hook", "postsync"))
	if err := nm.SetRules(cfg); err != nil {
		return err
	}
	for _, name := range order {
		a, _ := cfg.Account(name)
		s := &syncer.Syncer{Gen: cfg.General, Acct: *a, Log: log.With("account", name)}
		res, err := s.Run(ctx, plan[name])
		if err == nil {
			err = res.Err()
		}
		fmt.Printf("%s: %s\n", name, res.Summary())
		if res.Changed() {
			changes = append(changes, nm.ChangeFrom(name, res))
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
			failed = true
		}
	}
	if nm.Enabled() && len(changes) > 0 {
		if err := nm.Run(ctx, changes); err != nil {
			fmt.Fprintln(os.Stderr, "postsync:", err)
			failed = true
		}
	}
	if failed {
		return fmt.Errorf("some accounts failed")
	}
	return nil
}

// notmuchCmd: `notmuch` runs the hook now; `notmuch check` validates setup.
func notmuchCmd(ctx context.Context, cfgPath string, log *slog.Logger, args []string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	nm := hooks.New(cfg.Notmuch, cfg.Postsync, cfg.General.StateDir, log.With("hook", "postsync"))
	if len(args) > 0 && args[0] == "test-notify" {
		return nm.Note(ctx, hooks.Note{Title: "mailsync", Subtitle: "Test sender", Message: "Test notification — 通知テスト", Group: "mailsync-test", Click: true})
	}
	if !nm.Enabled() {
		return fmt.Errorf("no [notmuch] or [postsync] configured in %s", cfgPath)
	}
	if len(args) > 0 && args[0] == "check" {
		maildirs := map[string]string{}
		for _, a := range cfg.Accounts {
			maildirs[a.Name] = a.Maildir
		}
		warns := nm.Check(ctx, maildirs)
		for _, w := range warns {
			fmt.Println("WARN", w)
		}
		if len(warns) > 0 {
			return fmt.Errorf("%d problem(s)", len(warns))
		}
		fmt.Println("postsync setup ok")
		return nil
	}
	return nm.Run(ctx, []hooks.Change{{Account: "manual"}})
}

func ctlCmd(cfgPath string, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("ctl: missing subcommand")
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	req := ctl.Request{Cmd: args[0]}
	rest := args[1:]
	if req.Cmd == "sync" && len(rest) > 0 && rest[0] == "-w" {
		req.Wait = true
		rest = rest[1:]
	}
	if len(rest) > 0 {
		req.Target = rest[0]
	}
	timeout := 30 * time.Second
	if req.Wait {
		timeout = 0
	}
	resp, err := ctl.Call(cfg.General.Socket, req, timeout)
	if err != nil {
		return err
	}
	if resp.Msg != "" {
		fmt.Println(resp.Msg)
	}
	if len(resp.Status) > 0 {
		printStatus(resp.Status)
	}
	for _, e := range resp.Events {
		fmt.Printf("%s %-5s %-10s %s\n", e.Time.Format("15:04:05"), e.Level, e.Account, e.Msg)
	}
	if !resp.OK {
		return fmt.Errorf("%s", resp.Error)
	}
	return nil
}

func printStatus(sts []ctl.Status) {
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ACCOUNT\tSTATE\tLAST SYNC\tNEXT\tRESULT / ERROR")
	for _, s := range sts {
		last, next := "-", "-"
		if !s.LastSync.IsZero() {
			last = time.Since(s.LastSync).Round(time.Second).String() + " ago"
		}
		if !s.NextSync.IsZero() && !s.Paused {
			if d := time.Until(s.NextSync); d > 0 {
				next = "in " + d.Round(time.Second).String()
			} else {
				next = "now"
			}
		}
		info := s.LastResult
		if s.LastError != "" {
			info = "ERR " + s.LastError
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", s.Account, s.State, last, next, info)
	}
	tw.Flush()
}

func authCmd(ctx context.Context, cfgPath, cmd string, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("%s: need <account>", cmd)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	a, ok := cfg.Account(args[0])
	if !ok {
		return fmt.Errorf("unknown account %q", args[0])
	}
	p := &auth.Provider{Gen: cfg.General, Acct: *a}
	if cmd == "auth" {
		if err := p.Authorize(ctx, os.Stdout); err != nil {
			return err
		}
		// Nudge a running daemon so it picks up the new token right away.
		if _, err := ctl.Call(cfg.General.Socket, ctl.Request{Cmd: "sync", Target: a.Name}, 3*time.Second); err == nil {
			fmt.Println("daemon notified, syncing", a.Name)
		}
		return nil
	}
	if a.Auth != "oauth2" {
		return fmt.Errorf("account %s uses password auth", a.Name)
	}
	tok, err := p.Token(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("%s: token ok (%d chars)\n", a.Name, len(tok))
	return nil
}

func foldersCmd(ctx context.Context, cfgPath string, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("folders: need <account>")
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	a, ok := cfg.Account(args[0])
	if !ok {
		return fmt.Errorf("unknown account %q", args[0])
	}
	c, err := syncer.Connect(ctx, cfg.General, *a)
	if err != nil {
		return err
	}
	defer c.Close()
	list, err := c.List()
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "FOLDER\tMESSAGES\tSYNCED")
	for _, mb := range list {
		n := "-"
		noselect := false
		for _, at := range mb.Attrs {
			if strings.EqualFold(string(at), string(imap.MailboxAttrNoSelect)) {
				noselect = true
			}
		}
		if !noselect {
			if st, err := c.Status(mb.Mailbox); err == nil {
				n = fmt.Sprint(st.NumMessages)
			}
		}
		want := "no"
		if !noselect && a.WantFolder(mb.Mailbox) {
			want = "yes"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", mb.Mailbox, n, want)
	}
	tw.Flush()
	return nil
}

func verifyCondstore(ctx context.Context, cfgPath string, args []string) error {
	if len(args) != 1 || !strings.Contains(args[0], "/") {
		return fmt.Errorf("verify-condstore: need <account>/<folder>")
	}
	name, folder, _ := strings.Cut(args[0], "/")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	a, ok := cfg.Account(name)
	if !ok {
		return fmt.Errorf("unknown account %q", name)
	}
	c, err := syncer.Connect(ctx, cfg.General, *a)
	if err != nil {
		return err
	}
	defer c.Close()
	sel, err := c.Select(folder, true)
	if err != nil {
		return err
	}
	if sel.HighestModSeq == 0 {
		return fmt.Errorf("server does not support CONDSTORE")
	}
	fmt.Printf("%s: %d messages, HIGHESTMODSEQ %d, UIDNEXT %d\n", folder, sel.NumMessages, sel.HighestModSeq, sel.UIDNext)

	t := time.Now()
	full, _, err := syncer.RemoteFlags(c, sel, syncer.ModState{}, nil)
	if err != nil {
		return err
	}
	fmt.Printf("%-34s %6d msgs  %8s\n", "full UID FETCH 1:* FLAGS", len(full), time.Since(t).Round(time.Millisecond))

	cur := syncer.ModState{UIDValidity: sel.UIDValidity, ModSeq: sel.HighestModSeq, UIDNext: uint32(sel.UIDNext), Exists: sel.NumMessages}
	older := cur
	older.ModSeq = sel.HighestModSeq - min(sel.HighestModSeq-1, 50000)
	older.UIDNext-- // force UID SEARCH
	partial := maps.Clone(full)
	n := 0
	for u := range partial {
		if n == 100 {
			break
		}
		delete(partial, u)
		n++
	}
	stale := maps.Clone(full) // status disagrees with server for some msgs, which changed since 'older'
	cases := []struct {
		name string
		prev syncer.ModState
		st   map[uint32]string
	}{
		{"incremental, nothing changed", cur, full},
		{"incremental, older MODSEQ", older, full},
		{"incremental, 100 status rows gone", older, partial},
	}
	_ = stale
	bad := false
	for _, tc := range cases {
		t := time.Now()
		got, mode, err := syncer.RemoteFlags(c, sel, tc.prev, tc.st)
		if err != nil {
			return err
		}
		verdict := "same as full (" + mode + ")"
		if mode == syncer.ModeFull {
			verdict = "fell back to full!"
			bad = true
		} else if !maps.Equal(got, full) {
			verdict = fmt.Sprintf("MISMATCH (%d vs %d)", len(got), len(full))
			bad = true
		}
		fmt.Printf("%-34s %6d msgs  %8s  %s\n", tc.name, len(got), time.Since(t).Round(time.Millisecond), verdict)
	}
	if bad {
		return fmt.Errorf("incremental result differs")
	}
	return nil
}

const oauthUsage = `mailsync oauth — built-in OAuth2 credential manager (oama-compatible)

  mailsync oauth access <email>        print a valid access token (renews if expired)
  mailsync oauth renew <email>         force a token renewal
  mailsync oauth show <email>          show the stored credentials
  mailsync oauth authorize [--device] [--nohint] [--no-open] <service> <email>
                                       authorize via browser (or device code)
  mailsync oauth printenv              show the resolved oama configuration
  mailsync oauth template              print a starter oama config.yaml

Uses the oama config ([general] oama_config, default ~/.config/oama/config.yaml)
and the same token storage as oama, so both tools share credentials.
`

func oauthCmd(ctx context.Context, cfgPath string, args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Print(oauthUsage)
		return nil
	}
	if args[0] == "template" {
		fmt.Print(oauth.Template)
		return nil
	}
	var env *oauth.Env
	var err error
	if cfg, cerr := config.Load(cfgPath); cerr == nil {
		env, err = cfg.General.OAuthEnv()
	} else {
		env, err = oauth.Load("") // standalone use without a mailsync config
	}
	if err != nil {
		return err
	}
	need := func(n int) error {
		if len(args)-1 != n {
			return fmt.Errorf("oauth %s: wrong arguments\n\n%s", args[0], oauthUsage)
		}
		return nil
	}
	switch args[0] {
	case "access":
		if err := need(1); err != nil {
			return err
		}
		tok, err := env.Access(ctx, args[1])
		if err != nil {
			return err
		}
		fmt.Println(tok)
	case "renew":
		if err := need(1); err != nil {
			return err
		}
		exp, err := env.Renew(ctx, args[1])
		if err != nil {
			return err
		}
		fmt.Printf("Obtained new access token for %s - expires at %s.\n", args[1], exp)
	case "show":
		if err := need(1); err != nil {
			return err
		}
		r, err := env.Show(ctx, args[1])
		if err != nil {
			return err
		}
		or := func(p *string, d string) string {
			if p == nil {
				return d
			}
			return *p
		}
		fmt.Printf("email: %s\nservice: %s\nscope: %s\nrefresh_token: %s\naccess_token: %s\ntoken_type: %s\nexp_date: %s\n",
			or(r.Email, args[1]), or(r.Service, "error - missing service"), or(r.Scope, "warning -- missing scope"),
			or(r.RefreshToken, "error - missing refresh_token"), r.AccessToken, r.TokenType, or(r.ExpDate, "error - missing exp_date"))
	case "authorize":
		fs := flag.NewFlagSet("oauth authorize", flag.ContinueOnError)
		device := fs.Bool("device", false, "use the device code flow (RFC 8628)")
		nohint := fs.Bool("nohint", false, "don't pass login_hint")
		noOpen := fs.Bool("no-open", false, "don't open the browser automatically")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 2 {
			return fmt.Errorf("oauth authorize: need <service> <email>\n\n%s", oauthUsage)
		}
		return env.Authorize(ctx, fs.Arg(0), fs.Arg(1), oauth.AuthorizeOpts{Device: *device, NoHint: *nohint, Open: !*noOpen})
	case "printenv":
		out, err := env.Printenv()
		if err != nil {
			return err
		}
		fmt.Print(out)
	default:
		return fmt.Errorf("unknown oauth command %q\n\n%s", args[0], oauthUsage)
	}
	return nil
}

// archiveCmd: `mailsync archive [--id <msgid>]...`; with no --id, reads the
// message(s) from stdin (neomutt: <pipe-message>mailsync archive<enter>).
func archiveCmd(ctx context.Context, cfgPath string, log *slog.Logger, verbose bool, args []string) error {
	fs := flag.NewFlagSet("archive", flag.ContinueOnError)
	var ids multiFlag
	fs.Var(&ids, "id", "Message-ID to archive (repeatable); default: read message(s) from stdin")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		ids = archive.MessageIDs(os.Stdin)
	}
	if len(ids) == 0 {
		return fmt.Errorf("archive: no Message-ID in the piped message (pipe a message in or use --id).\n" +
			"neomutt/mutt with pipe_decode set strips headers: unset it around the pipe, e.g.\n" +
			`  macro index e "<enter-command>unset pipe_decode<enter><pipe-message>mailsync archive<enter><enter-command>set pipe_decode<enter><sync-mailbox>"`)
	}
	type target struct{ acct, folder string }
	syncs := map[target]bool{}
	var errs []string
	for _, id := range ids {
		res, err := archive.Archive(cfg, id)
		if err != nil {
			errs = append(errs, err.Error())
		}
		for _, r := range res {
			if verbose {
				fmt.Printf("%s: %s %s\n", r.Account, id, r.Action)
			}
			for _, f := range r.Folders {
				syncs[target{r.Account, f}] = true
			}
		}
	}
	// Update notmuch now so the client view changes immediately.
	nm := hooks.New(cfg.Notmuch, cfg.Postsync, cfg.General.StateDir, log.With("hook", "postsync"))
	if err := nm.NotmuchNow(ctx); err != nil {
		errs = append(errs, err.Error())
	}
	// Push to the server now (daemon); otherwise the next sync does it.
	for t := range syncs {
		if _, err := ctl.Call(cfg.General.Socket, ctl.Request{Cmd: "sync", Target: t.acct + "/" + t.folder}, 3*time.Second); err != nil && verbose {
			fmt.Fprintln(os.Stderr, "daemon not reachable; the change is pushed on the next sync")
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

// planCmd: read-only pre-flight check of what the first sync would do.
func planCmd(ctx context.Context, cfgPath string, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("plan: need <account>")
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	a, ok := cfg.Account(args[0])
	if !ok {
		return fmt.Errorf("unknown account %q", args[0])
	}
	c, err := syncer.Connect(ctx, cfg.General, *a)
	if err != nil {
		return err
	}
	defer c.Close()
	list, err := c.List()
	if err != nil {
		return err
	}
	lay := cfg.General.Layout(a)
	mapped := map[string]bool{}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "SERVER FOLDER\tLOCAL\tSERVER\tLOCAL MSGS\tSTATUS ROWS\tLOCAL-ONLY\tVERDICT")
	problems := 0
	for _, mb := range list {
		noselect := false
		for _, at := range mb.Attrs {
			if strings.EqualFold(string(at), string(imap.MailboxAttrNoSelect)) || strings.EqualFold(string(at), string(imap.MailboxAttrNonExistent)) {
				noselect = true
			}
		}
		if noselect || !a.WantFolder(mb.Mailbox) {
			continue
		}
		f := lay.Resolve(mb.Mailbox, mb.Delim)
		mapped[f.Local] = true
		st, err := c.Status(mb.Mailbox)
		if err != nil {
			fmt.Fprintf(tw, "%s\t%s\t-\t-\t-\t-\tERROR %v\n", mb.Mailbox, f.Local, err)
			problems++
			continue
		}
		server := int(st.NumMessages)
		dir := lay.MaildirPath(f)
		local, foreign := 0, 0
		_, dirErr := os.Stat(dir)
		if dirErr == nil {
			if idx, err := (maildir.Dir{Path: dir, MD5: f.MD5}).Scan(); err == nil {
				local, foreign = len(idx.UIDs), len(idx.Foreign)
			}
		}
		rows := -1
		if _, err := os.Stat(lay.StatusPath(f)); err == nil {
			if db, err := status.Open(lay.StatusPath(f)); err == nil {
				if m, err := db.Load(); err == nil {
					rows = len(m)
				}
				db.Close()
			}
		}
		saved, _ := layout.ReadValidity(lay.RemoteValidityPath(f))
		verdict := "ok"
		switch {
		case saved != 0 && saved != st.UIDValidity:
			verdict = "UIDVALIDITY CHANGED: folder will be skipped"
			problems++
		case dirErr != nil || rows < 0:
			verdict = fmt.Sprintf("new folder: will download %d", server)
			if server > 500 {
				verdict = "CHECK MAPPING: " + verdict
				problems++
			}
		default:
			if d := server - rows; d > 0 {
				verdict = fmt.Sprintf("ok, ~%d to download", d)
			}
			if a.PushNew && foreign > 0 {
				verdict += fmt.Sprintf(", %d to upload", foreign)
			}
		}
		rs := "-"
		if rows >= 0 {
			rs = fmt.Sprint(rows)
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%s\t%d\t%s\n", mb.Mailbox, f.Local, server, local, rs, foreign, verdict)
	}
	tw.Flush()
	if ents, err := os.ReadDir(a.Maildir); err == nil {
		var orphans []string
		for _, e := range ents {
			if e.IsDir() && !strings.HasPrefix(e.Name(), ".") && !mapped[e.Name()] {
				orphans = append(orphans, e.Name())
			}
		}
		if len(orphans) > 0 {
			fmt.Printf("\nlocal folders not synced (excluded or gone on the server): %s\n", strings.Join(orphans, ", "))
		}
	}
	if problems > 0 {
		return fmt.Errorf("%d folder(s) need attention", problems)
	}
	return nil
}

// configCmd prints the effective configuration as YAML, secrets redacted.
func configCmd(cfgPath string, args []string) error {
	if len(args) > 0 && args[0] != "show" {
		return fmt.Errorf("config: unknown subcommand %q", args[0])
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	if cfg.OAuth != nil {
		red := *cfg.OAuth
		red.Services = map[string]oauth.Service{}
		for n, s := range cfg.OAuth.Services {
			if s.ClientSecret != "" {
				s.ClientSecret = "<redacted>"
			}
			red.Services[n] = s
		}
		cfg.OAuth = &red
	}
	out, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	fmt.Printf("# %s\n%s", cfg.Path, out)
	return nil
}

const secretUsage = `mailsync secret — store secrets in the OS keychain (macOS Keychain / libsecret)

  mailsync secret set <account> [--stdin]              IMAP password for a password account
  mailsync secret set <service> client_id|client_secret [--stdin]
                                                       OAuth client settings (e.g. google)
  mailsync secret delete <account> | <service> <field>
  mailsync secret status                               what is stored (never shows values)

Values are read from a hidden prompt, or from stdin with --stdin.
Password accounts without password_cmd, and oauth services whose client_id /
client_secret are empty in the config, read these keychain items automatically.
`

func secretKey(cfg *config.Config, args []string) (key, label string, acct *config.Account, err error) {
	switch {
	case len(args) == 1:
		a, ok := cfg.Account(args[0])
		if !ok {
			return "", "", nil, fmt.Errorf("unknown account %q", args[0])
		}
		return secret.AccountKey(a.Name), "mailsync IMAP password: " + a.Name, a, nil
	case len(args) == 2 && (args[1] == "client_id" || args[1] == "client_secret"):
		return secret.OAuthKey(args[0], args[1]), "mailsync OAuth " + args[0] + " " + args[1], nil, nil
	}
	return "", "", nil, fmt.Errorf("need <account> or <service> client_id|client_secret\n\n%s", secretUsage)
}

func readSecret(prompt string, fromStdin bool) (string, error) {
	if fromStdin || !term.IsTerminal(int(os.Stdin.Fd())) {
		b, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<16))
		return strings.TrimRight(string(b), "\r\n"), err
	}
	fmt.Fprint(os.Stderr, prompt)
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	return strings.TrimSpace(string(b)), err
}

func secretCmd(ctx context.Context, cfgPath string, args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" {
		fmt.Print(secretUsage)
		return nil
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	stdin := false
	var rest []string
	for _, a := range args[1:] {
		if a == "--stdin" {
			stdin = true
		} else {
			rest = append(rest, a)
		}
	}
	switch args[0] {
	case "set":
		key, label, acct, err := secretKey(cfg, rest)
		if err != nil {
			return err
		}
		val, err := readSecret(label+": ", stdin)
		if err != nil {
			return err
		}
		if val == "" {
			return fmt.Errorf("empty value, nothing stored")
		}
		if err := secret.Set(key, label, val); err != nil {
			return err
		}
		fmt.Printf("stored %s in the keychain\n", key)
		if acct != nil && acct.Auth == "password" {
			if acct.IMAPBackend == "elixir" {
				err = imapd.Login(ctx, cfg.General.IMAPDSocket, acct.Name)
			} else {
				var c *imapclient.Client
				if c, err = syncer.Dial(ctx, cfg.General, *acct, nil); err == nil {
					_ = c.Logout().Wait()
				}
			}
			if err != nil {
				return fmt.Errorf("stored, but login test failed: %w", err)
			}
			fmt.Printf("%s: login ok\n", acct.Name)
		}
		return nil
	case "delete":
		key, _, _, err := secretKey(cfg, rest)
		if err != nil {
			return err
		}
		if err := secret.Delete(key); err != nil {
			return err
		}
		fmt.Printf("deleted %s\n", key)
		return nil
	case "status":
		mark := func(ok bool) string {
			if ok {
				return "stored"
			}
			return "MISSING"
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "ITEM\tSOURCE\tSTATE")
		for _, a := range cfg.Accounts {
			if a.Auth != "password" {
				continue
			}
			key := secret.AccountKey(a.Name)
			if a.PasswordCmd == secret.LookupCmd(key, false) {
				fmt.Fprintf(tw, "%s password\tkeychain %s\t%s\n", a.Name, key, mark(secret.Exists(key)))
			} else {
				fmt.Fprintf(tw, "%s password\tpassword_cmd\t-\n", a.Name)
			}
		}
		if cfg.OAuth != nil {
			names := make([]string, 0, len(cfg.OAuth.Services))
			for n := range cfg.OAuth.Services {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, n := range names {
				s := cfg.OAuth.Services[n]
				for _, f := range []struct{ field, val, cmd string }{
					{"client_id", s.ClientID, s.ClientIDCmd}, {"client_secret", s.ClientSecret, s.ClientSecretCmd},
				} {
					key := secret.OAuthKey(n, f.field)
					switch {
					case f.val != "":
						fmt.Fprintf(tw, "%s %s\tinline in config\t-\n", n, f.field)
					case f.cmd == secret.LookupCmd(key, false) || f.cmd == secret.LookupCmd(key, true):
						fmt.Fprintf(tw, "%s %s\tkeychain %s\t%s\n", n, f.field, key, mark(secret.Exists(key)))
					default:
						fmt.Fprintf(tw, "%s %s\t%s_cmd\t-\n", n, f.field, f.field)
					}
				}
			}
		}
		return tw.Flush()
	}
	return fmt.Errorf("unknown secret command %q\n\n%s", args[0], secretUsage)
}
