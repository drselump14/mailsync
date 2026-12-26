#!/usr/bin/env python3
"""Compares the watcher logs with the INBOX changes that the mailsync daemon synced.

For each change the daemon found on the server: when each watcher reported
something, relative to the start of the daemon's sync. "-" means nothing within
the window. The daemon's log is the reference, so a mail that the daemon missed
as well is only visible as an event without a daemon sync.
"""
import datetime as dt, json, os, re, sys

HOME = os.path.expanduser("~")
STATE = HOME + "/.local/state/mailsync-elixir/"
LOGS = {
    "ex 9m": ("watch.jsonl", None),
    "ex 28m": ("watch28.jsonl", None),
    "go 28m": ("watch-go.jsonl", None),
    "poll 10s": ("watch-poll.jsonl", "poll"),
}
ACCOUNT = "botoks"
BEFORE, AFTER = 45, 90  # seconds


def parse(text):
    return dt.datetime.fromisoformat(text.replace("Z", "+00:00"))


watchers = {}
for name, (file, via) in LOGS.items():
    with open(STATE + file) as f:
        watchers[name] = [e for e in map(json.loads, f) if e["event"] != "changed" or e.get("via") == via]
    for e in watchers[name]:
        e["at"] = parse(e["at"])

# From when all were connected.
start = max(next(e["at"] for e in w if e["event"] in ("ready", "poll_started")) for w in watchers.values())
if len(sys.argv) > 1:
    start = parse(sys.argv[1])

daemon, change = [], None
with open(HOME + "/Library/Logs/mailsync.log", errors="replace") as f:
    for line in f:
        if f"account={ACCOUNT} " not in line:
            continue
        if 'msg="folder synced"' in line and " folder=INBOX " in line:
            new, gone = (int(re.search(rf" {k}=(\d+)", line)[1]) for k in ("new", "deleted"))
            change = f"+{new} -{gone}" if new or gone else None
        elif 'msg="sync ok"' in line and change:
            took = re.search(r"errors \((?:(\d+)m)?([\d.]+)(m?s)\)", line)
            secs = float(took[2]) / (1000 if took[3] == "ms" else 1) + 60 * int(took[1] or 0)
            at = parse(line[5:].split(" ")[0]) - dt.timedelta(seconds=secs)
            if at > start:
                daemon.append((at, change))
            change = None

print(f"since {start.astimezone():%m-%d %H:%M:%S}; daemon found {len(daemon)} changes\n")
print("daemon sync     change  " + "".join(f"{n:>9}" for n in watchers))
missed = dict.fromkeys(watchers, 0)
for at, what in daemon:
    row = ""
    for name, events in watchers.items():
        gaps = [(e["at"] - at).total_seconds() for e in events if e["event"] == "changed"]
        gaps = [g for g in gaps if -BEFORE < g < AFTER]
        missed[name] += not gaps
        row += f"{min(gaps, key=abs):>+8.1f}s" if gaps else f"{'-':>9}"
    print(f"{at.astimezone():%m-%d %H:%M:%S}  {what:<7}{row}")
print()
for name, events in watchers.items():
    count = lambda kind: sum(e["event"] == kind and e["at"] >= start for e in events)
    print(f"{name}: missed {missed[name]}/{len(daemon)}, events {count('changed')}, "
          f"lost {count('lost')}, woke {count('woke')}")
