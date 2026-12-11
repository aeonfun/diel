#!/usr/bin/env python3
"""Normalize and persist bounty opportunities without making eligibility claims."""

from __future__ import annotations

import argparse
import datetime as dt
import hashlib
import json
import math
import os
import re
import sys
import tempfile
import urllib.parse
from pathlib import Path
from typing import Any

SCOPES = {"repo", "smart_contract", "web", "api", "mobile", "other"}
KINDS = {"ongoing", "contest"}
STATUSES = {"active", "paused", "upcoming", "closed", "unknown"}
SUBMISSION_METHODS = {"portal", "pvr", "email", "other"}
OPPORTUNITY_STATES = {"queued", "hunting", "needs_validation", "complete", "rejected"}
ACCESS = {"public", "registered", "application", "invite_only", "unknown"}
# A row left in `hunting` by a run that died is selectable again after this long;
# scanner runs are capped well below it, so a live hunt is never handed out twice.
HUNT_LEASE_HOURS = 6
REHUNT_WINDOW_DAYS = 30
LEDGER_PATH = "memory/findings-ledger.json"
TRACKER_PATH = "memory/submission-queue.json"
TRACKER_TAKEN_STATUSES = {"confirmed", "submitted"}
# An active row a source has not returned for this long is reported as stale.
STALE_SOURCE_DAYS = 7
# Code freshness bands, in days since a program's most recent push to a resolved repository.
HOT_DAYS = 30
WARM_DAYS = 120
# Ranking points by code freshness. An unknown or unread program scores like warm, never like cold.
FRESHNESS_POINTS = {"hot": 2, "warm": 1, "unknown": 1, "cold": 0, "archived": 0}
# A ref ends up in a scanner's `git fetch origin <ref>`, so only git ref name
# characters pass, and never a leading dash that git would read as an option.
SAFE_REF = re.compile(r"(?!-)[A-Za-z0-9._/@+-]+")


def now_utc() -> str:
    return dt.datetime.now(dt.timezone.utc).replace(microsecond=0).isoformat().replace("+00:00", "Z")


def _text(value: Any) -> str | None:
    if value is None:
        return None
    value = str(value).strip()
    return value or None


def parse_time(value: Any) -> dt.datetime | None:
    """An ISO 8601 date or timestamp as an aware datetime; no offset means UTC."""
    text = _text(value)
    if not text:
        return None
    parsed = dt.datetime.fromisoformat(text.replace("Z", "+00:00"))
    return parsed if parsed.tzinfo else parsed.replace(tzinfo=dt.timezone.utc)


def _timestamp(value: Any, field: str) -> str | None:
    try:
        parsed = parse_time(value)
    except ValueError:
        raise ValueError(f"{field} must be an ISO 8601 date or timestamp") from None
    if parsed is None:
        return None
    return parsed.astimezone(dt.timezone.utc).isoformat().replace("+00:00", "Z")


def _url(value: Any) -> str:
    raw = _text(value)
    if not raw:
        raise ValueError("program_url is required")
    parsed = urllib.parse.urlsplit(raw)
    if parsed.scheme != "https" or not parsed.netloc:
        raise ValueError("program_url must be an absolute https URL")
    path = parsed.path.rstrip("/") or "/"
    return urllib.parse.urlunsplit((parsed.scheme, parsed.netloc.lower(), path, parsed.query, ""))


def opportunity_id(row: dict[str, Any]) -> str:
    parts = [
        row["platform"].lower(),
        row["program_url"].lower(),
        (row.get("repo") or "").lower(),
        (row.get("target") or "").lower(),
        row["scope_type"],
    ]
    # The same repository scoped at two refs is two opportunities. Appended only
    # when set, so a row without a ref keeps the id it always had.
    if row.get("ref"):
        parts.append(row["ref"])
    key = "\x1f".join(parts)
    return "opp_" + hashlib.sha256(key.encode()).hexdigest()[:20]


def _code_repos(raw: Any) -> list[dict[str, Any]] | None:
    if raw is None:
        return None
    if not isinstance(raw, list):
        raise ValueError("code_repos must be a list or null")
    repos = []
    for entry in raw:
        if not isinstance(entry, dict):
            raise ValueError("code_repos entries must be objects")
        repo = _text(entry.get("repo"))
        if not repo or repo.count("/") != 1:
            raise ValueError(f"code_repos repo must be owner/name: {repo}")
        status = _text(entry.get("status"))
        if status == "not resolved":
            repos.append({"repo": repo, "status": status, "pushed_at": None, "archived": None})
        elif status == "resolved":
            archived = entry.get("archived")
            if not isinstance(archived, bool):
                raise ValueError("code_repos archived must be true or false")
            pushed = _timestamp(entry.get("pushed_at"), "code_repos pushed_at")
            if pushed is None:
                raise ValueError(f"code_repos entry for {repo} is resolved but has no pushed_at")
            repos.append({"repo": repo, "status": status, "pushed_at": pushed, "archived": archived})
        else:
            raise ValueError(f"invalid code_repos status: {status}")
    return sorted(repos, key=lambda x: x["repo"])


def code_fields(repos: list[dict[str, Any]] | None, now: str) -> dict[str, Any]:
    """A program's code freshness from its in-scope repositories; unresolved repositories never count."""
    if not repos:
        # No code_repos at all (freshness off, or a program with no repositories)
        # is unknown-as-null, never "unknown": there was nothing to read.
        return {"code_status": None, "code_last_push": None, "code_repo": None}
    resolved = [r for r in repos if r["status"] == "resolved"]
    if not resolved:
        return {"code_status": "unknown", "code_last_push": None, "code_repo": None}
    latest = max(resolved, key=lambda r: parse_time(r["pushed_at"]))
    if all(r["archived"] for r in resolved):
        status = "archived" if len(resolved) == len(repos) else "unknown"
    else:
        age = parse_time(now) - parse_time(latest["pushed_at"])
        if age <= dt.timedelta(days=HOT_DAYS):
            status = "hot"
        elif age <= dt.timedelta(days=WARM_DAYS):
            status = "warm"
        else:
            status = "cold"
    return {"code_status": status, "code_last_push": latest["pushed_at"], "code_repo": latest["repo"]}


def normalize(raw: dict[str, Any], checked_at: str | None = None) -> dict[str, Any]:
    platform = _text(raw.get("platform"))
    program = _text(raw.get("program"))
    if not platform or not program:
        raise ValueError("platform and program are required")
    scope = _text(raw.get("scope_type")) or "other"
    kind = _text(raw.get("kind")) or "ongoing"
    status = _text(raw.get("status")) or "unknown"
    method = _text(raw.get("submission_method")) or "portal"
    access = _text(raw.get("access")) or "unknown"
    if scope not in SCOPES:
        raise ValueError(f"invalid scope_type: {scope}")
    if kind not in KINDS:
        raise ValueError(f"invalid kind: {kind}")
    if status not in STATUSES:
        raise ValueError(f"invalid status: {status}")
    if method not in SUBMISSION_METHODS:
        raise ValueError(f"invalid submission_method: {method}")
    if access not in ACCESS:
        raise ValueError(f"invalid access: {access}")
    kyc = raw.get("kyc_required")
    if kyc is not None and not isinstance(kyc, bool):
        raise ValueError("kyc_required must be true, false or null")
    safe_harbor = raw.get("safe_harbor")
    if safe_harbor is not None and not isinstance(safe_harbor, bool):
        raise ValueError("safe_harbor must be true, false or null")
    fee = _submission_fee(raw.get("submission_fee"))

    repo = _text(raw.get("repo"))
    if repo:
        repo = repo.removeprefix("https://github.com/").removesuffix(".git").strip("/")
        if repo.count("/") != 1:
            raise ValueError(f"repo must be owner/name: {repo}")

    reward = raw.get("reward_ceiling")
    if reward in ("", None):
        reward = None
    else:
        reward = float(reward)
        if reward < 0:
            raise ValueError("reward_ceiling cannot be negative")
        if reward.is_integer():
            reward = int(reward)

    payout_raw = raw.get("payout_signal") or {}
    payout = {
        "recent_paid_reports": payout_raw.get("recent_paid_reports"),
        "recent_public_payouts": payout_raw.get("recent_public_payouts"),
        "payout_evidence_source": _text(payout_raw.get("payout_evidence_source")),
        "payout_evidence_date": _text(payout_raw.get("payout_evidence_date")),
    }
    if not payout["payout_evidence_source"]:
        payout["recent_paid_reports"] = None
        payout["recent_public_payouts"] = None
        payout["payout_evidence_date"] = None

    ref = _text(raw.get("ref")) if repo else None
    if ref and not SAFE_REF.fullmatch(ref):
        raise ValueError("ref must be a git ref name")

    seen = checked_at or now_utc()
    repos = _code_repos(raw.get("code_repos"))
    row = {
        "platform": platform.lower(),
        "program": program,
        "program_url": _url(raw.get("program_url")),
        "repo": repo,
        "ref": ref,
        "target": _text(raw.get("target")),
        "targets": sorted({str(x).strip() for x in (raw.get("targets") or []) if str(x).strip()}),
        "scope_type": scope,
        "reward_ceiling": reward,
        "reward_currency": _text(raw.get("reward_currency")),
        "status": status,
        "kind": kind,
        "submission_method": method,
        "access": access,
        "kyc_required": kyc,
        "safe_harbor": safe_harbor,
        "submission_fee": fee,
        "code_repos": repos,
        **code_fields(repos, seen),
        "last_verified": _text(raw.get("last_verified")),
        "start_at": _timestamp(raw.get("start_at"), "start_at"),
        "end_at": _timestamp(raw.get("end_at"), "end_at"),
        "payout_signal": payout,
        "notes": [str(x) for x in (raw.get("notes") or []) if str(x).strip()],
        "state": _text(raw.get("state")) or "queued",
        "first_seen": _text(raw.get("first_seen")) or seen,
        "last_seen": seen,
        "closed_at": None,
    }
    row["id"] = opportunity_id(row)
    return row


def _submission_fee(raw: Any) -> dict[str, Any] | None:
    """None means the program page was not read for a fee; {"amount": 0} means it states none."""
    if raw is None:
        return None
    if not isinstance(raw, dict):
        raise ValueError("submission_fee must be null or an object")
    amount = raw.get("amount")
    if isinstance(amount, bool) or not isinstance(amount, (int, float)) or amount < 0:
        raise ValueError("submission_fee.amount must be a non-negative number")
    refundable = raw.get("refundable")
    if refundable is not None and not isinstance(refundable, bool):
        raise ValueError("submission_fee.refundable must be true, false or null")
    currency = _text(raw.get("currency")) or "USD"
    return {
        "amount": int(amount) if float(amount).is_integer() else float(amount),
        "currency": currency,
        "refundable": refundable,
    }


class QueueError(ValueError):
    """The queue file is unreadable or the wrong shape; main exits 2 on it."""


def _load(path: Path) -> dict[str, Any]:
    if not path.exists():
        return {"version": 1, "updated_at": None, "sources": {}, "opportunities": []}
    try:
        with path.open() as fh:
            value = json.load(fh)
    except (OSError, ValueError) as exc:
        raise QueueError(f"unreadable opportunity queue {path}: {exc}") from None
    if not isinstance(value, dict) or not isinstance(value.get("opportunities", []), list):
        raise QueueError(f"invalid opportunity queue {path}: want an object with an opportunities list")
    value.setdefault("version", 1)
    value.setdefault("sources", {})
    return value


def _atomic_write(path: Path, value: dict[str, Any]) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp = tempfile.mkstemp(prefix=path.name + ".", dir=path.parent)
    try:
        with os.fdopen(fd, "w") as fh:
            json.dump(value, fh, indent=2, sort_keys=True)
            fh.write("\n")
        os.replace(tmp, path)
    except BaseException:
        try:
            os.unlink(tmp)
        except FileNotFoundError:
            pass
        raise


def merge(queue_path: Path, payload: dict[str, Any]) -> dict[str, Any]:
    queue = _load(queue_path)
    checked_at = _timestamp(payload.get("checked_at"), "checked_at") or now_utc()
    source = _text(payload.get("source"))
    if not source:
        raise ValueError("source is required")
    source = source.lower()
    source_status = _text(payload.get("status")) or "ok"
    queue["sources"][source] = {
        "status": source_status,
        "checked_at": checked_at,
        "detail": _text(payload.get("detail")),
    }
    existing = {x["id"]: x for x in queue.get("opportunities", []) if isinstance(x, dict) and x.get("id")}
    previous = dict(existing)
    accepted = 0
    rejected: list[str] = []
    returned: set[str] = set()
    verified = False
    for index, item in enumerate(payload.get("opportunities") or []):
        try:
            row = normalize(item, checked_at)
        except (TypeError, ValueError) as exc:
            rejected.append(f"row {index}: {exc}")
            continue
        old = previous.get(row["id"])
        if old:
            row["first_seen"] = old.get("first_seen") or row["first_seen"]
            row["state"] = old.get("state") or row["state"]
            if old.get("state_updated_at"):
                row["state_updated_at"] = old["state_updated_at"]
            # Terms read from a program page once stay known until a later read changes them.
            for key in ("kyc_required", "submission_fee", "safe_harbor"):
                if row[key] is None and old.get(key) is not None:
                    row[key] = old[key]
            # The hunt's audit trail survives a refresh: a later read must not erase who held the lease or when it ended.
            for key in ("run_id", "completed_at", "lease_expires_at"):
                if row.get(key) is None and old.get(key) is not None:
                    row[key] = old[key]
            # A sweep that did not look up repositories keeps the last readings; the status is re-derived from them.
            if row["code_repos"] is None and old.get("code_repos") is not None:
                row["code_repos"] = old["code_repos"]
                row.update(code_fields(row["code_repos"], checked_at))
        row["source"] = source
        existing[row["id"]] = row
        returned.add(row["id"])
        verified = verified or bool(row["last_verified"])
        accepted += 1
    closing_skipped = source_status == "ok" and bool(rejected)
    closed = 0
    if source_status == "ok" and not rejected:
        for row_id, old in previous.items():
            if old.get("source") != source or row_id in returned:
                continue
            existing[row_id] = dict(old, status="closed", closed_at=old.get("closed_at") or checked_at)
            closed += 1
    cutoff = parse_time(checked_at) - dt.timedelta(days=STALE_SOURCE_DAYS)
    stale_active = sum(
        1
        for row in existing.values()
        if row.get("source") == source and row.get("status") == "active" and row.get("last_seen") and parse_time(row["last_seen"]) < cutoff
    )
    queue["opportunities"] = sorted(existing.values(), key=lambda x: (x["platform"], x["program"], x["id"]))
    queue["updated_at"] = now_utc()
    _atomic_write(queue_path, queue)
    return {
        "source": source,
        "accepted": accepted,
        "closed": closed,
        "closing_skipped": closing_skipped,
        "rejected": rejected,
        "rejected_count": len(rejected),
        "total": len(existing),
        "stale_active": stale_active,
        "stale_source_check": "last_verified supplied by source" if verified else "not implemented for this source",
    }


def priority(row: dict[str, Any]) -> tuple[int, float, str]:
    active = 1 if row.get("status") == "active" else 0
    reward = 1 if (row.get("reward_ceiling") or 0) > 0 else 0
    resolvable = 1 if row.get("repo") or row.get("target") else 0
    payout = row.get("payout_signal") or {}
    evidence = 1 if payout.get("payout_evidence_source") else 0
    compatible = 1 if row.get("scope_type") in {"repo", "smart_contract"} else 0
    freshness = FRESHNESS_POINTS.get(row.get("code_status"), FRESHNESS_POINTS["unknown"])
    # The ranking terms are weighted x4 so freshness (0..2) only breaks ties
    # between otherwise-equal rows: a program with payout evidence always outranks
    # a fresher one without it, rather than tying it.
    score = active * 64 + reward * 32 + resolvable * 16 + evidence * 8 + compatible * 4 + freshness
    return score, float(row.get("reward_ceiling") or 0), row.get("last_verified") or ""


def _lease_expired(row: dict[str, Any], now: dt.datetime, lease_hours: float) -> bool:
    try:
        since = dt.datetime.fromisoformat(str(row.get("state_updated_at")).replace("Z", "+00:00"))
    except ValueError:
        return True
    return now - since > dt.timedelta(hours=lease_hours)


def _hunt_lease_held(row: dict[str, Any], now: dt.datetime, lease_hours: float) -> bool:
    try:
        until = parse_time(row.get("lease_expires_at"))
    except ValueError:
        until = None
    if until is not None:
        return until > now
    return not _lease_expired(row, now, lease_hours)


def _rehunt_window_open(row: dict[str, Any], now: dt.datetime) -> bool:
    done = None
    for field in ("completed_at", "state_updated_at"):
        try:
            done = parse_time(row.get(field))
        except ValueError:
            continue
        if done is not None:
            break
    if done is None:
        return True
    return now - done < dt.timedelta(days=REHUNT_WINDOW_DAYS)


class CheckError(RuntimeError):
    pass


def _repo_key(value: Any) -> str:
    text = str(value or "").strip().lower()
    return text.removeprefix("https://github.com/").removesuffix(".git").strip("/")


def _read_json(path: Path, label: str) -> Any:
    # A missing ledger or tracker reads as empty (a fresh instance has neither),
    # the same first-run rule the scanner follows; only an unreadable or
    # wrong-shape file refuses selection.
    try:
        with path.open() as fh:
            return json.load(fh)
    except FileNotFoundError:
        return None
    except (OSError, ValueError) as exc:
        raise CheckError(f"{label} is unreadable: {path} ({exc}); selection refused, no target was picked") from None


def _read_ledger(path: Path) -> list[Any]:
    value = _read_json(path, "findings ledger")
    if value is None:
        return []
    if not isinstance(value, list):
        raise CheckError(f"findings ledger is not a JSON list: {path}; selection refused, no target was picked")
    return value


def _read_tracker(path: Path) -> list[Any]:
    value = _read_json(path, "bounty tracker")
    if value is None:
        return []
    if not isinstance(value, dict) or not isinstance(value.get("submissions"), list):
        raise CheckError(f"bounty tracker is not an object with a submissions list: {path}; selection refused, no target was picked")
    return value["submissions"]


def taken_repos(ledger_path: Path, tracker_path: Path) -> dict[str, str]:
    # A confirmed finding in the ledger does not take its repository: the scanner dedupes per finding, and a
    # repository with one bug can still have another. Only the tracker's own in-flight or submitted rows hold it.
    # The ledger is still read, so a malformed one stops selection instead of passing silently.
    _read_ledger(ledger_path)
    taken: dict[str, str] = {}
    for item in _read_tracker(tracker_path):
        if isinstance(item, dict) and item.get("status") in TRACKER_TAKEN_STATUSES and item.get("repo"):
            taken.setdefault(_repo_key(item["repo"]), f"bounty tracker has a {item['status']} row for {item['repo']}")
    return taken


def _skip_reason(row: dict[str, Any], now: dt.datetime, lease_hours: float, taken: dict[str, str]) -> str | None:
    repo = _repo_key(row.get("repo"))
    if repo and repo in taken:
        return taken[repo]
    if row.get("state") == "hunting" and _hunt_lease_held(row, now, lease_hours):
        return f"hunt lease held until {row.get('lease_expires_at') or 'the lease window ends'}"
    if row.get("state") == "complete" and _rehunt_window_open(row, now):
        done = row.get("completed_at") or row.get("state_updated_at") or "at an unknown time"
        return f"completed {done}, inside the {REHUNT_WINDOW_DAYS}-day re-hunt window"
    return None


def select(
    queue_path: Path,
    scanner: str,
    limit: int,
    lease_hours: float = HUNT_LEASE_HOURS,
    ledger_path: Path = Path(LEDGER_PATH),
    tracker_path: Path = Path(TRACKER_PATH),
    require_safe_harbor: bool = False,
) -> tuple[list[dict[str, Any]], list[dict[str, Any]]]:
    queue = _load(queue_path)
    taken = taken_repos(ledger_path, tracker_path)
    scanner_scopes = {
        "repo": {"repo"},
        "sc-audit": {"repo", "smart_contract"},
        "web-pentest": {"web"},
    }
    scopes = scanner_scopes.get(scanner, {"repo", "smart_contract"})
    rows = []
    skipped: list[dict[str, Any]] = []
    today = dt.datetime.now(dt.timezone.utc)
    for row in queue.get("opportunities", []):
        if row.get("status") != "active" or row.get("scope_type") not in scopes:
            continue
        if scanner == "repo" and not row.get("repo"):
            continue
        if scanner == "sc-audit" and not (row.get("repo") or str(row.get("target") or "").startswith(("eth:0x", "base:0x", "arbitrum:0x", "optimism:0x", "polygon:0x", "bsc:0x", "avalanche:0x"))):
            continue
        # web-pentest actively attacks, so it takes only a row the operator
        # flagged "active-testing-authorized".
        if scanner == "web-pentest" and not (row.get("target") and "active-testing-authorized" in (row.get("notes") or [])):
            continue
        if row.get("access") == "invite_only":
            continue
        if row.get("state") == "rejected":
            continue
        # Only a source that states safe harbor true passes; null and false are both excluded.
        if require_safe_harbor and row.get("safe_harbor") is not True:
            continue
        # A pinned ref a live lookup showed is gone would only waste a scanner run.
        if "ref_missing" in (row.get("notes") or []):
            continue
        # Any row past its end date is over, whatever its kind says.
        if row.get("end_at"):
            try:
                end = parse_time(row["end_at"])
                if end and end <= today:
                    continue
            except (TypeError, ValueError):
                continue
        reason = _skip_reason(row, today, lease_hours, taken)
        if reason:
            skipped.append({"id": row["id"], "program": row["program"], "repo": row.get("repo"), "reason": reason})
            continue
        rows.append(row)
    return sorted(rows, key=priority, reverse=True)[:limit], skipped


def policy_clauses(row: dict[str, Any]) -> list[str]:
    """The exact program rule clauses bounty-radar stored as `policy:` notes."""
    return [str(n) for n in row.get("notes") or [] if str(n).startswith("policy:")]


def matching(queue_path: Path, repo: str | None = None, ref: str | None = None, target: str | None = None) -> list[dict[str, Any]]:
    """Rows for a target a scanner got explicitly (not through `next`).

    A repo matches case-insensitively; rows pinned to the scanned ref (null for
    the default branch) come back as `match: exact`, and only when there are
    none do the repo's other rows come back as `match: repo`, since a program's
    rules apply to the repository whatever ref a row pins. A target (an onchain
    address, a host) must match exactly. Each row carries its `policy` clauses.
    State and status are not filtered: a paused program's rules still apply.
    """
    queue = _load(queue_path)
    exact, same_repo = [], []
    want_repo = (repo or "").lower()
    for row in queue.get("opportunities", []):
        if want_repo and str(row.get("repo") or "").lower() == want_repo:
            (exact if (row.get("ref") or None) == (ref or None) else same_repo).append(row)
        elif target and row.get("target") == target:
            exact.append(row)
    rows, how = (exact, "exact") if exact else (same_repo, "repo")
    return [dict(r, match=how, policy=policy_clauses(r)) for r in sorted(rows, key=priority, reverse=True)]


def positive_hours(value: str) -> float:
    hours = float(value)
    if not math.isfinite(hours) or hours <= 0:
        raise argparse.ArgumentTypeError("hours must be a finite number greater than zero")
    return hours


def set_state(
    queue_path: Path,
    opportunity_id_value: str,
    state: str,
    run_id: str | None = None,
    lease_hours: float = HUNT_LEASE_HOURS,
) -> dict[str, Any]:
    if state not in OPPORTUNITY_STATES:
        raise ValueError(f"invalid opportunity state: {state}")
    if state == "complete" and not run_id:
        raise ValueError("a complete opportunity needs the run id that hunted it")
    queue = _load(queue_path)
    row = next((x for x in queue.get("opportunities", []) if x.get("id") == opportunity_id_value), None)
    if row is None:
        raise ValueError(f"unknown opportunity: {opportunity_id_value}")
    stamp = now_utc()
    row["state"] = state
    row["state_updated_at"] = stamp
    if run_id:
        row["run_id"] = run_id
    else:
        row.pop("run_id", None)
    row.pop("lease_expires_at", None)
    if state == "hunting":
        expires = parse_time(stamp) + dt.timedelta(hours=lease_hours)
        row["lease_expires_at"] = expires.astimezone(dt.timezone.utc).isoformat().replace("+00:00", "Z")
    if state == "complete":
        row["completed_at"] = stamp
    else:
        row.pop("completed_at", None)
    queue["updated_at"] = stamp
    _atomic_write(queue_path, queue)
    return row


def main() -> int:
    parser = argparse.ArgumentParser()
    sub = parser.add_subparsers(dest="command", required=True)
    p_merge = sub.add_parser("merge")
    p_merge.add_argument("--queue", required=True, type=Path)
    p_merge.add_argument("--input", required=True, type=Path)
    p_next = sub.add_parser("next")
    p_next.add_argument("--queue", required=True, type=Path)
    p_next.add_argument("--scanner", choices=("repo", "sc-audit"), required=True)
    p_next.add_argument("--limit", type=int, default=1)
    p_next.add_argument("--hunt-lease-hours", type=positive_hours, default=HUNT_LEASE_HOURS)
    p_next.add_argument("--ledger", type=Path)
    p_next.add_argument("--tracker", type=Path)
    p_next.add_argument("--require-safe-harbor", action="store_true", help="only rows whose source states safe harbor true")
    p_match = sub.add_parser("match")
    p_match.add_argument("--queue", required=True, type=Path)
    p_match.add_argument("--repo")
    p_match.add_argument("--ref")
    p_match.add_argument("--target")
    p_status = sub.add_parser("status")
    p_status.add_argument("--queue", required=True, type=Path)
    p_status.add_argument("--id", required=True)
    p_status.add_argument("--state", required=True, choices=sorted(OPPORTUNITY_STATES))
    p_status.add_argument("--run-id", default=os.environ.get("DIEL_RUN_ID"))
    p_status.add_argument("--lease-hours", type=positive_hours, default=HUNT_LEASE_HOURS)
    args = parser.parse_args()
    try:
        return run(parser, args)
    except ValueError as exc:
        # A wrong-shape queue or input is an operator error, not a crash: one
        # line on stderr and exit 2, like the ledger and tracker checks.
        print(f"opportunity_queue {args.command}: {exc}", file=sys.stderr)
        return 2


def run(parser: argparse.ArgumentParser, args: argparse.Namespace) -> int:
    if args.command == "merge":
        with args.input.open() as fh:
            print(json.dumps(merge(args.queue, json.load(fh)), sort_keys=True))
    elif args.command == "match":
        if not (args.repo or args.target):
            parser.error("match needs --repo or --target")
        print(json.dumps(matching(args.queue, args.repo, args.ref, args.target), indent=2, sort_keys=True))
    elif args.command == "next":
        ledger = args.ledger or args.queue.parent / Path(LEDGER_PATH).name
        tracker = args.tracker or args.queue.parent / Path(TRACKER_PATH).name
        if args.require_safe_harbor:
            print("bounty-radar: safe_harbor filter on; rows with safe_harbor null or false are excluded", file=sys.stderr)
        try:
            picked, skipped = select(args.queue, args.scanner, args.limit, args.hunt_lease_hours, ledger, tracker, args.require_safe_harbor)
        except CheckError as exc:
            print(f"opportunity_queue next: {exc}", file=sys.stderr)
            return 2
        for item in skipped:
            print(f"skipped {item['id']} {item['program']}: {item['reason']}", file=sys.stderr)
        print(json.dumps(picked, indent=2, sort_keys=True))
    else:
        print(json.dumps(set_state(args.queue, args.id, args.state, args.run_id, args.lease_hours), indent=2, sort_keys=True))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
