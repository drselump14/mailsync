#!/bin/sh
# Build mailsync's own notifier: terminal-notifier compiled from source,
# renamed "mailsync" with its own bundle id and icon, so notifications show
# the mailsync icon and have their own entry in System Settings >
# Notifications. mailsync uses it when notifier is left at the default.
#
# A second copy, "mailsync codes", shows one-time codes: macOS sets per app
# whether notifications stay on screen, and only codes should.
#
#   notifier/build.sh              build and install both
#   notifier/build.sh uninstall    remove them (mailsync falls back to
#                                  terminal-notifier, then osascript)
#
# TN_SRC: a terminal-notifier checkout (default ../terminal-notifier next
# to this repo; cloned there when missing).
# LINKS: where their symlinks go (default /Applications).
# DEST: where the apps go (default ~/.local/state/mailsync, mailsync's
# state dir).
set -eu

HERE=$(cd "$(dirname "$0")" && pwd)
TN_SRC=${TN_SRC:-$(cd "$HERE/../.." && pwd)/terminal-notifier}
DEST=${DEST:-$HOME/.local/state/mailsync}
# Symlinks in /Applications, as wa-notifier has: Notification Center
# shows the icon of an app it finds there.
LINKS=${LINKS:-/Applications}
ID=fr.julienxx.oss.terminal-notifier.mailsync
LSREGISTER=/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister

if [ "${1:-}" = uninstall ]; then
	for name in mailsync-notifier mailsync-codes; do
		APP="$DEST/$name.app" LINK="$LINKS/$name.app"
		[ -d "$APP" ] && "$LSREGISTER" -u "$APP" 2>/dev/null || true
		rm -rf "$APP"
		[ -L "$LINK" ] && rm -f "$LINK"
		echo "removed $APP and $LINK"
	done
	exit 0
fi

if [ ! -d "$TN_SRC" ]; then
	echo "cloning terminal-notifier into ${TN_SRC}…"
	git clone --depth 1 https://github.com/julienXX/terminal-notifier.git "$TN_SRC"
fi

WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

echo "compiling terminal-notifier…"
xcodebuild -quiet -project "$TN_SRC/Terminal Notifier.xcodeproj" -target terminal-notifier \
	-configuration Release SYMROOT="$WORK/build" OBJROOT="$WORK/obj" \
	MACOSX_DEPLOYMENT_TARGET=12.0 CODE_SIGN_IDENTITY=- CODE_SIGNING_REQUIRED=NO >/dev/null

echo "drawing the icon…"
SET="$WORK/icon.iconset"
mkdir -p "$SET"
for s in 16 32 128 256 512; do
	rsvg-convert -w $s -h $s "$HERE/icon.svg" -o "$SET/icon_${s}x${s}.png"
	rsvg-convert -w $((s * 2)) -h $((s * 2)) "$HERE/icon.svg" -o "$SET/icon_${s}x${s}@2x.png"
done
iconutil -c icns "$SET" -o "$WORK/icon.icns"

# install_app FILE BUNDLE_ID NAME [ALERT_STYLE]
install_app() {
	APP="$DEST/$1.app" LINK="$LINKS/$1.app"
	echo "installing ${APP}…"
	mkdir -p "$DEST"
	[ -d "$APP" ] && "$LSREGISTER" -u "$APP" 2>/dev/null || true
	rm -rf "$APP"
	cp -R "$WORK/build/Release/terminal-notifier.app" "$APP"
	PLIST="$APP/Contents/Info.plist"
	rm -f "$APP/Contents/Resources/"*.icns
	cp "$WORK/icon.icns" "$APP/Contents/Resources/icon.icns"
	/usr/libexec/PlistBuddy \
		-c "Set :CFBundleIdentifier $2" \
		-c "Set :CFBundleName $3" \
		-c "Delete :CFBundleIconFile" \
		-c "Add :CFBundleIconFile string icon" \
		"$PLIST"
	/usr/libexec/PlistBuddy -c "Delete :CFBundleDisplayName" "$PLIST" 2>/dev/null || true
	/usr/libexec/PlistBuddy -c "Add :CFBundleDisplayName string $3" "$PLIST"
	if [ -n "${4:-}" ]; then
		/usr/libexec/PlistBuddy -c "Add :NSUserNotificationAlertStyle string $4" "$PLIST"
	fi
	codesign --force --deep --sign - "$APP" 2>/dev/null
	if [ -e "$LINK" ] && [ ! -L "$LINK" ]; then
		echo "$LINK exists and is not a symlink: left alone"
	else
		ln -sfn "$APP" "$LINK"
		"$LSREGISTER" -f "$LINK"
	fi
	"$LSREGISTER" -f "$APP"
}

install_app mailsync-notifier "$ID" mailsync
install_app mailsync-codes "$ID.codes" "mailsync codes" alert

TN=Contents/MacOS/terminal-notifier
"$DEST/mailsync-notifier.app/$TN" -title mailsync -message "Notifications now come with the mailsync icon." -group mailsync-setup >/dev/null 2>&1 || true
"$DEST/mailsync-codes.app/$TN" -title "mailsync codes" -message "One-time codes stay here until you dismiss them." -group mailsync-setup >/dev/null 2>&1 || true
echo "done: $DEST/mailsync-notifier.app, $DEST/mailsync-codes.app"
echo "In System Settings > Notifications: allow both, and set \"mailsync codes\" to"
echo "Persistent (Alerts on older macOS) if its notification went away by itself."
