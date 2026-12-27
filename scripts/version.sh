#!/bin/sh
# Resolve and normalize the router-matter version for local and CI builds.
#
# Release versions are normalized to SemVer 2.0.0:
#   refs/tags/v1.2      -> 1.2.0
#   v1.2.3-rc_01        -> 1.2.3-rc.1
#   1.2.3+build_7       -> 1.2.3+build.7
# Dev/rc builds take the base version (latest tag, VERSION file or --base)
# and append -dev.<run>.<sha> / -rc.<run>.<sha>; existing prerelease/build
# metadata of the base is replaced by the build suffix.
#
# Usage:
#   scripts/version.sh [--channel auto|dev|rc|release]
#                      [--version <tag|version>] [--base <tag|version>]
#                      [--sha <commit>] [--run <number>]
#                      [--format version|env]
#
# Channel auto: git tag -> release, branch release|release/*|rc|rc/* -> rc,
# everything else (branches, pull requests, local checkouts) -> dev.
# --format env prints: version=..., channel=..., prerelease=..., tag=...
set -eu

ROOT=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)

CHANNEL="auto"
RAW_VERSION=""
BASE_VERSION=""
SHA=""
RUN=""
FORMAT="version"

usage() {
	cat <<'EOF'
Usage: scripts/version.sh [options]

Options:
  --channel auto|dev|rc|release  Build channel (default: auto).
  --version <tag|version>        Release version/tag, or base for dev/rc.
  --base <tag|version>           Base version for dev/rc (lower priority than --version).
  --sha <commit>                 Commit for dev/rc suffix (default: GITHUB_SHA or git HEAD).
  --run <number>                 CI run number for dev/rc suffix (default: GITHUB_RUN_NUMBER).
  --format version|env           Output format (default: version; env prints key=value lines).
  -h, --help                     Show this help.

Release normalization:
  * refs/tags/ and refs/heads/ prefixes and a leading v/V before a digit are stripped;
  * 1, 1.2 and 1.2.3 are padded to 1.0.0, 1.2.0 and 1.2.3;
  * leading zeros in numeric core/prerelease identifiers are removed;
  * '_' separates prerelease/build identifiers (rc_1 -> rc.1), invalid identifier
    characters become '-', empty identifiers are dropped.
Dev/rc builds:
  * base = --version/--base, else latest git tag, else VERSION file (0.1.0);
  * result = <base core>-dev.<run>.<sha> (run omitted if unknown) or -rc.<...>.
EOF
}

die() {
	printf 'version.sh: %s\n' "$*" >&2
	exit 2
}

while [ $# -gt 0 ]; do
	case "$1" in
		--channel) [ $# -ge 2 ] || die "--channel requires a value"; CHANNEL=$2; shift 2 ;;
		--version) [ $# -ge 2 ] || die "--version requires a value"; RAW_VERSION=$2; shift 2 ;;
		--base) [ $# -ge 2 ] || die "--base requires a value"; BASE_VERSION=$2; shift 2 ;;
		--sha) [ $# -ge 2 ] || die "--sha requires a value"; SHA=$2; shift 2 ;;
		--run) [ $# -ge 2 ] || die "--run requires a value"; RUN=$2; shift 2 ;;
		--format) [ $# -ge 2 ] || die "--format requires a value"; FORMAT=$2; shift 2 ;;
		-h|--help) usage; exit 0 ;;
		--*) die "unknown option: $1" ;;
		*) die "unexpected argument: $1" ;;
	esac
done

case "$FORMAT" in
	version|env) ;;
	*) die "invalid --format: $FORMAT (expected version or env)" ;;
esac

# normalize_release prints a SemVer-normalized version or fails with exit 1.
normalize_release() {
	printf '%s\n' "$1" | awk '
		function fail(msg) {
			printf "version.sh: %s: \"%s\"\n", msg, raw > "/dev/stderr"
			exit 1
		}
		function normalize_ids(s, trim_numeric,    arr, n, i, x, out, count) {
			gsub(/_/, ".", s)
			n = split(s, arr, ".")
			out = ""
			count = 0
			for (i = 1; i <= n; i++) {
				x = arr[i]
				gsub(/[^0-9A-Za-z-]/, "-", x)
				gsub(/-+/, "-", x)
				sub(/^-+/, "", x)
				sub(/-+$/, "", x)
				if (x == "") continue
				if (trim_numeric && x ~ /^[0-9]+$/) {
					sub(/^0+/, "", x)
					if (x == "") x = "0"
				}
				if (count > 0) out = out "."
				out = out x
				count++
			}
			return out
		}
		{
			raw = $0
			gsub(/\r/, "", raw)
			sub(/^[ \t]+/, "", raw)
			sub(/[ \t]+$/, "", raw)
			v = raw
			sub(/^refs\/tags\//, "", v)
			sub(/^refs\/heads\//, "", v)
			if (v ~ /^[vV][0-9]/) v = substr(v, 2)
			if (!match(v, /^[0-9]+(\.[0-9]+)*/)) {
				fail("invalid version")
			}
			core = substr(v, 1, RLENGTH)
			rest = substr(v, RLENGTH + 1)
			n = split(core, p, ".")
			if (n < 1 || n > 3) fail("invalid version core")
			for (i = 1; i <= n; i++) {
				if (p[i] !~ /^[0-9]+$/) fail("invalid version core")
				sub(/^0+/, "", p[i])
				if (p[i] == "") p[i] = "0"
			}
			major = p[1]
			minor = (n >= 2 ? p[2] : "0")
			patch = (n >= 3 ? p[3] : "0")
			pre = ""
			build = ""
			if (rest != "") {
				c = substr(rest, 1, 1)
				if (c != "-" && c != "+" && c != "_") fail("unexpected characters after version core")
				if (c == "_") rest = "-" substr(rest, 2)
				c = substr(rest, 1, 1)
				if (c == "-") {
					body = substr(rest, 2)
					plus = index(body, "+")
					if (plus > 0) {
						pre = substr(body, 1, plus - 1)
						build = substr(body, plus + 1)
					} else {
						pre = body
					}
					if (pre == "") fail("empty prerelease")
				} else {
					build = substr(rest, 2)
					if (build == "") fail("empty build metadata")
				}
			}
			pre_norm = normalize_ids(pre, 1)
			build_norm = normalize_ids(build, 0)
			if (pre != "" && pre_norm == "") fail("empty prerelease")
			if (build != "" && build_norm == "") fail("empty build metadata")
			out = major "." minor "." patch
			if (pre_norm != "") out = out "-" pre_norm
			if (build_norm != "") out = out "+" build_norm
			print out
		}
	'
}

read_version_file() {
	if [ -f "$ROOT/VERSION" ]; then
		tr -d '\r' < "$ROOT/VERSION" | sed -n '1s/^[[:space:]]*//;1s/[[:space:]]*$//;1p'
	fi
}

has_git() {
	command -v git >/dev/null 2>&1 && git -C "$ROOT" rev-parse --git-dir >/dev/null 2>&1
}

latest_tag() {
	has_git || return 0
	git -C "$ROOT" describe --tags --abbrev=0 --match 'v[0-9]*' 2>/dev/null ||
		git -C "$ROOT" describe --tags --abbrev=0 --match '[0-9]*' 2>/dev/null ||
		true
}

# Resolve CI/local git context.
REF_TYPE=${GITHUB_REF_TYPE:-}
REF_NAME=${GITHUB_REF_NAME:-}
REF=${GITHUB_REF:-}
if [ -z "$REF_NAME" ] && [ -n "$REF" ]; then
	case "$REF" in
		refs/tags/*) REF_TYPE=${REF_TYPE:-tag}; REF_NAME=${REF_NAME:-${REF#refs/tags/}} ;;
		refs/heads/*) REF_TYPE=${REF_TYPE:-branch}; REF_NAME=${REF_NAME:-${REF#refs/heads/}} ;;
	esac
fi
if [ -z "$REF_NAME" ] && [ "${GITHUB_EVENT_NAME:-}" = "release" ] && [ -n "$REF" ]; then
	REF_NAME=${REF#refs/tags/}
fi
if [ -z "$REF_NAME" ] && has_git; then
	REF_NAME=$(git -C "$ROOT" rev-parse --abbrev-ref HEAD 2>/dev/null || true)
	if [ "$REF_NAME" = "HEAD" ]; then
		REF_NAME=""
	fi
fi

if [ "$CHANNEL" = "auto" ]; then
	if [ "$REF_TYPE" = "tag" ] || [ "${GITHUB_EVENT_NAME:-}" = "release" ]; then
		CHANNEL="release"
	else
		case "$REF_NAME" in
			release|release/*|rc|rc/*) CHANNEL="rc" ;;
			*) CHANNEL="dev" ;;
		esac
	fi
fi
case "$CHANNEL" in
	dev|rc|release) ;;
	*) die "invalid --channel: $CHANNEL (expected auto, dev, rc or release)" ;;
esac

if [ -z "$SHA" ]; then
	SHA=${GITHUB_SHA:-}
	[ -n "$SHA" ] || SHA=$(git -C "$ROOT" rev-parse HEAD 2>/dev/null || true)
fi
SHORT_SHA=$(printf '%s' "$SHA" | tr '[:upper:]' '[:lower:]' | tr -cd '0-9a-z' | cut -c1-7)
[ -n "$SHORT_SHA" ] || SHORT_SHA="local"

if [ -z "$RUN" ]; then
	RUN=${GITHUB_RUN_NUMBER:-}
fi
RUN=$(printf '%s' "$RUN" | tr -cd '0-9')

DEFAULT_BASE=$(read_version_file)
[ -n "$DEFAULT_BASE" ] || DEFAULT_BASE="0.1.0"

case "$CHANNEL" in
	release)
		raw=$RAW_VERSION
		if [ -z "$raw" ]; then
			if [ "$REF_TYPE" = "tag" ] && [ -n "$REF_NAME" ]; then
				raw=$REF_NAME
			elif [ "${GITHUB_EVENT_NAME:-}" = "release" ] && [ -n "$REF" ]; then
				raw=${REF#refs/tags/}
			else
				raw=$(latest_tag)
				[ -n "$raw" ] || raw=$DEFAULT_BASE
			fi
		fi
		version=$(normalize_release "$raw") || exit 1
		if [ "$REF_TYPE" = "tag" ] && [ -n "$REF_NAME" ] && { [ -z "$RAW_VERSION" ] || [ "$RAW_VERSION" = "$REF_NAME" ]; }; then
			tag=$REF_NAME
		else
			tag="v$version"
		fi
		;;
	dev|rc)
		base=$RAW_VERSION
		[ -n "$base" ] || base=$BASE_VERSION
		if [ -z "$base" ]; then
			base=$(latest_tag)
			[ -n "$base" ] || base=$DEFAULT_BASE
		fi
		base_norm=$(normalize_release "$base") || exit 1
		core=${base_norm%%-*}
		core=${core%%+*}
		suffix="-$CHANNEL"
		if [ -n "$RUN" ]; then
			suffix="$suffix.$RUN"
		fi
		suffix="$suffix.$SHORT_SHA"
		version="$core$suffix"
		tag=""
		;;
esac

case "${version%%+*}" in
	*-*) prerelease=true ;;
	*) prerelease=false ;;
esac

case "$FORMAT" in
	version) printf '%s\n' "$version" ;;
	env)
		printf 'version=%s\n' "$version"
		printf 'channel=%s\n' "$CHANNEL"
		printf 'prerelease=%s\n' "$prerelease"
		printf 'tag=%s\n' "$tag"
		;;
esac
