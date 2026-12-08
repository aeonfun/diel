#!/usr/bin/env python3
"""Google Patch Rewards bookkeeping: scope, patch ledger, eligibility, submission drafts.

The model finds and writes patches; this helper owns every date and count the
program's rules turn on (merged and unreverted for a month, under 12 months
old, 3 submissions a month, the memory-safety multiplier deadline), so a run
never does that arithmetic by hand.

Three commands are for the operator only, never for a skill run: `hunt`
(branch + dispatch per hunt), `merge-hunts` (fold hunt branches back into
main) and `open-pr` (open a staged draft upstream; dry run unless --run).
"""

from __future__ import annotations

import argparse
import datetime as dt
import hashlib
import json
import os
import re
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path
from typing import Any

UA = "Aeon Next patch-rewards/1.0 (+local security research)"
RAW = "https://raw.githubusercontent.com/google/bughunters/main/"
RULES_PATH = "bughunters/articles/about/rules/open-source/patch-rewards-program-rules.md"
SCOPE_PATH = "patch-rewards-program/scope.md"
OSS_FUZZ = "https://github.com/google/oss-fuzz"
SUBMIT_URL = "https://bughunters.google.com/report/patch_rewards"

PARSERS = "Core infrastructure data parsers"
# The rules say the memory-safety multipliers run "until the end of 2026".
BONUS_END = dt.date(2026, 12, 31)
MIN_AGE_DAYS = 30
MAX_AGE_DAYS = 365
MAX_PER_MONTH = 3
CLAIM_SOON_DAYS = 7  # a waiting claim this close to eligible goes on the card
# A memory-safety patch must merge by this day to age a month before the multiplier ends.
MERGE_BY = dt.date(2026, 12, 1)

PATCH_STATES = {"idea", "drafted", "pr_open", "merged", "closed", "reverted", "submitted", "rewarded", "declined", "dropped"}
PROJECT_OUTCOMES = {"staged", "in_flight", "crowded", "hardened", "no_build", "inactive", "nothing_found"}
SUBMISSION_STATES = {"drafted", "submitted", "rewarded", "declined"}
# Reward table, tier 1 / tier 2, from the rules page (S3 = "one-liner special").
REWARDS = {"S0": (15000, 5000), "S1": (7500, 1337), "S2": (2000, 500), "S3": (500, 100)}
# The form's complexity and impact dropdowns, as published submissions show them.
# Only these four values are confirmed; the form may offer others.
FORM_CHOICES = {
    "S0": ("High effort or complexity", "Almost certain to prevent major vulnerabilities in the affected code"),
    "S1": ("High effort or complexity", "Compelling security benefits"),
    "S2": ("Modest effort or complexity", "Compelling security benefits"),
    "S3": ("Modest effort or complexity", "Compelling security benefits"),
}
GITHUB = re.compile(r"github\.com[/:]([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+?)(?:\.git)?/?$", re.I)
PR_URL = re.compile(r"^https://github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/pull/(\d+)/?$")
SCOPE_ROW = re.compile(r"^\[([^\]]+)\]\(([^)]+)\)\s*\|\s*([^|]+?)\s*\|\s*(.+?)\s*$")


def today() -> dt.date:
    return dt.datetime.now(dt.timezone.utc).date()


def now_utc() -> str:
    return dt.datetime.now(dt.timezone.utc).replace(microsecond=0).isoformat().replace("+00:00", "Z")


def get_text(url: str) -> str:
    headers = {"User-Agent": UA}
    token = os.environ.get("GH_TOKEN")
    if token and urllib.parse.urlsplit(url).netloc == "api.github.com":
        headers["Authorization"] = f"Bearer {token}"
    request = urllib.request.Request(url, headers=headers)
    with urllib.request.urlopen(request, timeout=30) as response:
        return response.read().decode("utf-8")


def get_json(url: str) -> Any:
    return json.loads(get_text(url))


def graphql(query: str) -> dict[str, Any]:
    """One GitHub GraphQL call; GraphQL has no keyless mode, so this needs GH_TOKEN."""
    token = os.environ.get("GH_TOKEN")
    if not token:
        raise RuntimeError("GH_TOKEN is not set (a local run with outbound off gets it only from AEON_GH_READ_TOKEN, a read-only PAT)")
    request = urllib.request.Request("https://api.github.com/graphql", data=json.dumps({"query": query}).encode(),
                                     headers={"User-Agent": UA, "Authorization": f"Bearer {token}",
                                              "Content-Type": "application/json"})
    with urllib.request.urlopen(request, timeout=60) as response:
        return json.loads(response.read().decode("utf-8"))


def gh_repo(url: str) -> str | None:
    match = GITHUB.search(url.strip())
    return f"{match.group(1)}/{match.group(2)}".lower() if match else None


def parse_date(value: Any) -> dt.date | None:
    if not value:
        return None
    return dt.datetime.fromisoformat(str(value).replace("Z", "+00:00")).date()


# ---------------------------------------------------------------- scope


def parse_scope(text: str) -> list[dict[str, Any]]:
    rows, tier = [], None
    for line in text.splitlines():
        if line.startswith("## Tier 1"):
            tier = 1
        elif line.startswith("## Tier 2"):
            tier = 2
        match = SCOPE_ROW.match(line.strip())
        if tier == 1 and match:
            name, url, added, area = (g.strip() for g in match.groups())
            rows.append({"name": name, "url": url, "repo": gh_repo(url), "tier": 1, "area": area,
                         "added": added, "multiplier": 3 if area == PARSERS else 2, "source": "scope.md"})
    return rows


def parse_oss_fuzz(projects: Path) -> list[dict[str, Any]]:
    rows = []
    for yaml in sorted(projects.glob("*/project.yaml")):
        text = yaml.read_text(errors="replace")
        repo = re.search(r"^main_repo:\s*['\"]?([^'\"\s]+)", text, re.M)
        lang = re.search(r"^language:\s*['\"]?([^'\"\s]+)", text, re.M)
        url = repo.group(1) if repo else ""
        rows.append({"name": yaml.parent.name, "url": url, "repo": gh_repo(url), "tier": 2,
                     "area": "OSS-Fuzz", "language": lang.group(1) if lang else None,
                     "disabled": bool(re.search(r"^disabled:\s*true", text, re.M)),
                     "multiplier": 1, "source": "oss-fuzz"})
    return rows


def fetch_oss_fuzz(workdir: Path) -> Path:
    clone = workdir / "oss-fuzz"
    if not clone.exists():
        subprocess.run(["git", "clone", "-q", "--depth", "1", "--filter=blob:none", "--sparse", OSS_FUZZ, str(clone)],
                       check=True, timeout=600)
        subprocess.run(["git", "-C", str(clone), "sparse-checkout", "set", "--no-cone", "/projects/*/project.yaml"],
                       check=True, timeout=600)
    return clone / "projects"


def merge_scope(tier1: list[dict[str, Any]], tier2: list[dict[str, Any]]) -> list[dict[str, Any]]:
    """Tier 1 wins over the same repository in OSS-Fuzz. A tier 1 row that links a website
    borrows the GitHub repo and language OSS-Fuzz lists under the same name, so it can be measured."""
    by_name = {row["name"].lower(): row for row in tier2}
    out = []
    for row in tier1:
        fuzz = by_name.get(row["name"].lower())
        if not row["repo"] and fuzz and fuzz["repo"]:
            row = {**row, "repo": fuzz["repo"], "language": fuzz.get("language")}
        out.append(row)
    seen = {row["repo"] for row in out if row["repo"]}
    names = {row["name"].lower() for row in out}
    for row in tier2:
        if (row["repo"] and row["repo"] in seen) or row["name"].lower() in names:
            continue
        out.append(row)
    return out


def scope(state: Path, workdir: Path) -> dict[str, Any]:
    ledger = load(state)
    rules = get_text(RAW + RULES_PATH)
    scope_md = get_text(RAW + SCOPE_PATH)
    rules_sha = hashlib.sha256(rules.encode()).hexdigest()
    scope_sha = hashlib.sha256(scope_md.encode()).hexdigest()
    tier1 = parse_scope(scope_md)
    try:
        tier2 = parse_oss_fuzz(fetch_oss_fuzz(workdir))
        oss_fuzz_error = None
    except (subprocess.SubprocessError, OSError) as exc:
        tier2, oss_fuzz_error = [], str(exc)
    targets = merge_scope(tier1, tier2)
    report = {
        "checked_at": now_utc(),
        "rules_changed": bool(ledger.get("rules_sha")) and ledger["rules_sha"] != rules_sha,
        "scope_changed": bool(ledger.get("scope_sha")) and ledger["scope_sha"] != scope_sha,
        "tier1": len(tier1), "tier2": len(targets) - len(tier1), "oss_fuzz_error": oss_fuzz_error,
        "bonus_end": BONUS_END.isoformat(),
    }
    ledger.update({"rules_sha": rules_sha, "scope_sha": scope_sha, "scope_checked_at": report["checked_at"]})
    save(state, ledger)
    # Keep the text the run read, and the one before a change, so a run can diff them.
    rules_file = state.parent / "rules.md"
    if report["rules_changed"] and rules_file.exists():
        os.replace(rules_file, state.parent / "rules.prev.md")
    rules_file.write_text(rules)
    # An OSS-Fuzz failure keeps the last good tier 2 instead of shrinking scope to tier 1.
    scope_file = state.parent / "scope.json"
    if oss_fuzz_error and scope_file.exists():
        old = json.loads(scope_file.read_text())
        targets = merge_scope(tier1, [row for row in old.get("targets", []) if row.get("tier") == 2])
    atomic_write(scope_file, {"checked_at": report["checked_at"], "targets": targets})
    return report


def lookup(scope_file: Path, query: str) -> dict[str, Any] | None:
    targets = json.loads(scope_file.read_text()).get("targets", [])
    query = query.strip().lower()
    repo = gh_repo(query) or (query if re.fullmatch(r"[\w.-]+/[\w.-]+", query) else None)
    for row in targets:
        if (repo and row.get("repo") == repo) or row["name"].lower() == query:
            return row
    # A scope project listed by homepage (Tink, Mozilla NSS, libvpx...) is found by the
    # repo a past hunt recorded for it under its scope name.
    hist = linked_repos(scope_file.parent, targets)
    if repo and repo in hist:
        return {**hist[repo], "repo": repo}
    return None


def linked_repos(state_dir: Path, targets: list[dict[str, Any]]) -> dict[str, dict[str, Any]]:
    """owner/repo -> scope row, for scope rows without a repo whose projects.json entry,
    keyed by owner/repo, carries the scope row's name."""
    path = state_dir / "projects.json"
    if not path.exists():
        return {}
    bare = {row["name"].lower(): row for row in targets if not row.get("repo")}
    out = {}
    for key, hist in json.loads(path.read_text()).items():
        row = bare.get(str(hist.get("name", "")).lower())
        if row and re.fullmatch(r"[\w.-]+/[\w.-]+", key):
            out[key.lower()] = row
    return out


def project_touch(ledger_path: Path, key: str, fields: dict[str, Any]) -> dict[str, Any]:
    """Upsert one `projects.json` row (keyed by owner/repo or scope name) and stamp `last_hunted`.
    A named helper so a run records a hunt outcome without hand-writing projects.json through an
    inline `python3 - <<EOF` heredoc: the outbound guard reads an opaque inline script by its text
    and has misclassified a benign projects.json write as an SMTP send, failing the whole run."""
    bad = fields.get("outcome")
    if bad is not None and bad not in PROJECT_OUTCOMES:
        raise SystemExit(f"bad outcome {bad!r} (want one of {sorted(PROJECT_OUTCOMES)})")
    path = ledger_path.parent / "projects.json"
    projects = json.loads(path.read_text()) if path.exists() else {}
    row = projects.get(key, {})
    row.update({k: v for k, v in fields.items() if v is not None})
    # An explicit null clears a field, e.g. an `outcome` a later run found was wrong.
    for k in [k for k, v in fields.items() if v is None]:
        row.pop(k, None)
    if "last_hunted" not in fields or fields["last_hunted"] is not None:  # null: never really hunted
        row["last_hunted"] = fields.get("last_hunted") or stamp(today())
    projects[key] = row
    atomic_write(path, projects)
    out: dict[str, Any] = {key: row}
    # A repo no scope row names is invisible to `rank` unless the entry carries the scope
    # name: without it a homepage-listed project (Tink, libvpx) ranks as never hunted.
    scope_file = ledger_path.parent / "scope.json"
    if scope_file.exists() and re.fullmatch(r"[\w.-]+/[\w.-]+", key) and not row.get("name"):
        targets = json.loads(scope_file.read_text()).get("targets", [])
        if not any(t.get("repo") == key.lower() for t in targets):
            out["warning"] = (f"no scope row has repo {key}: rerun with \"name\": \"<scope name from lookup>\" "
                              "so rank links this history")
    return out


# ---------------------------------------------------------------- ranking

# Words in an open PR title that mean someone else is already hardening the
# project (GitHub search allows at most five ORs in one query).
CROWD_TERMS = "harden OR hardening OR overflow OR bounds OR unsafe OR fuzz"
WEB_CROWD_TERMS = "harden OR hardening OR xss OR csp OR escape OR sanitize"
RECHECK_COMMITS = 40  # new commits since the last hunt that end a cooldown early
STALE_DAYS = 180  # no push for this long: nobody is around to review a patch
UNKNOWN = {"fresh": 0.5, "crowd": 0.7, "resp": 0.5}  # projects GitHub cannot measure
# What past hunts found, as odds a new hunt does better. Big famous libraries came back
# `crowded` or `hardened` every time (zlib, zstd, libpng, FFmpeg, bind9, nginx), so those
# weigh hardest; `no_opportunity` is the older name for `hardened`.
OUTCOME_FACTOR = {"crowded": 0.3, "hardened": 0.4, "no_opportunity": 0.4, "no_build": 0.3, "nothing_found": 0.7}
# Outcomes that mean the project cannot take a patch from us for a while: it does not
# build on the Linux runner (step c records `no_build` only after a real attempt there),
# or nobody lands outside work. They stay off the list this many days, and
# only `inactive` comes back early when RECHECK_COMMITS new commits land (a big build
# never gets smaller, and Chromium-sized repos always have new commits).
DEAD_DAYS = {"no_build": 90, "inactive": 90}
BATCH = 40
# The multiplier pays for memory-safety work, which only these languages need.
MEMORY_UNSAFE = {"c", "c++", "rust", "objective-c", "objective-c++", "assembly"}
# Areas whose projects are never written in a memory-unsafe language, so an unmeasured
# one does not get the memory-safety multiplier on an unknown language.
WEB_AREAS = {"Popular CMS platforms", "Popular web frameworks and libraries"}


def value(row: dict[str, Any], day: dt.date, language: str | None = None) -> float:
    """Square root of the S1 reward at today's multiplier: tier 1 still leads, but not 17 to 1."""
    tier1 = row.get("tier") == 1
    unsafe = language.lower() in MEMORY_UNSAFE if language else row.get("area") not in WEB_AREAS
    multiplier = row.get("multiplier", 1) if tier1 and unsafe and day <= MERGE_BY else 1
    return (REWARDS["S1"][0 if tier1 else 1] * multiplier) ** 0.5


def stamp(day: dt.date) -> str:
    return f"{day.isoformat()}T00:00:00Z"


def repo_signals(rows: list[dict[str, Any]], day: dt.date, hist_of) -> tuple[dict[str, dict[str, Any]], int]:
    """Push date, archive flag, language, commits in 90 days and since the last hunt, 40 repos per query."""
    out, failed = {}, 0
    recent = stamp(day - dt.timedelta(days=90))
    for start in range(0, len(rows), BATCH):
        chunk = rows[start:start + BATCH]
        parts = []
        for i, row in enumerate(chunk):
            owner, name = row["repo"].split("/", 1)
            last = parse_date(hist_of(row).get("last_hunted"))
            since = stamp(last) if last else recent
            parts.append(f'r{i}: repository(owner: "{owner}", name: "{name}") {{ pushedAt isArchived primaryLanguage {{ name }} '
                         f'defaultBranchRef {{ target {{ ... on Commit {{ recent: history(since: "{recent}") {{ totalCount }} '
                         f'fresh: history(since: "{since}") {{ totalCount }} }} }} }} }}')
        try:
            data = graphql("query { " + " ".join(parts) + " }").get("data") or {}
        except Exception:  # one failed batch leaves its repos unmeasured, never stops the ranking
            failed += len(chunk)
            continue
        for i, row in enumerate(chunk):
            repo = data.get(f"r{i}")
            if not repo:
                continue
            commit = (repo.get("defaultBranchRef") or {}).get("target") or {}
            out[row["repo"]] = {"pushed_at": repo.get("pushedAt"), "archived": repo.get("isArchived"),
                                "language": (repo.get("primaryLanguage") or {}).get("name"),
                                "commits_90d": (commit.get("recent") or {}).get("totalCount"),
                                "commits_new": (commit.get("fresh") or {}).get("totalCount")}
    return out, failed


def crowd_signals(repos: list[tuple[str, str | None]], day: dt.date) -> dict[str, dict[str, Any]]:
    """Open hardening-looking PRs (last 180 days) and PRs merged in the last 90 days."""
    out = {}
    opened = (day - dt.timedelta(days=180)).isoformat()
    merged = (day - dt.timedelta(days=90)).isoformat()
    for start in range(0, len(repos), 10):
        chunk = repos[start:start + 10]
        parts = []
        for i, (repo, language) in enumerate(chunk):
            terms = CROWD_TERMS if not language or language.lower() in MEMORY_UNSAFE else WEB_CROWD_TERMS
            parts.append(f'c{i}: search(query: "repo:{repo} is:pr is:open in:title created:>{opened} {terms}", '
                         f'type: ISSUE, first: 0) {{ issueCount }} '
                         f'm{i}: search(query: "repo:{repo} is:pr is:merged merged:>{merged}", type: ISSUE, first: 0) {{ issueCount }}')
        try:
            data = graphql("query { " + " ".join(parts) + " }").get("data") or {}
        except Exception:
            continue
        for i, (repo, _) in enumerate(chunk):
            crowd, done = data.get(f"c{i}"), data.get(f"m{i}")
            out[repo] = {"crowd_prs": crowd and crowd.get("issueCount"), "merged_90d": done and done.get("issueCount")}
    return out


def score(row: dict[str, Any], sig: dict[str, Any], hist: dict[str, Any], day: dt.date) -> tuple[float, dict[str, Any]]:
    """Reward value times the odds a new patch lands: fresh code, few rival hardening PRs, active merging."""
    new, rivals, merged = sig.get("commits_new"), sig.get("crowd_prs"), sig.get("merged_90d")
    fresh = UNKNOWN["fresh"] if new is None else min(1.0, max(0.1, new / 30))
    crowd = UNKNOWN["crowd"] if rivals is None else 1 / (1 + rivals)  # two rival PRs already cut the odds to a third
    resp = UNKNOWN["resp"] if merged is None else min(1.0, max(0.1, merged / 10))
    factor = OUTCOME_FACTOR.get(hist.get("outcome"), 1.0) * (2 if hist.get("google_report") else 1)
    worth = value(row, day, sig.get("language") or row.get("language"))
    why = {"value": round(worth), "fresh": round(fresh, 2), "crowd": round(crowd, 2), "resp": round(resp, 2),
           "factor": factor, "commits_new": new, "rival_prs": rivals, "merged_90d": merged,
           "last_hunted": hist.get("last_hunted"), "last_outcome": hist.get("outcome")}
    return round(worth * fresh * crowd * resp * factor, 1), why


def exclusion(row: dict[str, Any], sig: dict[str, Any], hist: dict[str, Any], open_rows: int,
              opts: dict[str, Any], day: dt.date) -> str | None:
    if row.get("disabled"):
        return "disabled"
    if hist.get("blocked"):
        return "blocked"
    if open_rows >= opts["per_project"]:
        return "open_patch"
    if sig.get("archived"):
        return "archived"
    pushed = parse_date(sig.get("pushed_at"))
    if pushed and (day - pushed).days > STALE_DAYS:
        return "stale"
    lang = (sig.get("language") or row.get("language") or "").lower()
    if opts["languages"] and lang and lang not in opts["languages"]:
        return "language"
    last = parse_date(hist.get("last_hunted"))
    dead = DEAD_DAYS.get(hist.get("outcome") or "")
    if dead and last and (day - last).days < dead:
        if hist.get("outcome") != "inactive" or (sig.get("commits_new") or 0) < RECHECK_COMMITS:
            return "dead"
    # A big push since the last look is new code to read: it ends the cooldown early.
    if last and (day - last).days < opts["cooldown_days"] and (sig.get("commits_new") or 0) < RECHECK_COMMITS:
        return "cooldown"
    return None


def rank(state: Path, day: dt.date, opts: dict[str, Any]) -> dict[str, Any]:
    targets = json.loads((state.parent / "scope.json").read_text()).get("targets", [])
    projects_file = state.parent / "projects.json"
    projects = {k.lower(): v for k, v in json.loads(projects_file.read_text()).items()} if projects_file.exists() else {}
    # A Google-filed report makes its project tier 1 even when no scope list names it.
    known = {r["repo"] for r in targets if r.get("repo")} | {r["name"].lower() for r in targets}
    for key, hist in projects.items():
        if hist.get("google_report") and key not in known and re.fullmatch(r"[\w.-]+/[\w.-]+", key):
            targets.append({"name": hist.get("name") or key, "repo": key, "tier": 1, "area": "Google-filed report",
                            "multiplier": 2, "source": "google_report"})

    # Entries are keyed by owner/repo; one for a project off GitHub is also found by its name field.
    named = {str(v.get("name", "")).lower(): v for v in projects.values() if v.get("name")}

    def hist_of(row: dict[str, Any]) -> dict[str, Any]:
        for key in (row.get("repo"), row["name"].lower()):
            if key and key in projects:
                return projects[key]
        return named.get(row["name"].lower(), {})

    # A scope row listed by homepage borrows the repo a past hunt recorded for it, so it
    # is measured, cooled down and excluded like any GitHub row instead of ranking as new.
    linked = {row["name"].lower(): key for key, row in linked_repos(state.parent, targets).items()}
    targets = [{**row, "repo": linked[row["name"].lower()]} if not row.get("repo") and row["name"].lower() in linked
               else row for row in targets]

    open_rows: dict[str, int] = {}
    for patch in load(state)["patches"]:
        if patch.get("state") in {"drafted", "pr_open"}:
            key = (patch.get("repo") or patch.get("project") or "").lower()
            open_rows[key] = open_rows.get(key, 0) + 1

    def opened(row: dict[str, Any]) -> int:
        return open_rows.get(row.get("repo") or "", 0) + open_rows.get(row["name"].lower(), 0)

    # Cheap pass first, so the costly per-repo searches only run on a short list.
    live = [r for r in targets if not r.get("disabled") and not hist_of(r).get("blocked")]
    try:
        graphql("query { rateLimit { remaining } }")
        signals, failed = repo_signals([r for r in live if r.get("repo")], day, hist_of)
        mode = "github"
    except Exception as exc:
        signals, failed, mode = {}, 0, f"none: {exc}"[:120]
    excluded: dict[str, int] = {}
    pool = []
    for row in targets:
        sig, hist = signals.get(row.get("repo") or "", {}), hist_of(row)
        reason = exclusion(row, sig, hist, opened(row), opts, day)
        if reason:
            excluded[reason] = excluded.get(reason, 0) + 1
            continue
        pool.append((score(row, sig, hist, day)[0], row))
    pool.sort(key=lambda item: (-item[0], -(signals.get(item[1].get("repo") or "", {}).get("commits_new") or 0)))
    short = [row for _, row in pool[:opts["top"] * 3]]
    if mode == "github":
        pairs = [(r["repo"], signals.get(r["repo"], {}).get("language") or r.get("language")) for r in short if r.get("repo")]
        for repo, crowd in crowd_signals(pairs, day).items():
            signals.setdefault(repo, {}).update(crowd)
    ranked = []
    for row in short:
        points, why = score(row, signals.get(row.get("repo") or "", {}), hist_of(row), day)
        ranked.append({"name": row["name"], "repo": row.get("repo"), "url": row.get("url"), "tier": row.get("tier"),
                       "area": row.get("area"), "language": signals.get(row.get("repo") or "", {}).get("language") or row.get("language"),
                       "score": points, "why": why})
    # Ties (every factor at its cap) go to the project with the most new code to read.
    ranked.sort(key=lambda r: (-r["score"], -(r["why"]["commits_new"] or 0)))
    days_left = (MERGE_BY - day).days
    result = {"ranked_at": now_utc(), "signals": mode, "unmeasured": failed, "candidates": len(pool),
              "bonus": {"merge_by": MERGE_BY.isoformat(), "days_left": days_left} if days_left >= 0 else None,
              "excluded": excluded, "ranked": ranked[:opts["top"]]}
    atomic_write(state.parent / "rank.json", result)
    return result


# ---------------------------------------------------------------- ledger


def load(path: Path) -> dict[str, Any]:
    if not path.exists():
        return {"version": 1, "patches": [], "submissions": []}
    data = json.loads(path.read_text())
    data.setdefault("patches", [])
    data.setdefault("submissions", [])
    return data


def atomic_write(path: Path, value: Any) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp = tempfile.mkstemp(dir=path.parent, prefix=path.name, suffix=".tmp")
    with os.fdopen(fd, "w") as handle:
        json.dump(value, handle, indent=2, sort_keys=True)
        handle.write("\n")
    os.replace(tmp, path)


def save(path: Path, ledger: dict[str, Any]) -> None:
    atomic_write(path, ledger)


def find(ledger: dict[str, Any], patch_id: str) -> dict[str, Any]:
    for row in ledger["patches"]:
        if row["id"] == patch_id:
            return row
    raise SystemExit(f"no patch {patch_id}")


def upsert(path: Path, row: dict[str, Any]) -> dict[str, Any]:
    ledger = load(path)
    if row.get("state", "idea") not in PATCH_STATES:
        raise SystemExit(f"bad state {row.get('state')}")
    if row.get("pr_url") and not PR_URL.match(row["pr_url"]):
        raise SystemExit(f"pr_url must be a github.com pull URL, got {row['pr_url']}")
    for existing in ledger["patches"]:
        if existing["id"] == row["id"] or (row.get("pr_url") and existing.get("pr_url") == row["pr_url"]):
            existing.update({k: v for k, v in row.items() if v is not None})
            existing["updated_at"] = now_utc()
            save(path, ledger)
            return existing
    row = {"state": "idea", "created_at": now_utc(), **row}
    ledger["patches"].append(row)
    save(path, ledger)
    return row


# ---------------------------------------------------------------- tracking


def pr_status(pr_url: str) -> dict[str, Any]:
    owner, repo, number = PR_URL.match(pr_url).groups()
    pr = get_json(f"https://api.github.com/repos/{owner}/{repo}/pulls/{number}")
    out = {"merged_at": pr.get("merged_at"), "merge_sha": pr.get("merge_commit_sha"),
           "pr_state": pr.get("state"), "title": pr.get("title"), "author": (pr.get("user") or {}).get("login"),
           "default_branch": (pr.get("base") or {}).get("ref")}
    if out["merged_at"]:
        out["revert"] = find_revert(owner, repo, number, out)
    return out


def find_revert(owner: str, repo: str, number: str, pr: dict[str, Any]) -> str | None:
    """A later commit on the PR's base branch that reverts it, by GitHub's revert wording or the merge sha."""
    since = pr["merged_at"]
    query = urllib.parse.urlencode({"sha": pr.get("default_branch") or "", "since": since, "per_page": 100})
    commits = get_json(f"https://api.github.com/repos/{owner}/{repo}/commits?{query}")
    short = (pr.get("merge_sha") or "")[:10]
    title = (pr.get("title") or "").strip().lower()
    for commit in commits:
        message = ((commit.get("commit") or {}).get("message") or "").lower()
        if not message.startswith("revert") and "this reverts commit" not in message:
            continue
        if (short and short in message) or f"#{number}" in message or (title and title in message):
            return commit.get("html_url") or commit.get("sha")
    return None


def track(path: Path) -> list[dict[str, Any]]:
    ledger = load(path)
    changes = []
    for row in ledger["patches"]:
        if row.get("state") not in {"pr_open", "merged", "submitted"} or not row.get("pr_url"):
            continue
        try:
            status = pr_status(row["pr_url"])
        except Exception as exc:  # one dead API call never stops the others
            row["last_error"] = str(exc)[:200]
            continue
        before = row.get("state")
        row["last_checked"] = now_utc()
        row.pop("last_error", None)
        if status["merged_at"]:
            row["merged_at"], row["merge_sha"] = status["merged_at"], status["merge_sha"]
            if status.get("revert"):
                row["state"], row["revert_ref"] = "reverted", status["revert"]
            elif before == "pr_open":
                row["state"] = "merged"
        elif status["pr_state"] == "closed":
            row["state"] = "closed"
        if row.get("state") != before:
            changes.append({"id": row["id"], "from": before, "to": row["state"], "pr_url": row["pr_url"]})
    save(path, ledger)
    return changes


QUIET_DAYS = 14  # an open PR with no word from anyone this long gets a follow-up
BONUS_QUIET_DAYS = 7  # a memory-safety PR racing MERGE_BY gets one sooner


def is_bot(user: dict[str, Any] | None) -> bool:
    login = (user or {}).get("login") or ""
    return (user or {}).get("type") == "Bot" or login.endswith("[bot]")


def pr_activity(pr_url: str, day: dt.date) -> dict[str, Any]:
    """Who spoke last on a PR: its author (us) or anyone else who is not a bot."""
    owner, repo, number = PR_URL.match(pr_url).groups()
    base = f"https://api.github.com/repos/{owner}/{repo}"
    pr = get_json(f"{base}/pulls/{number}")
    author = (pr.get("user") or {}).get("login")
    since = stamp(day - dt.timedelta(days=120))
    events = [(c.get("user"), c.get("created_at")) for c in get_json(f"{base}/issues/{number}/comments?per_page=100&since={since}")]
    events += [(r.get("user"), r.get("submitted_at")) for r in get_json(f"{base}/pulls/{number}/reviews?per_page=100")]
    ours = [pr.get("created_at")] + [at for user, at in events if (user or {}).get("login") == author]
    theirs = [at for user, at in events if not is_bot(user) and (user or {}).get("login") != author]
    return {"state": pr.get("state"), "merged": bool(pr.get("merged_at")),
            "last_ours": max(a for a in ours if a), "last_theirs": max((a for a in theirs if a), default=None)}


def nudges(path: Path, day: dt.date, carded: Path | None = None) -> list[dict[str, Any]]:
    """Open PRs that need the operator: a maintainer spoke last (`reply`), or nobody has
    spoken for QUIET_DAYS (`bump`; BONUS_QUIET_DAYS for a memory-safety PR that must merge
    by MERGE_BY). The operator's own follow-up comment resets the clock. With `carded`, each
    item says whether it is `new` (not on a card yet for that same message), and the file is
    rewritten, so a maintainer's "in queue" is carded once, not on every run."""
    seen = json.loads(carded.read_text()) if carded is not None and carded.exists() else {}
    out = []
    for row in load(path)["patches"]:
        if row.get("state") != "pr_open" or not PR_URL.match(row.get("pr_url") or ""):
            continue
        try:
            act = pr_activity(row["pr_url"], day)
        except Exception as exc:
            out.append({"id": row["id"], "pr_url": row["pr_url"], "kind": "error", "error": str(exc)[:200]})
            continue
        if act["state"] != "open" or act["merged"]:
            continue  # `track` records it
        last = max(filter(None, [act["last_ours"], act["last_theirs"]]))
        quiet = (day - parse_date(last)).days
        racing = bool(row.get("memory_safety")) and day <= MERGE_BY
        item = {"id": row["id"], "pr_url": row["pr_url"], "days_quiet": quiet,
                "last_ours": act["last_ours"], "last_theirs": act["last_theirs"]}
        if racing:
            item["merge_by_days_left"] = (MERGE_BY - day).days
        if act["last_theirs"] and act["last_theirs"] > act["last_ours"]:
            out.append({**item, "kind": "reply"})
        elif quiet >= (BONUS_QUIET_DAYS if racing else QUIET_DAYS):
            out.append({**item, "kind": "bump"})
    for item in out:
        mark_key = f'{item["kind"]}@{item.get("last_theirs") or item.get("last_ours")}'
        item["new"] = seen.get(item["id"]) != mark_key
        seen[item["id"]] = mark_key
    if carded is not None:
        atomic_write(carded, {i["id"]: seen[i["id"]] for i in out})
    return out


# ---------------------------------------------------------------- eligibility


def windows(row: dict[str, Any]) -> dict[str, Any]:
    merged = parse_date(row.get("merged_at"))
    if not merged:
        return {}
    bonus = row.get("tier") == 1 and bool(row.get("memory_safety"))
    eligible_from = merged + dt.timedelta(days=MIN_AGE_DAYS)
    return {
        "eligible_from": eligible_from.isoformat(),
        "expires": (merged + dt.timedelta(days=MAX_AGE_DAYS)).isoformat(),
        "multiplier": (3 if row.get("area") == PARSERS else 2) if bonus else 1,
        # Google does not say whether the multiplier keys on merge or submission
        # date; plan for submission, so a bonus patch must be claimable by the end.
        "bonus_at_risk": bonus and eligible_from > BONUS_END,
    }


def submissions_this_month(ledger: dict[str, Any], day: dt.date) -> int:
    count = 0
    for sub in ledger["submissions"]:
        when = parse_date(sub.get("submitted_at"))
        if sub.get("status") in {"submitted", "rewarded", "declined"} and when and (when.year, when.month) == (day.year, day.month):
            count += 1
    return count


def estimate(rows: list[dict[str, Any]]) -> int:
    total = 0
    for row in rows:
        base = REWARDS.get(row.get("category_estimate") or "S2", REWARDS["S2"])[0 if row.get("tier") == 1 else 1]
        total += base * (windows(row).get("multiplier") or 1)
    return total


def waiting_news(waiting: list[dict[str, Any]], day: dt.date, carded: Path | None) -> dict[str, Any]:
    """Whether the card should repeat the waiting-claims line: only when a
    claim becomes eligible within CLAIM_SOON_DAYS, or the waiting set (ids and
    dates) differs from the one last put on a card, which `carded` holds. The
    file is rewritten when the line is shown, so an unchanged far-off date is
    carded once, not on every hunt."""
    soon = [w["id"] for w in waiting
            if (dt.date.fromisoformat(w["eligible_from"]) - day).days <= CLAIM_SOON_DAYS]
    key = sorted(f'{w["id"]}@{w["eligible_from"]}' for w in waiting)
    prev = None
    if carded is not None and carded.exists():
        try:
            prev = json.loads(carded.read_text()).get("waiting")
        except (ValueError, AttributeError):
            prev = None
    changed = prev != key
    show = bool(soon) or (changed and bool(key or prev))
    if show and carded is not None:
        carded.parent.mkdir(parents=True, exist_ok=True)
        carded.write_text(json.dumps({"carded_on": day.isoformat(), "waiting": key}, indent=1) + "\n")
    return {"card_waiting": show, "waiting_soon": soon, "waiting_changed": changed}


def due(path: Path, day: dt.date, carded: Path | None = None) -> dict[str, Any]:
    ledger = load(path)
    ready, waiting, expired = {}, [], []
    for row in ledger["patches"]:
        if row.get("state") != "merged":
            continue
        win = windows(row)
        if not win:
            continue
        if day > dt.date.fromisoformat(win["expires"]):
            expired.append(row["id"])
        elif day < dt.date.fromisoformat(win["eligible_from"]):
            waiting.append({"id": row["id"], "project": row.get("project"), **win})
        else:
            ready.setdefault(row.get("project") or row.get("repo"), []).append({**row, **win})
    batches = []
    for project, rows in ready.items():
        batches.append({
            "project": project,
            "patch_ids": [r["id"] for r in rows],
            "estimate_usd": estimate(rows),
            "soonest_expiry": min(r["expires"] for r in rows),
            "has_bonus": any(r["multiplier"] > 1 for r in rows),
        })
    # Bonus batches first while the multiplier lasts, then the patch closest to aging out.
    batches.sort(key=lambda b: (not (b["has_bonus"] and day <= BONUS_END), b["soonest_expiry"], -b["estimate_usd"]))
    used = submissions_this_month(ledger, day)
    left = max(0, MAX_PER_MONTH - used)
    waiting = sorted(waiting, key=lambda w: w["eligible_from"])
    return {"today": day.isoformat(), "quota_used": used, "quota_left": left,
            "submit_now": batches[:left], "next_month": batches[left:],
            "waiting": waiting, "expired": expired, **waiting_news(waiting, day, carded)}


def render(path: Path, patch_ids: list[str], out: Path) -> dict[str, Any]:
    ledger = load(path)
    rows = [find(ledger, pid) for pid in patch_ids]
    projects = {r.get("project") for r in rows}
    if len(projects) != 1:
        raise SystemExit("a submission batches patches from one project only")
    for row in rows:
        if row.get("state") != "merged":
            raise SystemExit(f"{row['id']} is {row.get('state')}, not merged")
    project = projects.pop()
    sub_id = "prp-" + hashlib.sha256("|".join(sorted(patch_ids)).encode()).hexdigest()[:10]
    links = " ".join(r["pr_url"] for r in rows if r.get("pr_url"))
    top = min((r.get("category_estimate") or "S2" for r in rows), key=lambda c: c if c in REWARDS else "S2")
    complexity, impact = FORM_CHOICES.get(top, FORM_CHOICES["S2"])
    reports = sorted({r["google_report"] for r in rows if r.get("google_report")})
    lines = [
        f"<!-- {sub_id} | paste into {SUBMIT_URL} -->",
        "### Improvement category", "",
        "#### Submission title", "", rows[0].get("submission_title") or rows[0].get("title") or project, "",
        "#### Please select the best-matching category:", "", rows[0].get("prp_category") or "", "",
        "### Patch details", "",
        "#### Specify project (the scope is limited to the listed projects):", "", rows[0].get("area") or "", "",
        "#### Project name", "", project, "",
        "#### Patch name or short description", "", "; ".join(r.get("title") or r["id"] for r in rows), "",
        "#### Links to the diffs of the patch", "", links, "",
        "#### Complexity - select the option that best describes the patch's complexity:", "", complexity + " (pick the closest option on the form)", "",
        "#### Impact - select the option that best describes the security impact of the patch:", "", impact + " (pick the closest option on the form)", "",
        "#### Tell us more about the patch", "",
        "\n\n".join(r.get("impact") or "" for r in rows).strip(), "",
        *([f"Google vulnerability report(s) this fixes: {', '.join(reports)}", ""] if reports else []),
        "Merge and revert check:",
        "\n".join(f"- {r.get('pr_url')}: merged {r.get('merged_at')}, no revert found as of {r.get('last_checked')}" for r in rows),
    ]
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text("\n".join(lines) + "\n")
    sub = {"id": sub_id, "project": project, "patch_ids": patch_ids, "status": "drafted", "draft": str(out),
           "created_at": now_utc(), "estimate_usd": estimate(rows)}
    ledger["submissions"] = [s for s in ledger["submissions"] if s["id"] != sub_id] + [sub]
    save(path, ledger)
    return sub


def mark(path: Path, sub_id: str, status: str, amount: str | None) -> dict[str, Any]:
    if status not in SUBMISSION_STATES:
        raise SystemExit(f"bad status {status}")
    ledger = load(path)
    for sub in ledger["submissions"]:
        if sub["id"] == sub_id:
            sub["status"] = status
            sub[f"{status}_at"] = now_utc()
            if amount:
                sub["amount_usd"] = amount
            patch_state = {"submitted": "submitted", "rewarded": "rewarded", "declined": "declined"}.get(status)
            for pid in sub["patch_ids"] if patch_state else []:
                find(ledger, pid)["state"] = patch_state
            save(path, ledger)
            return sub
    raise SystemExit(f"no submission {sub_id}")


# ---------------------------------------------------------------- operator: shared

# Operator commands act on GitHub as a person would; a skill run must never call
# them (the skill makes no third-party writes), so they refuse inside a run.
RUN_ENV = "AEON_RUN_ID"
LOGIN = re.compile(r"^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$")
ENV_NAME = re.compile(r"^[A-Z_][A-Z0-9_]*$")
GIT_HOST = "https://github.com/"
API = "https://api.github.com/"


def operator_only(what: str) -> None:
    if os.environ.get(RUN_ENV):
        raise SystemExit(f"{what} is an operator command; a skill run never calls it")


def read_config(ledger: Path) -> dict[str, str]:
    """`key = value` lines of memory/skills/patch-rewards/config.md (comments after #)."""
    path = ledger.parent.parent / "skills" / "patch-rewards" / "config.md"
    out: dict[str, str] = {}
    if path.exists():
        for line in path.read_text().splitlines():
            match = re.match(r"^\s*([a-z_]+)\s*=\s*(.*?)\s*(?:#.*)?$", line)
            if match and match.group(2):
                out[match.group(1)] = match.group(2)
    return out


def git(cwd: Path | str, *args: str, env: dict[str, str] | None = None, check: bool = True) -> str:
    result = subprocess.run(["git", "-C", str(cwd), *args], capture_output=True, text=True, env=env, timeout=1800)
    if check and result.returncode:
        raise SystemExit(f"git {args[0]} failed: {(result.stderr or result.stdout).strip()[:400]}")
    return result.stdout


def gh_api(method: str, path: str, body: Any = None) -> Any:
    """One call through the operator's own `gh` login (hunt runs on the instance repo)."""
    cmd = ["gh", "api", "-X", method, path]
    if body is not None:
        cmd += ["--input", "-"]
    result = subprocess.run(cmd, input=json.dumps(body) if body is not None else None,
                            capture_output=True, text=True, timeout=120)
    if result.returncode:
        raise RuntimeError(f"gh api {method} {path}: {(result.stderr or result.stdout).strip()[:300]}")
    return json.loads(result.stdout) if result.stdout.strip() else None


def api(method: str, path: str, token: str | None, body: Any = None) -> Any:
    """GitHub REST as the PR account. The token goes in a header only, never in output."""
    headers = {"User-Agent": UA, "Accept": "application/vnd.github+json", "X-GitHub-Api-Version": "2022-11-28"}
    if token:
        headers["Authorization"] = f"Bearer {token}"
    data = json.dumps(body).encode() if body is not None else None
    if data is not None:
        headers["Content-Type"] = "application/json"
    request = urllib.request.Request(API + path.lstrip("/"), data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(request, timeout=60) as response:
            raw = response.read().decode("utf-8")
    except urllib.error.HTTPError as exc:
        detail = exc.read().decode("utf-8", "replace")[:300]
        raise RuntimeError(f"{method} {path}: HTTP {exc.code} {detail}") from None
    return json.loads(raw) if raw.strip() else None


# ---------------------------------------------------------------- operator: hunt


def hunt_target(spec: str) -> tuple[str, str]:
    """`name=target` or a bare target (owner/repo or a scope name); the name becomes hunt/<name>."""
    name, sep, target = spec.partition("=")
    if not sep:
        target = spec
        name = re.sub(r"[^a-z0-9._-]+", "-", spec.rstrip("/").rsplit("/", 1)[-1].lower()).strip("-")
    name, target = name.strip(), target.strip()
    if not target or not re.fullmatch(r"[A-Za-z0-9._-]+", name or ""):
        raise SystemExit(f"bad hunt {spec!r}: use name=owner/repo (name: letters, digits, . _ -)")
    return name, target


def origin_repo(cwd: Path) -> str | None:
    result = subprocess.run(["git", "-C", str(cwd), "remote", "get-url", "origin"], capture_output=True, text=True)
    return gh_repo(result.stdout) if result.returncode == 0 else None


def hunt(state: Path, specs: list[str], opts: dict[str, Any]) -> list[dict[str, Any]]:
    """Start one hunt per target: hunt/<name> from the base branch, then a workflow dispatch on it.

    Hunts run side by side on their own branches because a run commits its
    ledger at the end; `merge-hunts` folds the branches back into main."""
    operator_only("hunt")
    repo = opts["repo"]
    targets = [hunt_target(spec) for spec in specs]
    if len({name for name, _ in targets}) != len(targets):
        raise SystemExit("two hunts share a branch name; give each a distinct name=")
    scope_file = state.parent / "scope.json"
    if opts["dry_run"]:
        return [{"branch": f"hunt/{name}", "var": target, "repo": repo, "workflow": opts["workflow"],
                 "in_scope": (lookup(scope_file, target) is not None) if scope_file.exists() else None,
                 "dry_run": True} for name, target in targets]
    base = gh_api("GET", f"repos/{repo}/git/ref/heads/{opts['base']}")["object"]["sha"]
    out = []
    for name, target in targets:
        branch = f"hunt/{name}"
        row: dict[str, Any] = {"branch": branch, "var": target, "base_sha": base}
        if scope_file.exists() and lookup(scope_file, target) is None:
            out.append({**row, "error": "not in scope (prp.py lookup); the run would abort"})
            continue
        try:
            gh_api("POST", f"repos/{repo}/git/refs", {"ref": f"refs/heads/{branch}", "sha": base})
            row["branch_state"] = "created"
        except RuntimeError as exc:
            if "already exists" not in str(exc):
                out.append({**row, "error": str(exc)})
                continue
            # Reuse an old hunt branch only when main already has all of it.
            ahead = gh_api("GET", f"repos/{repo}/compare/{base}...{branch}").get("ahead_by", 0)
            if ahead:
                out.append({**row, "error": f"{branch} has {ahead} commits not on {opts['base']}: "
                                            "run merge-hunts first or pick another name"})
                continue
            gh_api("PATCH", f"repos/{repo}/git/refs/heads/{branch}", {"sha": base, "force": False})
            row["branch_state"] = "fast-forwarded"
        gh_api("POST", f"repos/{repo}/actions/workflows/{opts['workflow']}/dispatches",
               {"ref": branch, "inputs": {"skill": opts["skill"], "var": target}})
        out.append({**row, "dispatched": True})
    return out


# ---------------------------------------------------------------- operator: merge-hunts

# Engine bookkeeping: main's copy is the live one, a hunt branch's copy is stale.
KEEP_MAIN = ("memory/cron-state.json", "memory/grant-usage.json", "memory/provider-pause.json",
             "memory/provider-alerts.json", "memory/skill-health/", "memory/patch-rewards/rank.json")
# Row fields whose main value wins when both sides changed them (main has what the
# operator recorded after the hunt started, e.g. pr_open).
MAIN_KEYS = {"state", "status"}
MISSING = object()
TIMESTAMP = re.compile(r"^\d{4}-\d{2}-\d{2}(?:[T ]\d{2}:\d{2}(?::\d{2}(?:\.\d+)?)?)?(?:Z|[+-]\d{2}:?\d{2})?$")


def row_key(item: Any) -> str | None:
    return (item.get("id") or item.get("pr_url")) if isinstance(item, dict) else None


def later(a: str, b: str) -> str:
    try:
        da = dt.datetime.fromisoformat(a.replace("Z", "+00:00"))
        db = dt.datetime.fromisoformat(b.replace("Z", "+00:00"))
        if (da.tzinfo is None) != (db.tzinfo is None):
            da, db = da.replace(tzinfo=None), db.replace(tzinfo=None)
        return b if db > da else a
    except ValueError:
        return max(a, b)


def merge3(base: Any, ours: Any, theirs: Any, where: str, conflicts: list[dict[str, Any]]) -> Any:
    """3-way JSON merge: objects per key, lists of rows per row id, other lists as a union.

    MISSING means absent on that side. Both sides changing one scalar: `state` keeps
    main's, two timestamps keep the later, anything else takes the hunt branch (newer work)."""
    if ours == theirs:
        return ours
    if ours == base:
        return theirs
    if theirs == base:
        return ours
    if isinstance(ours, dict) and isinstance(theirs, dict):
        b = base if isinstance(base, dict) else {}
        out = {}
        for key in list(ours) + [k for k in theirs if k not in ours]:
            value = merge3(b.get(key, MISSING), ours.get(key, MISSING), theirs.get(key, MISSING), f"{where}.{key}", conflicts)
            if value is not MISSING:
                out[key] = value
        return out
    if isinstance(ours, list) and isinstance(theirs, list):
        rows = ours + theirs
        if rows and all(row_key(x) for x in rows):
            bi = {row_key(x): x for x in (base if isinstance(base, list) else []) if row_key(x)}
            oi, ti = {row_key(x): x for x in ours}, {row_key(x): x for x in theirs}
            ids = list(oi) + [k for k in ti if k not in oi]
            merged = [merge3(bi.get(k, MISSING), oi.get(k, MISSING), ti.get(k, MISSING), f"{where}[{k}]", conflicts) for k in ids]
            return [row for row in merged if row is not MISSING]
        b = base if isinstance(base, list) else []
        # Keep what neither side removed, plus what either side added.
        kept = [x for x in ours if x in theirs or x not in b]
        return kept + [x for x in theirs if x not in ours and x not in b]
    if ours is MISSING or theirs is MISSING:
        took = theirs if ours is MISSING else ours  # an edit beats a delete
    elif where.rsplit(".", 1)[-1] in MAIN_KEYS:
        took = ours
    elif isinstance(ours, str) and isinstance(theirs, str) and TIMESTAMP.match(ours) and TIMESTAMP.match(theirs):
        took = later(ours, theirs)
    else:
        took = theirs
    conflicts.append({"at": where, "main": None if ours is MISSING else ours,
                      "hunt": None if theirs is MISSING else theirs, "took": "main" if took is ours else "hunt"})
    return took


def json_style(text: str) -> dict[str, Any]:
    """Dump options that reproduce a file's own layout, so a merge does not reformat it."""
    data = json.loads(text)
    for sort_keys in (True, False):
        for ensure_ascii in (True, False):
            if json.dumps(data, indent=2, sort_keys=sort_keys, ensure_ascii=ensure_ascii).strip() == text.strip():
                return {"sort_keys": sort_keys, "ensure_ascii": ensure_ascii}
    return {"sort_keys": False, "ensure_ascii": False}


def show(repo: Path, rev: str, path: str) -> bytes | None:
    result = subprocess.run(["git", "-C", str(repo), "show", f"{rev}:{path}"], capture_output=True)
    return result.stdout if result.returncode == 0 else None


def merge_text(repo: Path, base: bytes, ours: bytes, theirs: bytes, union: bool) -> tuple[bytes, bool]:
    with tempfile.TemporaryDirectory() as tmp:
        files = []
        for name, data in (("ours", ours), ("base", base), ("theirs", theirs)):
            path = Path(tmp) / name
            path.write_bytes(data)
            files.append(str(path))
        args = ["git", "-C", str(repo), "merge-file", "-p", *(["--union"] if union else []), *files]
        result = subprocess.run(args, capture_output=True)
    return result.stdout, result.returncode == 0


def merge_file(repo: Path, rel: str, base_rev: str, branch: str, conflicts: list[dict[str, Any]]) -> str:
    """Bring one path the hunt branch changed into the working tree; returns what was done."""
    path = repo / rel
    theirs, base = show(repo, branch, rel), show(repo, base_rev, rel)
    ours = path.read_bytes() if path.is_file() else None
    if theirs is None:  # deleted on the hunt branch
        if ours is not None and ours == base:
            path.unlink()
            return "deleted"
        return "kept"
    if ours == theirs:
        return "same"
    if ours is not None and rel.startswith(KEEP_MAIN):
        return "kept-main"
    if ours is None or ours == base:
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(theirs)
        return "took-hunt"
    if base == theirs:
        return "kept"
    if rel.endswith(".json"):
        try:
            o = json.loads(ours)
            merged = merge3(json.loads(base) if base else MISSING, o, json.loads(theirs), rel, conflicts)
            text = json.dumps(merged, indent=2, **json_style(ours.decode("utf-8")))
            path.write_text(text + "\n")
            return "json-3way"
        except ValueError:
            pass  # not valid JSON on some side: fall through to a text merge
    if rel.startswith("output/"):
        path.write_bytes(theirs)  # a run's report: the newer one replaces it
        return "took-hunt"
    union = rel.startswith("memory/logs/")
    data, clean = merge_text(repo, base or b"", ours, theirs, union)
    if not clean:
        data, _ = merge_text(repo, base or b"", ours, theirs, True)
        conflicts.append({"at": rel, "took": "union of both sides (check by hand)"})
    path.write_bytes(data)
    return "union" if union else "text-3way"


def hunt_ref(name: str) -> str:
    name = name.removeprefix("origin/").removeprefix("hunt/")
    return f"origin/hunt/{name}"


def merge_hunts(repo: Path, names: list[str], opts: dict[str, Any]) -> dict[str, Any]:
    """Fold hunt branches into the checked-out branch (main) with one merge commit.

    Every path a hunt changed since its merge-base is merged on its own: JSON by
    key and row id, logs as a union, engine bookkeeping kept from main. The commit
    has every hunt tip as a parent, so git (and `hunt`) sees them as merged."""
    operator_only("merge-hunts")
    root = Path(git(repo, "rev-parse", "--show-toplevel").strip())
    if git(root, "status", "--porcelain", "--untracked-files=no").strip():
        raise SystemExit("working tree has uncommitted changes; commit or stash them first")
    if opts["fetch"]:
        if git(root, "rev-parse", "--is-shallow-repository").strip() == "true":
            git(root, "fetch", "-q", "--unshallow", "origin")
        git(root, "fetch", "-q", "origin", "+refs/heads/*:refs/remotes/origin/*")
    refs = [hunt_ref(n) for n in names]
    if opts["all"]:
        listed = git(root, "for-each-ref", "--format=%(refname:short)", "refs/remotes/origin/hunt/").split()
        refs += [r for r in listed if r not in refs]
    if not refs:
        raise SystemExit("no hunt branches given (names or --all)")
    head = git(root, "rev-parse", "HEAD").strip()
    merged, skipped, conflicts, touched = [], [], [], {}
    for ref in refs:
        if subprocess.run(["git", "-C", str(root), "rev-parse", "-q", "--verify", ref + "^{commit}"], capture_output=True).returncode:
            skipped.append({"branch": ref, "why": "no such branch"})
            continue
        if not int(git(root, "rev-list", "--count", f"HEAD..{ref}").strip()):
            skipped.append({"branch": ref, "why": "already merged"})
            continue
        base = git(root, "merge-base", "HEAD", ref).strip()
        files = [f for f in git(root, "diff", "--name-only", "--no-renames", "-z", base, ref).split("\0") if f]
        for rel in files:
            touched[rel] = merge_file(root, rel, base, ref, conflicts)
        merged.append(ref)
    result: dict[str, Any] = {"merged": merged, "skipped": skipped, "files": len(touched), "conflicts": conflicts,
                              "actions": {a: sum(1 for v in touched.values() if v == a) for a in sorted(set(touched.values()))},
                              "commit": None}
    if not merged:
        return result
    changed = [rel for rel, action in touched.items() if action not in {"same", "kept", "kept-main"}]
    if changed:
        git(root, "add", "-A", "--", *changed)
    if not opts["commit"]:
        return result
    names_line = ", ".join(r.removeprefix("origin/") for r in merged)
    message = f"Merge patch-rewards hunts: {names_line}\n\nMerged by prp.py merge-hunts ({len(touched)} files, {len(conflicts)} conflicts resolved)."
    tree = git(root, "write-tree").strip()
    parents = [arg for ref in merged for arg in ("-p", git(root, "rev-parse", ref).strip())]
    commit = git(root, "commit-tree", tree, "-p", head, *parents, "-m", message).strip()
    git(root, "update-ref", "-m", "prp.py merge-hunts", "HEAD", commit, head)
    git(root, "reset", "-q")
    result["commit"] = commit
    return result


# ---------------------------------------------------------------- operator: open-pr

PRIVATE_HEADING = re.compile(r"not for the pr|keep out|kept out|operator|reviewer notes", re.I)
PLACEHOLDER = re.compile(r"(?i:<fill|<you>|TODO\(operator\))|NNNN")
# Words that belong to the reward claim, never to an upstream PR.
LEAK = re.compile(r"\bpanel\b|patch rewards|bughunters|category estimate|\bS[0-3] x[123]\b", re.I)
DASHES = re.compile("[\u2013\u2014]")
NO_CLA = re.compile(r"\b(?:no|there is no) CLA\b|\bCLA\W*none\b|\bCLA\b[^.\n]{0,40}\b(?:none needed|not (?:needed|required))", re.I)


def sections(text: str) -> list[tuple[str, list[str]]]:
    out: list[tuple[str, list[str]]] = [("", [])]
    for line in text.splitlines():
        if line.startswith("## "):
            out.append((line[3:].strip(), []))
        else:
            out[-1][1].append(line)
    return out


def header_field(header: str, *names: str) -> str | None:
    """`- **name:** value` or `- name: value` lines at the top of a draft."""
    for name in names:
        match = re.search(rf"^\s*[-*]\s*(?:\*\*)?{name}(?:\*\*)?\s*:\s*(?:\*\*)?\s*(.+)$", header, re.I | re.M)
        if match:
            return match.group(1).strip()
    return None


def parse_draft(text: str, repo: str) -> dict[str, Any]:
    """Title, body, base branch, branch name and CLA author rule from a staged draft.

    The body is everything under `## PR body` up to the first operator-only
    heading (`## Not for the PR ...`, `## Reviewer notes ...`); a project's own
    `## ` headings inside the body (WordPress's `## Use of AI Tools`) stay in it."""
    parts = sections(text)
    header = "\n".join(parts[0][1])
    title, body, ended = None, None, False
    for i, (name, lines) in enumerate(parts):
        if name.lower() == "pr title":
            title = next((ln.strip().strip("`").strip() for ln in lines if ln.strip()), None)
        if name.lower() == "pr body":
            collected = list(lines)
            for later_name, later_lines in parts[i + 1:]:
                if PRIVATE_HEADING.search(later_name) or later_name.lower() in {"pr title", "apply", "before opening"}:
                    ended = True
                    break
                collected += [f"## {later_name}", *later_lines]
            while collected and collected[-1].strip() in {"", "---"}:
                collected.pop()
            while collected and not collected[0].strip():
                collected.pop(0)
            body = "\n".join(collected) + "\n"
    base = header_field(header, "base", "base_branch")
    if base:
        base = base.strip("`").split()[0].strip("`")
    else:
        for pattern in (r"base branch\W*`([^`]+)`", r"target\W*`([^`]+)`", rf"{re.escape(repo)}\W{{0,3}}`([^`]+)`",
                        r"default branch\W*`([^`]+)`"):
            match = re.search(pattern, header, re.I)
            if match:
                base = match.group(1)
                break
    branch = None
    for _, lines in parts:
        match = re.search(r"git (?:checkout|switch)(?: -q)? -[bcB] ([^\s`<>]+)", "\n".join(lines))
        if match:
            branch = match.group(1)
            break
    return {"title": title, "body": body, "body_ended": ended, "base": base, "branch": branch,
            "author_rule": header_field(header, "author"), "cla": header_field(header, "cla"),
            "names_cla": bool(re.search(r"\bCLA\b|ICLA", header)), "no_cla": bool(NO_CLA.search(header)),
            "account_cla": bool(re.search(r"cla-assistant", header, re.I))}


def cla_author(draft: dict[str, Any], account_ident: str, config: dict[str, str], override: str | None) -> tuple[str | None, str]:
    """Commit author per the draft's CLA rule, and why. None means the operator must say."""
    if override:
        return override, "--author"
    rule = (draft.get("author_rule") or "").strip("`").strip()
    if rule:
        word = rule.split()[0].lower().rstrip(".,;")
        if word in {"account", "operator", "login"}:
            return account_ident, f"draft author: {rule}"
        if word in {"cla_author", "email", "cla"}:
            if not config.get("cla_author"):
                return None, "draft asks for cla_author but config.md sets none"
            return config["cla_author"], f"draft author: {rule}"
        if re.fullmatch(r"[^<>]+ <[^<>@\s]+@[^<>\s]+>", rule):
            return rule, "draft author line"
        return None, f"unreadable draft author line: {rule}"
    cla = (draft.get("cla") or "").lower()
    if cla.startswith(("none", "no ", "not ")) or draft.get("no_cla"):
        return account_ident, "draft says no CLA"
    if draft.get("account_cla"):
        return account_ident, "cla-assistant checks the GitHub account, not the email"
    if draft.get("names_cla"):
        # An email-bound CLA (OpenSSL) and an account-bound one (cla-assistant) need
        # different authors; a guess would fail the project's CLA check in public.
        return None, "draft names a CLA without an author rule: add `- **author:** account|cla_author` or pass --author"
    return account_ident, "no CLA named"


def scan_text(label: str, text: str) -> list[str]:
    issues = []
    if PLACEHOLDER.search(text):
        issues.append(f"{label} has a placeholder: {PLACEHOLDER.search(text).group(0)}")
    if DASHES.search(text):
        issues.append(f"{label} has an em or en dash")
    if label != "commit messages" and LEAK.search(text):
        issues.append(f"{label} mentions the reward claim: {LEAK.search(text).group(0)}")
    return issues


def patch_messages(patch: str) -> str:
    """Commit message text of a format-patch mbox (Subject and body, not the diff)."""
    out, inside = [], False
    for line in patch.splitlines():
        if re.match(r"^From [0-9a-f]{40} ", line):
            inside = True
        elif inside and line == "---":
            inside = False
        elif inside and not line.startswith(("From:", "Date:", "Content-", "MIME-")):
            out.append(line)
    return "\n".join(out)


def git_env(name: str, email: str) -> dict[str, str]:
    return {**os.environ, "GIT_AUTHOR_NAME": name, "GIT_AUTHOR_EMAIL": email, "GIT_COMMITTER_NAME": name,
            "GIT_COMMITTER_EMAIL": email, "GIT_TERMINAL_PROMPT": "0"}


def open_pr(state: Path, patch_id: str, opts: dict[str, Any]) -> dict[str, Any]:
    """Open a staged draft upstream as the configured account. Dry run unless opts['run'].

    Order: every local step (clone, apply, author, rebase, checks) before the first
    outward write (fork, push, PR), so a failure leaves nothing public behind."""
    ledger = load(state)
    row = find(ledger, patch_id)
    root = state.parent.parent.parent
    config = read_config(state)
    blockers: list[str] = []
    if row.get("state") != "drafted":
        blockers.append(f"row is {row.get('state')}, not drafted")
    repo = row.get("repo") or ""
    if not re.fullmatch(r"[\w.-]+/[\w.-]+", repo):
        raise SystemExit(f"{patch_id}: repo {repo!r} is not owner/repo on GitHub; this channel is opened by hand")
    draft_path = root / (row.get("draft") or f"memory/patch-rewards/drafts/{patch_id}.md")
    patch_path = root / (row.get("patch_file") or f"memory/patch-rewards/patches/{patch_id}.patch")
    for path in (draft_path, patch_path):
        if not path.is_file():
            raise SystemExit(f"{patch_id}: missing {path}")
    draft = parse_draft(draft_path.read_text(), repo)
    patch_text = patch_path.read_text()
    account = opts.get("account") or config.get("github_login")
    if not account or not LOGIN.match(account):
        raise SystemExit("no PR account: set github_login in memory/skills/patch-rewards/config.md or pass --account")
    token_env = opts.get("token_env") or "PRP_PR_TOKEN"
    if not ENV_NAME.match(token_env):
        raise SystemExit(f"bad --token-env {token_env!r}")
    try:
        user_id = api("GET", f"users/{account}", None)["id"]
        ident = f"{account} <{user_id}+{account}@users.noreply.github.com>"
    except Exception:
        ident = f"{account} <ID+{account}@users.noreply.github.com>"
        if opts["run"]:
            raise
    author, author_why = cla_author(draft, ident, config, opts.get("author"))
    title = opts.get("title") or draft["title"]
    body = Path(opts["body_file"]).read_text() if opts.get("body_file") else draft["body"]
    base = opts.get("base") or row.get("base_branch") or draft["base"]
    branch = opts.get("branch") or draft["branch"] or patch_id
    base_sha = row.get("base_sha")
    if not author:
        blockers.append(author_why)
    if not title:
        blockers.append("draft has no `## PR title` section (or pass --title)")
    if not body:
        blockers.append("draft has no `## PR body` section (or pass --body-file)")
    elif not opts.get("body_file") and not draft["body_ended"]:
        blockers.append("PR body runs to the end of the draft: put operator notes under `## Not for the PR` (or pass --body-file)")
    if not base:
        blockers.append("no base branch in the draft (add `- **base:** <branch>` or pass --base)")
    if not base_sha:
        blockers.append("row has no base_sha")
    if not re.fullmatch(r"[A-Za-z0-9._/-]+", branch):
        blockers.append(f"bad branch name {branch!r}")
    blockers += scan_text("PR title", title or "") + scan_text("PR body", body or "")
    blockers += scan_text("commit messages", patch_messages(patch_text))
    commits = len(re.findall(r"^From [0-9a-f]{40} ", patch_text, re.M))
    plan = {
        "id": patch_id, "repo": repo, "account": account, "author": author, "author_rule": author_why,
        "fork": f"{account}/{repo.split('/', 1)[1]} (GitHub may name it differently)",
        "branch": branch, "base": base, "base_sha": base_sha, "rebase": opts["rebase"], "commits": commits,
        "title": title, "body_chars": len(body or ""), "body_preview": (body or "")[:400],
        "channel": row.get("channel"), "blockers": blockers,
        "steps": [
            f"clone {GIT_HOST}{repo}.git, branch {branch} at {base_sha}",
            f"git am {patch_path.relative_to(root)} ({commits} commits), author and committer {author}",
            f"rebase onto origin/{base}" if opts["rebase"] else f"keep base {base_sha}",
            f"fork {repo} as {account} (POST repos/{repo}/forks)",
            f"push {branch} to the fork with the token from ${token_env}",
            f"POST repos/{repo}/pulls head={account}:{branch} base={base} with the draft's PR body",
            f"ledger {patch_id}: state pr_open, pr_url",
        ],
    }
    if not opts["run"]:
        nxt = "fix the blockers, then rerun" if blockers else f"rerun with --run and {token_env} set to the {account} token"
        return {"dry_run": True, **plan, "next": nxt}
    operator_only("open-pr --run")
    if blockers:
        raise SystemExit("not opening: " + "; ".join(blockers))
    token = os.environ.get(token_env)
    if not token:
        raise SystemExit(f"${token_env} is not set (inline it: {token_env}=\"$(pass show ...)\")")
    login = (api("GET", "user", token) or {}).get("login", "")
    if login.lower() != account.lower():
        raise SystemExit(f"${token_env} belongs to {login or 'nobody'}, not {account}")

    # Local work first.
    name, email = re.fullmatch(r"(.+?) <(.+)>", author).groups()
    env = git_env(name, email)
    work = Path(opts.get("workdir") or tempfile.mkdtemp(prefix=f"prp-open-{patch_id}-"))
    src = work / "src"
    if not src.exists():
        clone = subprocess.run(["git", "clone", "-q", "--filter=blob:none", f"{GIT_HOST}{repo}.git", str(src)],
                               capture_output=True, text=True, timeout=3600, env=env)
        if clone.returncode:
            raise SystemExit(f"clone of {repo} failed (nothing pushed): {clone.stderr.strip()[:300]}")
    git(src, "fetch", "-q", "origin", base, env=env)
    git(src, "checkout", "-q", "-B", branch, base_sha, env=env)
    git(src, "-c", f"user.name={name}", "-c", f"user.email={email}", "am", "-q", str(patch_path.resolve()), env=env)
    upstream = f"origin/{base}" if opts["rebase"] else base_sha
    amend = "git commit -q --amend --no-edit --reset-author"
    rebase = subprocess.run(["git", "-C", str(src), "-c", f"user.name={name}", "-c", f"user.email={email}",
                             "rebase", "-q", "--exec", amend, upstream], capture_output=True, text=True, env=env)
    if rebase.returncode:
        git(src, "rebase", "--abort", env=env, check=False)
        raise SystemExit(f"rebase onto {upstream} failed (nothing pushed): {rebase.stderr.strip()[:300]}; retry with --no-rebase")
    idents = git(src, "log", "--format=%an <%ae>%n%cn <%ce>", f"{upstream}..HEAD").splitlines()
    bad = sorted({i for i in idents if i != author})
    if bad or not idents:
        raise SystemExit(f"author check failed (nothing pushed): {bad or 'no commits'}")
    head_sha = git(src, "rev-parse", "HEAD").strip()

    # Outward steps.
    existing = api("GET", f"repos/{repo}/pulls?" + urllib.parse.urlencode({"head": f"{account}:{branch}", "state": "open"}), token) or []
    fork = api("POST", f"repos/{repo}/forks", token, {"default_branch_only": True})["full_name"]
    for _ in range(20):  # a new fork takes a few seconds to accept pushes
        try:
            api("GET", f"repos/{fork}", token)
            break
        except RuntimeError:
            time.sleep(3)
    helper = f'!f() {{ echo username={account}; echo "password=${{{token_env}}}"; }}; f'
    push = subprocess.run(["git", "-C", str(src), "-c", "credential.helper=", "-c", f"credential.helper={helper}",
                           "push", "-q", f"{GIT_HOST}{fork}.git", f"HEAD:refs/heads/{branch}"],
                          capture_output=True, text=True, env=env, timeout=1800)
    if push.returncode:
        raise SystemExit(f"push to {fork} failed: {push.stderr.strip()[:300]}")
    if existing:
        pr = existing[0]
        opened = False
    else:
        pr = api("POST", f"repos/{repo}/pulls", token, {"title": title, "head": f"{account}:{branch}", "base": base,
                                                        "body": body, "maintainer_can_modify": True})
        opened = True
    upsert(state, {"id": patch_id, "state": "pr_open", "pr_url": pr["html_url"], "pr_opened_at": today().isoformat(),
                   "pr_author": author, "pr_branch": f"{fork}:{branch}"})
    return {"dry_run": False, **plan, "fork": fork, "head_sha": head_sha, "workdir": str(work),
            "pr_url": pr["html_url"], "opened": opened}


# ---------------------------------------------------------------- cli


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--ledger", type=Path, default=Path("memory/patch-rewards/ledger.json"))
    sub = parser.add_subparsers(dest="cmd", required=True)
    p = sub.add_parser("scope", help="refresh tier 1 + OSS-Fuzz scope, flag rule changes")
    p.add_argument("--workdir", type=Path, required=True, help="scratch dir for the OSS-Fuzz sparse clone")
    p = sub.add_parser("lookup", help="is a repo or project name in scope, and at which tier")
    p.add_argument("query")
    p = sub.add_parser("add", help="add or update a patch row from a JSON object")
    p.add_argument("json")
    p = sub.add_parser("project", help="upsert one projects.json row (channel, outcome, blocked, google_report...) and stamp last_hunted")
    p.add_argument("key", help="owner/repo or scope name")
    p.add_argument("--json", default="{}", help="JSON object of fields to set (null values are ignored)")
    p = sub.add_parser("rank", help="score every in-scope project for the next hunt")
    p.add_argument("--languages", default="", help="comma list; empty = any")
    p.add_argument("--cooldown-days", type=int, default=30)
    p.add_argument("--per-project", type=int, default=1)
    p.add_argument("--top", type=int, default=15)
    p.add_argument("--today", type=dt.date.fromisoformat, default=None)
    sub.add_parser("track", help="refresh PR state, merges and reverts")
    p = sub.add_parser("nudges", help="open PRs where a maintainer spoke last or nobody spoke for 14 days")
    p.add_argument("--today", type=dt.date.fromisoformat, default=None)
    p.add_argument("--carded", type=Path, default=None, help="file of nudges already put on a card")
    p = sub.add_parser("due", help="what can be submitted now, what waits, what expired")
    p.add_argument("--today", type=dt.date.fromisoformat, default=None)
    p.add_argument("--carded", type=Path, default=None,
                   help="file of the waiting claims last put on a card; sets card_waiting and is rewritten when it is true")
    p = sub.add_parser("render", help="write one submission draft for patches of one project")
    p.add_argument("--out", type=Path, required=True)
    p.add_argument("patch_ids", nargs="+")
    p = sub.add_parser("mark", help="record what the operator did with a submission")
    p.add_argument("submission_id")
    p.add_argument("status", choices=sorted(SUBMISSION_STATES))
    p.add_argument("--amount")
    p = sub.add_parser("hunt", help="operator: start hunts, one hunt/<name> branch + workflow dispatch each")
    p.add_argument("targets", nargs="+", metavar="name=owner/repo", help="or a bare owner/repo or scope name")
    p.add_argument("--repo", help="instance repo owner/name (default: this clone's origin)")
    p.add_argument("--base", default="main", help="branch each hunt starts from")
    p.add_argument("--workflow", default="aeon.yml")
    p.add_argument("--skill", default="patch-rewards")
    p.add_argument("--dry-run", action="store_true", help="print the branches and dispatches, change nothing")
    p = sub.add_parser("merge-hunts", help="operator: fold hunt branches into the checked-out branch (3-way JSON merge)")
    p.add_argument("branches", nargs="*", metavar="name", help="hunt names (x, hunt/x or origin/hunt/x)")
    p.add_argument("--all", action="store_true", help="every origin/hunt/* branch not merged yet")
    p.add_argument("--no-fetch", dest="fetch", action="store_false", help="skip git fetch origin")
    p.add_argument("--no-commit", dest="commit", action="store_false", help="stage the result, do not commit")
    p = sub.add_parser("open-pr", help="operator: open a drafted patch upstream (dry run unless --run)")
    p.add_argument("patch_id")
    p.add_argument("--run", action="store_true", help="really fork, push and open the PR")
    p.add_argument("--account", help="GitHub login that forks and opens (default: config github_login)")
    p.add_argument("--token-env", default="PRP_PR_TOKEN", help="env var holding that account's token")
    p.add_argument("--author", help="'Name <email>' for the commits; overrides the draft's CLA rule")
    p.add_argument("--title", help="PR title instead of the draft's")
    p.add_argument("--body-file", help="PR body file instead of the draft's ## PR body")
    p.add_argument("--base", help="base branch instead of the draft's")
    p.add_argument("--branch", help="head branch name instead of the draft's")
    p.add_argument("--no-rebase", dest="rebase", action="store_false", help="keep the draft's base_sha")
    p.add_argument("--workdir", help="where to clone (default: a new temp dir)")
    args = parser.parse_args()

    if args.cmd == "scope":
        result: Any = scope(args.ledger, args.workdir)
    elif args.cmd == "lookup":
        result = lookup(args.ledger.parent / "scope.json", args.query)
        if result is None:
            print("null")
            return 3
    elif args.cmd == "add":
        result = upsert(args.ledger, json.loads(args.json))
    elif args.cmd == "project":
        result = project_touch(args.ledger, args.key, json.loads(args.json))
    elif args.cmd == "rank":
        langs = {lang.strip().lower() for lang in args.languages.split(",") if lang.strip()}
        result = rank(args.ledger, args.today or today(), {"languages": langs, "cooldown_days": args.cooldown_days,
                                                           "per_project": args.per_project, "top": args.top})
    elif args.cmd == "track":
        result = track(args.ledger)
    elif args.cmd == "nudges":
        result = nudges(args.ledger, args.today or today(), args.carded)
    elif args.cmd == "due":
        result = due(args.ledger, args.today or today(), args.carded)
    elif args.cmd == "render":
        result = render(args.ledger, args.patch_ids, args.out)
    elif args.cmd == "mark":
        result = mark(args.ledger, args.submission_id, args.status, args.amount)
    elif args.cmd == "hunt":
        repo = args.repo or origin_repo(Path.cwd())
        if not repo:
            raise SystemExit("no --repo and no GitHub origin in this clone")
        result = hunt(args.ledger, args.targets, {"repo": repo, "base": args.base, "workflow": args.workflow,
                                                  "skill": args.skill, "dry_run": args.dry_run})
    elif args.cmd == "merge-hunts":
        result = merge_hunts(Path.cwd(), args.branches, {"all": args.all, "fetch": args.fetch, "commit": args.commit})
    else:
        result = open_pr(args.ledger, args.patch_id, {
            "run": args.run, "account": args.account, "token_env": args.token_env, "author": args.author,
            "title": args.title, "body_file": args.body_file, "base": args.base, "branch": args.branch,
            "rebase": args.rebase, "workdir": args.workdir})
    json.dump(result, sys.stdout, indent=2)
    print()
    return 0


if __name__ == "__main__":
    sys.exit(main())
