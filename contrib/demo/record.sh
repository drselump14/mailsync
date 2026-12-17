#!/bin/sh
# Records the GIFs in docs/ with invented mail (needs vhs, python3 and mailsync).
# HOME is a temporary folder, so your own mail, config and daemon are not touched.
#   contrib/demo/record.sh [summary|read|search|html]...
set -eu
cd "$(dirname "$0")/../.."
here=$PWD/contrib/demo
[ $# -gt 0 ] || set -- summary read search html
bin=${MAILSYNC:-$(command -v mailsync)}

python3 "$here/demo.py" serve 2>/dev/null &
srv=$!
tmp=$(mktemp -d)
trap 'kill $srv 2>/dev/null; rm -rf "$tmp"' EXIT

for name; do
	home=$tmp/$name
	python3 "$here/demo.py" setup "$home"
	printf '#!/bin/sh\nHOME=%s exec %s -c %s/config.yaml "$@"\n' "$home" "$bin" "$home" >"$tmp/mailsync"
	chmod +x "$tmp/mailsync"
	"$tmp/mailsync" index update >/dev/null
	if [ "$name" = html ]; then
		"$here/html.sh" "$home" "$bin" docs/tui-html.gif
		continue
	fi
	PATH=$tmp:$PATH vhs -o "docs/tui-$name.gif" "$here/$name.tape"
done
