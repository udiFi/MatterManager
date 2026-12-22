#!/bin/sh
# Foreground launcher for router-matter on Linux, OpenWrt, Keenetic/Entware.
# Usage: ./start-server.sh [config path]
# Config defaults to $RM_CONFIG or config/config.json.
set -eu

cd "$(dirname "$0")"

CONFIG="${1:-${RM_CONFIG:-config/config.json}}"

BIN=""
for candidate in router-matter router-matter-linux-*; do
	[ -f "$candidate" ] || continue
	case "$candidate" in
		*.exe|*.cmd|*.sh|*.txt|*.md) continue ;;
	esac
	BIN="$candidate"
	break
done

if [ -z "$BIN" ]; then
	echo "start-server: router-matter binary not found next to $0" >&2
	echo "copy the matching dist/router-matter-linux-* here," >&2
	echo "or build with: go build -trimpath -o router-matter ./cmd/router-matter" >&2
	exit 1
fi

chmod +x "$BIN" 2>/dev/null || true

echo "router-matter: $BIN"
echo "config: $CONFIG"
echo "panel: http://<router-ip>:8787 (Ctrl+C to stop)"
exec "$BIN" run -config "$CONFIG"
