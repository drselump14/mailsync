#!/bin/sh
# Builds the Elixir IMAP service and runs it as a LaunchAgent.
#   imapd/install.sh             build, install, (re)start
#   imapd/install.sh uninstall   back to go-imap: also takes imap_backend out of
#                                the config and restarts the daemon
set -eu
label=local.mailsync-imap
plist="$HOME/Library/LaunchAgents/$label.plist"
share="$HOME/.local/share/mailsync-elixir"
state="$HOME/.local/state/mailsync-elixir"
config="${MAILSYNC_CONFIG:-$HOME/.config/mailsync/config.yaml}"
domain="gui/$(id -u)"

stop() {
	launchctl bootout "$domain/$label" 2>/dev/null || return 0
	while launchctl print "$domain/$label" >/dev/null 2>&1; do sleep 0.2; done
}

if [ "${1:-}" = uninstall ]; then
	cp -p "$config" "$config.bak-elixir"
	sed '/^ *imap_backend: elixir *$/d' "$config.bak-elixir" >"$config"
	launchctl kickstart -k "$domain/local.mailsync"
	stop
	rm -f "$plist"
	echo "Go does the IMAP work again (config before: $config.bak-elixir)."
	exit
fi

cd "$(dirname "$0")"
export MISE_ERLANG_VERSION=28.1.1 MISE_ELIXIR_VERSION=1.19.5-otp-28 MIX_ENV=prod
rm -rf "$share/release.new"
mise exec -- mix release --overwrite --path "$share/release.new"
mkdir -p "$state" "$HOME/Library/Logs"
stop
rm -rf "$share/release"
mv "$share/release.new" "$share/release"
cat >"$plist" <<P
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>$label</string>
	<key>ProgramArguments</key>
	<array><string>$share/release/bin/mailsync_imap</string><string>start</string></array>
	<key>EnvironmentVariables</key>
	<dict>
		<key>LANG</key><string>en_US.UTF-8</string>
		<key>PATH</key><string>/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>
		<key>RELEASE_DISTRIBUTION</key><string>none</string>
		<key>MAILSYNC_BIN</key><string>/usr/local/bin/mailsync</string>
		<key>MAILSYNC_IMAP_ACCOUNTS</key><string>auto</string>
		<key>MAILSYNC_IMAP_MODE</key><string>sync</string>
		<key>MAILSYNC_IMAP_API</key><string>on</string>
		<key>MAILSYNC_IMAP_WRITES</key><string>on</string>
		<key>MAILSYNC_IMAP_POLL_SECONDS</key><string>10</string>
		<key>MAILSYNC_IMAP_LOG</key><string>$state/watch.jsonl</string>
	</dict>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><true/>
	<key>ThrottleInterval</key><integer>10</integer>
	<key>StandardOutPath</key><string>$HOME/Library/Logs/mailsync-imap.log</string>
	<key>StandardErrorPath</key><string>$HOME/Library/Logs/mailsync-imap.log</string>
</dict>
</plist>
P
launchctl bootstrap "$domain" "$plist"
echo "$label runs, for the accounts with imap_backend: elixir."
