#!/bin/sh
# Records docs/tui-html.gif: HTML mail drawn in the terminal. vhs cannot show
# kitty's images, so this films a kitty window of its own (macOS; needs kitty,
# mailsync-html, ImageMagick and the Screen Recording permission).
# Run by record.sh: html.sh HOME MAILSYNC OUT.gif
set -eu
home=$1 bin=$2 out=$3
sock=unix:$home/kitty.sock
shots=$home/shots
mkdir "$shots"
k() { kitty @ --to "$sock" "$@"; }

env -u TMUX kitty --config NONE -o allow_remote_control=yes -o font_size=20 \
	-o background=#1e1e2e -o remember_window_size=no -o initial_window_width=1400 \
	-o initial_window_height=860 -o hide_window_decorations=titlebar-only \
	-o macos_quit_when_last_window_closed=yes -o confirm_os_window_close=0 \
	--listen-on "$sock" --title "mailsync demo" \
	env HOME="$home" "$bin" -c "$home/config.yaml" tui >/dev/null 2>&1 &
pid=$!
trap 'kill $pid 2>/dev/null || :' EXIT
sleep 6
win=$(k ls | python3 -c 'import json,sys; print(json.load(sys.stdin)[0]["platform_window_id"])')

key() { for c; do k send-text "$c"; sleep 0.4; done; }
n=0 frames=
shot() { # how long the picture stays, in 1/100 s
	sleep 1.5
	n=$((n + 1))
	f=$(printf '%s/%02d.png' "$shots" $n)
	screencapture -x -o -l"$win" "$f"
	magick "$f" -resize 1200x "$f"
	frames="$frames -delay $1 $f"
}

key L G; sleep 2; shot 250 # the newsletter, previewed beside the list
key z; sleep 2; shot 250   # alone, the whole width
for _ in 1 2 3 4; do key j j j j j; shot 50; done
shot 250
key H; shot 250            # as text, and back
key H; shot 150
key z q g j j j j j; sleep 2; shot 200 # a mail with a photo
key "$(printf '\r')"; sleep 2; shot 150
key j j j j j j j j; shot 300
# shellcheck disable=SC2086 # a list of arguments, no spaces in the paths
magick $frames -loop 0 +dither -colors 128 -layers optimize "$out"
