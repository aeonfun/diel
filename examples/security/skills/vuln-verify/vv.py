#!/usr/bin/env python3
"""vuln-verify helper: the plain-code checks a model must not do by eye.

Every command prints one JSON object and exits 0 when the check passes, 1 when
it fails, 2 on bad input. Commands:

  leads   --state-root R [--repo owner/repo] [--key K] [--park-after N] [--mark-empty [--run-id ID]]
  claim   --state-root R --key K [--run-id ID] [--park-after N] [--force]
  cite    --repo-dir D --file F [--symbol S] [--line N]
  untouched --repo-dir D --base SHA [--allow GLOB ...]
  record  --state-root R [--repo-dir D] '<verdict json>'

For a confirmed verdict, record re-runs poc.command in --repo-dir itself: it
must show poc.bug_marker on the untouched code and the patch must remove it.
A confirmed verdict is refused when that re-run is missing or does not hold, so
"confirmed" never rests on the model's own poc.output string.
"""

import argparse
import fnmatch
import json
import os
import re
import shutil
import subprocess
import sys
from datetime import datetime, timezone

# How long record's PoC re-execution may run per invocation (unpatched and
# patched are each one run). A PoC that cannot settle inside this is treated as
# not-reproduced, never as confirmed.
REEXEC_TIMEOUT_S = 600

VERDICTS_PATH = os.path.join("memory", "skills", "vuln-verify", "verdicts.json")
LEDGER_PATH = os.path.join("memory", "findings-ledger.json")
RECALL_LEADS_PATH = os.path.join("memory", "skills", "scanner-recall", "leads.json")
VARIANTS_PATH = os.path.join("memory", "variant-candidates.json")
# Which lead each run claimed. skill.toml lists it under refusal_keep, so the
# engine commits it even for a run the provider refused (that run fails closed
# and publishes nothing else); the run's own record in memory/events says how
# it ended.
ATTEMPTS_PATH = os.path.join("memory", "skills", "vuln-verify", "attempts.json")
EVENTS_DIR = os.path.join("memory", "events")
# A claim on a parked lead that was not forced, or `leads --mark-empty` with no
# open lead (or a requested --key that is not open). skill.toml lists it under
# violation_keep: the run then misses its required disprover task and writes
# only this file, which the engine records as a skill skip, not a failure.
SKIPPED_PATH = os.path.join("memory", "skills", "vuln-verify", "skipped.json")
# A lead the provider refused this many runs in a row is parked: auto-pick
# skips it (it would be refused again every slot), and so does an explicit
# lead unless the claim is forced.
PARK_AFTER = 2
MAX_ATTEMPTS = 200
RUN_ID = re.compile(r"^run_[A-Za-z0-9_-]+$")
FINAL_STATUS = ("completed", "lost", "partial")

CONFIDENCE_RANK = {"high": 0, "medium": 1, "low": 2}
LEDGER_OPEN = ("needs_validation", "plausible")
# skill.toml sets required_tool_work = { task = 1 }: a run that records any
# verdict without one fresh disprover task fails after it ends. record refuses
# a verdict without the disprover's reply, so the run learns it while it can
# still call the task (a rejection or needs_env too, not only a confirm).
DISPROVER_VERDICTS = ("refuted", "could_not_refute")


def out(obj, code=0):
    print(json.dumps(obj, indent=2, sort_keys=True))
    sys.exit(code)


def load_array(path):
    try:
        with open(path, encoding="utf-8") as f:
            data = json.load(f)
    except FileNotFoundError:
        return []
    if not isinstance(data, list):
        raise ValueError(f"{path} is not a JSON array")
    return data


def write_array(path, rows):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    tmp = path + ".tmp"
    with open(tmp, "w", encoding="utf-8") as f:
        json.dump(rows, f, indent=2)
        f.write("\n")
    os.replace(tmp, path)


def lead_key(row):
    parts = [row.get("repo", ""), row.get("file", ""), row.get("symbol", ""), row.get("attack_class", "")]
    return "|".join(str(p).strip().lower() for p in parts)


def run_outcome(root, run_id):
    """How a claimed run ended, from its engine record: "refused" (the
    provider refused it), "done" (the skill succeeded), "failed" (anything
    else), or None while the record is missing or the run is still going."""
    if not RUN_ID.match(str(run_id or "")):
        return None
    try:
        with open(os.path.join(root, EVENTS_DIR, run_id + ".json"), encoding="utf-8") as f:
            rec = json.load(f)
    except (OSError, ValueError):
        return None
    if not isinstance(rec, dict) or rec.get("status") not in FINAL_STATUS:
        return None
    if rec.get("skill_success") is True:
        return "done"
    log = [a for a in rec.get("attempt_log") or [] if isinstance(a, dict)]
    if (log and log[-1].get("reason") == "refusal") or "provider refused:" in str(rec.get("error", "")):
        return "refused"
    return "failed"


def load_attempts(root):
    """The claim rows, each with its outcome filled in from the run record
    once the run has ended (a stamped outcome is kept as is)."""
    rows = [r for r in load_array(os.path.join(root, ATTEMPTS_PATH)) if isinstance(r, dict)]
    for row in rows:
        if not row.get("outcome"):
            outcome = run_outcome(root, row.get("run_id"))
            if outcome:
                row["outcome"] = outcome
    return rows


def refusals(rows):
    """Per lead key: the refused runs since its last run that was not
    refused. A run that got past the refusal resets the count."""
    by_key = {}
    for row in sorted(rows, key=lambda r: str(r.get("claimed_at", ""))):
        key = row.get("key")
        if not key or not row.get("outcome"):
            continue
        if row["outcome"] == "refused":
            by_key.setdefault(key, []).append(row.get("run_id"))
        else:
            by_key.pop(key, None)
    return by_key


def cmd_leads(args):
    root = args.state_root
    done = {r.get("key") for r in load_array(os.path.join(root, VERDICTS_PATH))}
    refused = refusals(load_attempts(root))
    leads = []
    for row in load_array(os.path.join(root, LEDGER_PATH)):
        if row.get("verdict") in LEDGER_OPEN:
            leads.append(dict(row, source="findings-ledger", status=row.get("verdict")))
    for row in load_array(os.path.join(root, RECALL_LEADS_PATH)):
        if not row.get("status"):
            leads.append(dict(row, source="scanner-recall", status=row.get("verdict", "confirmed")))
    for row in load_array(os.path.join(root, VARIANTS_PATH)):
        leads.append(dict(row, source="variant-hunt", status="candidate"))
    seen = set()
    picked = []
    parked = []
    for row in leads:
        key = lead_key(row)
        if key in done or key in seen:
            continue
        if args.repo and row.get("repo", "").lower() != args.repo.lower():
            continue
        seen.add(key)
        runs = refused.get(key, [])
        if len(runs) >= args.park_after:
            parked.append(dict(row, key=key, refusals=len(runs), refused_runs=runs))
        else:
            picked.append(dict(row, key=key))
    status_rank = {"confirmed": 0, "needs_validation": 1, "plausible": 2, "candidate": 3}

    def rank(r):
        return (
            CONFIDENCE_RANK.get(str(r.get("confidence", "")).lower(), 3),
            status_rank.get(r.get("status"), 4),
        )

    picked.sort(key=rank)
    parked.sort(key=rank)
    # Nothing to settle is a clean skip, not a failure: no open lead (parked
    # ones stay for claim), or an exact requested lead that is not open
    # (already settled, or never a lead), which the run must not swap for
    # another. Without this marker the run ends with no disprover task and
    # the engine fails it on required_tool_work.
    want = str(args.key or "").strip().lower()
    if want:
        missing = not any(want in (r["key"], str(r.get("report_key", "")).strip().lower())
                          for r in picked + parked)
    else:
        missing = not picked
    if missing and args.mark_empty:
        run_id = str(args.run_id or os.environ.get("DIEL_RUN_ID", "")).strip()
        if not RUN_ID.match(run_id):
            out({"ok": False, "problems": ["no run id for the skip: pass --run-id or set DIEL_RUN_ID"]}, 2)
        if want:
            reason = f"requested lead {want} is not open"
        else:
            reason = "no open leads" + (f" for {args.repo.lower()}" if args.repo else "")
        skipped = [r for r in load_array(os.path.join(root, SKIPPED_PATH)) if isinstance(r, dict) and r.get("run_id") != run_id]
        row = {"run_id": run_id, "reason": reason,
               "skipped_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")}
        if want:
            row["key"] = want
        skipped.append(row)
        write_array(os.path.join(root, SKIPPED_PATH), skipped[-MAX_ATTEMPTS:])
        out({"count": len(picked), "leads": picked, "parked": parked, "skipped": True, "reason": reason})
    out({"count": len(picked), "leads": picked, "parked": parked})


def cmd_claim(args):
    root = args.state_root
    key = str(args.key or "").strip().lower()
    run_id = str(args.run_id or os.environ.get("DIEL_RUN_ID", "")).strip()
    if not key or key.count("|") != 3:
        out({"ok": False, "problems": ["--key must be a lead key: repo|file|symbol|attack_class"]}, 2)
    if not RUN_ID.match(run_id):
        out({"ok": False, "problems": ["no run id: pass --run-id or set DIEL_RUN_ID"]}, 2)
    rows = [r for r in load_attempts(root) if r.get("run_id") != run_id]
    prior = refusals(rows).get(key, [])
    if len(prior) >= args.park_after and not args.force:
        # Not claimed: the run stops before any model work on the lead, so
        # it is no new refusal, and the count is kept for a forced run.
        reason = f"lead parked after {len(prior)} refusals"
        skipped = [r for r in load_array(os.path.join(root, SKIPPED_PATH)) if isinstance(r, dict) and r.get("run_id") != run_id]
        skipped.append({"key": key, "run_id": run_id, "reason": reason, "refused_runs": prior,
                        "skipped_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")})
        write_array(os.path.join(root, SKIPPED_PATH), skipped[-MAX_ATTEMPTS:])
        out({"ok": False, "key": key, "run_id": run_id, "refusals": len(prior), "parked": True, "skipped": True, "reason": reason}, 1)
    rows.append({"key": key, "run_id": run_id, "claimed_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")})
    write_array(os.path.join(root, ATTEMPTS_PATH), rows[-MAX_ATTEMPTS:])
    out({"ok": True, "key": key, "run_id": run_id, "refusals": len(prior), "parked": len(prior) >= args.park_after, "forced": bool(args.force)})


def cmd_cite(args):
    problems = []
    path = os.path.join(args.repo_dir, args.file)
    real_root = os.path.realpath(args.repo_dir)
    if not os.path.realpath(path).startswith(real_root + os.sep):
        out({"ok": False, "problems": ["file escapes the repo dir"]}, 2)
    if not os.path.isfile(path):
        out({"ok": False, "problems": [f"{args.file} does not exist"]}, 1)
    with open(path, encoding="utf-8", errors="replace") as f:
        lines = f.read().splitlines()
    if args.line is not None and not 1 <= args.line <= len(lines):
        problems.append(f"line {args.line} is outside {args.file} ({len(lines)} lines)")
    symbol_lines = []
    if args.symbol:
        name = args.symbol.split(".")[-1].split("::")[-1].strip("() ")
        symbol_lines = [i + 1 for i, text in enumerate(lines) if name and name in text]
        if not symbol_lines:
            problems.append(f"symbol {name!r} does not appear in {args.file}")
    out({"ok": not problems, "problems": problems, "lines": len(lines), "symbol_lines": symbol_lines[:20]}, 0 if not problems else 1)


def git(repo_dir, *argv):
    res = subprocess.run(["git", "-C", repo_dir, *argv], capture_output=True, text=True)
    if res.returncode != 0:
        out({"ok": False, "problems": [f"git {' '.join(argv)}: {res.stderr.strip()}"]}, 2)
    return res.stdout


def cmd_untouched(args):
    changed = set(filter(None, git(args.repo_dir, "diff", "--name-only", args.base).splitlines()))
    changed |= set(filter(None, git(args.repo_dir, "ls-files", "--others", "--exclude-standard").splitlines()))
    allowed = args.allow or []
    edited = sorted(p for p in changed if not any(fnmatch.fnmatch(p, g) for g in allowed))
    added = sorted(p for p in changed if p not in edited)
    out({"ok": not edited, "edited_outside_allow": edited, "allowed_changes": added}, 0 if not edited else 1)


REQUIRED = {
    "confirmed": ["threat_model", "poc", "fail_pass", "patch"],
    "rejected": ["reason"],
    "needs_env": ["missing"],
}


def _git(repo_dir, *argv):
    return subprocess.run(["git", "-C", repo_dir, *argv], capture_output=True, text=True)


def _run_poc(repo_dir, command):
    """Run the PoC command in repo_dir, capturing merged output and exit code.
    Returns (exit_code|None, combined_output). exit_code is None when the
    command could not be run at all (missing binary, timeout)."""
    try:
        res = subprocess.run(
            command, cwd=repo_dir, shell=True, capture_output=True, text=True,
            timeout=REEXEC_TIMEOUT_S,
        )
    except subprocess.TimeoutExpired as exc:
        return None, f"[timeout after {REEXEC_TIMEOUT_S}s]\n{exc.stdout or ''}{exc.stderr or ''}"
    except OSError as exc:
        return None, f"[could not run: {exc}]"
    return res.returncode, (res.stdout or "") + (res.stderr or "")


def _inside(path, root):
    """True when path is root or lies under it (both resolved)."""
    path, root = os.path.realpath(path), os.path.realpath(root)
    return path == root or path.startswith(root.rstrip(os.sep) + os.sep)


def reexec_fail_pass(repo_dir, base, poc_command, bug_marker, patch_text, state_root=None):
    """Independently reproduce the fail->pass the model claims, so a 'confirmed'
    verdict cannot rest on free strings. Resets the clone's tracked files to
    base (keeping the untracked PoC), runs the PoC unpatched (the bug_marker
    must appear), applies the patch, runs it again (the marker must be gone),
    then restores the clone. A relative patch path is read from state_root.
    Refuses a clone that is or holds the workspace, or that has tracked
    uncommitted edits, since the resets would wipe them. Returns (problems,
    evidence)."""
    problems = []
    if not shutil.which("git") or not os.path.isdir(os.path.join(repo_dir, ".git")):
        return [f"--repo-dir {repo_dir!r} is not a git clone to re-run the PoC in"], {}
    if state_root and (_inside(state_root, repo_dir) or _inside(repo_dir, state_root)):
        return [f"--repo-dir {repo_dir!r} is the workspace or overlaps it; pass the disposable "
                "target clone, never $STATE_ROOT (the re-run resets its tracked files)"], {}
    dirty = _git(repo_dir, "status", "--porcelain", "--untracked-files=no")
    if dirty.returncode != 0 or dirty.stdout.strip():
        return [f"--repo-dir {repo_dir!r} has tracked uncommitted changes; the re-run resets tracked "
                "files, so commit or discard them first (an untracked PoC is fine)"], {}
    saved = _git(repo_dir, "rev-parse", "HEAD").stdout.strip()
    moved = False
    try:
        if _git(repo_dir, "reset", "--hard", base).returncode != 0:
            return [f"could not reset the clone to head_sha {base} to re-run the PoC"], {}
        moved = True
        unp_code, unp_out = _run_poc(repo_dir, poc_command)
        if unp_code is None:
            problems.append(f"PoC command could not be run unpatched: {unp_out.strip()[:200]}")
        unp_marker = bug_marker in unp_out
        if unp_code is not None and not unp_marker:
            problems.append("PoC did not show the bug unpatched: bug_marker absent from its output")
        # Apply the patch (unified diff text, or a path to one: absolute, or
        # relative to the state root, never to whatever cwd the model ran from).
        patch_path = patch_text
        if state_root and "\n" not in patch_text and not os.path.isabs(patch_text):
            patch_path = os.path.join(state_root, patch_text)
        if "\n" not in patch_text and os.path.isfile(patch_path):
            with open(patch_path, encoding="utf-8") as f:
                diff = f.read()
        else:
            diff = patch_text
        apply = subprocess.run(["git", "-C", repo_dir, "apply", "--whitespace=nowarn", "-"],
                               input=diff, capture_output=True, text=True)
        pat_code = pat_out = pat_marker = None
        if apply.returncode != 0:
            problems.append(f"patch does not apply on head_sha {base}: {apply.stderr.strip()[:200]}")
        else:
            pat_code, pat_out = _run_poc(repo_dir, poc_command)
            if pat_code is None:
                problems.append(f"PoC command could not be run patched: {pat_out.strip()[:200]}")
            else:
                pat_marker = bug_marker in pat_out
                if pat_marker:
                    problems.append("patch did not remove the bug: bug_marker still present after the patch")
        evidence = {
            "reran": True,
            "head_sha": base,
            "bug_marker": bug_marker,
            "unpatched": {"exit": unp_code, "marker_present": unp_marker, "output_tail": unp_out[-1500:]},
            "patched": {"exit": pat_code, "marker_present": pat_marker,
                        "output_tail": (pat_out or "")[-1500:] if pat_out is not None else None},
        }
        return problems, evidence
    finally:
        if moved and saved:
            _git(repo_dir, "reset", "--hard", saved)


def check_record(rec):
    problems = []
    for field in ("repo", "file", "attack_class", "verdict", "head_sha"):
        if not str(rec.get(field, "")).strip():
            problems.append(f"missing {field}")
    verdict = rec.get("verdict")
    if verdict not in REQUIRED:
        return problems + [f"verdict must be one of {sorted(REQUIRED)}"]
    for field in REQUIRED[verdict]:
        if not rec.get(field):
            problems.append(f"{verdict} needs {field}")
    disprover = rec.get("disprover") if isinstance(rec.get("disprover"), dict) else {}
    if disprover.get("verdict") not in DISPROVER_VERDICTS or not str(disprover.get("reason", "")).strip():
        problems.append("every verdict needs disprover {verdict: refuted|could_not_refute, reason} "
                        "from one fresh `task` (step 6), even a rejection or needs_env with no PoC; "
                        "call the task, then record again")
    if verdict != "rejected":
        tm = rec.get("threat_model") or {}
        if verdict == "confirmed" and not (str(tm.get("attacker", "")).strip() and str(tm.get("boundary", "")).strip()):
            problems.append("threat_model needs attacker and boundary")
    if verdict == "confirmed":
        poc = rec.get("poc") or {}
        for field in ("path", "command", "output", "bug_marker"):
            if not str(poc.get(field, "")).strip():
                problems.append(f"poc needs {field}")
        fp = rec.get("fail_pass") or {}
        if fp.get("unpatched") != "bug_shown" or fp.get("patched") != "bug_gone":
            problems.append("fail_pass must be unpatched=bug_shown and patched=bug_gone")
        if rec.get("disprover", {}).get("verdict") != "could_not_refute":
            problems.append("confirmed needs disprover.verdict = could_not_refute")
        if not rec.get("untouched_ok"):
            problems.append("confirmed needs untouched_ok from the untouched check")
    return problems


def reexec_problems(rec, repo_dir, state_root=None):
    """For a confirmed record, re-run the PoC in repo_dir and return (problems,
    evidence). A confirmed verdict is refused unless the PoC really shows the
    bug unpatched and the patch really removes it."""
    if rec.get("verdict") != "confirmed":
        return [], None
    if not repo_dir:
        return ["confirmed needs --repo-dir so record can re-run the PoC; a confirmed "
                "verdict is not accepted on the model's own poc.output string"], None
    poc = rec.get("poc") or {}
    command, marker = str(poc.get("command", "")), str(poc.get("bug_marker", ""))
    patch = rec.get("patch")
    if not command or not marker or not patch:
        # check_record already flags these; skip re-run until they are present.
        return [], None
    return reexec_fail_pass(repo_dir, str(rec.get("head_sha", "")).strip(), command, marker,
                            patch if isinstance(patch, str) else json.dumps(patch), state_root)


def cmd_record(args):
    try:
        rec = json.loads(args.json)
    except json.JSONDecodeError as exc:
        out({"ok": False, "problems": [f"bad json: {exc}"]}, 2)
    problems = check_record(rec)
    if problems:
        out({"ok": False, "problems": problems}, 1)
    reexec_evidence = None
    rprob, reexec_evidence = reexec_problems(rec, args.repo_dir, args.state_root)
    if rprob:
        out({"ok": False, "problems": rprob, "reexec": reexec_evidence,
             "hint": "re-run the PoC until it shows the bug_marker unpatched and the patch removes it, "
                     "or record needs_env/rejected honestly"}, 1)
    root = args.state_root
    now = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    rec["key"] = lead_key(rec)
    rec["verified_at"] = now
    if reexec_evidence:
        rec["reexec"] = reexec_evidence
    path = os.path.join(root, VERDICTS_PATH)
    rows = [r for r in load_array(path) if r.get("key") != rec["key"]]
    rows.append(rec)
    write_array(path, rows)
    ledger_updated = False
    fp = rec.get("fingerprint")
    if fp:
        lpath = os.path.join(root, LEDGER_PATH)
        ledger = load_array(lpath)
        for row in ledger:
            if row.get("fingerprint") == fp:
                row["verdict"] = {"confirmed": "confirmed", "rejected": "rejected"}.get(rec["verdict"], row.get("verdict"))
                row["last_seen"] = now[:10]
                row["reason"] = rec.get("reason") or row.get("reason")
                ledger_updated = True
        if ledger_updated:
            write_array(lpath, ledger)
    out({"ok": True, "key": rec["key"], "verdict": rec["verdict"], "ledger_updated": ledger_updated})


def main():
    p = argparse.ArgumentParser(prog="vv.py")
    sub = p.add_subparsers(dest="cmd", required=True)
    s = sub.add_parser("leads")
    s.add_argument("--state-root", required=True)
    s.add_argument("--repo")
    s.add_argument("--key", help="exact lead key or report_key the run was asked for; "
                   "with --mark-empty, a key that is not open records a clean skip")
    s.add_argument("--park-after", type=int, default=PARK_AFTER)
    s.add_argument("--mark-empty", action="store_true",
                   help="record a clean skip in skipped.json when there is no lead to settle")
    s.add_argument("--run-id", help="run id for --mark-empty; defaults to DIEL_RUN_ID")
    s = sub.add_parser("claim")
    s.add_argument("--state-root", required=True)
    s.add_argument("--key", required=True)
    s.add_argument("--run-id")
    s.add_argument("--park-after", type=int, default=PARK_AFTER)
    s.add_argument("--force", action="store_true")
    s = sub.add_parser("cite")
    s.add_argument("--repo-dir", required=True)
    s.add_argument("--file", required=True)
    s.add_argument("--symbol")
    s.add_argument("--line", type=int)
    s = sub.add_parser("untouched")
    s.add_argument("--repo-dir", required=True)
    s.add_argument("--base", required=True)
    s.add_argument("--allow", action="append")
    s = sub.add_parser("record")
    s.add_argument("--state-root", required=True)
    s.add_argument("--repo-dir", help="the clone to re-run a confirmed PoC in (required for verdict=confirmed)")
    s.add_argument("json")
    args = p.parse_args()
    try:
        {"leads": cmd_leads, "claim": cmd_claim, "cite": cmd_cite, "untouched": cmd_untouched, "record": cmd_record}[args.cmd](args)
    except ValueError as exc:
        out({"ok": False, "problems": [str(exc)]}, 2)


if __name__ == "__main__":
    main()
