#!/bin/sh
# Cross-compile router-matter for router-class Linux targets.
#
# Every binary is static (CGO disabled) and stripped, so it runs on OpenWrt
# (musl), Keenetic/Entware (musl) and any glibc distribution without extra
# packages.  Output goes to dist/ together with a SHA256SUMS file.
set -eu

cd "$(dirname "$0")/.."

VERSION="${VERSION:-}"
if [ -z "$VERSION" ]; then
	if [ -f VERSION ]; then
		VERSION=$(tr -d '\r\n' < VERSION)
	else
		VERSION="0.1.0"
	fi
fi
GO="${GO:-go}"
LDFLAGS="-s -w -X router-matter/internal/app.Version=$VERSION"

mkdir -p dist

build() {
	out=$1
	shift
	echo "  $out"
	env CGO_ENABLED=0 "$@" "$GO" build -trimpath -ldflags "$LDFLAGS" -o "$out" ./cmd/router-matter
}

echo "router-matter $VERSION"
build dist/router-matter-linux-amd64  GOOS=linux GOARCH=amd64
build dist/router-matter-linux-386    GOOS=linux GOARCH=386
build dist/router-matter-linux-arm64  GOOS=linux GOARCH=arm64
build dist/router-matter-linux-armv7  GOOS=linux GOARCH=arm GOARM=7
build dist/router-matter-linux-armv6  GOOS=linux GOARCH=arm GOARM=6
build dist/router-matter-linux-armv5  GOOS=linux GOARCH=arm GOARM=5
# Most Keenetic and many OpenWrt boards are MIPS32 little-endian without an FPU.
build dist/router-matter-linux-mipsle-softfloat GOOS=linux GOARCH=mipsle GOMIPS=softfloat
build dist/router-matter-linux-mips-softfloat   GOOS=linux GOARCH=mips GOMIPS=softfloat
build dist/router-matter-linux-mips64le GOOS=linux GOARCH=mips64le
build dist/router-matter-linux-mips64   GOOS=linux GOARCH=mips64

if command -v sha256sum >/dev/null 2>&1; then
	(cd dist && sha256sum router-matter-* >SHA256SUMS)
elif command -v shasum >/dev/null 2>&1; then
	(cd dist && shasum -a 256 router-matter-* >SHA256SUMS)
fi

echo
ls -lh dist/
