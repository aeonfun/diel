#!/usr/bin/env bash
# ensure-ultrafuzz.sh - best-effort build+stage of the ultrafuzz CLI so
# sc-audit's step-7 discovery arm can prefer it (`command -v ultrafuzz`). Prints
# the absolute path of a usable `ultrafuzz` on success and exits 0; on any
# failure prints nothing to stdout, logs the reason to stderr, exits 1, and
# sc-audit cleanly degrades to hand-written property harnesses.
#
# This only BUILDS the CLI; it never runs a campaign. The campaign
# (`ultrafuzz run`) stays dispatch-only and CI-only per SKILL.md - agents there
# run skip-permissions, so never detach a run from inside an audit.
#
# ultrafuzz is a pnpm monorepo with no published package, so it is cloned at a
# pinned tag and built once into a cache dir; a warm cache short-circuits.
set -euo pipefail

ref="${ULTRAFUZZ_REF:-v0.1.5}"
cache="${ULTRAFUZZ_CACHE:-$HOME/.cache/aeon-tools/ultrafuzz}"
bindir="${TOOLCHAIN_BIN:-$HOME/.cache/aeon-tools/bin}"
src="$cache/$ref"
cli="$src/packages/cli/dist/index.js"

# Already usable anywhere on PATH? Use it.
if command -v ultrafuzz >/dev/null 2>&1; then
	command -v ultrafuzz
	exit 0
fi
if [ -x "$bindir/ultrafuzz" ] && [ -f "$cli" ]; then
	printf '%s\n' "$bindir/ultrafuzz"
	exit 0
fi

# node >= 22.19 is required by ultrafuzz's engines field.
if ! command -v node >/dev/null 2>&1; then
	echo "ultrafuzz: node not found" >&2
	exit 1
fi
node_major="$(node -p 'process.versions.node.split(".") [0]' 2>/dev/null || echo 0)"
if [ "${node_major:-0}" -lt 22 ]; then
	echo "ultrafuzz: node >=22.19 required, have $(node --version)" >&2
	exit 1
fi
# corepack ships the pinned pnpm (packageManager = pnpm@11.1.1); fall back to an
# already-present pnpm if corepack is unavailable.
if command -v corepack >/dev/null 2>&1; then
	corepack enable >/dev/null 2>&1 || true
elif ! command -v pnpm >/dev/null 2>&1; then
	echo "ultrafuzz: neither corepack nor pnpm available" >&2
	exit 1
fi

mkdir -p "$cache"
if [ ! -d "$src/.git" ]; then
	rm -rf "$src"
	if ! git clone --depth 1 --branch "$ref" https://github.com/monad-developers/ultrafuzz "$src" >&2; then
		echo "ultrafuzz: clone of $ref failed" >&2
		exit 1
	fi
fi

cd "$src"
# corepack reads packageManager from package.json and fetches the right pnpm.
run_pnpm() { if command -v corepack >/dev/null 2>&1; then corepack pnpm "$@"; else pnpm "$@"; fi; }
if ! run_pnpm install --frozen-lockfile >&2; then
	echo "ultrafuzz: pnpm install failed" >&2
	exit 1
fi
# Build just the CLI and its workspace deps, not the whole repo.
if ! run_pnpm --filter '@ultrafuzz/cli...' build >&2; then
	echo "ultrafuzz: cli build failed" >&2
	exit 1
fi
[ -f "$cli" ] || {
	echo "ultrafuzz: cli entrypoint missing after build" >&2
	exit 1
}

mkdir -p "$bindir"
cat >"$bindir/ultrafuzz" <<EOF
#!/usr/bin/env bash
exec node "$cli" "\$@"
EOF
chmod +x "$bindir/ultrafuzz"
"$bindir/ultrafuzz" --version >/dev/null 2>&1 || "$bindir/ultrafuzz" --help >/dev/null 2>&1 || {
	echo "ultrafuzz: staged wrapper will not run" >&2
	exit 1
}
printf '%s\n' "$bindir/ultrafuzz"
