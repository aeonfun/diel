#!/usr/bin/env python3
"""scanner-recall helper: the advisory filter a model must not rewrite each run.

Prints one JSON object. Exit 0 when the input was read (even with no
candidates), 2 on bad input. Command:

  candidates --advisories FILE [--state-root R] [--ecosystems a,b] [--ghsa ID] [--limit N]

FILE is what `gh api -X GET /advisories ...` (a list) or `gh api
/advisories/<id>` (one advisory) printed. A candidate is a reviewed, not
withdrawn advisory with at least one fix commit on github.com in the advisory's
own repository, not already measured in memory/scanner-recall.json, within
--ecosystems when given. Candidates keep the API order (newest first).
"""

import argparse
import hashlib
import json
import os
import re
import sys

LEDGER_PATH = os.path.join("memory", "scanner-recall.json")
REPO_URL = re.compile(r"^https?://github\.com/([^/\s#?]+)/([^/\s#?]+?)(?:\.git)?/?(?:[#?].*)?$", re.I)
COMMIT_URL = re.compile(r"https?://github\.com/([^/\s]+)/([^/\s]+)/(?:pull/\d+/)?commits?/([0-9a-f]{7,40})\b", re.I)
GHSA = re.compile(r"^GHSA(-[23456789cfghjmpqrvwx]{4}){3}$", re.I)
SUMMARY_MAX = 160


def out(obj, code=0):
    print(json.dumps(obj, indent=2, sort_keys=True))
    sys.exit(code)


def load_json(path):
    with open(path, encoding="utf-8") as f:
        return json.load(f)


def ledger_ids(root):
    try:
        rows = load_json(os.path.join(root, LEDGER_PATH))
    except FileNotFoundError:
        return set()
    if not isinstance(rows, list):
        raise ValueError(f"{LEDGER_PATH} is not a JSON array")
    return {str(r.get("ghsa", "")).upper() for r in rows if isinstance(r, dict) and r.get("ghsa")}


def as_list(v):
    return v if isinstance(v, list) else []


def ref_url(ref):
    # The REST API gives references as strings; other advisory exports give
    # {"url": ...}. Take either.
    if isinstance(ref, str):
        return ref
    if isinstance(ref, dict) and isinstance(ref.get("url"), str):
        return ref["url"]
    return ""


def source_repo(adv):
    m = REPO_URL.match(str(adv.get("source_code_location") or "").strip())
    return f"{m.group(1)}/{m.group(2)}" if m else ""


def fix_commits(adv):
    """(repo, [sha]) of the advisory's fix commits on github.com.

    The repo is the advisory's source_code_location when it is on github.com,
    else the repo of its first commit reference. Commits in any other repo (a
    fork, a dependency) are not this advisory's fix.
    """
    refs = []
    for r in as_list(adv.get("references")):
        for m in COMMIT_URL.finditer(ref_url(r)):
            refs.append((f"{m.group(1)}/{m.group(2)}", m.group(3).lower()))
    repo = source_repo(adv) or (refs[0][0] if refs else "")
    shas = []
    for r, sha in refs:
        if r.lower() == repo.lower() and sha not in shas:
            shas.append(sha)
    # A short sha that prefixes a full one is the same commit.
    shas = [s for s in shas if not any(o != s and o.startswith(s) for o in shas)]
    return repo, shas


def packages(adv):
    eco, names = [], []
    for v in as_list(adv.get("vulnerabilities")):
        pkg = v.get("package") if isinstance(v, dict) else None
        if not isinstance(pkg, dict):
            continue
        e = str(pkg.get("ecosystem") or "").lower()
        if e and e not in eco:
            eco.append(e)
        n = str(pkg.get("name") or "")
        if n and n not in names:
            names.append(n)
    return eco, names


def cwes(adv):
    ids = []
    for c in as_list(adv.get("cwes")):
        cid = c.get("cwe_id") if isinstance(c, dict) else c
        if isinstance(cid, str) and cid and cid not in ids:
            ids.append(cid)
    return ids


def cmd_candidates(a):
    try:
        data = load_json(a.advisories)
    except (OSError, ValueError) as e:
        out({"error": f"cannot read advisories from {a.advisories}: {e}"}, 2)
    if isinstance(data, dict) and "ghsa_id" in data:
        data = [data]
    if not isinstance(data, list):
        msg = data.get("message") if isinstance(data, dict) else None
        out({"error": "advisories is not a JSON array" + (f": {msg}" if msg else "")}, 2)
    try:
        seen = ledger_ids(a.state_root)
    except (OSError, ValueError) as e:
        out({"error": str(e)}, 2)
    want_eco = {e.strip().lower() for e in (a.ecosystems or "").split(",") if e.strip()}
    want = (a.ghsa or "").strip().upper()
    if want and not GHSA.match(want):
        out({"error": f"--ghsa {a.ghsa!r} is not a GHSA id"}, 2)

    skipped = {"withdrawn": 0, "not_reviewed": 0, "in_ledger": 0, "no_fix_commit": 0, "ecosystem": 0}
    cands = []
    for adv in data:
        if not isinstance(adv, dict):
            continue
        # Ids compare case-blind but print as the API wrote them, so a
        # ledger row matches the advisory page.
        raw_id = str(adv.get("ghsa_id") or "")
        gid = raw_id.upper()
        if not gid or (want and gid != want):
            continue
        if adv.get("withdrawn_at"):
            skipped["withdrawn"] += 1
            continue
        if adv.get("type") not in (None, "reviewed"):
            skipped["not_reviewed"] += 1
            continue
        in_ledger = gid in seen
        # An explicit id is measured or aborted, never swapped: keep it and
        # say it is already in the ledger instead of dropping it.
        if in_ledger and not want:
            skipped["in_ledger"] += 1
            continue
        repo, shas = fix_commits(adv)
        if not shas:
            skipped["no_fix_commit"] += 1
            continue
        eco, names = packages(adv)
        if want_eco and not want_eco.intersection(eco):
            skipped["ecosystem"] += 1
            continue
        c = {
            "ghsa": raw_id,
            "published_at": str(adv.get("published_at") or ""),
            "severity": str(adv.get("severity") or ""),
            "summary": str(adv.get("summary") or "")[:SUMMARY_MAX],
            "repo": repo,
            "fix_commits": shas,
            "ecosystems": eco,
            "packages": names,
            "cwes": cwes(adv),
        }
        if want:
            c["in_ledger"] = in_ledger
        cands.append(c)
    total = len(cands)
    out({"advisories": len(data), "total": total, "candidates": cands[: max(a.limit, 0)], "skipped": skipped})


def cmd_trace_summary(a):
    """Keep task structure without copying the private nested model trace."""
    raw = open(a.trace, "rb").read()
    started = {}
    ended = {}
    for line in raw.splitlines():
        try:
            event = json.loads(line)
        except ValueError:
            continue
        if event.get("toolName") != "task":
            continue
        call_id = event.get("toolCallId")
        if event.get("type") == "tool_execution_start":
            args = event.get("args") or {}
            started[call_id] = {"context": str(args.get("context") or "").splitlines()[0],
                                "children": len(args.get("tasks") or [])}
        elif event.get("type") == "tool_execution_end":
            ended[call_id] = {"ended": True, "errored": bool(event.get("isError"))}
    calls = [{**value, **ended.get(call_id, {"ended": False, "errored": False})}
             for call_id, value in started.items()]
    print(json.dumps({"trace_sha256": hashlib.sha256(raw).hexdigest(),
                      "task_calls": calls, "task_count": len(calls)}, indent=2))


def main():
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = p.add_subparsers(dest="cmd", required=True)
    c = sub.add_parser("candidates", help="advisories with a fix commit, not yet measured")
    c.add_argument("--advisories", required=True, help="file with the gh api /advisories output")
    c.add_argument("--state-root", default=".", help="workspace root holding memory/scanner-recall.json")
    c.add_argument("--ecosystems", default="", help="comma-separated allowlist (npm, pip, go, ...)")
    c.add_argument("--ghsa", default="", help="keep only this advisory, even if already measured")
    c.add_argument("--limit", type=int, default=20, help="most candidates to print (default 20)")
    c.set_defaults(fn=cmd_candidates)
    t = sub.add_parser("trace-summary", help="secret-free nested task receipt")
    t.add_argument("--trace", required=True, help="nested omp.jsonl")
    t.set_defaults(fn=cmd_trace_summary)
    a = p.parse_args()
    a.fn(a)


if __name__ == "__main__":
    main()
