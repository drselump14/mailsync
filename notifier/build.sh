#!/bin/sh
# Build mailsync's own notifier: terminal-notifier compiled from source,
# renamed "mailsync" with its own bundle id and icon, so notifications show
# the mailsync icon and have their own entry in System Settings >
# Notifications. mailsync uses it when notifier is left at the default.
#
#   notifier/build.sh              build and install
#   notifier/build.sh uninstall    remove it (mailsync falls back to
#                                  terminal-notifier, then osascript)
#
# TN_SRC: a terminal-notifier checkout (default ../terminal-notifier next
# to this repo; cloned there when missing).
# LINK: the /Applications symlink to it (default
# /Applications/mailsync-notifier.app).
# DEST: where the app goes (default ~/.local/state/mailsync, mailsync's
# state dir).
set -eu

HERE=$(cd "$(dirname "$0")" && pwd)
TN_SRC=${TN_SRC:-$(cd "$HERE/../.." && pwd)/terminal-notifier}
DEST=${DEST:-$HOME/.local/state/mailsync}
APP="$DEST/mailsync-notifier.app"
# A symlink in /Applications, as wa-notifier has: Notification Center
# shows the icon of an app it finds there.
LINK=${LINK:-/Applications/mailsync-notifier.app}
ID=fr.julienxx.oss.terminal-notifier.mailsync
LSREGISTER=/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister

if [ "${1:-}" = uninstall ]; then
	[ -d "$APP" ] && "$LSREGISTER" -u "$APP" 2>/dev/null || true
	rm -rf "$APP"
	[ -L "$LINK" ] && rm -f "$LINK"
	echo "removed $APP and $LINK"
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

echo "installing ${APP}…"
mkdir -p "$DEST"
[ -d "$APP" ] && "$LSREGISTER" -u "$APP" 2>/dev/null || true
rm -rf "$APP"
cp -R "$WORK/build/Release/terminal-notifier.app" "$APP"
PLIST="$APP/Contents/Info.plist"
rm -f "$APP/Contents/Resources/"*.icns
cp "$WORK/icon.icns" "$APP/Contents/Resources/icon.icns"
/usr/libexec/PlistBuddy \
	-c "Set :CFBundleIdentifier $ID" \
	-c "Set :CFBundleName mailsync" \
	-c "Delete :CFBundleIconFile" \
	-c "Add :CFBundleIconFile string icon" \
	"$PLIST"
/usr/libexec/PlistBuddy -c "Delete :CFBundleDisplayName" "$PLIST" 2>/dev/null || true
/usr/libexec/PlistBuddy -c "Add :CFBundleDisplayName string mailsync" "$PLIST"
codesign --force --deep --sign - "$APP" 2>/dev/null
if [ -e "$LINK" ] && [ ! -L "$LINK" ]; then
	echo "$LINK exists and is not a symlink: left alone"
else
	ln -sfn "$APP" "$LINK"
	"$LSREGISTER" -f "$LINK"
fi
"$LSREGISTER" -f "$APP"

"$APP/Contents/MacOS/terminal-notifier" -title mailsync -message "Notifications now come with the mailsync icon." -group mailsync-setup >/dev/null 2>&1 || true
echo "done: $APP"
echo "(allow it in System Settings > Notifications > mailsync if nothing showed up)"
