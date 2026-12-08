#!/usr/bin/env bash
# stage-solc.sh - stage the exact solc a target was compiled with, before any
# build. The toolchain ships one current solc, so a verified contract pinned to
# an older release (0.8.30, 0.8.36...) is missing, and a build with forge
# --offline then fails with "can't install missing solc <ver> in offline mode".
#
# Usage: stage-solc.sh [--no-install] <compilerVersion>
#   compilerVersion as the explorer reports it: 0.8.30, v0.8.30+commit.73712a01
#   --no-install    use the version only when it is already installed (local mode)
#
# Installs the version with solc-select (network, bounded to 120 s), selects it
# for Slither, and prints the compiler binary path on stdout: put it in
# foundry.toml as `solc = "<path>"` so forge never needs to fetch, and pass it to
# slither_export.py as --solc. Exit 2 = compiler-unavailable (bad version, no
# solc-select, install failed or not installed with --no-install); the reason
# goes to stderr and the audit continues on source alone.
set -euo pipefail

install=1
if [ "${1:-}" = "--no-install" ]; then
	install=0
	shift
fi
raw="${1:-}"
ver="${raw#v}"
ver="${ver%%+*}"
if ! [[ "$ver" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
	echo "stage-solc: not a solc version: '${raw}'" >&2
	exit 2
fi
ss="$(command -v solc-select || true)"
if [ -z "$ss" ]; then
	echo "stage-solc: solc-select is not on PATH" >&2
	exit 2
fi

installed() { "$ss" versions 2>/dev/null | awk '{print $1}' | grep -qx "$ver"; }

if ! installed; then
	if [ "$install" = 0 ]; then
		echo "stage-solc: solc $ver is not installed and --no-install was given" >&2
		exit 2
	fi
	t=()
	if command -v timeout >/dev/null 2>&1; then
		t=(timeout 120)
	fi
	if ! ${t[@]+"${t[@]}"} "$ss" install "$ver" >&2 || ! installed; then
		echo "stage-solc: solc-select could not install solc $ver" >&2
		exit 2
	fi
fi
"$ss" use "$ver" >&2

bin=""
for dir in "${VIRTUAL_ENV:+$VIRTUAL_ENV/.solc-select}" "$HOME/.solc-select"; do
	if [ -n "$dir" ] && [ -x "$dir/artifacts/solc-$ver/solc-$ver" ]; then
		bin="$dir/artifacts/solc-$ver/solc-$ver"
		break
	fi
done
if [ -z "$bin" ]; then
	bin="$(command -v solc || true)"
fi
if [ -z "$bin" ] || ! "$bin" --version 2>/dev/null | grep -q "Version: ${ver}+"; then
	echo "stage-solc: solc $ver was selected but its binary does not report that version" >&2
	exit 2
fi
printf '%s\n' "$bin"
