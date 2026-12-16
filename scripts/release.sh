#!/usr/bin/env bash
# release.sh - cut a Diel release in two steps, without hand-editing versions.
#
#   scripts/release.sh bump vX.Y.Z   set the version in every file that carries
#                                    it, commit on release/vX.Y.Z, push, open a PR
#   scripts/release.sh tag vX.Y.Z    after that PR merged: check main carries
#                                    vX.Y.Z, push an annotated tag (release.yml
#                                    then builds the binaries)
#
# The script never waits: watch the PR checks and the release run yourself.
# Commits and tags use your GitHub noreply address (from `gh api user`), or
# RELEASE_GIT_NAME / RELEASE_GIT_EMAIL when set.
set -euo pipefail

# Every place that carries the version: file|text before|text after|value.
# value "new" gets the version being released; "prev" gets the current one
# (semver_test.go checks the source version is newer than the last release).
# A file in this list that does not change, or the version turning up anywhere
# else, stops the bump: add the new place here instead of editing it by hand.
targets=(
	'README.md|sh -s -- v|   # pin|new'
	'install.sh|sh install.sh v||new'
	'docs/install.md|sh -s -- v|   # pin|new'
	'internal/pack/pack.go|aeonfun/diel@v|#examples/|new'
	'internal/tui/auth_extra.go|("| (a1b2c3d)")|new'
	'internal/version/version.go|var Semver = "|"|new'
	'internal/version/version.go|carries ("v|")|new'
	'internal/version/version.go|// Short is "| (a1b2c3d)"|new'
	'internal/update/semver_test.go|Compare(tag, "v|")|prev'
	'internal/update/semver_test.go|newer than v|", tag)|prev'
	'plugins/claude/.claude-plugin/plugin.json|"version": "|"|new'
	'plugins/codex/.codex-plugin/plugin.json|"version": "|"|new'
)

# Not ours, never scanned for the version: dependency pins, and reference
# text that quotes other projects' versions (the sc-audit protocol notes cite
# Solidity release numbers), test fixtures and pack versions, and the
# changelog, which names every release by hand. An entry ending in / skips
# that directory; an entry with * is a glob.
ignored=(CHANGELOG.md go.mod go.sum examples/crypto/skills/sc-audit/references/ internal/runner/testdata/ internal/pack/testdata/ "*_test.go" "examples/*/pack.toml")

die() {
	echo "release: $*" >&2
	exit 1
}

usage() {
	sed -n '2,8p' "$0" | sed 's/^# \{0,1\}//' >&2
	exit 2
}

need() {
	local c
	for c in "$@"; do
		command -v "$c" >/dev/null 2>&1 || die "$c is not on PATH"
	done
}

# check_tag vX.Y.Z -> prints X.Y.Z
check_tag() {
	[[ $1 =~ ^v([0-9]+\.[0-9]+\.[0-9]+)$ ]] || die "want a stable tag like v1.2.3, got '$1'"
	echo "${BASH_REMATCH[1]}"
}

# newer A B: true when version A > version B (both X.Y.Z).
newer() {
	local -a a b
	local i
	IFS=. read -r -a a <<<"$1"
	IFS=. read -r -a b <<<"$2"
	for i in 0 1 2; do
		((10#${a[i]} > 10#${b[i]})) && return 0
		((10#${a[i]} < 10#${b[i]})) && return 1
	done
	return 1
}

# semver_at REF: the version internal/version/version.go carries at REF.
semver_at() {
	git show "$1:internal/version/version.go" | sed -n 's/^var Semver = "\([^"]*\)"$/\1/p'
}

target_files() {
	local t
	for t in "${targets[@]}"; do
		echo "${t%%|*}"
	done | sort -u
}

# is_target FILE: true when FILE is one of the target files.
is_target() {
	[[ $'\n'"$known"$'\n' == *$'\n'"$1"$'\n'* ]]
}

# scan X.Y.Z: file:line:text of every tracked text file holding the version
# (vX.Y.Z or X.Y.Z, not part of a longer number like X.Y.Z5 or 1X.Y.Z).
scan() {
	local f ig
	{ git grep -I -l -F -e "$1" -- . || true; } | while IFS= read -r f; do
		for ig in "${ignored[@]}"; do
			# shellcheck disable=SC2053 # an entry with * is a glob on purpose
			[[ $f == "$ig" || ($ig == */ && $f == "$ig"*) || ($ig == *"*"* && $f == $ig) ]] && continue 2
		done
		V=$1 perl -ne 'print "$ARGV:$.: $_" if /(?<![0-9.])\Q$ENV{V}\E(?![0-9])/' "$f"
	done
}

# noreply_identity: sets git_name / git_email, refusing a real address.
noreply_identity() {
	git_name=${RELEASE_GIT_NAME:-}
	git_email=${RELEASE_GIT_EMAIL:-}
	if [[ -z $git_name || -z $git_email ]]; then
		local who
		who=$(gh api user --jq '"\(.id)+\(.login)@users.noreply.github.com\t\(.name // .login)"') ||
			die "gh api user failed; log in with gh or set RELEASE_GIT_NAME and RELEASE_GIT_EMAIL"
		[[ -n $git_email ]] || git_email=${who%%$'\t'*}
		[[ -n $git_name ]] || git_name=${who#*$'\t'}
	fi
	[[ $git_email == *@users.noreply.github.com ]] ||
		die "commit email must be a GitHub noreply address, got $git_email"
}

restore_on_fail() {
	local status=$?
	if ((status != 0)) && [[ -n ${orig:-} ]]; then
		echo "release: bump failed, putting the checkout back on $orig" >&2
		git checkout --quiet -- . || true
		git switch --quiet "$orig" 2>/dev/null || git switch --quiet --detach "$orig" || true
		git branch --quiet -D "$branch" 2>/dev/null || true
	fi
	return "$status"
}

bump_release() {
	local new old t f before after value v n stray
	new=$(check_tag "$1")
	tag=v$new
	branch=release/$tag
	need git gh perl
	noreply_identity

	[[ -z $(git status --porcelain --untracked-files=no) ]] ||
		die "the working tree has uncommitted changes; commit or stash them first"
	git fetch --quiet origin main --tags
	git show-ref --verify --quiet "refs/heads/$branch" && die "branch $branch already exists locally"
	git ls-remote --exit-code --heads origin "$branch" >/dev/null && die "branch $branch already exists on origin"
	git ls-remote --exit-code --tags origin "refs/tags/$tag" >/dev/null && die "tag $tag already exists on origin"

	old=$(semver_at origin/main)
	[[ $old =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "could not read the version from internal/version/version.go on main"
	newer "$new" "$old" || die "$tag is not newer than v$old on main"

	orig=$(git symbolic-ref --quiet --short HEAD || git rev-parse HEAD)
	trap restore_on_fail EXIT
	git switch --quiet --detach origin/main

	# Every place main mentions the current version must be a known target.
	stray=$(scan "$old" | while IFS= read -r v; do
		is_target "${v%%:*}" || echo "$v"
	done)
	[[ -z $stray ]] || die "v$old also appears outside the known files (add them to targets in scripts/release.sh):
$stray"

	for t in "${targets[@]}"; do
		IFS='|' read -r f before after value <<<"$t"
		[[ -f $f ]] || die "$f is listed in targets but does not exist"
		v=$new
		[[ $value == prev ]] && v=$old
		n=$(PRE=$before POST=$after V=$v perl -i -pe '
			BEGIN { $pre = $ENV{PRE}; $post = $ENV{POST}; $v = $ENV{V} }
			$n += s/(\Q$pre\E)[0-9]+\.[0-9]+\.[0-9]+(?=\Q$post\E)/$1$v/g;
			END { print STDERR ($n || 0), "\n" }' "$f" 2>&1)
		[[ $n =~ ^[1-9][0-9]*$ ]] || die "$f: found no version after '$before' (got: $n)"
	done

	while IFS= read -r f; do
		git diff --quiet -- "$f" && die "$f did not change; is it already at $tag?"
	done <<<"$known"

	# After the edit the old version may stay only where it is the previous release.
	stray=$(scan "$old" | grep -v '^internal/update/semver_test.go:' || true)
	[[ -z $stray ]] || die "v$old is still mentioned after the bump:
$stray"
	stray=$(scan "$new" | while IFS= read -r v; do
		is_target "${v%%:*}" || echo "$v"
	done)
	[[ -z $stray ]] || die "$tag appears outside the known files:
$stray"

	git switch --quiet --no-track -c "$branch"
	local -a files=()
	while IFS= read -r f; do files+=("$f"); done <<<"$known"
	git add -- "${files[@]}"
	git -c user.name="$git_name" -c user.email="$git_email" commit --quiet -m "chore: version $new"
	git push --quiet -u origin "$branch"
	trap - EXIT

	git --no-pager diff --stat HEAD~1 HEAD
	gh pr create --base main --head "$branch" --title "chore: version $new" --body "Bumps the source version to $new for the $tag release (made by \`scripts/release.sh bump $tag\`).

Ships everything merged since v$old.

After this merges: \`scripts/release.sh tag $tag\`."
}

tag_release() {
	local want main_ver f
	want=$(check_tag "$1")
	tag=v$want
	need git gh
	noreply_identity

	git fetch --quiet origin main --tags
	main_ver=$(semver_at origin/main)
	[[ $main_ver == "$want" ]] ||
		die "main carries version $main_ver, not $want; merge the release/$tag PR first"
	while IFS= read -r f; do
		[[ $f == internal/update/semver_test.go ]] && continue
		[[ $(git show "origin/main:$f") == *"$want"* ]] || die "$f on main does not mention $want"
	done <<<"$known"
	git show-ref --verify --quiet "refs/tags/$tag" && die "tag $tag already exists locally"
	git ls-remote --exit-code --tags origin "refs/tags/$tag" >/dev/null && die "tag $tag already exists on origin"

	local sha
	sha=$(git rev-parse origin/main)
	git -c user.name="$git_name" -c user.email="$git_email" tag -a "$tag" -m "$tag" "$sha"
	git push --quiet origin "refs/tags/$tag"
	echo "pushed $tag on ${sha:0:7} ($(git log -1 --format=%s "$sha"))"
	cat <<EOF

Next:
  1. wait for release.yml on $tag:  gh run list --workflow release.yml --branch $tag
  2. set the notes:                 gh release edit $tag --notes-file <notes.md>
  3. smoke the installer:           d=\$(mktemp -d) && DIEL_INSTALL_DIR=\$d DIEL_NO_MODIFY_PATH=1 DIEL_NO_OMP=1 DIEL_NO_PASS=1 sh install.sh $tag && "\$d/diel" version
EOF
}

cd "$(git rev-parse --show-toplevel)"
known=$(target_files)
(($# == 2)) || usage
case $1 in
bump) bump_release "$2" ;;
tag) tag_release "$2" ;;
*) usage ;;
esac
