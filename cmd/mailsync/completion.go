package main

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"

	"github.com/drselump14/mailsync/internal/config"
)

// completeCmd prints completion candidates, one per line. It never fails
// loudly: a broken config just yields no candidates.
func completeCmd(cfgPath string, args []string) {
	if len(args) == 0 {
		return
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return
	}
	var out []string
	switch args[0] {
	case "accounts":
		for _, a := range cfg.Accounts {
			out = append(out, a.Name)
		}
	case "oauth-accounts", "password-accounts":
		want := map[string]string{"oauth-accounts": "oauth2", "password-accounts": "password"}[args[0]]
		for _, a := range cfg.Accounts {
			if a.Auth == want {
				out = append(out, a.Name)
			}
		}
	case "emails":
		seen := map[string]bool{}
		for _, a := range cfg.Accounts {
			if a.Auth == "oauth2" && !seen[a.OamaEmail] {
				seen[a.OamaEmail] = true
				out = append(out, a.OamaEmail)
			}
		}
	case "services":
		seen := map[string]bool{"google": true, "microsoft": true}
		if cfg.OAuth != nil {
			for n := range cfg.OAuth.Services {
				seen[n] = true
			}
		}
		for n := range seen {
			out = append(out, n)
		}
	case "targets", "folders":
		for _, a := range cfg.Accounts {
			if args[0] == "targets" {
				out = append(out, a.Name)
			}
			b, err := os.ReadFile(cfg.General.Layout(&a).FolderCachePath())
			if err != nil {
				continue
			}
			var names []string
			if json.Unmarshal(b, &names) == nil {
				for _, n := range names {
					out = append(out, a.Name+"/"+n)
				}
			}
		}
	}
	sort.Strings(out)
	for _, s := range out {
		fmt.Println(s)
	}
}

func completionCmd(args []string) error {
	if len(args) != 1 || args[0] != "zsh" {
		return fmt.Errorf("usage: mailsync completion zsh   (install: mailsync completion zsh > ~/.zfunc/_mailsync)")
	}
	fmt.Print(zshCompletion)
	return nil
}

const zshCompletion = `#compdef mailsync
# zsh completion for mailsync.  Install:
#   mailsync completion zsh > ~/.zfunc/_mailsync   (with fpath+=~/.zfunc before compinit)

# __mailsync_values <kind>: candidates from the config (honours -c).
__mailsync_values() {
  local -a cfg
  [[ -n ${opt_args[-c]} ]] && cfg=(-c ${opt_args[-c]})
  reply=(${(f)"$(_call_program mailsync-values mailsync ${cfg} __complete $1 2>/dev/null)"})
}
__mailsync_accounts()   { local -a reply; __mailsync_values accounts;          _describe -t accounts 'account' reply }
__mailsync_oauthaccts() { local -a reply; __mailsync_values oauth-accounts;    _describe -t accounts 'OAuth account' reply }
__mailsync_emails()     { local -a reply; __mailsync_values emails;            _describe -t emails 'email' reply }
__mailsync_services()   { local -a reply; __mailsync_values services;          _describe -t services 'OAuth service' reply }
__mailsync_targets()    { local -a reply; __mailsync_values targets;           _describe -t targets 'account or account/folder' reply }
__mailsync_folders()    { local -a reply; __mailsync_values folders;           _describe -t folders 'account/folder' reply }
__mailsync_secret_item() {
  local -a reply accts svcs
  __mailsync_values accounts; accts=($reply)
  __mailsync_values services; svcs=($reply)
  _alternative "accounts:account (IMAP password):compadd -a accts" "services:OAuth service:compadd -a svcs"
}

_mailsync() {
  local curcontext="$curcontext" state line ret=1
  typeset -A opt_args
  local -a _ms_cmds=(
    'daemon:run in foreground: periodic sync, IDLE, control socket'
    'sync:one-shot sync of account[/folder]'
    'ctl:control the running daemon'
    'progress:live view of the daemon (sync progress)'
    'search:full-text search (any language, substrings)'
    'read:mark everything a query matches read'
    'tui:mail reader (list + message, important first)'
    'compose:write a new mail, or the one a mailto\: link asks for'
    'triage:INBOX split into important and bulk; per-sender overrides'
    'newsletters:senders you can unsubscribe from (-i: interactive)'
    'ask:find mail from a question (LLM writes the searches)'
    'index:maintain the search index'
    'show:print a message readably'
    'archive:archive message(s) piped from the mail client'
    'rules:test on_new_mail rules against a message'
    'plugin:built-in plugins (otp, event)'
    'mcp:MCP server for an AI (stdio)'
    'auth:authorize an account (opens the browser)'
    'token:check a token can be obtained'
    'oauth:built-in oama (access, renew, show, authorize, ...)'
    'secret:store passwords / OAuth client in the keychain'
    'folders:list server folders with message counts'
    'plan:what the next sync would do per folder'
    'verify-condstore:check incremental flag sync (read-only)'
    'postsync:run or check the post-sync pipeline'
    'config:print the effective config (secrets redacted)'
    'completion:print the shell completion script'
    'help:show help'
  )
  _arguments -C \
    '-c[config file]:config file:_files -g "*.(yaml|yml|toml)(-.)"' \
    '-v[debug logging]' \
    '1:command:->command' \
    '*::arg:->args' && ret=0

  case $state in
    command) _describe -t commands 'mailsync command' _ms_cmds && ret=0 ;;
    args)
      curcontext="${curcontext%:*:*}:mailsync-${words[1]}:"
      case ${words[1]} in
        sync)               _arguments '*:target:__mailsync_targets' && ret=0 ;;
        auth|token)         _arguments '1:account:__mailsync_oauthaccts' && ret=0 ;;
        folders|plan)       _arguments '1:account:__mailsync_accounts' && ret=0 ;;
        verify-condstore)   _arguments '1:account/folder:__mailsync_folders' && ret=0 ;;
        archive)            _arguments '*--id[Message-ID to archive]:message id:' && ret=0 ;;
        rules)              _arguments '1:subcommand:((test\:"show which rules match a message"))' '*:message file:_files' && ret=0 ;;
        plugin)             _arguments '1:plugin:((otp\:"copy and notify a one-time code" event\:"open the qkal add screen in a kitty window"))' '--no-clipboard[do not copy]' '--no-notify[no notification]' && ret=0 ;;
        completion)         _arguments '1:shell:(zsh)' && ret=0 ;;
        index)              _arguments '1:subcommand:((update\:"index new/changed mail" status\:"size and message count" rebuild\:"rebuild from scratch" model\:"download the local semantic search model"))' && ret=0 ;;
        search)
          _arguments '--limit[max results]:count:' '--maildir[write results as a maildir]:dir:_files -/' \
            '--prompt[read the query from the terminal]' '--mode[ranking]:mode:(hybrid keyword)' \
            '-i[interactive search (kitty overlay)]' '--pane[kitty pane]:pane:(vsplit hsplit overlay none)'  '--sort[order]:order:(relevance date)' \
            '*:query:_values -w "query" "from\:[sender]" "to\:[recipient]" "subject\:[subject]" "body\:[body]" "account\:[account]" "folder\:[folder]" "is\:unread" "is\:read" "is\:flagged" "is\:replied" "after\:[YYYY-MM-DD]" "before\:[YYYY-MM-DD]"' && ret=0 ;;
        config)             _arguments '1:subcommand:((show\:"print the effective config"))' && ret=0 ;;
        postsync|notmuch)
          _arguments '1:subcommand:((check\:"check notmuch and notifier setup" test-notify\:"send a test notification"))' && ret=0 ;;
        ctl)
          if (( CURRENT == 2 )); then
            local -a sub=(
              'status:daemon status' 'sync:sync now' 'events:recent daemon events'
              'pause:pause syncing' 'resume:resume syncing' 'renew:force OAuth token renewal'
              'reload:re-read the config' 'ping:check the daemon is alive')
            _describe -t commands 'ctl command' sub && ret=0
          else
            case ${words[2]} in
              sync)                       _arguments '-w[wait for the sync to finish]' '*:target:__mailsync_targets' && ret=0 ;;
              status|pause|resume|renew)  _arguments '2:account:__mailsync_accounts' && ret=0 ;;
            esac
          fi ;;
        oauth)
          if (( CURRENT == 2 )); then
            local -a sub=(
              'access:print a valid access token' 'renew:force a token renewal'
              'show:show stored credentials' 'authorize:authorize via browser or device code'
              'printenv:show the resolved oauth configuration' 'template:print a starter config')
            _describe -t commands 'oauth command' sub && ret=0
          else
            case ${words[2]} in
              access|renew|show) _arguments '2:email:__mailsync_emails' && ret=0 ;;
              authorize)
                _arguments '--device[device code flow]' '--nohint[no login hint]' '--no-open[do not open the browser]' \
                  '2:service:__mailsync_services' '3:email:__mailsync_emails' && ret=0 ;;
            esac
          fi ;;
        secret)
          if (( CURRENT == 2 )); then
            local -a sub=('set:store a secret' 'delete:remove a secret' 'status:what is stored (no values)')
            _describe -t commands 'secret command' sub && ret=0
          else
            case ${words[2]} in
              set|delete)
                if (( CURRENT == 3 )); then
                  __mailsync_secret_item && ret=0
                else
                  local -a svcs reply; __mailsync_values services; svcs=($reply)
                  if (( ${svcs[(Ie)${words[3]}]} )) && (( CURRENT == 4 )); then
                    _values 'field' client_id client_secret && ret=0
                  else
                    _arguments '--stdin[read the value from stdin]' && ret=0
                  fi
                fi ;;
            esac
          fi ;;
      esac ;;
  esac
  return ret
}

if [[ $zsh_eval_context[-1] == loadautofunc ]]; then
  _mailsync "$@"
else
  compdef _mailsync mailsync
fi
`
