#!/usr/bin/env bash
# Builds the Bifrost gateway with the add-ons (scoped API keys, clustering) from the upstream code
# checked out next to this directory. Upstream files are never modified: the UI is built from a
# temporary copy with the add-on overlay applied.
#
#   addons/build.sh                 # UI + binary -> tmp/bifrost-http-addons
#   SKIP_UI=1 addons/build.sh       # binary only (reuses the last built UI)
#   OUT=/path/bin VERSION=v1 addons/build.sh
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
ADDONS="$ROOT/addons"
OUT=${OUT:-$ROOT/tmp/bifrost-http-addons}
EMBED="$ADDONS/cmd/bifrost-http/ui"

echo "==> syncing third-party replace directives from transports/go.mod"
cd "$ADDONS"
grep -E '^replace [^ ]+ => [^.][^ ]* v' "$ROOT/transports/go.mod" | while read -r _ mod _ target ver; do
	go mod edit -replace="$mod=$target@$ver"
done
GOWORK=off go mod tidy

if [ "${SKIP_UI:-0}" != 1 ]; then
	echo "==> building the UI with the add-on overlay"
	WORK="$ROOT/tmp/addons-ui"
	rm -rf "$WORK" && mkdir -p "$WORK"
	[ -d "$ROOT/ui/node_modules" ] || (cd "$ROOT/ui" && npm ci --no-audit --no-fund)
	rsync -a --exclude node_modules --exclude out --exclude dist "$ROOT/ui/" "$WORK/"
	ln -s "$ROOT/ui/node_modules" "$WORK/node_modules"
	cp -R "$ADDONS/ui/overlay/." "$WORK/"
	node "$ADDONS/ui/mergeLocales.mjs" "$ADDONS/ui/locales" "$WORK/locales"
	(cd "$WORK" && npx vite build && npx tsc --noEmit && node scripts/i18nCheck.mjs >/dev/null)
	rm -rf "$EMBED" && cp -R "$WORK/out" "$EMBED" && touch "$EMBED/.gitkeep"
fi
[ -n "$(ls -A "$EMBED" | grep -v '^.gitkeep$' || true)" ] || { echo "no UI built yet: run without SKIP_UI=1" >&2; exit 1; }

echo "==> building $OUT"
GOWORK=off CGO_ENABLED=1 go build -ldflags "-X main.Version=${VERSION:-addons-dev}" -o "$OUT" ./cmd/bifrost-http
echo "built $OUT"
