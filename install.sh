#!/bin/sh
# Install the diel binary from a GitHub Release.
#
#   curl -fsSL https://raw.githubusercontent.com/aeonfun/diel/main/install.sh | sh
#   sh install.sh v0.1.1            # a pinned Diel release (recommended for CI)
#
# While aeonfun/diel is private (for now) the raw URL returns 404; with
# a gh login that can read the repo:
#
#   gh api repos/aeonfun/diel/contents/install.sh -H 'Accept: application/vnd.github.raw' | sh
#
# Downloads diel_<version>_<os>_<arch>.tar.gz and checksums.txt from the
# release, verifies the SHA-256, and installs to ~/.local/bin. Never uses sudo.
# A private repo's release is downloaded with a logged-in `gh`.
#
# It changes nothing else without asking: on a terminal it asks before adding
# the install directory to your shell profile and before installing pass; with
# no terminal it only prints how. macOS and Linux only (Windows: use WSL).
#
#   DIEL_INSTALL_DIR      install directory (default ~/.local/bin)
#   DIEL_VERSION          version when no argument is given (default: latest release)
#   DIEL_MODIFY_PATH=1    add the install directory to your shell profile without asking
#   DIEL_NO_MODIFY_PATH=1 never touch your shell profile
#   DIEL_NO_OMP=1         do not fetch omp, the agent loop diel runs
#   DIEL_WITH_PASS=1      install pass and gnupg with Homebrew without asking (optional
#                             secret store; `diel secrets init` offers it later too)
#   DIEL_NO_PASS=1        never install pass, and print no hint about it
#
# A switch set to 0, false, no or off counts as unset.
set -eu

repo="${DIEL_REPO:-aeonfun/diel}"
dir="${DIEL_INSTALL_DIR:-$HOME/.local/bin}"
base="${DIEL_DOWNLOAD_BASE:-https://github.com/$repo/releases/download}"
api="${DIEL_API_BASE:-https://api.github.com}"
version="${1:-${DIEL_VERSION:-latest}}"

fail() {
	echo "diel install: $*" >&2
	exit 1
}

# on VALUE: a switch is on unless it is empty, 0, false, no or off.
on() {
	case "$(printf '%s' "$1" | tr '[:upper:]' '[:lower:]')" in
	'' | 0 | false | no | off) return 1 ;;
	esac
	return 0
}

fetch() { curl --proto '=https' --tlsv1.2 -fsSL "$@"; }

# A question for the person running the installer. `curl | sh` gives the
# script the download as stdin, so the answer is read from the terminal, and
# only when one is attached (stdout too, so a CI log never waits on input).
# An empty answer takes the default ($2); with no terminal the answer is no.
confirm() {
	{ [ -t 1 ] && { : </dev/tty; } 2>/dev/null; } || return 1
	printf '%s ' "$1" >/dev/tty
	read -r answer </dev/tty || answer=
	case "$answer" in
	[Yy]*) return 0 ;;
	[Nn]*) return 1 ;;
	esac
	[ "$2" = yes ]
}

case "$(uname -s)" in
Darwin) os=darwin ;;
Linux) os=linux ;;
MINGW* | MSYS* | CYGWIN* | Windows*) fail "Windows is not supported; install WSL (wsl --install) and run this installer inside it" ;;
*) fail "no release for $(uname -s); diel runs on macOS and Linux" ;;
esac
case "$(uname -m)" in
x86_64 | amd64) arch=amd64 ;;
arm64 | aarch64) arch=arm64 ;;
*) fail "no release for $(uname -m); build from source: go build ./cmd/diel" ;;
esac

if command -v sha256sum >/dev/null 2>&1; then
	sha256() { sha256sum "$1" | cut -d' ' -f1; }
elif command -v shasum >/dev/null 2>&1; then
	sha256() { shasum -a 256 "$1" | cut -d' ' -f1; }
else
	fail "need sha256sum or shasum to verify the download"
fi

have_gh() { command -v gh >/dev/null 2>&1 && gh auth status >/dev/null 2>&1; }

if [ "$version" = latest ]; then
	tag=$(fetch "$api/repos/$repo/releases/latest" 2>/dev/null | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n1) || true
	if [ -z "$tag" ] && have_gh; then
		tag=$(gh release view --repo "$repo" --json tagName --jq .tagName 2>/dev/null) || true
	fi
	[ -n "$tag" ] || fail "could not find the latest release of $repo; pass the tag of a Diel release listed at https://github.com/$repo/releases: sh install.sh vX.Y.Z (tags from before the rename to Diel have no diel assets)"
else
	case "$version" in v*) tag=$version ;; *) tag=v$version ;; esac
fi

asset="diel_${tag#v}_${os}_${arch}.tar.gz"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM

echo "diel install: $tag for $os/$arch"
if ! fetch -o "$tmp/$asset" "$base/$tag/$asset" 2>/dev/null ||
	! fetch -o "$tmp/checksums.txt" "$base/$tag/checksums.txt" 2>/dev/null; then
	have_gh || fail "could not download $asset from $repo $tag (a private repo needs 'gh auth login')"
	rm -f "$tmp/$asset" "$tmp/checksums.txt"
	gh release download "$tag" --repo "$repo" --dir "$tmp" --pattern "$asset" --pattern checksums.txt ||
		fail "could not download $asset from $repo $tag"
fi

want=$(awk -v a="$asset" '$2 == a { print $1 }' "$tmp/checksums.txt")
[ -n "$want" ] || fail "checksums.txt has no entry for $asset"
got=$(sha256 "$tmp/$asset")
[ "$got" = "$want" ] || fail "checksum mismatch for $asset (got $got, want $want); nothing installed"

tar -xzf "$tmp/$asset" -C "$tmp" diel || fail "$asset has no diel binary"
mkdir -p "$dir"
cp "$tmp/diel" "$dir/.diel.new.$$"
chmod 0755 "$dir/.diel.new.$$"
mv -f "$dir/.diel.new.$$" "$dir/diel"

echo "diel install: installed $("$dir/diel" version) to $dir/diel"

# The profile a new terminal of the user's login shell reads. macOS terminals
# start bash as a login shell, which reads ~/.bash_profile, not ~/.bashrc.
shell_name=${SHELL:-sh}
shell_name=${shell_name##*/}
case "$shell_name" in
zsh) rc="${ZDOTDIR:-$HOME}/.zshrc" ;;
bash) if [ "$os" = darwin ]; then rc="$HOME/.bash_profile"; else rc="$HOME/.bashrc"; fi ;;
fish) rc= ;;
*) rc="$HOME/.profile" ;;
esac

diel_cmd=diel
case ":$PATH:" in
*":$dir:"*) ;;
*)
	diel_cmd="$dir/diel"
	line="export PATH=\"$dir:\$PATH\""
	if [ "$shell_name" = fish ]; then
		echo "diel install: $dir is not on PATH; add it with: fish_add_path $dir"
	elif on "${DIEL_NO_MODIFY_PATH:-}" ||
		{ ! on "${DIEL_MODIFY_PATH:-}" && ! confirm "diel install: add $dir to PATH in $rc? [Y/n]" yes; }; then
		echo "diel install: $dir is not on PATH; add it to your shell profile: $line"
	else
		if ! grep -qsF "$line" "$rc"; then
			printf '\n# added by the diel installer\n%s\n' "$line" >>"$rc"
			echo "diel install: added $dir to PATH in $rc"
		fi
		echo "diel install: new terminals find diel; for this one, run: $line"
	fi
	;;
esac

# diel runs its skills through a pinned omp; fetch it now so the first
# run works. A failure here is not an install failure: the binary is in place.
if ! on "${DIEL_NO_OMP:-}"; then
	if [ "$os" = darwin ]; then cache="$HOME/Library/Caches"; else cache="${XDG_CACHE_HOME:-$HOME/.cache}"; fi
	echo "diel install: fetching omp, the agent loop diel runs, into $cache/diel/omp"
	"$dir/diel" omp setup ||
		echo "diel install: could not fetch omp; diel is installed, retry with: diel omp setup" >&2
fi

# pass is the optional store for an instance's secrets (diel secrets init,
# which offers to install it too). Homebrew installs it without sudo, but only
# when asked; elsewhere the package manager needs root, so the installer only
# says how.
if ! on "${DIEL_NO_PASS:-}" && ! { command -v pass >/dev/null 2>&1 && command -v gpg >/dev/null 2>&1; }; then
	if command -v brew >/dev/null 2>&1; then
		pkgs="pass gnupg"
		[ "$os" = darwin ] && pkgs="$pkgs pinentry-mac"
		if on "${DIEL_WITH_PASS:-}" || confirm "diel install: install $pkgs with Homebrew (optional secret store)? [y/N]" no; then
			echo "diel install: installing pass and gnupg, the secret store diel uses"
			# shellcheck disable=SC2086
			brew install $pkgs ||
				echo "diel install: could not install pass; diel is installed, retry with: brew install $pkgs" >&2
		else
			echo "diel install: optional: diel can keep secrets in pass; install it later with: brew install $pkgs (or diel secrets init)"
		fi
	else
		echo "diel install: optional: diel can keep secrets in pass; install it with your package manager (e.g. sudo apt install pass gnupg)"
	fi
fi

echo "next: $diel_cmd init my-agent"
echo "      cd my-agent && $diel_cmd auth login && $diel_cmd run heartbeat"
