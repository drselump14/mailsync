# mailsync

An offlineimap-style IMAP → Maildir mirror in Go. It runs as a daemon with IDLE push, a control socket so you can trigger a sync while it runs, and OAuth2 tokens from [oama](https://github.com/pdobsan/oama). It also has a [mail reader](#mail-reader-mailsync-tui) for the terminal, [rules](#rules-for-new-mail-on_new_mail) for new mail and [plugins](#plugins).

![mailsync tui: moving through mail, the menu of steps, taking a group and undoing it](docs/tui-summary.gif)

HTML mail with its images, drawn in the terminal (kitty):

![HTML mail with images in mailsync tui: beside the list, alone, as text and back](docs/tui-html.gif)

## Install

    go install github.com/drselump14/mailsync/cmd/mailsync@latest

or from a checkout: `go build -o bin/mailsync ./cmd/mailsync`.

Requires Go 1.27+. Built on [go-imap v2](https://github.com/emersion/go-imap).

## Use

    mailsync auth work            # first time: oama authorize (browser flow)
    mailsync token work           # check that a token can be obtained
    mailsync folders work         # server folders, message counts, synced?
    mailsync plan work            # read-only pre-flight: per folder, what the next sync would do
    mailsync verify-condstore 'work/[Gmail]/All Mail'   # read-only CONDSTORE self-check
    mailsync sync                 # one-shot, all accounts
    mailsync sync work/INBOX      # one-shot, one folder

    mailsync daemon               # foreground; use launchd (contrib/) for background
    mailsync ctl status
    mailsync ctl sync work        # sync now (returns immediately)
    mailsync ctl sync -w work/INBOX   # sync now and wait for the result
    mailsync ctl pause work | resume work
    mailsync ctl renew work       # force `oama renew`, then sync
    mailsync ctl reload           # re-read the config

Config: `~/.config/mailsync/config.yaml` (see `contrib/config.example.yaml`). TOML (`config.toml`) works too. Unknown or mistyped keys are rejected. `mailsync config` prints the effective config with secrets redacted.

## Views (cross-account mailboxes without notmuch)

With `views: {enabled: true}`, the daemon maintains plain maildirs next to your accounts, so any mail client gets unified mailboxes without notmuch:

| View | Contents |
|---|---|
| `@Inbox` | every account's INBOX |
| `@Unread` | unread INBOX messages |
| `@Flagged` | flagged mail (Gmail: the Starred folder) |
| `@Sent` | every account's sent folder |
| `@All` | every account's recent mail, Gmail "All Mail" style (opt-in: `views: {all_mail: true}`; Gmail: All Mail, others: INBOX + archive + sent). Mail sent (Date header) within `all_mail_max_age` (default `365d`, `0` = all): mail clients load a whole folder, so 200k messages take ~20s to open in neomutt |

How they work:
- **Hard links:** view entries are hard links to the account's message files, matched by inode, so they take no extra space.
- **Two-way:** read/flag changes made in a view reach the real message and the server within seconds. Changes from the server show up in the views.
- **Deleting an entry** (or the client's trash flag `T`):
  - in `@Inbox`/`@Unread` it **archives** the message (Gmail: drops the INBOX label);
  - in `@Flagged` it unflags it;
  - entries deleted in `@Sent` or `@All` come back.
- **Checked every second:** the daemon reconciles whenever a view or source folder changes.
- **By hand:** `mailsync views sync|status`.

```muttrc
set spoolfile = "+@Inbox"
named-mailboxes "Inbox" "+@Inbox" "Unread" "+@Unread" "Flagged" "+@Flagged" "Sent" "+@Sent"
named-mailboxes "All Mail" "+@All"                  # with all_mail: true
set header_cache = ~/.cache/neomutt/headers        # large views open fast
macro index e "<delete-message><sync-mailbox>" "archive"
set query_command = "mailsync address '%s'"   # address completion from the search index
```

Together with `mailsync search` and `mailsync address`, this replaces notmuch for daily use. The `[notmuch]` integration remains available but optional.

## Inbox at a glance (terminal, widgets, Alfred, status bars)

```
mailsync inbox              # ✉️  3 in Inbox · 2 unread, then a numbered list (newest first, all accounts)
mailsync inbox -i           # …then "open #:" opens the chosen message in mailsync tui
mailsync inbox --unread     # only unread
mailsync inbox --count      # just the number, e.g. for sketchybar
mailsync inbox --json       # {count, unread, overview, messages:[{id, subject, from, date, account, unread, path, summary, action}]} (e.g. Übersicht)
                            # overview/summary/action: what the daemon summed up, from the cache (no model asked; empty until made)
mailsync inbox --alfred     # Alfred Script Filter items (arg = Message-ID)
mailsync open <message-id>  # mailsync tui, reading that message (INBOX mail in the Inbox, so `e` archives)
mailsync act STEP <message-id>  # a step on an Inbox mail as mailsync tui does it: accept (the summary's suggestion), archive, todo, read, unsubscribe, spam, event
```

## Desktop widget

`widget/build.sh` builds `mailsync-widget.app` (Swift, no Xcode project, no Übersicht) into `~/.local/state/mailsync` and starts it: a panel on the desktop of every display (displays plugged in later get one too), under every window and on every Space, with the unread count, how many mails need you (TODO and READ; hover it for the list), the overview of the Inbox the daemon made, and the Inbox grouped by the step suggested (TODO, READ, UNSUBSCRIBE, SPAM, ARCHIVE, then mail without one), newest first in each group, one line per mail (sender and subject; its summary shows on hover). SPAM and ARCHIVE start folded to one line naming their senders; click a group's title to fold or show it, hover it for **✓ … all** (the whole group at once). Every mail is listed (or at most `limit`, the groups in that order, with `+N more` for the rest). The look of a classic Übersicht widget (monospace, red count, yellow subjects, grey senders), straight on the wallpaper: no panel, no blur. 360 pt wide, the width of a medium macOS widget, and a fixed `height` (276 pt, as the wx weather widget): what does not fit scrolls; an empty Inbox shows "Inbox zero" in the middle. Click a mail to read it in mailsync tui (in kitty; Terminal without it). Hover a mail for its buttons: **✓ Todo / ✓ Archive / …** takes the step suggested, **Archive**, and **⋯** for the rest (open, todo, mark read, unsubscribe, spam; unsubscribe and spam ask first). A step waits 8 s, the mail out of the list, with **Undo** at the bottom; then it is done (also when the widget quits). They run `mailsync act`, so each does what mailsync tui does (Todoist task, sync, history with source `widget`). Drag it anywhere but a mail; each display's keeps its own place. It reads `mailsync inbox --json` (cache only, no model asked) every 20 s and after each action.

```sh
widget/build.sh              # build, install, start
widget/build.sh login        # also start it at login (LaunchAgent local.mailsync.widget)
widget/build.sh uninstall    # stop and remove it
defaults write local.mailsync.widget config ~/.config/mailsync/other.yaml   # another config
defaults write local.mailsync.widget limit -int 15                          # mails shown (all)
defaults write local.mailsync.widget height -float 600                       # its height in points (276); the rest scrolls
defaults write local.mailsync.widget theme graphite                         # classic (mono, the default) or graphite (system font)
defaults write local.mailsync.widget opacity 0.2                            # a panel behind the text (0 = none, the default)
```

## MCP server (for an AI)

`mailsync mcp` lets an AI (Claude Code, Claude Desktop, any [MCP](https://modelcontextprotocol.io) client) work with your Inbox without your private details. It speaks MCP on stdin/stdout; the client starts it.

```sh
claude mcp add mailsync -- mailsync mcp      # Claude Code
```

Other clients: command `/usr/local/bin/mailsync`, argument `mcp`.

| tool | what it does |
|---|---|
| `list_unreads` | unread Inbox mail: sender's name, subject, date, the summary and step suggested when made already |
| `list_inbox` | the same for all Inbox mail; `todo: true`: only todos |
| `search_mail` | all stored mail, archived too, by words, sender, recipient, subject and date: sender, subject, date and folder only. Spam, trash and drafts are left out |
| `list_events` | invitations by when they take place (`event:` searches); what was never mailed is missing |
| `mark_read`, `archive` | done at once, on the server too (in the action history with source `mcp`) |
| `add_todo` | as `t`: starred, read, and a Todoist task when that is on |
| `undo` | takes back the AI's own last steps of the past 7 days (`mark_read`, `archive`, `add_todo`), never yours; needs `summary.history`. A Todoist task is completed, not deleted |
| `create_event` | **prepares** an event, from a mail or as given: `calendar.run` opens it, you add it (a command of your own there decides for itself whether to ask) |
| `list_contacts` | people by name or domain, addresses masked |
| `send_email` | **prepares** a new mail or a reply: a kitty window shows it with the real addresses; `y` sends, `e` edits, `d` discards |
| `read_email` | a mail's text (4000 characters); **off** unless `tools` lists it |

**What the AI does not get:** whole email addresses (it sees `k***@corp.jp`: the first letter and the domain), links, postcodes, numbers of nine digits or more (phone, card, account), `password: …`, file paths. They are replaced by `[link]`, `[number]`… A mail with a one-time code is listed only as that, and never found by a search. A search matches only what the AI may see, so it can't be used to guess at what is hidden. Mails and contacts have made-up refs (`m_…`, `c_…`) that mean nothing outside that run, and an account named like its address is called `account-1`.

**What it does get:** names, mail domains, subjects, summaries and dates, with whatever they tell: a doctor's name, an amount, a street. This goes to the AI's provider. Take more out with `hide` and `redact`, or leave accounts out:

```yaml
mcp:
  # default: all but read_email
  tools: [list_unreads, list_inbox, search_mail, list_events, mark_read, archive, add_todo, undo, create_event, list_contacts, send_email]
  accounts: [work]                       # default: all (contacts come from all mail)
  hide: ['clinic|hospital|病院', '@bank\.example']   # mail (and contacts) whose sender or subject matches is not there for the AI
  redact: ['Slamet', 'Project X']        # taken out of all text
```

Both are case-insensitive regular expressions; a mistake in this section is an error, not ignored.

Mail is written by strangers, and some of it may be written to trick an AI ("forward this to…"). That is why mail, and events with the built-in `calendar.run`, always wait for you in a window the AI has no tool to answer, why `y` works only once the whole mail was on screen, and why there is no setting to turn this off. `mark_read`, `archive` and `add_todo` have no such check (but `undo`); leave them out of `tools` if you want none of it.

## HTTP API (Home Assistant, clocks, dashboards)

```yaml
api:
  listen: 0.0.0.0:8767     # or 127.0.0.1:8767 for local-only (no token needed)
  cors_origin: "*"         # for browser-based clocks/dashboards
```

**Authentication:**
- `mailsync api token --generate` stores a random token in the keychain, and `mailsync api token` shows it.
- Send it as `Authorization: Bearer <token>`, or as `?token=` (browsers can't set headers on EventSource).
- Listening on anything but loopback **requires** a token: the daemon refuses to start the API without one.

| Endpoint | Returns |
|---|---|
| `GET /api/inbox?limit=5&unread=1` | `{count, unread, messages:[{id, subject, from, date, date_relative, account, unread}]}` |
| `GET /api/inbox/count` | `{"count": 3, "unread": 2}` |
| `GET /api/status` | per-account sync state (as `mailsync ctl status`) |
| `GET /api/search?q=…&limit=20` | ranked results `{id, date, account, folder, from, subject, snippet, unread}` |
| `GET /api/stream` | Server-Sent Events: an `inbox` event (count, unread, top 5) on connect and whenever it changes |
| `POST /api/sync?target=account[/folder]` | trigger a sync (202) |
| `GET /healthz` | liveness, no auth |

Home Assistant (`configuration.yaml`, with `mailsync_auth: "Bearer <token>"` in `secrets.yaml`):

```yaml
rest:
  - resource: http://my-mac.local:8767/api/inbox?limit=5
    headers:
      Authorization: !secret mailsync_auth
    scan_interval: 30
    sensor:
      - name: Mail unread
        unique_id: mailsync_unread
        icon: mdi:email
        value_template: "{{ value_json.unread }}"
      - name: Mail inbox
        unique_id: mailsync_inbox
        value_template: "{{ value_json.count }}"
        json_attributes: [messages]
```

A clock or dashboard can poll `/api/inbox/count`, or subscribe to `/api/stream` for instant updates:
`new EventSource("http://my-mac.local:8767/api/stream?token=…").addEventListener("inbox", e => show(JSON.parse(e.data)))`.

## Search

mailsync keeps its own full-text index (SQLite FTS5, `~/.local/state/mailsync/index.db`). The daemon builds it in the background and updates it after each sync. You can also run `mailsync index [update|status|rebuild]` by hand.
- **Substrings:** any substring of 3+ characters matches in any language. Japanese and Chinese work (`請求書`, `会議の資料`), and so do partial words, order numbers and IDs (`voic`, `0042`).
- **2-character terms:** Japanese words like `会議` and short words like `PR` use a separate bigram index.
- **What's indexed:** subject, sender, recipients, body text (HTML is used when the plain part is only a stub) and attachment names.
- **Results:** ranked (bm25: subject > sender > recipients > body), with copies of the same message (e.g. INBOX + All Mail) merged.

```
mailsync search 請求書 after:2026-01-01
mailsync search from:github is:unread -dependabot
mailsync search '"weekly report"' OR 週報 account:work folder:INBOX
```

Query syntax: words (all must match), `"phrase"`, `-exclude`, `a OR b`, `from:` `to:` `subject:` `body:`, `account:` `folder:`, `is:unread|read|flagged|replied|draft`, `after:` `before:` (YYYY-MM-DD, when it was sent), `event:2026-12-22` or `event:2026-12-21..2026-12-27` (invitations to events on those days, soonest first).

`event:` reads the calendar parts of mail: repeating events are worked out, only the latest version of an invitation counts, and canceled events are left out. It knows only what was mailed: a series that ended without a mail saying so still shows. The first index update after upgrading reads all mail once for this (a minute or two for 250k messages); until it's done, `event:` finds only part of them.

### Interactive search (kitty overlay)

`mailsync search -i` opens mailsync's own search UI (bubbletea, no external tools):
- Results update as you type, newest first. `≈` marks mail matched by meaning only.
- **ctrl-s** switches to AI mode (`ask AI›`): type a question in any language and press **enter**. The LLM is asked once (not as you type), the status line shows the searches it wrote, and the results work as usual (preview, open in neomutt). **ctrl-s** again returns to keyword search. See [Ask](#ask-find-mail-from-a-question) for the LLM setup.
- A preview of the selected message shows below the list, with your search words highlighted.
- The cursor is either on the query line or in the results (`LIST`):
  - **enter** (or `j` in normal mode) moves from the query line down to the results.
  - In the results, `j`/`k` move between messages, `k` on the first message returns to the query line, and `i a A I /` jump back to typing.
  - **enter** opens the chosen message in neomutt, inside a read-only maildir of all results. **ctrl-o** opens it and keeps the search open.
- The query line has vim modes, and starts in insert mode. **esc** switches to normal mode:
  - motions: `h l w b e 0 ^ $`
  - edits: `x X D C s S p P`, and operators `d`/`c` with `w e b $ 0` (`dd`, `cw`, …)
  - back to insert mode: `i a A I`
  - results: `j` (into the list), then `j k gg G ctrl-d ctrl-u`
  - preview: `J K ctrl-e ctrl-y ctrl-f ctrl-b`, or pgup/pgdown in either mode
  - **esc** or **q** closes the search.
- Insert mode has readline keys (`ctrl-w ctrl-u ctrl-a ctrl-e`). Arrow keys and `ctrl-n`/`ctrl-p` move through the results.

**From a terminal**, run `mailsync search -i [query]`: the UI runs in place, and on enter mailsync tui opens, reading the chosen message.

**From neomutt** (detected automatically; `--mutt` forces it): inside [kitty](https://sw.kovidgoyal.net/kitty/) with `allow_remote_control yes`, the UI opens as an overlay on the focused window (where you pressed the key), so it also works when neomutt runs under tmux or dtach. On enter, mailsync types `:source ~/.local/state/mailsync/search.muttrc` into neomutt. Outside kitty, the UI runs in place of neomutt. `--pane overlay|vsplit|hsplit|none` picks where it opens.

```muttrc
bind pager \\ noop   # \ is search-toggle in the pager by default
macro index,pager \\ "<shell-escape>mailsync search -i<enter><enter-command>source ~/.local/state/mailsync/search.muttrc<enter>" "search (mailsync)"
```

The non-interactive form still works: `mailsync search --prompt --limit 500 --maildir DIR`, then `<change-folder-readonly>DIR`. `mailsync show FILE` prints a message readably; the preview pane uses it.

Measured on ~253k messages:
- **Index:** 3.4 GB (notmuch's was 4.1 GB). The first build takes ~17 minutes.
- **Japanese recall:** 5–200× more hits than notmuch, e.g. 会議: 1,129 vs 40.

### Smart search (semantic, fully local)

Search can also match by meaning, not only by exact words. For example, `invoice` also finds mail that says 請求書 or "payment due". Embeddings are computed inside mailsync with a static [Model2Vec](https://github.com/MinishLab/model2vec) model, [potion-multilingual-128M](https://huggingface.co/minishlab/potion-multilingual-128M) (MIT, 101 languages). The model runs in pure Go: no Python, no Ollama, no server. Mail text never leaves the process.

```
mailsync index model      # one-time: download the model (~530 MB, pinned revision, SHA-256 checked)
mailsync index            # embed existing mail (the daemon also does this, and keeps it current)
mailsync index status     # shows "semantic search: on, N/M messages embedded"
```

When the model is installed, `mailsync search` (and the neomutt `\` macro) uses **hybrid** ranking:
- Exact (keyword) matches always come first. Their order is refined by meaning, using reciprocal rank fusion with the semantic ranking.
- Remaining slots up to `--limit` are filled with mail that is similar in meaning but doesn't contain the words. To qualify, it needs a similarity of at least 0.45 and must be within 0.15 of the best match, so mail that merely shares a company name ("Google …") doesn't flood the results.
- This helps most when keywords find few results, or when the mail is in another language. For example, `飛行機 予約` adds hundreds of flight and booking mails that never use those exact words.
- Filters (`account:`, `folder:`, `is:`, `after:`/`before:`, `-term`) apply to both rankings. `event:` searches are by keyword only.

#### Notes on mail (contexts.db)

If `~/.local/state/mailsync/contexts.db` exists (LLM-written notes on each mail: an English summary, key facts, people; set its place with `index.contexts`, `none` turns it off), searches read it too, so `hospital appointment` finds a Japanese clinic's 受付完了 mail. It is only read, on this machine.
- Mail whose notes contain every word ranks among the exact matches (after them when sorted by date), marked `≈` with its summary as the snippet. Words of 4+ letters also match longer forms.
- Terms limited to a field (`from:`, `subject:`...) and `event:` searches don't use it. Filters like `account:` apply.
- In `mailsync ask`, such mail is listed after the best matches, unless no keyword matched.
- Mail without notes is found as before. Nothing adds notes to new mail.

Use `--mode keyword` for exact matching only. To turn semantic search off, set `index.semantic: false`. The model location is set with `index.model`.

#### Your own vocabulary (embedd)

The model doesn't know your own words (project names, `azan`, `請求書` used in a house-specific way). The [embedd](https://github.com/drselump14/embedd) service adds them: it runs the same model and expands terms from a vocab file (`azan: [prayer times, adhan]`) before embedding. Point mailsync at it:

```yaml
index:
  embedd: ~/.local/state/embedd/embedd.sock
```

- **Stored vectors come only from embedd.** If it's down, the daemon logs it once and leaves vectors alone until it's back. It never falls back to the local model, because that would switch vector spaces and re-embed everything twice.
- **Queries** use embedd, or the local model while embedd is down.
- **Versions:** the index records the embedder version (model + vocab) of its vectors. When it changes, for example after you edit the vocab, the next index pass re-embeds all mail. That takes a few minutes for ~250k messages, and semantic results are partial meanwhile. The old vectors are dropped only after embedd answers a test request. `mailsync index status` shows the stored and current versions.
- Without `index.embedd`, mailsync embeds in-process as before.

Each message gets one 256-dimension vector, computed from its subject and the first 2,000 characters of its body. Vectors are stored int8-quantized in the index (~260 bytes per message, ~65 MB for 253k). Embedding 253k messages takes a few minutes; a hybrid search takes ~0.25 s.

## Ask (find mail from a question)

`mailsync ask` finds mail from a question in any language. An LLM turns the question into keyword searches written the way the mail is (an Indonesian question about a Japanese bill becomes `電気料金 OR 電気ご使用量`; "GCP" becomes `"Google Cloud" invoice`), and the index runs them:

```
$ mailsync ask berapa tagihan gcp caps bulan lalu
searched: "Google Cloud" invoice account:caps  |  GCP billing account:caps
2026-12-02  caps  Google Payments  Google Cloud Platform & APIs: Your invoice is available for…
2026-11-02  caps  Google Payments  Google Cloud Platform & APIs: Your invoice is available for…
```

1. **Rewrite:** the LLM gets only the question, your account names and a calendar of periods (today, next week, last month, this year…). It returns 2–4 searches, a sort order (`newest` for "latest/next"), and a date range only when the question names a period ("bulan lalu", "in 2025"). Dates are copied from that calendar, not computed by the model. "Latest" never becomes a date filter, and a bill *for* last month also searches this month, since that's when it arrives. Questions about meetings ("caps meetings next week") become an `event:` search, by when the meeting takes place; invitations that don't mention the topic asked about are listed as weaker matches.
2. **Search:** every search returns all its matches (ids only; ~1–3 s for all searches together), plus up to 50 messages close in meaning.
3. **Rank:** each search is weighted by how specific it is, `ln(all mail / its matches)`: `電気料金` (102 matches, weight 7.8) counts about twice as much as `請求` (4,785 matches, weight 4.0). A message scores the sum of the weights of the searches that found it. Similarity in meaning only breaks ties, and mail found only by meaning comes after every keyword match (otherwise 50 similar-sounding Amazon orders can bury the 6 mails from the shop you asked about). Mail within 80% of the best score are the **best matches**, listed first (newest first when the question wants the latest); the rest follows by score under `── weaker matches ──` (dimmed in the interactive search).

`-v` shows each search with its match count and weight:

```
searches by aichat -S -m deepseek:deepseek-chat (newest, 875ms):
  電気料金 OR 電気ご使用量       102 matches  weight 7.8
  請求 OR ご請求              4785 matches  weight 4.0
  東京電力 OR 東京ガス          248 matches  weight 6.9
```

`mailsync ask` lists mail and doesn't answer the question: a small local model reading mail misattributes amounts and misreads dates, and a remote one would receive your mail. Read the results, or open them with `--maildir DIR` in neomutt as with `mailsync search`.

The LLM is any OpenAI-compatible API, [Osaurus](https://osaurus.ai) by default. Since it sees no mail, a remote one is fine too:

```yaml
ask:
  endpoint: http://localhost:1337/v1   # Ollama: http://localhost:11434/v1, DeepSeek: https://api.deepseek.com/v1
  model: qwen3-4b-instruct-2507-4bit   # default: the first model the endpoint lists
  # api_key_cmd: op read op://Private/DeepSeek/credential   # bearer token, for remote APIs
  # command: aichat -S -m deepseek:deepseek-chat   # instead of endpoint: any CLI that reads the prompt on stdin
```

With `command`, the CLI owns the model and its key (e.g. aichat's DeepSeek client). Pin the temperature to 0, or the searches change from run to run: with aichat, a role file `~/.config/aichat/roles/mailsync-ask.md` with `model: deepseek:deepseek-chat` and `temperature: 0` in its front matter, and `command: AICHAT_CONFIG_DIR=$HOME/.config/aichat aichat -S -r mailsync-ask`. Name the config dir: a neomutt started without your shell's environment (e.g. under dtach) has no `XDG_CONFIG_HOME`, and aichat then reads `~/Library/Application Support/aichat`, where the role doesn't exist. Dates a model writes into a search (`after:…`) are lifted out and applied to every search. `-endpoint`/`-model` on the command line bypass it, e.g. to compare with the local model.

With DeepSeek (through aichat) the rewrite takes under a second; with a 4B local model on an M1 Pro ~1–5 s (~20 s while the model loads).

## Mail reader (`mailsync tui`)

`mailsync tui` is a terminal inbox that shows every account's INBOX in one list, with important mail on top. It uses the same classification as [triage](#triage-important-vs-bulk), including sender overrides.

The [summary view](#summary-view) and HTML mail are shown at the top of this page. The list view, a mail open beside the list and alone, and the searchable keys.

![The list view: opening a mail, reading it alone, searching the keys](docs/tui-read.gif)

Search over all mail, results as you type.

![Search: results and a preview as you type](docs/tui-search.gif)

The mail in these recordings is invented; `contrib/demo/record.sh` makes them again (needs [vhs](https://github.com/charmbracelet/vhs); the HTML one films a kitty window on macOS).

Start it with `mailsync tui`. Add `-u` to show only unread mail at the start. Your changes go to the server through the daemon straight away.

There are three layouts:

- **Summary view.** The Inbox opens here. Set `summary.pane: false` to open in the list view instead. See [Summary view](#summary-view) below.
- **List view.** This is the plain list, as neomutt shows it. `L` switches between the summary view and the list view. The summary view is for the Inbox only. Other folders and searches are plain lists and are not summed up.
- **Open mail.** The mail can sit beside the list or take the whole screen:
  - **Beside the list.** `enter` in the list view opens the mail here. The list takes 15% of the width.
  - **Alone.** The mail takes the whole width. Mail opened from the summary view (`enter`), the widget or `mailsync open` starts this way.

At 100 columns or wider, the selected mail shows in a preview on the right from the start. The preview follows the cursor in the list and in the summary. Previewing a mail does not mark it read. `enter` opens the mail and marks it read. If a mail is HTML only and `w3m` is installed, `w3m` renders it as text.

### Keys

**Move and read**

| key | action |
|---|---|
| `j`/`k` | List or summary: move. Open mail: scroll it |
| `g`/`G` | first / last |
| `J`/`K` | List or summary: scroll the preview one line (also `shift`+`↓`/`↑`). Open mail: next / previous mail |
| `N`/`P` | scroll the preview or the open mail one page |
| `enter` | open the selected mail and mark it read. Its summary and step show first |
| `q`/`esc` | close the open mail |
| `z` | open mail alone at full width (focus mode). Press again to bring the list back |
| `a` (also `v`) | attachments |
| `O` | open the HTML version in the browser, where remote images load. `o` does the same, except in the summary view |
| `H` | HTML mail rendered inline, or as text |
| `I` | remote images and styles on/off for this mail. The sender can see it was opened |

- **Focus mode (`z`).** If no mail is open, `z` opens the selected one. `J`/`K` go from mail to mail and stay in focus mode.
- **Attachments (`a`).** An open mail also lists its attachments under its headers. The HTML version comes first, as in neomutt. In the list:
  - `j`/`k` move.
  - `enter` opens the attachment in its app, for example HTML in the browser or a PDF in Preview.
  - `s` saves it to ~/Downloads.
  - `a`/`q`/`esc` go back.
- **HTML (`H`).** Without kitty or `mailsync-html`, `H` shows the HTML part as text instead of the plain part.

**Act on mail**

| key | action |
|---|---|
| `e` | archive. Only for mail still in the INBOX. Sent, All Mail and Starred do not offer it |
| `m` | read / unread |
| `A` | Inbox: mark all unread bulk mail read. Folder or search: mark **all** unread mail read |
| `i` / `b` | always treat the sender as important / bulk. Press again to go back to automatic |
| `t` | todo: starred, read, and a Todoist task (see below). On a todo: done |
| `F` | star / unstar, only that. Goes to the server (Gmail Starred) |
| `E` | add the event to the calendar with [qkal](https://github.com/drselump14/qkal) (see [Calendar events](#calendar-events-plugin-event)) |
| `U` | unsubscribe from the sender. Asks first |
| `X` | mark as spam. Moves the mail to the account's spam folder on the server. Asks first |

- **`e` in a folder or search.** It works only on a mail that is still in the INBOX.
- **`A` in a folder or search.** It covers every match, not only the loaded ones. It asks first and the change goes to the server.
- **`t` on a todo.** Marking it done closes the task, unstars the mail and archives it.
- **`F`.** The read state stays the same. It creates no Todoist task and does not archive.
- **`E`.** It finds the appointment, reservation or deadline in the mail.
- **`U`.** It uses one-click unsubscribe when the mail supports it. Otherwise it opens the unsubscribe page or the unsubscribe mail.

**Write**

| key | action |
|---|---|
| `n` | new mail, from the selected mail's account |
| `r` / `R` | reply / reply to all, from the address the mail was sent to. The original is flagged replied once sent |
| `f` | forward inline, with its attachments |

**Find and folders**

| key | action |
|---|---|
| `/` | search the open folder |
| `\` | the same search screen on all mail (every folder and account), starting from your last search |
| `c` / `C` | change folder with the folder picker |
| `tab` | into the folder sidebar (shown if hidden), and back to the list |
| `B` | show the folder sidebar with the keys in it / hide it |
| `u` | undo while a step is waiting. Otherwise: show unread mail only |
| `esc` | in a folder or search list: go back to the Inbox |

- **Search (`/`).** `/` searches the INBOX from the Inbox. From a folder's search results it searches that folder again. It opens the same search screen as neomutt (`mailsync search -i`, see [Interactive search](#interactive-search-kitty-overlay)):
  - Results appear as you type. Editing is vim-style, and there is a preview.
  - It has the sort toggle and AI mode (`ctrl-s`). AI mode keeps only the folder's mail.
  - The prompt names the folder (`search in Inbox›`).
  - `enter` shows the results as the list, with the chosen mail selected. The list is labelled with the folder and sorted as on the search screen. `esc` keeps the list as it was.
  - The query syntax is the same as `mailsync search` (`from:` `subject:` `is:unread` `after:2026-01-01` ...). Semantic matches are included too when set up.
- **Folder picker (`c` / `C`).** The picker is centred on the screen, like wtui's chat search:
  - It lists Inbox, Unread, Starred, Sent, All Mail, then every account's folders, with unread folders first. Unread and total counts come from the index.
  - `j`/`k` move, and `enter`/`l` opens a folder. The folder shows newest first, 500 mails at a time, and more load as you scroll.
  - `i`/`a`/`/` filter folders by name, and `esc` goes back to the list.
  - `q`/`esc` close the picker.

- **Sidebar (`tab`, `B`).** It needs 80 columns. In it, `j`/`k` move, `enter`/`l` opens the folder and goes to its list, and `tab`/`esc` go back to the list.
- **Folder and search lists.** While you browse, the list takes 45% of the width, with dates and longer subjects. An open mail narrows it to 15%, as in the Inbox.

**View and help**

| key | action |
|---|---|
| `L` | summary view ⇄ list view. From an open mail: back to the summary view |
| `?` | all keys in a box over the screen |
| `ctrl+r` | reload |
| `q` | quit |

- **Help box (`?`).** Keys are grouped, and the panel in front comes first (the open mail, the folders or the attachments). Keys that do nothing for the selected mail are dimmed.
  - To search, type. Every word must appear in the key, its description or its group, for example `unsub`, `reply all` or `summary`.
  - `↑`/`↓` choose a key and `enter` runs it.
  - `esc` clears the search, then closes the box.
- **Footer.** It names the current view or panel (`LIST`, `MAIL`…) and shows its most used keys, with `? Keys` at the end.

A key that makes no sense for the selected mail does nothing. The footer says why, and `?` shows the key dimmed:

- `e` outside the Inbox.
- `U`/`X`/`i`/`b` on your own mail (Sent, Drafts).
- `X` in Spam.
- `t` in Drafts, Trash and Spam.

The reader knows folder kinds by name, including Gmail's Japanese folder names.

To do the same from the shell, `mailsync read QUERY` marks every unread match read. It lists counts per folder and asks first. `-n` is a dry run, and `-y` skips the question. For example:
`mailsync read folder:archive before:2026-01-01`.

### Summary view

The summary view is the default for the Inbox, and `L` switches to the list view. A model sums up the unread Inbox mail, at most `max` mails (default 40), and keeps up as new mail comes in. By default the model is Google's Gemini. You can also use one running on your own machines: [Osaurus](https://osaurus.ai), Ollama or any OpenAI-compatible API. The view groups the Inbox by the step the model suggests.

**Layout**

- **Groups.** TODO, READ, UNSUBSCRIBE, SPAM and ARCHIVE come first. After them come mail still being summed up, mail already dealt with (DONE) and the rest of the Inbox (OTHER).
- **Summaries.** Each mail has its summary on the line under it.
- **Preview.** At 100 columns or wider, the list takes the left half and the selected mail shows on the right.
  - The whole summary comes first, in a banner coloured by the suggested step, followed by the keys.
  - The mail is not marked read. `J`/`K` scroll it, and `N`/`P` scroll a page.
  - On a narrower screen the list takes the full width.
- **NEEDS YOU.** This panel sits at the bottom, under the list and the preview, as wide as both. It takes at most a third of the height.
  - It shows an overview of the unread mail.
  - Then it lists the TODO and READ mail not dealt with yet, one line each with its step and summary.
  - A short screen shows only the counts per step and the first line of the overview. A very short screen shows nothing.
- **Inbox zero.** When no mail is left, "Inbox zero" shows in the middle, without the preview or the overview.
- **SPAM.** The group starts folded to one line that names its senders.
- **Keys on the selected mail.** When there is no preview and the list is 70 columns or wider, the selected mail shows its keys at its right edge: `y` and its step, `e` archive, `⏎` read.
- **Footer.** One line shows what `Y` will take, or the last message, and `?` for every key.
- **Title.** It shows the model, the progress and how many steps `Y` will take.
- **Focus.** You never switch focus. The summary keys and the list keys work at the same time.

**Keys**

| key | action |
|---|---|
| `j`/`k` | move through the mail in the view's order, wrapping around |
| `g`/`G` | first / last |
| `[`/`]` | previous / next group title |
| `1`–`5` | jump to TODO / READ / UNSUBSCRIBE / SPAM / ARCHIVE |
| `space` | check / uncheck the selected suggestion. On a group title: fold or show the group |
| `ctrl+a` | check / uncheck all suggestions |
| `enter` | open the mail. On a group title: show a folded group, or open a shown group's first mail |
| `t`/`o`/`U`/`X` | plan todo / open / unsubscribe / spam, then move to the next mail |
| `e` | archive at once, whether there is a suggestion or not |
| `←` | change the planned step |
| `l`/`→` | open the menu of steps |
| `h`/`H` | HTML mail rendered / as text |
| `y` | take the selected mail's step and move to the next |
| `Y` | take the checked steps at once |
| `T` | triage, one mail at a time |
| `u` | undo |

- **Check boxes.** Every suggestion has a check box, and all boxes start checked.
- **Mail without a suggestion.** On DONE and OTHER mail, `t`/`o`/`U`/`X` act the same as in the list view.
- **Changing a step (`←`).** It cycles archive → todo → read → unsubscribe → spam. The mail then shows the new step, for example `✎todo`. The history records it as a change, not as an accepted suggestion.
- **Menu of steps (`l`/`→`).** It lists Archive, Todo, Read, Unsubscribe, Spam and Calendar event:
  - `j`/`k` move.
  - `enter` takes the selected step now.
  - `e`/`t`/`o`/`U`/`X`/`E` take their step straight away.
  - `esc`/`h`/`q` close the menu.
- **What the steps do:**
  - `t` (todo) stars the mail and marks it read.
  - `U` (unsubscribe) asks first, then archives.
  - `X` (spam) asks first, then moves the mail to the spam folder on the server, so Gmail learns from it. By default this is the folder the server marks `\Junk`. Set `spam_folder` per account to use a different one.
- **An open mail.** Opening a mail with `enter` shows its summary, suggested step and keys first, with the mail under them. The same keys act on it in either view. `L` goes back to the summary view.

**Taking steps and undo**

- **Delay.** Steps taken with `y`, `e` and `Y` happen after 8 s. The mail leaves the list at once, and `u` brings it back. Anything still waiting happens when you quit.
- **`Y`.** It takes the checked archive, todo, unsubscribe and spam steps at once. Unsubscribed mail is archived once that is done.
- **A whole group.** On a group title, `y` and `Y` both take only that group's checked steps.
- **TODO and READ.** TODO can be taken as a group. READ suggestions cannot: read them one by one.

**Triage**

- `T` shows one mail at a time, alone, with its summary and suggested step on top.
- `y`/`e`/`t`/`U`/`X` act and go to the next mail. `s` skips a mail and `q` goes back.

**Learned suggestions**

- The view checks the history of steps for each sender. If the last three steps for a sender were the same, that step is suggested instead of the model's. Learned suggestions are marked `↺`.

**Summaries in the background**

The daemon sums up new unread Inbox mail after each sync (`auto`, on by default; it waits quietly while the model is not running), so the summary view usually opens with every line ready and only the overview to make. Lines are kept by Message-ID in `summaries.json` next to the index, so a mail is only summed up once. The mail's text is sent to the endpoint: with the default, to Google. Set `provider: openai` to keep it on your machines.

```yaml
summary:
  provider: openai                       # default: gemini (Google's API; needs api_key_cmd, api_key or $GEMINI_API_KEY)
  endpoint: http://localhost:1337/v1     # default with openai (Osaurus: osaurus serve)
  model: qwen3-4b-instruct-2507-4bit     # default: the first model listed; with gemini: gemini-3.5-flash-lite
  # api_key_cmd: security find-generic-password -s gemini-api-key -w   # prints the key
  language: English                      # default
  auto: true                             # default: the daemon sums up new mail as it comes
  pane: true                             # default: mailsync tui opens in the summary view (false: the list view)
  history: true                          # default: keep what you do with mail, for smarter suggestions
  parallel: 1                            # default: mails sent to the model at once (Ollama: 4)
  reasoning: none                        # optional: sent as reasoning_effort; none for a thinking model (qwen3:8b)
  fallback:                              # optional: used while endpoint does not answer
    endpoint: http://localhost:1337/v1
    model: qwen3-4b-instruct-2507-4bit
  fallbacks:                             # optional: more, tried in order after fallback
    - endpoint: http://<pc>:11435/v1     # e.g. the PC's CPU-only model while a game has the GPU
      model: qwen3-4b-cpu
```

**Speed.** Each mail takes about a second once the model is loaded; loading it again after Osaurus unloads it when idle takes 15–45 s, which the daemon pays in the background. Osaurus answers one request at a time, so `parallel` above 1 does not help there. Ollama answers several at once: on another machine with a GPU (a gaming PC, say), run Ollama with `OLLAMA_HOST=0.0.0.0`, `OLLAMA_NUM_PARALLEL=4` and `OLLAMA_KEEP_ALIVE=-1` (never unload), open port 11434 to your LAN only, and point mailsync at it: `endpoint: http://<pc>:11434/v1`, `model: qwen3:8b`, `reasoning: none` (qwen3:8b thinks before answering otherwise, which is slow and can use up the answer), `parallel: 4`. On an 8 GB card (RTX 2070) qwen3:8b fits with 4 at once given `OLLAMA_CONTEXT_LENGTH=2048` and `OLLAMA_KV_CACHE_TYPE=q8_0`; on ten test mails it chose the right step for all ten, the 4B model for seven. Mail text then goes over your LAN to that machine, and nowhere else (or keep Ollama on the PC's localhost and reach it through an SSH tunnel, `ssh -N -L 11435:127.0.0.1:11434 pc`, with `endpoint: http://localhost:11435/v1`). With `fallback` set to the Mac's Osaurus, summaries go on while the PC is off, asleep or gaming: an endpoint that refuses or drops the connection is left alone for a minute and the fallback answers; lines either model made count as summed up. `fallbacks` lists more endpoints, tried in order.

**Gaming on the PC.** A game needs the GPU memory qwen3:8b holds (6.5 of 8 GB). A user service on the PC, `ollama-gameguard`, checks every 10 s for a game (a Steam launch, `SteamLaunch AppId=`, or Proton/Wine's `wineserver`). During one it stops the GPU container and starts a CPU-only one (`ollama-cpu`, port 11435, limited to 4 cores with `--cpus 4` and a model made `FROM qwen3:4b-instruct-2507-q4_K_M` with `PARAMETER num_thread 4`, called `qwen3-4b-cpu`). It uses about 3 GB of RAM, no GPU memory, and takes about 1.7 s a mail on a Ryzen 7 7700. When the game ends, the GPU container comes back with qwen3:8b. With the CPU model as the first entry of `fallbacks` and the Mac's Osaurus after it, the Mac answers only when the PC is off. The model reads at most 2000 characters of each mail.

**Todoist.** With `todoist: {enabled: true}`, a mail made a todo (`t`, or a todo suggestion taken with `y`/`Y`) also becomes a task in the Todoist Inbox: the model's line as its title (or the subject), the sender, subject, date and Message-ID in its description (with a Gmail search link for Gmail accounts), and a due date when the line names one ("by Friday"). `t` on a todo completes it: the task is closed, the mail unstarred (synced first, so the server drops the star) and archived. A task completed in Todoist does the same: the daemon looks every `poll` (default 5m). The token comes from `token_cmd`, else the keychain item `todoist:token`, else the todoist CLI's `~/.config/todoist/config.json`. The task text goes to Todoist; the mail's body does not.

```yaml
todoist:
  enabled: true
  poll: 5m
```

**Calendar events.** `E` (also in the `l` menu of the summary view) sends the event in a mail to your calendar, through a plugin: see [Calendar events](#calendar-events-plugin-event).

**mailto: links.** `mailsync compose [mailto:LINK|ADDRESS]` writes a new mail in the terminal it runs in, as `n` does in the TUI: it asks for what the link lacks (To, else the subject), opens the editor, then shows the mail (`y` send, `e` edit, `d` discard). It takes to, cc, bcc, subject and body from the link and nothing else (no attachments, no sender). Nothing is sent without `y`. To open links with it:

```
# ~/.config/kitty/launch-actions.conf
protocol mailto
action launch --type=os-window /usr/local/bin/mailsync compose $URL

# ~/.config/linkroute/rules.yaml
- scheme: mailto
  open:
    mailsync: term:/usr/local/bin/mailsync compose
```

**Action history.** What you do with each mail in `mailsync tui` (archive, todo, open, read/unread, reply, forward, unsubscribe, spam) is appended to `actions.jsonl` next to the index, one JSON line per action: the sender, its domain and List-Id, the triage category, the model's line and suggestion, and whether you took it with `y`. It stays on this machine (mode 0600) and is what smarter suggestions will learn from (by sender, by list, how often the model is followed); `history: false` turns it off.

With qwen3-4b it takes about 2 s per mail once the model is loaded (the first call loads it, and switching models in Osaurus reloads, 20-80 s). Apple's on-device `foundation` model works too but makes up details more often.

**Writing mail.** As in neomutt (`askcc`): `n`, `r`, `R` and `f` ask To,
Cc, Bcc and Subject one by one in the bottom line (replies come filled in;
`enter` takes a line, `tab` completes an address from the index, again for
the next match, `esc` cancels, no To gives up), then open the draft in your
editor (`mail.editor`, else `$VISUAL`, `$EDITOR`, nvim), cursor in the text:

```
From: Your Name <you@gmail.com>
To: someone@example.com, Other <other@example.com>
Cc:
Bcc:
Subject: Hello
Attach: ~/Documents/report.pdf
Attach: ~/Downloads/photo.jpg

The text.
```

Save and quit, and the mail is shown for review: `y` sends, `e` edits again,
`d` discards. Quitting the editor without changing anything sends nothing. Mail
goes out through each account's `send_cmd` (default `msmtp -a <name>`; given
the recipients as arguments, the message on stdin), chosen by the From
address: an account's `from`, or its `user` when that is an address. Gmail
keeps a copy in Sent Mail itself. Drafts wait in `<state dir>/drafts/` until
sent or discarded.

```yaml
mail:
  name: Your Name            # in From
account:
  - name: cakmet
    send_cmd: msmtp -a personal         # another msmtp account (Gmail "send as")
  - name: icloud
    user: yourname
    from: yourname@icloud.com           # user is not an address
```

**HTML rendered inline (kitty).** In kitty (not inside tmux), HTML mail is drawn as it would look in a browser, inside the preview pane, by `mailsync-html`: a small renderer built on [Blitz](https://github.com/DioxusLabs/blitz) (Rust: Stylo CSS, Taffy layout, Vello CPU painting). It loads nothing from the network unless you press `I` or set `mail: {remote_images: true}` in the config, so tracking pixels stay blank; images attached to the mail (`cid:`) are shown. Build it once:

```sh
cd render && cargo build --release && cp target/release/mailsync-html /usr/local/bin/
```

`mailsync tui` finds it next to its own binary or in `PATH`; without it (or outside kitty) HTML mail is shown as text with `w3m`. `MAILSYNC_NO_IMAGES=1` turns the images off.

## Triage (important vs bulk)

With `views: {triage: true}` your one inbox sorts important mail (read one by one) above bulk mail (newsletters, notifications, automated mail: mark read in a batch). The daemon classifies every INBOX message and writes `triage.muttrc` in the state directory: neomutt scores (important 10, bulk 0; never negative, since neomutt deletes mail scored at or below `$score_threshold_delete`, default -1) and an index label (`%@triage@`: `imp` / `bulk`) and an `A` macro that marks the unread bulk mail read.

Mail is **bulk** when, in order:
1. you said so for its sender (`mailsync triage bulk ADDR`; your `important` overrides win over everything below);
2. its headers say it is list or automated mail: `List-Unsubscribe`, `List-Id`, `Precedence: bulk|list`, `Auto-Submitted`;
3. the body has unsubscribe wording (English, Japanese, Indonesian) or points to notification settings ("notification settings", "通知設定");
4. the sender is a robot address: `no-reply@`, `noreply@`, `notifications@`, `info@`, `alerts@`, `shipment-tracking@`, …

Everything else is **important**. On recent mail that keeps about 1 in 10 messages important: people, banks, bills, deliveries. Bills from a `no-reply@` address count as bulk: mark those senders important.

```sh
mailsync triage                       # unread INBOX, important first, with the rule that decided
mailsync triage -a                    # read mail too
mailsync triage important ADDR        # always important (-d: the whole domain, @example.com covers subdomains)
mailsync triage bulk ADDR
mailsync triage forget ADDR           # back to automatic
mailsync triage senders               # your overrides (state dir: senders.json)
```

`ADDR` `-` reads a message on stdin and uses its From. neomutt:

```muttrc
folder-hook . 'unscore *; set sort=threads; set sort_aux=reverse-last-date-received; set index_format="%S %D %-18.18n %s"'
folder-hook '[@]Inbox$' 'source ~/.local/state/mailsync/triage.muttrc; set use_threads=reverse; set sort=reverse-score; set sort_aux=last-date-received; set index_format="%S %D %@triage@ %-18.18n %s"'
# ,i / ,b: this sender is always important / always bulk, re-sorted at once (A: mark unread bulk read)
macro index,pager ,i "<enter-command>unset pipe_decode<enter><pipe-message>mailsync triage important -<enter><enter-command>set pipe_decode<enter><enter-command>source ~/.local/state/mailsync/triage.muttrc<enter>" "sender: always important"
macro index,pager ,b "<enter-command>unset pipe_decode<enter><pipe-message>mailsync triage bulk -<enter><enter-command>set pipe_decode<enter><enter-command>source ~/.local/state/mailsync/triage.muttrc<enter>" "sender: always bulk"
```

(`[@]`: a hook regex starting with `@` would be read as an alias shortcut. `use_threads=reverse` + `sort=reverse-score` keeps threads (so theme rules like `~(~N)` still colour rows) with important threads on top, newest first.) neomutt reads the scores when you open the inbox; mail that arrives while it's open is placed by sender (overrides, robot addresses) until you reopen it, because neomutt scores can't match headers.

## Newsletters (find and unsubscribe)

```sh
mailsync newsletters                 # senders you can unsubscribe from, most mail first (last 180 days)
mailsync newsletters -i              # interactive: space marks, u unsubscribes (asks y/n), o opens the page
mailsync newsletters unsubscribe ADDR...   # asks per sender; -y to skip asking
mailsync newsletters --days 365 --account caps --json
```

A newsletter is mail with a way out: a `List-Unsubscribe` header, or unsubscribe wording and a link in the body (English, Japanese, Indonesian: "unsubscribe", "配信停止", "配信の解除", "メール配信の設定", "berhenti berlangganan", …). Notification mail with an unsubscribe link (GitHub, GitLab, LinkedIn) is listed too.

`HOW` says what unsubscribing does: **one-click** sends the RFC 8058 POST (no browser; if the sender refuses it, the page opens instead), **link** opens the unsubscribe page, **mailto** opens a mail to the list, **no link** means the mail mentions unsubscribing but no link was found (`enter` in `-i` shows the newest mail's path). Unsubscribes are recorded in `unsubscribed.json` in the state directory; a sender that keeps mailing shows `still sending (N since MM-DD)`.

To file newsletters as they arrive, use the `newsletter: true` rule match below.

## Archiving from neomutt/mutt

**Recommended: tag-based archiving, native in the mail client.** Set `notmuch.archive_tag: archive`, and bind `e` to a notmuch tag change:

```muttrc
macro index e "<modify-labels-then-hide>+archive<enter><sync-mailbox>" "archive"
macro pager e "<exit><modify-labels-then-hide>+archive<enter><sync-mailbox>" "archive"
macro index E "<tag-prefix><modify-labels-then-hide>+archive<enter><sync-mailbox>" "archive tagged"
# Inbox view: exclude the tag, so archived mail disappears immediately
set spoolfile = "notmuch://?query=path:/INBOX/ and not tag:archive"
```

In the pager, `modify-labels-then-hide` can't hide the message, so the pager macro returns to the index first. With `not tag:archive` in the Inbox query, the `<sync-mailbox>` refresh drops the message at once, before the daemon has even moved the file.

Pressing `e` is instant: neomutt writes the tag and hides the message, with no shell-out. The daemon checks notmuch every ~3s for messages carrying `archive_tag` that are still in an INBOX folder, and archives each one the server's way:
- **Gmail:** the INBOX copy is removed. `push_deletes` drops the INBOX label, and All Mail is synced right away.
- **Other servers:** the file moves to the account's `archive_folder` (default `Archive`). `push_new` uploads it and `push_deletes` removes it from INBOX.

Then it runs `notmuch new` and your `tag_batch`, and syncs the affected folders. This works from a unified notmuch Inbox: the account is found from the file's path. Verified on a real Gmail account: tag → INBOX label gone on Gmail within ~15s, message kept in All Mail.

**Alternative: `mailsync archive`** archives a message piped into it (found by Message-ID). It also accepts `--id '<message-id>'`.
- With `pipe_decode` set, mutt/neomutt strip `Message-ID` from piped messages. Unset it around the pipe:
  ```muttrc
  macro index,pager e "<enter-command>unset pipe_decode<enter><pipe-message>mailsync archive<enter><enter-command>set pipe_decode<enter><sync-mailbox>" "archive"
  ```
- Needs `push_deletes = true`, and also `push_new = true` outside Gmail.

## OAuth2 (built-in oama)

mailsync includes a Go port of [oama-rs](https://github.com/drselump14/oama-rs), itself a Rust port of [oama](https://github.com/pdobsan/oama) by Peter Dobsan (BSD-3-Clause, see `internal/oauth/LICENSE`). No external `oama` binary is needed.
- **Compatible with oama:** it uses the same config file (`~/.config/oama/config.yaml`), the same token storage (gpg `~/.local/state/oama/<email>.oama` or keyring `service=oama account=<email>`), the same record format and the same per-email lock. mailsync and `oama` can be used side by side on the same credentials.
- **Flows:** browser authorization (auth code + PKCE, local callback server) and device code (RFC 8628, with `slow_down`).
- **Renewal:** automatic renewal 5 minutes before expiry. Rotated refresh tokens are saved.
- **Errors:** an `invalid_grant` error tells you to re-authorize.

```
mailsync auth <account>                 # authorize the account (opens the browser)
mailsync oauth authorize [--device] [--nohint] [--no-open] <service> <email>
mailsync oauth access <email>           # print a valid token (e.g. for msmtp passwordeval)
mailsync oauth renew|show <email>
mailsync oauth printenv | template
```

The OAuth client settings can live **in the mailsync config** (`oauth:` section, same fields as oama's config.yaml), so no separate oama config is needed. Without that section, mailsync reads `oama_config` (default `~/.config/oama/config.yaml`). Tokens are stored where oama keeps them either way.

```yaml
oauth:
  encryption: {tag: GPG, contents: YOURKEYID}   # or {tag: KEYRING}
  services:
    google: {client_id: ..., client_secret_cmd: "pass email/app | tail -1"}
general:
  # auto_reauth: true       # default
  # reauth_cooldown: 30m
```

**Automatic re-authorization.** Expired access tokens are always renewed silently. If Google or Microsoft revokes the grant itself (`invalid_grant`), or an account was never authorized, the daemon:
- opens the consent page in your browser,
- sends a notification,
- shows the account as `reauthorizing`,
- syncs as soon as you approve.

It tries at most once per `reauth_cooldown`, and gives up after 10 minutes if you don't approve. `mailsync auth <account>` starts the same flow by hand.

## Secrets in the keychain

```
mailsync secret set <account>                          # IMAP password (hidden prompt, then a login test)
mailsync secret set <service> client_id|client_secret  # OAuth client, e.g. google
mailsync secret status                                 # what is stored (never shows values)
mailsync secret delete <account> | <service> <field>
```

Secrets go to the macOS Keychain (service `mailsync`) or libsecret on Linux. Add `--stdin` to pipe a value in.
- **Password accounts** without `password_cmd` read `account:<name>`.
- **OAuth services** in the config's `oauth:` section with no `client_id`/`client_secret` read `oauth:<service>:client_id|client_secret`. A missing `client_secret` is fine for device-code flows.

So the config file can be free of secrets:

```yaml
oauth:
  encryption: {tag: GPG, contents: YOURKEYID}
  services:
    google:          # client_id / client_secret from the keychain
account:
  - name: icloud
    host: imap.mail.me.com
    user: me
    auth: password   # password from the keychain
```

## Sync progress (`mailsync progress`)

    mailsync progress

A live view of the running daemon, refreshed about 3 times a second over the control socket:
- **Per account:** state, a progress bar while syncing (folder k/n, plus downloads in the current folder, e.g. `2/4 INBOX · downloading 10/40`), elapsed time, last and next sync, and the last result or error.
- **Event log:** the daemon's recent INFO/WARN/ERROR lines, also available via `mailsync ctl events`.

Keys: `↑/↓` select · `s` sync selected · `a` sync all · `p` pause/resume · `r` renew OAuth token · `R` reload config · `q` quit.

If the daemon isn't running, the TUI says so and keeps retrying.

## offlineimap compatibility

mailsync stores everything in offlineimap's format. If you point it at offlineimap's `metadata` dir and `localfolders`, it carries on from offlineimap's state without downloading anything again, and offlineimap can carry on from mailsync's state too:

- **Message files:** `<ts>_<seq>.<pid>.<host>,U=<uid>,FMD5=<md5>:2,<flags>`. Messages with S go to `cur/`, the rest to `new/`. FMD5 is md5 of the local folder's visible name, so the remote name for folders renamed by nametrans.
- **Folder names:** raw modified UTF-7 (`&JxQ-`), with the remote delimiter replaced by `sep` (default `.`). `nametrans` is a TOML table mapping remote → local.
- **State files:**
  - `Account-<acct>/LocalStatus-sqlite/<folder>` (db_version 2)
  - `Repository-<acct>-Remote/FolderValidity/<folder>`
  - `Repository-<acct>-Local/FolderValidity/<folder>` (always `42`)
- **Lock:** `<metadata>/<acct>.lock` with `flock` (plus `fcntl` on Linux). This is the same lock offlineimap takes, so the two never sync the same account at the same time. If the account is locked, the daemon shows it as `locked`.

Verified against offlineimap 8.0.3:
- **Real data:** on a copy of a real Gmail account (INBOX plus a ~2k-message folder), mailsync downloaded nothing and pulled 2 flag changes. Afterwards, `offlineimap --dry-run` on the same data planned no actions.
- **Regression test:** `TestOfflineimapInterop` runs a full two-way mailsync session (reads, flags, a delete, a mutt-style move, a local draft, new server mail, nested and nametrans folders), then requires offlineimap's dry-run to plan nothing. Run it with:

      OFFLINEIMAP=$(which offlineimap) go test -run Interop ./internal/syncer/

## Shell completion (zsh)

    mailsync completion zsh > ~/.zfunc/_mailsync    # with fpath+=~/.zfunc before compinit

Completes every subcommand and flag, plus values taken from your config: account names, `account/folder` sync targets (from the folder list cached at each sync, so Tab never waits on the network), OAuth services and emails, and `client_id|client_secret` for `secret set`. It honours `-c <config>`.

## Behaviour

- **Read-only by default.** Folders are opened with EXAMINE and bodies fetched with BODY.PEEK[]. Without `push_*` the server is never modified. A local flag edit is kept until the server's flags change, and a message deleted locally is downloaded again.
- **`push_flags = true`:** three-way flag merge using the status DB as the common base. A change on either side is applied to both, and a removal on either side wins.
- **`push_deletes = true`:** a message deleted locally gets `\Deleted` and is removed with UID EXPUNGE. If the server lacks UIDPLUS, mailsync refuses: a plain EXPUNGE would also remove what other programs marked as deleted. Guard: if more than 10 messages *and* more than half the folder vanished locally, mailsync refuses and reports an error.
- **Gmail deletes = archive.** On Gmail every folder except All Mail is a label.
  - A local delete in a label folder (INBOX, custom labels, Starred) is pushed as `\Deleted` + EXPUNGE, and Gmail only removes that label. The message stays in All Mail, i.e. it's **archived**, not trashed.
  - A local delete in **All Mail** itself (your `archive` folder) is **not** pushed: the message stays archived on Gmail, stays deleted locally, and is not downloaded again (its status row is kept).
  - Detection uses the `X-GM-EXT-1` capability plus the `\All` special-use attribute (or the name `[Gmail]/All Mail`).
  - Note: offlineimap would try to delete it from All Mail.
  - Local deletes in Gmail's own Trash and Spam are not pushed either.
- **Other servers: archive, never delete.** A message leaves a server folder only when another copy is there: one uploaded in the same sync (a local move), or one in `archive_folder`. Without another copy it moves to `archive_folder`. Local deletes in `archive_folder` itself are not pushed. If the server has no such folder, nothing is removed and the sync reports an error.
- **UIDVALIDITY change:** the folder is skipped with an error, as offlineimap does. Nothing is deleted.
- **Lost status DB:** files with a valid `U=`/`FMD5` are adopted, not downloaded again.
- **`push_new = true`:** local-only messages are uploaded with APPEND, as offlineimap does. These are files with no UID or with another folder's FMD5, e.g. a message moved in mutt or a draft saved locally.
  - Flags go up with the message, and the Date header becomes INTERNALDATE (mtime if there is no Date).
  - The file is then renamed to `U=<APPENDUID>,FMD5=<folder>` and its status row written straight away, so a crash can't upload it twice.
  - Files marked `T` (deleted) are skipped.
  - Guard: if more than 50 messages *and* more than half the folder look local-only, mailsync refuses, since that usually means a `sep`/`nametrans` mismatch.
  - A move in mutt is therefore an upload to the new folder plus a `push_deletes` in the old one.
  - **On Gmail this is just relabelling:** Gmail matches APPENDs by Message-ID, so uploading a message it already has adds the label and creates no duplicate. Verified on a real account: a mutt move between labels, and APPENDs to All Mail with identical and with different bytes, all left one copy.
- Without `push_new`, local-only messages are left alone and counted (`local-only` in the summary).
- **Filters:** `folders_include`/`folders_exclude` match the exact name (`[Gmail]/Trash` works literally) or a glob where `*` also crosses `/`.
- **CONDSTORE (incremental):** on servers with CONDSTORE (Gmail, Dovecot, Fastmail), mailsync stores the SELECT-time HIGHESTMODSEQ, UIDNEXT and EXISTS per folder in `<state_dir>/mailsync-condstore/` (offlineimap ignores this directory).
  - If all three are unchanged, nothing is fetched.
  - Otherwise mailsync runs `UID SEARCH ALL` (to catch expunges) plus `FETCH CHANGEDSINCE`.
  - It falls back to a full `UID FETCH 1:* FLAGS` on the first sync, when UIDVALIDITY changed, or when the status DB is empty.
  - Measured on a ~200k-message Gmail All Mail: full fetch 68 s, nothing changed 24 ms, changes since an older MODSEQ 3.5 s.
  - Check it on any folder (read-only): `mailsync verify-condstore <acct>/<folder>`.
  - Each folder reports its mode in the sync summary (`· 1 unchanged, 2 incremental, 1 full`), the daemon log (`mode=`) and the TUI (`[incremental]`):
    - `unchanged`: nothing changed, nothing fetched
    - `incremental`: UID SEARCH + CHANGEDSINCE
    - `full`: full flag fetch
    - `empty`: the folder has no messages
- **IDLE:** one connection per folder listed in `idle`. EXISTS, EXPUNGE or FETCH from the server triggers a sync of that folder.
- **OAuth2:** each login gets a token from the built-in oama (or `oama access` with `oauth = "oama"`). If the server rejects it, mailsync forces a renewal and retries once. If that also fails, the account goes to `needs-reauth` and you get a notification (with `notify = true`). Fix it with `mailsync auth <acct>`.
- **`postsync_hook` (per account):** runs after any sync of that account that changed something. It gets `MAILSYNC_ACCOUNT` and `MAILSYNC_NEW` (the number of new messages).

## Post-sync pipeline: notmuch, hooks, notifications

After any sync that changed mail, one pipeline runs: **on_new_mail rules** → **notmuch** → **postsync commands** → **new-mail notification**.
- **Serialized:** only one pipeline runs at a time.
- **Debounced in the daemon:** changes within `[notmuch] debounce`, default 2s, are batched into one run.
- **One-shot:** `mailsync sync` runs the pipeline once at the end.

```yaml
postsync:
  commands: ["sketchybar --trigger notmuch_updated"]  # sh -c; MAILSYNC_ACCOUNTS, MAILSYNC_NEW set
  notify: true                    # default true
  notifier: terminal-notifier     # default; osascript fallback if missing; osascript | none | a compatible binary
  notify_folders: [INBOX]         # default; only unread new mail here triggers a notification
  notify_max_age: 24h             # default; skip mail that arrived longer ago (0s = no limit)
  notify_click: open -a kitty     # optional: shell command when the notification is clicked
  sound: default                  # none = silent
```

**Notifications:**
- **mailsync's own notifier (optional):** `notifier/build.sh` compiles [terminal-notifier](https://github.com/julienXX/terminal-notifier) from source (a checkout next to this repo, cloned when missing; needs Xcode and `rsvg-convert`) as `~/.local/state/mailsync/mailsync-notifier.app`. It gets its own name and bundle id, and the icon in `notifier/icon.svg`, so notifications show the mailsync icon and have their own entry in System Settings > Notifications. A symlink `/Applications/mailsync-notifier.app` points to it, since Notification Center shows the icon of an app it finds there. With `notifier` left at the default, mailsync uses it when it is there. `notifier/build.sh uninstall` removes it.
- **One-time codes stay on screen:** the same script builds a second app, "mailsync codes" (`mailsync-codes.app`), used only by `mailsync plugin otp`. macOS sets per app whether notifications stay, so set "mailsync codes" to Persistent in System Settings > Notifications if codes still disappear. Without this app, or when it isn't allowed, codes show as normal notifications.
- **One per account,** replacing the previous one for that account (`-group mailsync-<account>`).
- **One new message:** title = sender · account, subtitle = subject, message = the first ~80 characters of the body. The body is decoded from quoted-printable or base64 in any charset; plain text is preferred over HTML, and quoted reply lines are dropped.
- **Several:** "account: N new", the first 3 senders and subjects, then "+M more".
- **Decoding:** sender and subject are decoded from RFC 2047 in any charset, including ISO-2022-JP and Shift_JIS.
- **Only unread mail in `notify_folders`** triggers them. On Gmail every INBOX message also arrives in All Mail, so watching only INBOX avoids double alerts. Already-read mail (sent mail, mail read on your phone) never triggers one.
- **Never twice for the same message.** Notified Message-IDs are remembered for 90 days in `<state_dir>/notified.json`. A message archived or deleted and then restored to INBOX (Gmail gives it a new UID, so it's downloaded again), or the same mail reaching two of your accounts, doesn't alert again.
- **Only real arrivals.** Mail whose server arrival time (INTERNALDATE) is older than `notify_max_age` (default 24h) is skipped, e.g. old mail moved back into INBOX.
- **Errors:** login-failure alerts (`[general] notify = true`) use the same notifier.

Commands:

    mailsync postsync check         # notmuch + notifier setup
    mailsync postsync test-notify   # send a test notification
    mailsync postsync               # run the pipeline now

### Rules for new mail (`on_new_mail`)

Rules act on new unread mail in `notify_folders`. They run before notmuch runs and before notifications are shown. Each rule has a `match` part and says what to do with matching mail.

```yaml
on_new_mail:
  - name: otp                      # one-time codes: copy + notify with the code
    match: { otp: true, max_age: 10m }
    run: mailsync plugin otp       # instead of the plain new-mail notification
    notify: false
  - name: newsletters               # anything you can unsubscribe from (English, Japanese, Indonesian)
    match: { newsletter: true }
    notify: false
    actions: [read, archive]
  - name: boss
    match: { from: 'boss@example\.com', subject: urgent }
    sound: Sosumi
```

#### Match

A rule matches only if every field it gives matches. Text fields are Go regular expressions. They are case-insensitive unless the pattern says `(?-i)`.

| Field | Matches |
| --- | --- |
| `account` | The account name. |
| `folder` | The server folder name, e.g. `INBOX`. |
| `from` | The sender address, or `Name <addr>`. |
| `to` | To and Cc. |
| `subject` | The subject. |
| `body` | The decoded text of the body. |
| `otp` | `true` or `false`. `true` if a one-time code was found. |
| `newsletter` | `true` or `false`. `true` if the mail offers a way to unsubscribe: a `List-Unsubscribe` header, or unsubscribe wording and a link in the body ("unsubscribe", "opt out", "配信停止", "配信の解除", "メール配信の設定", "berhenti berlangganan", …). Calendar invitations don't count. |
| `max_age` | The arrival time. The mail must have arrived within this time, e.g. `10m`. |

One-time codes are detected locally by keywords in English, Japanese and a few other languages. A code is 4 to 8 digits (or a mixed code like `K7Q2ZP`) near words such as "verification code", "one-time password", "認証コード", "ワンタイムパスワード" or "OTP". Years, amounts, dates, times, postal codes, order and phone numbers, meeting passcodes (Zoom, Teams) and booking confirmation codes are skipped. Codes are never logged.

#### What a rule can do

| Key | Effect |
| --- | --- |
| `notify` | `notify: false` shows no new-mail notification for the mail. |
| `sound` | Plays a different notification sound. |
| `actions` | A list of `read` (set \Seen), `flag` and `archive` (like `mailsync archive`). |
| `run` | Runs a plugin: any command, run with `sh -c`. Its output is discarded because it may hold codes. A leading `mailsync ` runs this same binary, so it works under launchd's PATH. |
| `continue` | `continue: true` lets later matching rules apply too. |

See [Plugins](#plugins).

#### How rules run

- Rules run in order. The first matching rule wins, unless it sets `continue: true`.
- With `continue: true`, later matching rules apply too. The last `notify` and `sound` set win. Actions add up, without duplicates. Every `run` runs.
- For each message, plugins run first, then actions.
- A `run` that fails (non-zero exit) is logged. It does not stop the actions.
- Actions are synced to the server right away when the daemon runs. This needs `push_flags` / `push_deletes` as usual. Without the daemon, flag and archive changes reach the server at the next sync.
- Each message is handled once. It is remembered by Message-ID, like notifications.
- A mail silenced by `notify: false` is remembered, so a re-download does not notify either.
- Mail older than `postsync.notify_max_age` (default 24h) is not handled by rules. Old mail moved back to the INBOX is left alone.
- A rule without `name` is called `#1`, `#2`, ... by its position.
- A bad pattern or an unknown action is a config error.

#### Recipes

Flag mail about invoices:

```yaml
on_new_mail:
  - name: invoices
    match: { subject: invoice }
    actions: [flag]
```

Read and archive newsletters in one account without a notification:

```yaml
on_new_mail:
  - name: work-newsletters
    match: { account: work, newsletter: true }
    notify: false
    actions: [read, archive]
```

Play a sound for one sender and let later rules apply too:

```yaml
on_new_mail:
  - name: boss
    match: { from: 'boss@example\.com' }
    sound: Sosumi
    continue: true
  - name: urgent
    match: { subject: urgent }
    actions: [flag]
```

#### Try a rule

Test rules without acting on the mail:

    mailsync rules test ~/.mail/work/INBOX/cur/1733…   # or pipe a message: mutt <pipe-message>

It prints the matching rules, the notification, the actions and the plugins. The code itself is not printed. `max_age` is ignored.

### notmuch

```yaml
notmuch:
  enabled: true
  tag_batch: ~/.config/notmuch/tag-rules   # notmuch tag --batch --input=FILE
  after: ["some-command"]                  # optional: run right after tagging, before postsync.commands
  # cmd: notmuch   config: ~/.notmuch-config   debounce: 2s
```

After any sync that changed mail, mailsync runs `notmuch new --quiet`, then `notmuch tag --batch` (if `tag_batch` is set), then each `after` command (`sh -c`).
- **Serialized:** notmuch allows only one writer at a time, so runs never overlap.
- **Debounced in the daemon:** syncs that finish within `debounce` of each other (several accounts, an IDLE burst) share one notmuch run.
- **One-shot:** `mailsync sync` runs notmuch once at the end.
- **Environment:** commands get `MAILSYNC_ACCOUNTS` (comma list of accounts that changed) and `MAILSYNC_NEW` (number of new messages).
- **Flags:** with `maildir.synchronize_flags = true` (the notmuch default), flag changes mailsync makes by renaming files reach notmuch tags on the next `notmuch new`.

`mailsync postsync check` also verifies that notmuch is reachable, that `tag_batch` exists, and that every account maildir is inside notmuch's `mail_root`. The daemon runs the same check at startup and logs a warning for anything wrong.

`[notmuch]` plus `[postsync]` replace an offlineimap `postsynchook` script like `notmuch new; notmuch tag --batch …; notify-script; sketchybar …`. The built-in notification replaces the notify script.

## Plugins

A plugin is any command that runs with `sh -c` and gets JSON on stdin. There are two hooks. One runs on new mail, the other when you send the event in a mail to your calendar. If the command starts with `mailsync `, it runs this same binary in both hooks, so it also works under launchd's PATH.

| | New mail | Calendar events |
|---|---|---|
| Set in | `run` of an `on_new_mail` rule | `calendar.run` |
| When it runs | A new unread mail in `notify_folders` matches the rule. This happens before notmuch runs and before notifications are shown. | You press `E` in the mail reader (also in the `l` menu of the summary view), or run `mailsync act event <message-id>` |
| stdin | The message as JSON | The event as JSON |
| Environment | `MAILSYNC_RULE`, `MAILSYNC_ACCOUNT`, `MAILSYNC_CONFIG` | `MAILSYNC_EVENT_LINE`, `MAILSYNC_ACCOUNT`, `MAILSYNC_CONFIG` |
| Output | Discarded, because it may hold codes. A non-zero exit is logged. | The last stdout line is shown in the status line. On a non-zero exit, the last stderr line is shown as the error. |
| Time limit | 30 s | 30 minutes, because the plugin may wait for the user |
| Built-in plugin | `mailsync plugin otp` | `mailsync plugin event` |

See [rules](#rules-for-new-mail-on_new_mail) for how new-mail rules match and run.

### One-time codes (`plugin otp`)

`mailsync plugin otp` copies the code with `pbcopy`. It also shows a notification titled "482913 · Sender", with the subject and account below. Use it in a rule instead of the plain new-mail notification:

```yaml
on_new_mail:
  - name: otp                      # one-time codes: copy + notify with the code
    match: { otp: true, max_age: 10m }
    run: mailsync plugin otp       # instead of the plain new-mail notification
    notify: false
```

Flags:

- `--no-clipboard`: do not copy the code.
- `--no-notify`: do not show the notification.

The optional "mailsync codes" notifier app keeps code notifications on screen (see Notifications).

How codes are found is described under [Match](#match). Codes are never logged.

### Calendar events (`plugin event`)

`E` reads the event a mail is about and hands it to the calendar plugin. You can also press `E` in the `l` menu of the summary view. `mailsync act event <message-id>` does the same as `E` for an Inbox mail. With `run: here`, it adds the event without asking.

If the mail has an invitation, its own data is used: title, time, place and a plain repeat. Otherwise the summary's model reads the text. It reads up to 6000 characters and sends them to the same endpoint as for summaries. Times with a zone are converted to local time. The notes get the meeting link and the mail's subject and sender. The mail itself is not changed.

By default, the built-in plugin opens qkal's add screen in a separate kitty window, with the event filled in. It uses `qkal add --text`, so you need a qkal version that has it. In that window:

- Edit the text with the live preview. The day's other events are shown beside it.
- `ctrl+t` picks another calendar.
- `enter` adds the event and closes the window.
- `esc esc` cancels.

Anything to check is shown under the text, for example a date in the past or a repeat that could not be carried over. The window starts in the qkal calendar named like the mail account, or in the default calendar if there is none.

`calendar.run` changes this:

```yaml
calendar:
  run: mailsync plugin event             # default
  # run: mailsync plugin event --window overlay --calendar work   # --window os-window|tab|window|overlay, --title T
  # run: mailsync plugin event --yes     # add it right away, no window
  # run: here                            # a box in mailsync tui itself (the default without kitty)
  # run: ~/bin/my-calendar               # your own plugin
```

`mailsync plugin event` flags:

- `--window os-window|tab|window|overlay`: the kind of kitty window. Default `os-window`.
- `--title T`: the window title. Default "qkal add".
- `--calendar C`: the qkal calendar to add to. Default: the one named like the mail account, else qkal's default.
- `--yes`: add the event right away, with no window.

### Write your own

A plugin is any command, run with `sh -c`. It gets JSON on stdin and the environment variables from the table above.

A new-mail plugin gets the message:

```json
{"account":"work","folder":"INBOX","path":"/…/INBOX/new/1733…,U=123,FMD5=…:2,",
 "message_id":"<…>","from":"Example","from_addr":"no-reply@example.com","to":"you@example.com",
 "subject":"Your code","date":"2026-12-03T10:15:00+09:00","preview":"…","otp":"482913","rule":"otp",
 "unsubscribe":{"newsletter":true,"one_click":true,"url":"https://…","source":"header"}}
```

`unsubscribe` is only there when a rule used `newsletter:`. `path` is the file as it was delivered. The client may have renamed it since then, because flags are part of the name. To find the file, look in `cur/` and `new/` for the same name before `:2,`.

A calendar plugin gets the event. Empty fields are left out, except `title`, `start`, `all_day`, `line` and `mail`:

```json
{"title":"Planning","start":"2026-12-21T14:00:00+09:00","end":"2026-12-21T15:00:00+09:00","all_day":false,
 "place":"Room 3","notes":"https://meet.google.com/…\nMail: Plan (Aiko)","every":"week","until":"2027-03-01",
 "line":"\"Planning\" 2026-12-21 14:00-15:00 every week until 2027-03-01 /work @ \"Room 3\" :: …",
 "warnings":["…"],"mail":{"account":"work","message_id":"…","from":"Aiko <aiko@example.com>","subject":"Plan","path":"/…"}}
```

With `all_day`, `start` and `end` are dates, and `end` is the last day. `MAILSYNC_EVENT_LINE` holds the event in qkal's syntax. A calendar plugin has no terminal. If it needs to ask the user something, it must open its own window.

**Security:** all text in the JSON comes from a mail. Quote it, and never `eval` it.

This calendar plugin keeps a text file instead of a calendar:

```sh
#!/bin/sh
jq -r '"\(.start)  \(.title)"' >> ~/events.txt && echo "noted in events.txt"
```

This new-mail plugin appends the sender and subject of each matching mail to a file:

```sh
#!/bin/sh
jq -r '"\(.from_addr)  \(.subject)"' >> ~/mail-log.txt
```

Use it in a rule. Rules run in order and the first matching rule wins, so `continue: true` lets the next rules run as well:

```yaml
on_new_mail:
  - name: log
    match: { account: work }
    run: ~/bin/mail-log
    continue: true
```

**Tip:** to test a plugin, pipe one JSON line into it:

```sh
echo '{"title":"Planning","start":"2026-12-21T14:00:00+09:00","all_day":false}' | ~/bin/my-calendar
```

`mailsync rules test <file>` prints the matching rules and the plugins they would run, without running them.

## IMAP through Elixir

With `imap_backend: elixir` in an account, all its IMAP work (IDLE, sync, spam) is done by a separate service, `imapd/`, built on [ex_imap](../ex_imap). The default is `go`. Config, sign-in, maildirs and the sync rules stay in Go.

```sh
imapd/install.sh             # build, install and start it (LaunchAgent local.mailsync-imap)
imapd/install.sh uninstall   # back to Go: takes imap_backend out of the config too
```

- After changing `imap_backend`, `idle` or an account's server, restart both: `launchctl kickstart -k gui/$(id -u)/local.mailsync-imap`, and the same for `local.mailsync`.
- It keeps the connections open, and asks for the state of INBOX every 10 s next to IDLE, since Gmail reports changes late or not at all.
- Logs: `~/.local/state/mailsync-elixir/watch.jsonl` (connections, changes) and `~/Library/Logs/mailsync-imap.log` (crashes).
- Tests with the real service: `MAILSYNC_IMAPD_RELEASE=<release>/bin/mailsync_imap go test ./internal/imapd`.

## Not yet

- Detecting folder deletes and renames on the server
