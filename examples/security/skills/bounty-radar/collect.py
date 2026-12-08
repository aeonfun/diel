#!/usr/bin/env python3
"""Fetch verified public JSON bounty feeds and emit normalized input records."""

from __future__ import annotations

import argparse
import concurrent.futures
import datetime as dt
import http.client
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
from typing import Any, Callable

UA = "Aeon Next bounty-radar/1.0 (+local security research)"
GITHUB = re.compile(r"https?://github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)", re.I)
ADDRESS = re.compile(r"0x[a-fA-F0-9]{40}")
SHA = re.compile(r"[0-9a-fA-F]{7,40}")
# Immunefi gives a contest an endDate and an ongoing bounty none. The name only
# backs that up for a contest listed without dates, which stays status unknown.
CONTEST_NAME = re.compile(r"^(audit comp|attackathon|iop|bug bounty comp|mitigation audit)\b", re.I)


def get_json(url: str) -> Any:
    request = urllib.request.Request(url, headers={"User-Agent": UA, "Accept": "application/json"})
    with urllib.request.urlopen(request, timeout=30) as response:
        if response.status != 200:
            raise RuntimeError(f"HTTP {response.status} from {url}")
        return json.load(response)


def iso(value: Any) -> str | None:
    if value is None:
        return None
    if isinstance(value, (int, float)):
        return dt.datetime.fromtimestamp(value / 1000, dt.timezone.utc).isoformat().replace("+00:00", "Z")
    return str(value)


def repo_from(value: Any) -> str | None:
    match = GITHUB.search(str(value or ""))
    if not match:
        return None
    return f"{match.group(1)}/{match.group(2).removesuffix('.git')}"


def contract_target(value: Any) -> str | None:
    raw = str(value or "")
    address = ADDRESS.search(raw)
    if not address:
        return None
    host = urllib.parse.urlsplit(raw).netloc.lower()
    chains = {
        "etherscan.io": "eth",
        "basescan.org": "base",
        "arbiscan.io": "arbitrum",
        "optimistic.etherscan.io": "optimism",
        "polygonscan.com": "polygon",
        "bscscan.com": "bsc",
        "snowtrace.io": "avalanche",
    }
    chain = next((name for domain, name in chains.items() if host == domain or host.endswith("." + domain)), None)
    return f"{chain}:{address.group(0).lower()}" if chain else None


def amount(value: Any) -> float | int | None:
    if value in (None, ""):
        return None
    cleaned = re.sub(r"[^0-9.-]", "", str(value))
    if not cleaned:
        return None
    result = float(cleaned)
    return int(result) if result.is_integer() else result


# (default branch, branch and tag names, complete): complete is False for refs
# rebuilt from the queue, which hold only the names earlier rows used and so
# can confirm a name but never prove one absent.
RemoteRefs = tuple[str | None, set[str], bool]


def remote_refs(repo: str) -> RemoteRefs | None:
    """Return (default branch, branch and tag names, True) for a public repository.

    One `git ls-remote`, anonymous: run outside any repository so no local
    auth header applies, with no credential helper and no prompt. None when
    it cannot be read.
    """
    try:
        out = subprocess.run(
            ["git", "-c", "credential.helper=", "ls-remote", "--symref", f"https://github.com/{repo}.git"],
            capture_output=True, text=True, timeout=30, check=True, cwd=tempfile.gettempdir(),
            env={**os.environ, "GIT_TERMINAL_PROMPT": "0", "GIT_ASKPASS": "true"},
        ).stdout
    except (OSError, subprocess.SubprocessError):
        return None
    default, names = None, set()
    for line in out.splitlines():
        sha_or_ref, _, name = line.partition("\t")
        if name == "HEAD" and sha_or_ref.startswith("ref: refs/heads/"):
            default = sha_or_ref.removeprefix("ref: refs/heads/")
        for prefix in ("refs/heads/", "refs/tags/"):
            if name.startswith(prefix):
                names.add(name.removeprefix(prefix).removesuffix("^{}"))
    return default, names, True


PINNED = re.compile(r"github\.com/[^/]+/[^/]+/(tree|blob|commit|releases/tag)/", re.I)


# Refs from the last good sweep, by repository: a lookup that fails this run
# reuses them, so one network error never changes a row's ref or its id.
CACHED_REFS: dict[str, RemoteRefs] = {}
REF_LOOKUP_DEADLINE = 300


def prior_rows(queue: Any) -> list[dict[str, Any]]:
    """The rows of a prior queue, or none when the file is not a queue (a hand edit, a list)."""
    rows = queue.get("opportunities") if isinstance(queue, dict) else None
    return [row for row in rows if isinstance(row, dict)] if isinstance(rows, list) else []


def cached_refs(queue: dict[str, Any]) -> dict[str, RemoteRefs]:
    cached: dict[str, RemoteRefs] = {}
    for row in prior_rows(queue):
        repo = row.get("repo")
        notes = row.get("notes") or []
        if not repo:
            continue
        default = next((n.removeprefix("default_branch=") for n in notes if n.startswith("default_branch=")), None)
        known_default, names, _ = cached.get(repo, (None, set(), False))
        # Only a ref a live lookup confirmed may stand in for one.
        confirmed = row.get("ref") if not {"ref_missing", "ref_unverified"} & set(notes) else None
        names = names | {x for x in (confirmed, default) if x}
        cached[repo] = (known_default or default, names, False)
    return cached


def bounded_lookup(lookup: Callable[[str], Any], keys: list[str], cache: dict[str, Any]) -> dict[str, Any]:
    """Run one lookup per key concurrently under a shared deadline.

    A key not answered by the deadline, or answered None, falls back to the
    cache. A lookup still running at the deadline is abandoned, not killed, so
    the process can take up to its 30s subprocess timeout longer to exit.
    """
    pool = concurrent.futures.ThreadPoolExecutor(max_workers=8)
    futures = {pool.submit(lookup, key): key for key in keys}
    found: dict[str, Any] = {}
    try:
        for future in concurrent.futures.as_completed(futures, timeout=REF_LOOKUP_DEADLINE):
            found[futures[future]] = future.result()
    except concurrent.futures.TimeoutError:
        pass
    finally:
        pool.shutdown(wait=False, cancel_futures=True)
    # found holds only the keys a live lookup answered this run, so a caller can
    # tell a fresh reading from one that fell back to the cache.
    return {key: found.get(key) or cache.get(key) for key in keys}, found


def ref_index(urls: list[Any]) -> dict[str, RemoteRefs | None]:
    """Look up refs once per repository that some URL pins a version of."""
    repos = sorted({repo for url in urls if PINNED.search(str(url or "")) and (repo := repo_from(url))})
    return bounded_lookup(remote_refs, repos, CACHED_REFS)[0]


CACHED_REPOS: dict[str, dict[str, Any]] = {}


GITHUB_OWNER = re.compile(r"^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$")
GITHUB_NAME = re.compile(r"^[A-Za-z0-9_.-]{1,100}$")


GONE = {"gone": True}


def repo_freshness(repo: str) -> dict[str, Any] | None:
    """A repository's pushed_at and archived flag from the GitHub API, read through the authenticated gh CLI.

    None when it cannot be read (a transient failure), so the caller falls back to the queue's last reading.
    GONE when GitHub says the repository is not there (deleted, renamed or private): that is not resolved and
    the old reading is not kept. A name that is not a plain owner/name (for example one with a "." or ".."
    segment) is never sent to the API.
    """
    owner, _, name = repo.partition("/")
    if not GITHUB_OWNER.match(owner) or not GITHUB_NAME.match(name) or name in {".", ".."}:
        return None
    try:
        out = subprocess.run(
            ["gh", "api", f"repos/{repo}", "--jq", "{pushed_at: .pushed_at, archived: .archived}"],
            capture_output=True, text=True, timeout=30, check=True, cwd=tempfile.gettempdir(),
            env={**os.environ, "GH_PROMPT_DISABLED": "1"},
        ).stdout
        data = json.loads(out)
    except subprocess.CalledProcessError as exc:
        return GONE if "HTTP 404" in (exc.stderr or "") else None
    except (OSError, subprocess.SubprocessError, ValueError):
        return None
    if not isinstance(data, dict) or not isinstance(data.get("pushed_at"), str) or not isinstance(data.get("archived"), bool):
        return None
    return {"pushed_at": data["pushed_at"], "archived": data["archived"]}


def cached_freshness(queue: dict[str, Any]) -> dict[str, dict[str, Any]]:
    cached: dict[str, dict[str, Any]] = {}
    for row in prior_rows(queue):
        for entry in row.get("code_repos") or []:
            if isinstance(entry, dict) and entry.get("status") == "resolved" and isinstance(entry.get("repo"), str) and {"pushed_at", "archived"} <= entry.keys():
                cached[entry["repo"]] = {"pushed_at": entry["pushed_at"], "archived": entry["archived"]}
    return cached


def readable(reading: Any) -> bool:
    return isinstance(reading, dict) and not reading.get("gone")


def code_freshness(rows: list[dict[str, Any]]) -> list[dict[str, Any]]:
    """Give every row of a program that program's in-scope repositories and their last push.

    A repository that cannot be read is recorded as "not resolved", never guessed.
    """
    repos_by_program: dict[str, set[str]] = {}
    for row in rows:
        scoped = repos_by_program.setdefault(row["program_url"], set())
        if row.get("repo"):
            scoped.add(row["repo"])
    every_repo = sorted({repo for repos in repos_by_program.values() for repo in repos})
    readings, found = bounded_lookup(repo_freshness, every_repo, CACHED_REPOS)
    if every_repo:
        live = sum(1 for r in every_repo if readable(found.get(r)))
        resolved_total = sum(1 for r in every_repo if readable(readings.get(r)))
        cached = resolved_total - live
        not_resolved = len(every_repo) - resolved_total
        # Surfaces a sweep where gh never worked (lost token, missing grant, rate
        # limit): it shows as all cached or all not resolved, not silently fresh.
        print(f"bounty-radar: freshness: {live} live, {cached} cached, {not_resolved} not resolved", file=sys.stderr)
    entries = {
        program: [
            {"repo": repo, "status": "resolved", **readings[repo]}
            if readable(readings.get(repo))
            else {"repo": repo, "status": "not resolved", "pushed_at": None, "archived": None}
            for repo in sorted(repos)
        ]
        for program, repos in repos_by_program.items()
    }
    return [{**row, "code_repos": entries[row["program_url"]]} for row in rows]


def github_asset(value: Any, refs: RemoteRefs | None = None) -> tuple[str, str | None, bool, str | None] | None:
    """Return (owner/repo, ref, whole_repo, ref_note) for a GitHub asset URL.

    A bare repository has no ref. A tree, blob or commit link pins a tag,
    commit or branch: the longest prefix of the path that names a real branch
    or tag from `refs` (so release/v1.x stays whole), else the first segment (a
    commit, or unverified when refs is None). releases/tag/<t> is the whole
    repository at tag t. The default branch is no pin at all. At the ref's
    root the asset is the whole repository, below it only that path.
    ref_note is "ref_unverified" when the name could not be checked (no refs,
    or cached refs that do not hold it), or "ref_missing" when a live lookup
    shows the pinned name (not a commit sha) is gone.
    """
    match = GITHUB.search(str(value or ""))
    if not match:
        return None
    repo = f"{match.group(1)}/{match.group(2).removesuffix('.git')}"
    rest = [urllib.parse.unquote(x) for x in urllib.parse.urlsplit(str(value)).path.split("/")[3:] if x]
    if not rest:
        return repo, None, True, None
    names = refs[1] if refs else set()
    if rest[:2] == ["releases", "tag"] and len(rest) >= 3:
        ref, path = "/".join(rest[2:]), []
        matched = ref in names
    elif rest[0] in {"tree", "blob", "commit"} and len(rest) >= 2:
        candidates = rest[1:]
        size = next((k for k in range(len(candidates), 0, -1) if "/".join(candidates[:k]) in names), 0)
        matched = size > 0
        ref, path = "/".join(candidates[: size or 1]), candidates[size or 1:]
    else:
        return repo, None, False, None
    note = None
    if refs is None:
        note = "ref_unverified"
    elif not matched and not SHA.fullmatch(ref):
        note = "ref_missing" if refs[2] else "ref_unverified"
    if refs and ref == refs[0]:
        ref = None
    return repo, ref, rest[0] != "blob" and not path, note


def ref_notes(refs: RemoteRefs | None, notes: set[str]) -> list[str]:
    """The row's ref notes, plus the default branch a later sweep can fall back on."""
    default = [f"default_branch={refs[0]}"] if refs and refs[0] else []
    return sorted(notes) + default


def immunefi() -> list[dict[str, Any]]:
    data = get_json("https://immunefi.com/public-api/bounties.json")
    refs = ref_index([asset.get("url") for item in data for asset in item.get("assets") or []])
    rows = []
    for item in data:
        assets = item.get("assets") or []
        slug = item.get("slug")
        program = item.get("project") or slug
        start = iso(item.get("launchDate"))
        end = iso(item.get("endDate"))
        is_contest = bool(end) or bool(CONTEST_NAME.match(str(program)))
        status = "paused" if item.get("isPaused") else "active"
        if is_contest and not item.get("isPaused"):
            status = "unknown"
            current = dt.datetime.now(dt.timezone.utc)
            try:
                start_dt = dt.datetime.fromisoformat(start.replace("Z", "+00:00")) if start else None
                end_dt = dt.datetime.fromisoformat(end.replace("Z", "+00:00")) if end else None
                if start_dt and start_dt > current:
                    status = "upcoming"
                elif end_dt and end_dt <= current:
                    status = "closed"
                elif end_dt:
                    status = "active"
            except (TypeError, ValueError):
                status = "unknown"
        notes = [f"program_type={item.get('programType')}"] if item.get("programType") else []
        # githubUrl is the project's profile link, not an asset: it never becomes scope.
        if item.get("githubUrl"):
            notes.append(f"github_profile={item.get('githubUrl')}")
        base = {
            "platform": "immunefi",
            "program": program,
            "program_url": f"https://immunefi.com/bug-bounty/{slug}/information/",
            "reward_ceiling": item.get("maxBounty"),
            "reward_currency": "USD",
            "status": status,
            "kind": "contest" if is_contest else "ongoing",
            "submission_method": "portal",
            "access": "invite_only" if item.get("inviteOnly") else "public",
            "kyc_required": None if item.get("kyc") is None else bool(item.get("kyc")),
            "last_verified": item.get("updatedDate"),
            "start_at": start,
            "end_at": end,
            "payout_signal": {},
            "notes": notes,
        }
        sourced: dict[tuple[str, str, str], dict[str, Any]] = {}
        grouped: dict[str, list[str]] = {"smart_contract": [], "web": [], "other": []}
        for asset in assets:
            url = str(asset.get("url") or "").strip()
            raw_type = str(asset.get("type") or "").lower()
            found = github_asset(url, refs.get(repo_from(url) or ""))
            if found:
                repo, ref, whole, ref_note = found
                scope = "smart_contract" if raw_type == "smart_contract" else "repo"
                entry = sourced.setdefault((repo, scope, ref or ""), {"whole": False, "urls": set(), "ref_notes": set()})
                entry["whole"] = entry["whole"] or whole
                entry["urls"].add(url)
                if ref_note and ref:
                    entry["ref_notes"].add(ref_note)
                continue
            if raw_type == "smart_contract":
                target = contract_target(url) or url
                if target:
                    grouped["smart_contract"].append(target)
            elif raw_type in {"websites_and_applications", "website", "web"}:
                if url:
                    grouped["web"].append(url)
            elif url:
                grouped["other"].append(url)
        for (repo, scope, ref), entry in sorted(sourced.items()):
            repo_url = f"https://github.com/{repo}"
            urls = sorted(entry["urls"])
            rows.append({
                **base,
                "repo": repo,
                # Scanners check this ref out; null means the default branch.
                "ref": ref or None,
                # A null target means only the listed paths are in scope, not the repository.
                "target": repo_url if entry["whole"] else None,
                "targets": urls,
                "scope_type": scope,
                "notes": base["notes"] + ["scope=whole_repo" if entry["whole"] else f"scope=paths:{len(urls)}"] + ref_notes(refs.get(repo), entry["ref_notes"]),
            })
        for scope, targets in grouped.items():
            unique = sorted(set(targets))
            if unique:
                rows.append({**base, "repo": None, "target": unique[0] if len(unique) == 1 else None, "targets": unique, "scope_type": scope, "notes": base["notes"] + [f"assets={len(unique)}"]})
        if not sourced and not any(grouped.values()):
            rows.append({**base, "repo": None, "target": None, "scope_type": "other"})
    return rows


def codehawks() -> list[dict[str, Any]]:
    data = get_json("https://codehawks.cyfrin.io/trpc/competitions.getCompetitions?batch=1&input=%7B%7D")
    competitions = data[0]["result"]["data"]
    refs = ref_index([item.get("githubUrl") for item in competitions])
    now = dt.datetime.now(dt.timezone.utc)
    rows = []
    for item in competitions:
        start = iso(item.get("startDate"))
        end = iso(item.get("endDate"))
        status = "active"
        try:
            start_dt = dt.datetime.fromisoformat(start.replace("Z", "+00:00")) if start else None
            end_dt = dt.datetime.fromisoformat(end.replace("Z", "+00:00")) if end else None
            if start_dt and start_dt > now:
                status = "upcoming"
            if end_dt and end_dt <= now:
                status = "closed"
        except (TypeError, ValueError):
            status = "unknown"
        reward = amount(item.get("reward"))
        repo = repo_from(item.get("githubUrl"))
        found = github_asset(item.get("githubUrl"), refs.get(repo)) if repo else None
        rows.append({
            "platform": "codehawks",
            "program": item.get("name") or item.get("urlSlug"),
            "program_url": f"https://codehawks.cyfrin.io/c/{item.get('urlSlug')}",
            "repo": repo,
            "ref": found[1] if found else None,
            "target": item.get("githubUrl"),
            "scope_type": "repo" if repo_from(item.get("githubUrl")) else "smart_contract",
            "reward_ceiling": reward,
            "reward_currency": str(item.get("currency") or "").upper() or None,
            "status": status,
            "kind": "contest",
            "submission_method": "portal",
            "access": "public",
            "start_at": start,
            "end_at": end,
            "payout_signal": {},
            "notes": ([f"currency_usd_rate={item.get('currencyUsdRate')}"] if item.get("currencyUsdRate") is not None else [])
            + (ref_notes(refs.get(repo), {found[3]} if found and found[1] and found[3] else set()) if repo else []),
        })
    return rows


def bugcrowd(pages: int) -> list[dict[str, Any]]:
    rows = []
    for page in range(1, pages + 1):
        query = urllib.parse.urlencode({"category": "bug_bounty", "sort_by": "promoted", "page": page})
        data = get_json("https://bugcrowd.com/engagements.json?" + query)
        for item in data.get("engagements") or []:
            reward = item.get("rewardSummary") or {}
            rows.append({
                "platform": "bugcrowd",
                "program": item.get("name"),
                "program_url": urllib.parse.urljoin("https://bugcrowd.com", item.get("briefUrl") or ""),
                "repo": None,
                "target": urllib.parse.urljoin("https://bugcrowd.com", item.get("briefUrl") or ""),
                "scope_type": "other",
                "reward_ceiling": amount(reward.get("maxReward")),
                "reward_currency": "USD",
                "status": "active" if item.get("accessStatus") == "open" and not any(item.get(k) for k in ("isPrivate", "isBanned", "isDemo")) else "paused",
                "kind": "ongoing",
                "submission_method": "portal",
                "access": "public" if item.get("accessStatus") == "open" else "unknown",
                "end_at": iso(item.get("endsAt")),
                "payout_signal": {},
                "notes": ["scope requires public brief resolution"],
            })
    return rows


HACKENPROOF = "https://hackenproof.com"
# HackenProof throttles quickly: a burst of requests gets a 429 for minutes. One
# request every few seconds, and a 429 is waited out, never hammered.
HACKENPROOF_PAUSE = 3.0
HACKENPROOF_PAGES = 80
RETRY_AFTER_DEFAULT, RETRY_AFTER_MAX, ATTEMPTS = 30, 120, 3


def fetch_text(url: str) -> str:
    """GET a public HTML page, waiting out a 429 (or 503) instead of hammering."""
    last = ""
    for attempt in range(ATTEMPTS):
        request = urllib.request.Request(url, headers={"User-Agent": UA, "Accept": "text/html"})
        try:
            with urllib.request.urlopen(request, timeout=30) as response:
                if response.status == 200:
                    return response.read().decode("utf-8", "replace")
                last = f"HTTP {response.status}"
        except urllib.error.HTTPError as exc:
            last = f"HTTP {exc.code}"
            if exc.code not in (429, 503):
                break
            try:
                wait = int(exc.headers.get("Retry-After") or RETRY_AFTER_DEFAULT)
            except ValueError:
                wait = RETRY_AFTER_DEFAULT
            if attempt + 1 < ATTEMPTS:
                time.sleep(min(max(wait, 1), RETRY_AFTER_MAX))
    raise RuntimeError(f"{last} from {url}")


def nuxt_payload(page: str) -> Any:
    """Decode the page's __NUXT_DATA__ (a devalue array: values refer to each other by index)."""
    match = re.search(r'<script[^>]*id="__NUXT_DATA__"[^>]*>(.*?)</script>', page, re.S)
    if not match:
        raise RuntimeError("page has no __NUXT_DATA__ payload")
    table = json.loads(match.group(1))
    memo: dict[int, Any] = {}

    def value(item: Any) -> Any:
        if isinstance(item, int) and not isinstance(item, bool):
            return resolve(item) if item >= 0 else None
        return item

    def resolve(index: int) -> Any:
        if index in memo:
            return memo[index]
        raw = table[index]
        if isinstance(raw, list):
            if raw and raw[0] in ("Reactive", "ShallowReactive", "Ref", "ShallowRef", "EmptyRef", "EmptyShallowRef"):
                memo[index] = resolve(raw[1]) if len(raw) > 1 and isinstance(raw[1], int) else None
                return memo[index]
            out: list[Any] = []
            memo[index] = out
            if not (raw and isinstance(raw[0], str) and raw[0] in ("Date", "Set", "Map", "BigInt", "null", "undefined", "NaN", "Infinity", "-Infinity", "-0", "URL", "Error", "RegExp")):
                out.extend(value(x) for x in raw)
            return out
        if isinstance(raw, dict):
            memo[index] = {}
            memo[index].update({k: value(x) for k, x in raw.items()})
            return memo[index]
        memo[index] = raw
        return raw

    return resolve(0)


def hackenproof_listing(page: str) -> tuple[list[dict[str, Any]], int, int | None]:
    """Return (programs, total_items, next_page) from one /programs page, or raise if its shape changed."""
    stack, seen, holder = [nuxt_payload(page)], set(), None
    while stack and holder is None:
        item = stack.pop()
        if id(item) in seen:
            continue
        seen.add(id(item))
        if isinstance(item, dict):
            if "programs" in item and "total_items" in item:
                holder = item
            stack.extend(item.values())
        elif isinstance(item, list):
            stack.extend(item)
    if holder is None or not isinstance(holder.get("programs"), list):
        raise RuntimeError("HackenProof listing payload changed shape: no programs list")
    programs = holder["programs"]
    for program in programs:
        if not isinstance(program, dict) or not all(k in program for k in ("slug", "name", "state", "reward")):
            raise RuntimeError("HackenProof program record changed shape: slug, name, state or reward is missing")
    total = holder.get("total_items")
    nxt = holder.get("next_page")
    return programs, int(total) if isinstance(total, int) else 0, nxt if isinstance(nxt, int) else None


def hackenproof_assets(page: str) -> list[tuple[str, str]]:
    """The program's in-scope (target, type) pairs, read from its __NUXT_DATA__ payload
    rather than the scope table's rendered HTML: the table cell also holds the copy
    button's own "Copy" and "Copied" text and a display label, and a target named
    before its URL (as some programs list) breaks a first-text rule built for the
    common case. The payload has none of that, and out_of_scope distinguishes an
    excluded asset the table alone cannot. [] when the program lists no in-scope asset."""
    stack: list[Any] = [nuxt_payload(page)]
    seen: set[int] = set()
    rows: list[tuple[Any, str, str]] = []
    while stack:
        item = stack.pop()
        if id(item) in seen:
            continue
        seen.add(id(item))
        if isinstance(item, dict):
            if "target" in item and "target_description" in item and "out_of_scope" in item:
                target = item.get("target")
                if not item.get("out_of_scope") and isinstance(target, str) and target.strip():
                    rows.append((item.get("position"), target.strip(), str(item.get("title") or "")))
            stack.extend(item.values())
        elif isinstance(item, list):
            stack.extend(item)
    rows.sort(key=lambda r: (not isinstance(r[0], (int, float)), r[0] if isinstance(r[0], (int, float)) else 0))
    return [(target, kind) for _, target, kind in rows]


def hackenproof_end(value: Any) -> str | None:
    """A program's endDate ("30 Sep 2026") as an ISO timestamp, or None."""
    if not value:
        return None
    try:
        return dt.datetime.strptime(str(value).strip(), "%d %b %Y").replace(tzinfo=dt.timezone.utc).isoformat().replace("+00:00", "Z")
    except ValueError:
        return None


def hackenproof(details: int = 25) -> list[dict[str, Any]]:
    """Every HackenProof program from the public directory, with scope for the `details` richest active ones.

    A page that cannot be read, or a payload that changed shape, raises: the caller
    records a miss and the queue keeps its old rows. A partial list is never returned.
    """
    programs: list[dict[str, Any]] = []
    page_no, expected = 1, 0
    while page_no is not None:
        if page_no > HACKENPROOF_PAGES:
            raise RuntimeError(f"HackenProof listing did not end within {HACKENPROOF_PAGES} pages")
        if page_no > 1:
            time.sleep(HACKENPROOF_PAUSE)
        batch, total, page_no = hackenproof_listing(fetch_text(f"{HACKENPROOF}/programs" + (f"?page={page_no}" if page_no > 1 else "")))
        expected = expected or total
        programs.extend(batch)
    if not programs:
        raise RuntimeError("HackenProof listing returned no programs")
    if expected and len(programs) < expected:
        raise RuntimeError(f"HackenProof listing returned {len(programs)} of {expected} programs")
    now = dt.datetime.now(dt.timezone.utc)
    bases = []
    for item in programs:
        # isUnending programs carry a stale endDate that never governed anything on
        # HackenProof's side; a program's actual liveness is activityStatus, not the
        # date math below, which only applies when the program can really end.
        unending = bool(item.get("isUnending"))
        end = None if unending else hackenproof_end(item.get("endDate"))
        activity = item.get("activityStatus")
        activity_name = str(activity.get("name") if isinstance(activity, dict) else activity or "").strip().lower()
        status = "active" if item.get("state") == "published" else "paused"
        if status == "active" and activity_name == "completed":
            # activityStatus says so directly; stronger than our own date math, and
            # the only signal at all for a Completed program whose endDate math
            # would otherwise leave it active (none seen live, but not assumed).
            status = "closed"
        elif status == "active" and end and dt.datetime.fromisoformat(end.replace("Z", "+00:00")) <= now:
            status = "closed"
        elif status == "active" and activity_name and activity_name != "active":
            status = "paused"
        paid = amount(item.get("rewardPaid"))
        bases.append({
            "platform": "hackenproof",
            "program": item.get("name") or item["slug"],
            "program_url": f"{HACKENPROOF}/programs/{item['slug']}",
            "reward_ceiling": amount(item.get("reward")),
            "reward_currency": "USD",
            "status": status,
            "kind": "contest" if item.get("isAudit") else "ongoing",
            "submission_method": "portal",
            "access": "public",
            "start_at": hackenproof_end(item.get("startDate")),
            "end_at": end,
            "payout_signal": {},
            "notes": ([f"reward_paid_usd={paid}"] if paid else []) + ["scope=unresolved"],
        })
    # Scope costs one page each, so only the richest live programs get it.
    ranked = sorted((b for b in bases if b["status"] == "active"), key=lambda b: -(b["reward_ceiling"] or 0))[:max(0, details)]
    resolved: dict[str, list[tuple[str, str]]] = {}
    for position, base in enumerate(ranked):
        if position:
            time.sleep(HACKENPROOF_PAUSE)
        resolved[base["program_url"]] = hackenproof_assets(fetch_text(base["program_url"]))
    refs = ref_index([target for assets in resolved.values() for target, _ in assets])
    rows: list[dict[str, Any]] = []
    for base in bases:
        assets = resolved.get(base["program_url"])
        if not assets:
            rows.append({**base, "repo": None, "target": None, "scope_type": "other"})
            continue
        base = {**base, "notes": [n for n in base["notes"] if n != "scope=unresolved"]}
        sourced: dict[tuple[str, str, str], dict[str, Any]] = {}
        grouped: dict[str, list[str]] = {"smart_contract": [], "web": [], "other": []}
        for target, kind in assets:
            found = github_asset(target, refs.get(repo_from(target) or ""))
            if found:
                repo, ref, whole, ref_note = found
                scope = "smart_contract" if kind.lower() == "smart contract" else "repo"
                entry = sourced.setdefault((repo, scope, ref or ""), {"whole": False, "urls": set(), "ref_notes": set()})
                entry["whole"] = entry["whole"] or whole
                entry["urls"].add(target)
                if ref_note and ref:
                    entry["ref_notes"].add(ref_note)
            elif kind.lower() == "smart contract":
                grouped["smart_contract"].append(contract_target(target) or target)
            elif target.lower().startswith(("http://", "https://")) and kind.lower() in ("web", "website", "web app", "web application", "api"):
                grouped["web"].append(target)
            else:
                grouped["other"].append(target)
        for (repo, scope, ref), entry in sorted(sourced.items()):
            urls = sorted(entry["urls"])
            rows.append({
                **base,
                "repo": repo,
                "ref": ref or None,
                "target": f"https://github.com/{repo}" if entry["whole"] else None,
                "targets": urls,
                "scope_type": scope,
                "notes": base["notes"] + ["scope=whole_repo" if entry["whole"] else f"scope=paths:{len(urls)}"] + ref_notes(refs.get(repo), entry["ref_notes"]),
            })
        for scope, targets in grouped.items():
            unique = sorted(set(targets))
            if unique:
                rows.append({**base, "repo": None, "target": unique[0] if len(unique) == 1 else None, "targets": unique, "scope_type": scope, "notes": base["notes"] + [f"assets={len(unique)}"]})
        if not sourced and not any(grouped.values()):
            rows.append({**base, "repo": None, "target": None, "scope_type": "other"})
    return rows


def github_identifier(value: Any) -> str:
    """A scoped GitHub identifier with a scheme the matchers require.

    HackerOne often lists an asset as a bare `github.com/owner/repo` with no
    scheme, which `GITHUB` (and so `github_asset`/`repo_from`) would skip. Add
    `https://` to those; leave anything else untouched.
    """
    raw = str(value or "").strip()
    return "https://" + raw if raw.lower().startswith("github.com/") else raw


# HackerOne asset types that name an app, by store id or package, not a host.
H1_APP_TYPES = {"GOOGLE_PLAY_APP_ID", "APPLE_STORE_APP_ID", "TESTFLIGHT", "WINDOWS_APP_STORE_APP_ID", "OTHER_APK", "OTHER_IPA"}


def targetable(identifier: str, asset_type: str) -> bool:
    """A concrete scope a tool can be pointed at, not a freeform label.

    A typed asset (SOURCE_CODE, URL, an app id, DOWNLOADABLE_EXECUTABLES, ...)
    is a real paying scope even when its identifier is a product name such as
    "WordPress Core". Only HackerOne's catch-all `OTHER` type (or no type) is
    often prose ("Primary Assets", "API & SDKs", "Any host owned by X"); there
    an identifier counts when it has no whitespace or still embeds a URL or a
    dotted host, so a comma-joined wildcard list survives while a description
    does not.
    """
    if not identifier:
        return False
    if asset_type not in ("", "OTHER") or not any(c.isspace() for c in identifier):
        return True
    return bool(re.search(r"https?://|\*?[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+", identifier))


SOLANA_ACCOUNT = re.compile(r"^[1-9A-HJ-NP-Za-km-z]{32,44}$")
SOURCE_SUFFIXES = (".rs", ".sol", ".vy", ".move", ".cairo", ".toml")
SOURCE_LOOKUP_LIMIT = 24
SOURCE_LOOKUP_PAUSE = 6.5  # code search allows 10 requests a minute
SOURCE_CACHE_DAYS = 7


def onchain_addresses(targets: list[str]) -> list[str]:
    """On-chain addresses named by a row's targets: a Solana account on solscan or an EVM address."""
    found: list[str] = []
    for target in targets:
        raw = str(target or "").strip()
        parts = urllib.parse.urlsplit(raw)
        if parts.netloc.lower().endswith("solscan.io"):
            tail = parts.path.rstrip("/").rsplit("/", 1)[-1]
            if SOLANA_ACCOUNT.match(tail):
                found.append(tail)
            continue
        address = ADDRESS.search(raw)
        if address:
            found.append(address.group(0).lower())
    return list(dict.fromkeys(found))


def search_code(address: str) -> list[tuple[str, str]]:
    """GitHub code search for an address. Needs a token; raises when there is none or the call fails."""
    token = os.environ.get("GH_TOKEN") or os.environ.get("GITHUB_TOKEN")
    if not token:
        raise RuntimeError("no GitHub token for code search")
    url = "https://api.github.com/search/code?" + urllib.parse.urlencode({"q": address, "per_page": 30})
    request = urllib.request.Request(url, headers={"User-Agent": UA, "Accept": "application/vnd.github+json", "Authorization": f"Bearer {token}"})
    with urllib.request.urlopen(request, timeout=30) as response:
        data = json.load(response)
    return [(item["repository"]["full_name"], item["path"]) for item in data.get("items") or []]


def source_like(path: str) -> bool:
    return path.endswith(SOURCE_SUFFIXES)


RESOLVED_MARK = "source=resolved via code search"
CARRIED_MARK = "source=carried from the prior sweep"
POLICY_NOTE = "policy: repository found by GitHub code search, not named by the program: confirm the deployed program/address matches this repo (declare_id!, Anchor.toml, verified build) before reporting"


def held_key(row: dict[str, Any]) -> tuple[str, str, str]:
    """A contract-only row's identity apart from the repo it resolves to."""
    return ((row.get("program_url") or "").lower().rstrip("/"), (row.get("target") or "").lower(), row.get("scope_type") or "")


def held_repos(queue_path: Path | None) -> dict[tuple[str, str, str], str]:
    """The repo this skill resolved for each contract-only program in the prior queue, so
    an unresolved row keeps its id instead of flipping between repo and null. A row that
    names its repo itself is never held: only one carrying the resolved-by-search note, or
    the carried note a failed lookup left on such a row, is."""
    out: dict[tuple[str, str, str], str] = {}
    if not (queue_path and queue_path.exists()):
        return out
    try:
        queue = json.loads(queue_path.read_text())
    except (OSError, ValueError):
        return out
    for row in prior_rows(queue):
        notes = row.get("notes") if isinstance(row.get("notes"), list) else []
        if row.get("repo") and any(isinstance(n, str) and n.startswith((RESOLVED_MARK, CARRIED_MARK)) for n in notes):
            out[held_key(row)] = row["repo"]
    return out


def resolve_into_cache(rows: list[dict[str, Any]], path: Path, queue_path: Path | None = None) -> str:
    """Run the source-map resolution. A bad cache or an unwritable path costs the resolution, never the sweep."""
    if not (os.environ.get("GH_TOKEN") or os.environ.get("GITHUB_TOKEN")):
        return "source resolution skipped: no GitHub token, so code search cannot run"
    try:
        cache = json.loads(path.read_text()) if path.exists() else {}
        if not isinstance(cache, dict):
            cache = {}
        stats = resolve_contract_sources(rows, cache=cache, held=held_repos(queue_path))
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(json.dumps(cache, indent=2, sort_keys=True) + "\n")
    except Exception as exc:
        return f"source resolution failed: {exc}"
    return "source resolution: " + ", ".join(f"{k}={v}" for k, v in stats.items())


def resolve_contract_sources(rows: list[dict[str, Any]], lookup=None, cache: dict[str, Any] | None = None,
                             held: dict[tuple[str, str], str] | None = None,
                             limit: int = SOURCE_LOOKUP_LIMIT, pause: float = SOURCE_LOOKUP_PAUSE,
                             now: dt.datetime | None = None) -> dict[str, int]:
    """Fill `repo` on contract-only HackerOne rows by finding the repo that declares their addresses.

    A program that lists only deployed addresses leaves `repo` null, so no
    scanner can select it even when the source is public. Each address is
    searched on GitHub; hits count only in source-like files, so an aggregator's
    text list of scopes never wins. The repo matching the most of the row's
    addresses is taken, and it must declare at least half of the row's addresses
    (and at least two when the row has fewer than three); a tie, a weak match, or
    no hit leaves the row as it was. An unresolved row keeps the repo the prior
    queue already held for it, so a failed or capped lookup never changes its id.
    A lookup that fails is skipped, never cached. Results are cached per address for
    SOURCE_CACHE_DAYS so repeated runs stay inside code search's rate limit.
    """
    lookup = lookup or search_code
    cache = cache if cache is not None else {}
    held = held or {}
    now = now or dt.datetime.now(dt.timezone.utc)
    stats = {"resolved": 0, "unresolved": 0, "carried": 0, "lookups": 0, "failed": 0, "cached": 0}
    calls = 0

    def hits_for(address: str) -> list[tuple[str, str]] | None:
        nonlocal calls
        entry = cache.get(address)
        if entry:
            try:
                fresh = now - dt.datetime.fromisoformat(entry["checked"].replace("Z", "+00:00")) < dt.timedelta(days=SOURCE_CACHE_DAYS)
            except (KeyError, ValueError, AttributeError):
                fresh = False
            if fresh:
                stats["cached"] += 1
                return [tuple(h) for h in entry["hits"]]
        if calls >= limit:
            return None
        if calls:
            time.sleep(pause)
        calls += 1
        stats["lookups"] += 1
        try:
            hits = lookup(address)
        except (urllib.error.URLError, http.client.HTTPException, OSError, ValueError, RuntimeError, KeyError):
            stats["failed"] += 1
            return None
        cache[address] = {"checked": now.replace(microsecond=0).isoformat().replace("+00:00", "Z"), "hits": [list(h) for h in hits]}
        return hits

    for row in rows:
        if row.get("platform") != "hackerone" or row.get("scope_type") != "smart_contract" or row.get("repo"):
            continue
        addresses = onchain_addresses(row.get("targets") or [])
        if not addresses:
            continue
        matched: dict[str, set[str]] = {}
        paths: dict[str, set[str]] = {}
        incomplete = False
        for address in addresses:
            found = hits_for(address)
            incomplete = incomplete or found is None
            for repo, path in found or []:
                if source_like(path):
                    matched.setdefault(repo, set()).add(address)
                    paths.setdefault(repo, set()).add(path)
        best = sorted(matched.items(), key=lambda kv: -len(kv[1]))
        # One address in a stranger's repo is a mention, not the source: the repo
        # must declare at least half of the row's addresses, and at least two of
        # them when the row has fewer than three.
        strong = len(best[0][1]) * 2 >= len(addresses) and (len(addresses) >= 3 or len(best[0][1]) >= 2) if best else False
        if strong and (len(best) == 1 or len(best[0][1]) > len(best[1][1])):
            repo = best[0][0]
            row["repo"] = repo
            row["notes"] = list(row.get("notes") or []) + [
                f"{RESOLVED_MARK}: {len(best[0][1])}/{len(addresses)} addresses in {repo}",
                POLICY_NOTE,
            ]
            stats["resolved"] += 1
        else:
            # A lookup that failed or was capped says nothing, so the prior repo stays.
            # A clean no-match says the repo is not there, so a stale one is dropped.
            prior = held.get(held_key(row)) if incomplete else None
            if prior:
                row["repo"] = prior
                row["notes"] = list(row.get("notes") or []) + [f"{CARRIED_MARK}: {prior}", POLICY_NOTE]
                stats["carried"] += 1
            else:
                stats["unresolved"] += 1
    return stats


def arkadiyt() -> list[dict[str, Any]]:
    """HackerOne scopes from arkadiyt/bounty-targets-data.

    HackerOne's directory is client-rendered and bot-protected, so a live
    browse is unreliable; the arkadiyt repo publishes an hourly JSON dump of the
    same public scopes that is not. Keep programs that pay (`offers_bounties`)
    and, within them, only the assets that pay (`eligible_for_bounty`). Resolve
    each asset like `immunefi()` does: a GitHub asset becomes a repo row (a
    smart-contract GitHub asset stays `smart_contract`, a path, blob or tree link
    stays scoped to that path rather than the whole repository), and any other
    paying scope is kept as a `repo: null` row by type (a contract address is
    `smart_contract`, a URL, wildcard, CIDR or IP is `web`, an `API` asset is
    `api`, an app-store id or app package is `mobile`), so a repo scanner skips
    it (SKILL.md step 5).
    A freeform `OTHER` label that names nothing to scan is dropped; a paying
    program left with no row that way still gets one program-level `other` row,
    like `immunefi()`, so it stays in the queue. These are ongoing bounties, scanned at
    default-branch HEAD (ref null) unless an asset pins one. A failed fetch, a
    payload that is not a non-empty list, or one that yields no rows (a renamed
    field reads as "nothing pays") raises so `main()` records a miss and the
    merge keeps this source's existing rows rather than wiping them to zero.
    """
    data = get_json("https://raw.githubusercontent.com/arkadiyt/bounty-targets-data/main/data/hackerone_data.json")
    if not isinstance(data, list) or not data:
        raise RuntimeError(f"arkadiyt hackerone_data.json: expected a non-empty list, got {type(data).__name__}")
    programs = data
    refs = ref_index([
        github_identifier(asset.get("asset_identifier"))
        for item in programs for asset in (item.get("targets") or {}).get("in_scope") or []
    ])
    rows: list[dict[str, Any]] = []
    for item in programs:
        if not item.get("offers_bounties"):
            continue
        handle = item.get("handle") or item.get("id") or item.get("name")
        base = {
            "platform": "hackerone",
            "program": item.get("name") or handle,
            "program_url": item.get("url") or "",
            "reward_ceiling": None,
            "reward_currency": "USD",
            "status": "active" if item.get("submission_state") == "open" else "paused",
            "kind": "ongoing",
            "submission_method": "portal",
            "access": "public",
            "kyc_required": None,
            "last_verified": None,
            "start_at": None,
            "end_at": None,
            "payout_signal": {},
            "notes": [f"handle={handle}", "source=arkadiyt"],
        }
        sourced: dict[tuple[str, str, str], dict[str, Any]] = {}
        grouped: dict[str, list[str]] = {"smart_contract": [], "web": [], "api": [], "mobile": [], "other": []}
        untargetable = False
        for asset in (item.get("targets") or {}).get("in_scope") or []:
            if not asset.get("eligible_for_bounty"):
                continue
            url = github_identifier(asset.get("asset_identifier"))
            found = github_asset(url, refs.get(repo_from(url) or ""))
            if found:
                repo, ref, whole, ref_note = found
                scope = "smart_contract" if str(asset.get("asset_type") or "").upper() == "SMART_CONTRACT" else "repo"
                entry = sourced.setdefault((repo, scope, ref or ""), {"whole": False, "urls": set(), "ref_notes": set()})
                entry["whole"] = entry["whole"] or whole
                entry["urls"].add(url)
                if ref_note and ref:
                    entry["ref_notes"].add(ref_note)
                continue
            # A paying scope that is not a GitHub repo still belongs in the queue
            # as a repo: null row, the same as immunefi() (SKILL.md step 5); a repo
            # scanner skips it by scope_type. Only a concrete target counts: a
            # freeform HackerOne OTHER label ("Primary Assets", "API & SDKs") names
            # nothing to scan, so targetable() drops it.
            identifier = str(asset.get("asset_identifier") or "").strip()
            asset_type = str(asset.get("asset_type") or "").upper()
            if not targetable(identifier, asset_type):
                untargetable = untargetable or bool(identifier)
                continue
            if asset_type == "SMART_CONTRACT":
                grouped["smart_contract"].append(contract_target(identifier) or identifier)
            elif asset_type in {"URL", "WILDCARD", "CIDR", "IP_ADDRESS"}:
                grouped["web"].append(identifier)
            elif asset_type == "API":
                grouped["api"].append(identifier)
            elif asset_type in H1_APP_TYPES:
                grouped["mobile"].append(identifier)
            else:
                grouped["other"].append(identifier)
        for (repo, scope, ref), entry in sorted(sourced.items()):
            repo_url = f"https://github.com/{repo}"
            urls = sorted(entry["urls"])
            rows.append({
                **base,
                "repo": repo,
                "ref": ref or None,
                "target": repo_url if entry["whole"] else None,
                "targets": urls,
                "scope_type": scope,
                "notes": base["notes"] + ["scope=whole_repo" if entry["whole"] else f"scope=paths:{len(urls)}"] + ref_notes(refs.get(repo), entry["ref_notes"]),
            })
        for scope, targets in grouped.items():
            unique = sorted(set(targets))
            if unique:
                rows.append({**base, "repo": None, "target": unique[0] if len(unique) == 1 else None, "targets": unique, "scope_type": scope, "notes": base["notes"] + [f"assets={len(unique)}"]})
        # A paying program whose only paying scopes are freeform labels (Tor's
        # "Tor Browser", AT&T's "Other Assets") keeps one program-level row, like
        # immunefi(). Only a named asset counts, so a dump with a renamed
        # eligible_for_bounty or asset_identifier still yields zero rows and raises.
        if untargetable and not sourced and not any(grouped.values()):
            rows.append({**base, "repo": None, "target": None, "scope_type": "other"})
    if not rows:
        raise RuntimeError("arkadiyt hackerone_data.json: no paying in-scope assets; the dump's fields may have changed")
    return rows


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("source", choices=("immunefi", "bugcrowd", "codehawks", "arkadiyt", "hackenproof"))
    parser.add_argument("--pages", type=int, default=2)
    parser.add_argument("--details", type=int, default=25, help="hackenproof: how many of the richest live programs get their scope page read")
    parser.add_argument("--output", required=True, type=Path)
    parser.add_argument("--queue", type=Path, help="existing opportunity queue; its refs and repo readings back up a failed lookup")
    parser.add_argument("--source-map", type=Path, help="cache of on-chain address -> source repo lookups; enables resolving contract-only rows")
    parser.add_argument("--freshness", action="store_true", help="read each in-scope repository's last push and archived flag with gh api")
    args = parser.parse_args()
    if args.queue and args.queue.exists():
        try:
            queue = json.loads(args.queue.read_text())
            CACHED_REFS.update(cached_refs(queue))
            CACHED_REPOS.update(cached_freshness(queue))
        except (OSError, ValueError) as exc:
            print(f"bounty-radar: ignoring unreadable queue {args.queue}: {exc}", file=sys.stderr)
    collectors = {"immunefi": immunefi, "codehawks": codehawks, "bugcrowd": lambda: bugcrowd(args.pages), "arkadiyt": arkadiyt, "hackenproof": lambda: hackenproof(args.details)}
    checked = dt.datetime.now(dt.timezone.utc).replace(microsecond=0).isoformat().replace("+00:00", "Z")
    try:
        rows = collectors[args.source]()
        detail = resolve_into_cache(rows, args.source_map, args.queue) if args.source_map else None
        if args.freshness:
            rows = code_freshness(rows)
        payload = {"source": args.source, "status": "ok", "checked_at": checked, "opportunities": rows}
        if detail is not None:
            payload["detail"] = detail
    except Exception as exc:
        payload = {"source": args.source, "status": "miss", "checked_at": checked, "detail": str(exc), "opportunities": []}
    args.output.parent.mkdir(parents=True, exist_ok=True)
    args.output.write_text(json.dumps(payload, indent=2, sort_keys=True) + "\n")
    return 0 if payload["status"] == "ok" else 1


if __name__ == "__main__":
    raise SystemExit(main())
