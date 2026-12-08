import sys
from pathlib import Path

# The helpers ship inside the skill; their tests stay here so an install never copies them.
sys.path.insert(0, str(Path(__file__).resolve().parents[4] / "examples" / "security" / "skills" / "bounty-radar"))

import contextlib
import io
import json
import sys
import tempfile
import unittest
from unittest import mock
from pathlib import Path
from unittest import mock

import opportunity_queue as q

NOW = "2026-10-30T00:00:00Z"


def repo(name, pushed, archived=False):
    return {"repo": name, "status": "resolved", "pushed_at": pushed, "archived": archived}


def row(**overrides):
    value = {
        "platform": "immunefi",
        "program": "Example",
        "program_url": "https://immunefi.com/bug-bounty/example/",
        "repo": "owner/repo",
        "scope_type": "repo",
        "reward_ceiling": 50000,
        "reward_currency": "USD",
        "status": "active",
        "kind": "ongoing",
        "submission_method": "portal",
        "payout_signal": {},
    }
    value.update(overrides)
    return value


class QueueTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.path = Path(self.tmp.name) / "queue.json"
        self.ledger = Path(self.tmp.name) / "findings-ledger.json"
        self.tracker = Path(self.tmp.name) / "submission-queue.json"
        self.write_ledger([])
        self.write_tracker([])

    def tearDown(self):
        self.tmp.cleanup()

    def merge(self, source, rows, status="ok", checked_at="2026-10-01T00:00:00Z"):
        return q.merge(self.path, {"source": source, "status": status, "checked_at": checked_at, "opportunities": rows})

    def write_ledger(self, rows):
        self.ledger.write_text(json.dumps(rows))

    def write_tracker(self, rows):
        self.tracker.write_text(json.dumps({"submissions": rows, "version": 1, "updated_at": "2026-10-01T00:00:00Z"}))

    def select(self, limit=1, scanner="repo"):
        return q.select(self.path, scanner, limit, ledger_path=self.ledger, tracker_path=self.tracker)

    def pick(self, limit=1, scanner="repo"):
        return self.select(limit, scanner)[0]

    def test_sources_merge_independently_and_deduplicate(self):
        self.merge("immunefi", [row(), row()])
        self.merge("codehawks", [row(platform="codehawks", program="Contest", program_url="https://codehawks.cyfrin.io/c/contest", kind="contest", end_at="2099-01-01T00:00:00Z")])
        doc = json.loads(self.path.read_text())
        self.assertEqual(2, len(doc["opportunities"]))
        self.assertEqual({"immunefi", "codehawks"}, set(doc["sources"]))

    def test_successful_refresh_closes_only_that_sources_vanished_rows(self):
        self.merge("immunefi", [row(program="Old")])
        self.merge("codehawks", [row(platform="codehawks", program="Contest", program_url="https://codehawks.cyfrin.io/c/contest")])
        self.merge("immunefi", [row(program="New", program_url="https://immunefi.com/bug-bounty/new/")])
        status = {x["program"]: x["status"] for x in json.loads(self.path.read_text())["opportunities"]}
        self.assertEqual({"Old": "closed", "New": "active", "Contest": "active"}, status)

    def test_vanished_program_is_kept_closed_and_closed_at_is_set_once(self):
        self.merge("immunefi", [row()], checked_at="2026-10-01T00:00:00Z")
        self.merge("immunefi", [], checked_at="2026-10-02T00:00:00Z")
        self.merge("immunefi", [], checked_at="2026-10-03T00:00:00Z")
        kept = json.loads(self.path.read_text())["opportunities"][0]
        self.assertEqual(("closed", "2026-10-02T00:00:00Z", "2026-10-01T00:00:00Z"), (kept["status"], kept["closed_at"], kept["last_seen"]))
        self.assertEqual([], self.select()[0])

    def test_reappearing_program_is_active_again_and_clears_closed_at(self):
        self.merge("immunefi", [row()], checked_at="2026-10-01T00:00:00Z")
        self.merge("immunefi", [], checked_at="2026-10-02T00:00:00Z")
        self.merge("immunefi", [row()], checked_at="2026-10-05T00:00:00Z")
        back = json.loads(self.path.read_text())["opportunities"][0]
        self.assertEqual(("active", None, "2026-10-05T00:00:00Z"), (back["status"], back["closed_at"], back["last_seen"]))
        self.assertEqual(1, len(self.select()[0]))

    def test_rows_of_other_sources_are_never_closed_by_a_refresh(self):
        self.merge("immunefi", [row(program="Bounty")])
        self.merge("codehawks", [row(platform="codehawks", program="Contest", program_url="https://codehawks.cyfrin.io/c/contest", kind="contest")])
        self.merge("codehawks", [])
        status = {x["program"]: x["status"] for x in json.loads(self.path.read_text())["opportunities"]}
        self.assertEqual({"Bounty": "active", "Contest": "closed"}, status)

    def test_run_with_rejected_rows_closes_nothing_and_reports_the_skip(self):
        self.merge("immunefi", [row(program="Gone", program_url="https://immunefi.com/bug-bounty/gone/")])
        result = self.merge("immunefi", [row(), row(program="Broken", program_url="https://immunefi.com/bug-bounty/broken/", access="secret")])
        status = {x["program"]: x["status"] for x in json.loads(self.path.read_text())["opportunities"]}
        self.assertEqual({"Gone": "active", "Example": "active"}, status)
        self.assertEqual((True, 1, 0), (result["closing_skipped"], result["rejected_count"], result["closed"]))

    def test_clean_run_still_closes_an_absent_row(self):
        self.merge("immunefi", [row(program="Gone", program_url="https://immunefi.com/bug-bounty/gone/")])
        result = self.merge("immunefi", [row()])
        status = {x["program"]: x["status"] for x in json.loads(self.path.read_text())["opportunities"]}
        self.assertEqual({"Gone": "closed", "Example": "active"}, status)
        self.assertEqual((False, 0, 1), (result["closing_skipped"], result["rejected_count"], result["closed"]))

    def test_failed_refresh_closes_nothing(self):
        self.merge("immunefi", [row()])
        self.merge("immunefi", [], status="miss")
        self.assertEqual("active", json.loads(self.path.read_text())["opportunities"][0]["status"])

    def test_stale_active_rows_are_counted_after_seven_days_unseen(self):
        self.merge("immunefi", [row(program="Stays"), row(program="Drops", program_url="https://immunefi.com/bug-bounty/drops/")], checked_at="2026-10-01T00:00:00Z")
        self.merge("immunefi", [row(program="Stays")], checked_at="2026-10-10T00:00:00Z")
        recent = self.merge("immunefi", [], status="miss", checked_at="2026-10-15T00:00:00Z")
        self.assertEqual(0, recent["stale_active"])
        stale = self.merge("immunefi", [], status="miss", checked_at="2026-10-20T00:00:00Z")
        self.assertEqual(1, stale["stale_active"])

    def test_source_without_per_program_verification_is_flagged_not_stamped(self):
        result = self.merge("bugcrowd", [row(platform="bugcrowd", program="API", program_url="https://bugcrowd.com/engagements/api", repo=None, scope_type="api")])
        kept = json.loads(self.path.read_text())["opportunities"][0]
        self.assertIsNone(kept["last_verified"])
        self.assertEqual("not implemented for this source", result["stale_source_check"])

    def test_failed_refresh_preserves_last_good_rows(self):
        self.merge("immunefi", [row()])
        self.merge("immunefi", [], status="miss")
        doc = json.loads(self.path.read_text())
        self.assertEqual(1, len(doc["opportunities"]))
        self.assertEqual("miss", doc["sources"]["immunefi"]["status"])

    def test_successful_refresh_preserves_continuation_state(self):
        self.merge("immunefi", [row()])
        item = self.pick(1)[0]
        q.set_state(self.path, item["id"], "needs_validation")
        self.merge("immunefi", [row(reward_ceiling=75000)])
        refreshed = json.loads(self.path.read_text())["opportunities"][0]
        self.assertEqual("needs_validation", refreshed["state"])
        self.assertEqual(75000, refreshed["reward_ceiling"])
        self.assertIn("state_updated_at", refreshed)

    def test_repo_and_non_repo_scope_are_preserved(self):
        self.merge("bugcrowd", [row(platform="bugcrowd", program="API", program_url="https://bugcrowd.com/engagements/api", repo=None, scope_type="api")])
        item = json.loads(self.path.read_text())["opportunities"][0]
        self.assertIsNone(item["repo"])
        self.assertEqual("api", item["scope_type"])
        self.assertEqual([], self.pick(5))

    def test_unknown_payout_is_not_manufactured(self):
        self.merge("immunefi", [row(payout_signal={"recent_paid_reports": 9})])
        payout = json.loads(self.path.read_text())["opportunities"][0]["payout_signal"]
        self.assertEqual({"recent_paid_reports": None, "recent_public_payouts": None, "payout_evidence_source": None, "payout_evidence_date": None}, payout)

    def test_closed_contest_is_never_selected(self):
        self.merge("codehawks", [row(platform="codehawks", kind="contest", status="active", end_at="2020-01-01T00:00:00Z")])
        self.assertEqual([], self.pick(1))

    def test_anything_past_its_end_date_is_never_selected(self):
        self.merge("immunefi", [row(kind="ongoing", status="active", end_at="2020-01-01T00:00:00Z")])
        self.assertEqual([], self.pick(1))

    def test_date_only_end_is_read_as_utc_and_never_crashes_selection(self):
        self.merge("cantina", [
            row(platform="cantina", program="Ended", end_at="2020-01-15"),
            row(platform="cantina", program="Open", program_url="https://cantina.xyz/open", end_at="2999-01-15T00:00:00"),
        ])
        stored = {x["program"]: x["end_at"] for x in json.loads(self.path.read_text())["opportunities"]}
        self.assertEqual({"Ended": "2020-01-15T00:00:00Z", "Open": "2999-01-15T00:00:00Z"}, stored)
        self.assertEqual(["Open"], [x["program"] for x in self.pick(5)])

    def test_unparseable_end_is_rejected(self):
        with self.assertRaises(ValueError):
            q.normalize(row(end_at="next friday"))

    def test_ref_outside_git_ref_names_is_rejected(self):
        for bad in ("x$(id);ls", "main branch", "--upload-pack=sh", "v1`id`"):
            with self.assertRaises(ValueError, msg=bad):
                q.normalize(row(ref=bad))
        self.assertEqual("release/v1.2+rc@x", q.normalize(row(ref="release/v1.2+rc@x"))["ref"])

    def test_ref_a_lookup_showed_gone_is_never_selected(self):
        self.merge("immunefi", [row(ref="gone", notes=["ref_missing"])])
        self.assertEqual([], self.pick(1))

    def test_ref_is_kept_and_splits_the_opportunity(self):
        self.merge("immunefi", [row(), row(ref="v0.8.1"), row(ref="v0.9.0")])
        picked = self.pick(5)
        self.assertEqual([None, "v0.8.1", "v0.9.0"], sorted((x["ref"] for x in picked), key=lambda r: r or ""))
        self.assertEqual(q.opportunity_id(q.normalize(row())), q.opportunity_id({**q.normalize(row()), "ref": None}))

    def test_hunting_state_removes_only_selected_opportunity(self):
        self.merge("immunefi", [row(), row(program="Second", program_url="https://immunefi.com/bug-bounty/second/")])
        picked = self.pick(2)
        q.set_state(self.path, picked[0]["id"], "hunting")
        remaining = self.pick(2)
        self.assertEqual([picked[1]["id"]], [x["id"] for x in remaining])

    def test_invite_only_program_is_never_selected(self):
        self.merge("immunefi", [row(access="invite_only")])
        self.assertEqual([], self.pick(1))

    def test_hunt_left_by_a_dead_run_is_reclaimed_after_the_lease(self):
        self.merge("immunefi", [row()])
        item = self.pick(1)[0]
        q.set_state(self.path, item["id"], "hunting")
        self.assertEqual([], self.pick(1))
        doc = json.loads(self.path.read_text())
        doc["opportunities"][0]["state_updated_at"] = "2020-01-01T00:00:00Z"
        doc["opportunities"][0]["lease_expires_at"] = "2020-01-01T06:00:00Z"
        self.path.write_text(json.dumps(doc))
        self.assertEqual([item["id"]], [x["id"] for x in self.pick(1)])

    def test_hunting_write_back_records_a_lease_that_selection_honors(self):
        self.merge("immunefi", [row()])
        item = self.pick(1)[0]
        q.set_state(self.path, item["id"], "hunting", run_id="run_1")
        stored = json.loads(self.path.read_text())["opportunities"][0]
        self.assertEqual("run_1", stored["run_id"])
        self.assertGreater(q.parse_time(stored["lease_expires_at"]), q.parse_time(stored["state_updated_at"]))
        self.assertEqual([], self.pick(1))

    def test_completed_target_is_not_picked_again_inside_the_rehunt_window(self):
        self.merge("immunefi", [row()])
        item = self.pick(1)[0]
        q.set_state(self.path, item["id"], "complete", run_id="run_1")
        stored = json.loads(self.path.read_text())["opportunities"][0]
        self.assertEqual(("run_1", None), (stored["run_id"], stored.get("lease_expires_at")))
        self.assertIn("completed_at", stored)
        self.assertEqual([], self.pick(1))

    def test_completed_target_is_picked_again_after_the_rehunt_window(self):
        self.merge("immunefi", [row()])
        item = self.pick(1)[0]
        q.set_state(self.path, item["id"], "complete", run_id="run_1")
        doc = json.loads(self.path.read_text())
        doc["opportunities"][0]["completed_at"] = "2020-01-01T00:00:00Z"
        self.path.write_text(json.dumps(doc))
        self.assertEqual([item["id"]], [x["id"] for x in self.pick(1)])

    def test_complete_without_a_run_id_is_refused(self):
        self.merge("immunefi", [row()])
        item = self.pick(1)[0]
        with self.assertRaises(ValueError):
            q.set_state(self.path, item["id"], "complete")

    def test_a_confirmed_ledger_row_does_not_take_its_repo(self):
        self.merge("immunefi", [row()])
        self.write_ledger([{"repo": "Owner/Repo", "verdict": "confirmed", "fingerprint": "f1"}])
        picked, skipped = self.select()
        self.assertEqual(1, len(picked))
        self.assertEqual([], skipped)

    def test_a_refresh_keeps_the_hunt_audit_trail(self):
        self.merge("immunefi", [row()])
        opp_id = self.select()[0][0]["id"]
        q.set_state(self.path, opp_id, "hunting", run_id="run_1", lease_hours=12)
        before = [x for x in json.loads(self.path.read_text())["opportunities"] if x["id"] == opp_id][0]
        self.merge("immunefi", [row()], checked_at="2026-10-02T00:00:00Z")
        after = [x for x in json.loads(self.path.read_text())["opportunities"] if x["id"] == opp_id][0]
        for key in ("run_id", "lease_expires_at"):
            self.assertEqual(before[key], after[key], key)
        # and after the hunt completes, a refresh keeps completed_at
        q.set_state(self.path, opp_id, "complete", run_id="run_1")
        done = [x for x in json.loads(self.path.read_text())["opportunities"] if x["id"] == opp_id][0]["completed_at"]
        self.merge("immunefi", [row()], checked_at="2026-10-03T00:00:00Z")
        kept = [x for x in json.loads(self.path.read_text())["opportunities"] if x["id"] == opp_id][0]
        self.assertEqual(kept["completed_at"], done)

    def test_open_lead_in_the_ledger_does_not_skip_the_repo(self):
        self.merge("immunefi", [row()])
        self.write_ledger([{"repo": "owner/repo", "verdict": "needs_validation", "fingerprint": "f1"}])
        self.assertEqual(1, len(self.pick(1)))

    def test_confirmed_or_submitted_tracker_row_skips_the_repo(self):
        self.merge("immunefi", [row()])
        for status in ("confirmed", "submitted"):
            self.write_tracker([{"repo": "owner/repo", "status": status}])
            picked, skipped = self.select()
            self.assertEqual([], picked)
            self.assertIn("bounty tracker", skipped[0]["reason"])
        self.write_tracker([{"repo": "owner/repo", "status": "drafted"}])
        self.assertEqual(1, len(self.pick(1)))

    def test_tracker_object_skips_submitted_repo_and_selection_succeeds(self):
        self.merge("immunefi", [row(), row(repo="other/repo", program="Other", program_url="https://immunefi.com/bug-bounty/other/")])
        self.tracker.write_text(json.dumps({"submissions": [{"repo": "owner/repo", "status": "submitted"}], "version": 1, "updated_at": "2026-10-01T00:00:00Z"}))
        picked, skipped = self.select(5)
        self.assertEqual(["other/repo"], [x["repo"] for x in picked])
        self.assertEqual(["owner/repo"], [x["repo"] for x in skipped])
        self.assertIn("bounty tracker", skipped[0]["reason"])

    def test_tracker_bare_list_is_refused_with_a_clear_message(self):
        self.merge("immunefi", [row()])
        self.tracker.write_text(json.dumps([{"repo": "owner/repo", "status": "submitted"}]))
        with self.assertRaisesRegex(q.CheckError, "bounty tracker is not an object with a submissions list"):
            self.select()

    def test_a_missing_ledger_and_tracker_read_as_empty(self):
        self.merge("immunefi", [row()])
        self.ledger.unlink()
        self.tracker.unlink()
        picked, skipped = self.select()
        self.assertEqual(1, len(picked))
        self.assertEqual([], skipped)

    def test_unreadable_tracker_fails_closed_with_a_clear_message(self):
        self.merge("immunefi", [row()])
        self.tracker.write_text("{not json")
        with self.assertRaisesRegex(q.CheckError, "bounty tracker is unreadable"):
            self.select()

    def test_ledger_that_is_not_a_list_fails_closed(self):
        self.merge("immunefi", [row()])
        self.write_ledger({"rows": []})
        with self.assertRaisesRegex(q.CheckError, "findings ledger is not a JSON list"):
            self.select()

    def test_skipped_targets_say_why_they_were_passed_over(self):
        self.merge("immunefi", [row(), row(program="Second", program_url="https://immunefi.com/bug-bounty/second/")])
        first = self.pick(1)[0]
        q.set_state(self.path, first["id"], "complete", run_id="run_1")
        picked, skipped = self.select(5)
        self.assertEqual([first["id"]], [x["id"] for x in skipped])
        self.assertIn("re-hunt window", skipped[0]["reason"])
        self.assertNotIn(first["id"], [x["id"] for x in picked])

    def test_explicit_target_finds_its_row_and_policy_clauses(self):
        notes = ["policy source: cantina-api. Each 'policy:' note is an exact program rule:", "policy: Assets are only in scope once deployed on-chain.", "ref_unverified", "policy: Vulnerabilities in CosmWasm are out of scope."]
        self.merge("cantina", [row(repo="InjectiveLabs/swap-contract", notes=notes), row(repo="InjectiveLabs/swap-contract", ref="v1.2.0", program_url="https://cantina.xyz/p", notes=["policy: Only official releases."])])
        default = q.matching(self.path, repo="injectivelabs/Swap-Contract")
        self.assertEqual(1, len(default))
        self.assertEqual("exact", default[0]["match"])
        self.assertEqual(["policy: Assets are only in scope once deployed on-chain.", "policy: Vulnerabilities in CosmWasm are out of scope."], default[0]["policy"])
        pinned = q.matching(self.path, repo="InjectiveLabs/swap-contract", ref="v1.2.0")
        self.assertEqual(["policy: Only official releases."], pinned[0]["policy"])
        other = q.matching(self.path, repo="InjectiveLabs/swap-contract", ref="v9")
        self.assertEqual({"repo"}, {r["match"] for r in other})
        self.assertEqual(2, len(other))
        self.assertEqual([], q.matching(self.path, repo="someone/else"))
        self.merge("immunefi", [row(repo=None, scope_type="smart_contract", target="eth:0xabc", notes=["policy: Testnet is out of scope."])])
        self.assertEqual(["policy: Testnet is out of scope."], q.matching(self.path, target="eth:0xabc")[0]["policy"])

    def test_unknown_access_value_is_rejected(self):
        result = self.merge("immunefi", [row(access="secret")])
        self.assertEqual(0, result["accepted"])


    def test_missing_submission_fee_stays_unknown_not_free(self):
        self.merge("immunefi", [row()])
        self.assertIsNone(json.loads(self.path.read_text())["opportunities"][0]["submission_fee"])

    def test_submission_fee_zero_is_distinct_from_unknown(self):
        self.merge("immunefi", [row(submission_fee={"amount": 0})])
        fee = json.loads(self.path.read_text())["opportunities"][0]["submission_fee"]
        self.assertEqual({"amount": 0, "currency": "USD", "refundable": None}, fee)

    def test_submission_fee_keeps_amount_and_refund_terms(self):
        self.merge("immunefi", [row(submission_fee={"amount": 100, "currency": "USDC", "refundable": True})])
        fee = json.loads(self.path.read_text())["opportunities"][0]["submission_fee"]
        self.assertEqual((100, "USDC", True), (fee["amount"], fee["currency"], fee["refundable"]))

    def test_malformed_submission_fee_is_rejected(self):
        for bad in ("100", {"amount": -1}, {"amount": True}, {"amount": 5, "refundable": "yes"}, {}):
            result = self.merge("immunefi", [row(submission_fee=bad)])
            self.assertEqual(0, result["accepted"], bad)

    def test_read_terms_survive_a_sweep_that_did_not_reread_them(self):
        fee = {"amount": 100, "currency": "USD", "refundable": True}
        self.merge("immunefi", [row(submission_fee=fee, kyc_required=True)])
        self.merge("immunefi", [row()])
        kept = json.loads(self.path.read_text())["opportunities"][0]
        self.assertEqual((fee, True), (kept["submission_fee"], kept["kyc_required"]))

    def test_a_reread_can_change_the_terms(self):
        self.merge("immunefi", [row(submission_fee={"amount": 100}, kyc_required=True)])
        self.merge("immunefi", [row(submission_fee={"amount": 0}, kyc_required=False)])
        kept = json.loads(self.path.read_text())["opportunities"][0]
        self.assertEqual((0, False), (kept["submission_fee"]["amount"], kept["kyc_required"]))

    def test_code_status_bands_come_from_the_most_recent_push(self):
        for status, pushed in (("hot", "2026-10-05T00:00:00Z"), ("warm", "2026-08-15T00:00:00Z"), ("cold", "2025-01-01T00:00:00Z")):
            got = q.normalize(row(code_repos=[repo("owner/repo", pushed)]), NOW)
            self.assertEqual((status, "owner/repo", pushed), (got["code_status"], got["code_repo"], got["code_last_push"]))
        latest = q.normalize(row(code_repos=[repo("owner/old", "2025-01-01T00:00:00Z"), repo("owner/new", "2026-10-29T00:00:00Z")]), NOW)
        self.assertEqual(("hot", "owner/new", "2026-10-29T00:00:00Z"), (latest["code_status"], latest["code_repo"], latest["code_last_push"]))

    def test_code_status_is_archived_only_when_every_resolved_repo_is_archived(self):
        all_archived = q.normalize(row(code_repos=[repo("o/a", "2026-10-29T00:00:00Z", True), repo("o/b", "2020-01-01T00:00:00Z", True)]), NOW)
        self.assertEqual("archived", all_archived["code_status"])
        mixed = q.normalize(row(code_repos=[repo("o/a", "2020-01-01T00:00:00Z", True), repo("o/b", "2020-01-01T00:00:00Z", False)]), NOW)
        self.assertEqual("cold", mixed["code_status"])

    def test_no_resolved_repo_is_unknown_never_cold_and_unresolved_is_not_guessed(self):
        only_unread = q.normalize(row(code_repos=[{"repo": "o/a", "status": "not resolved"}]), NOW)
        self.assertEqual(("unknown", None, None), (only_unread["code_status"], only_unread["code_repo"], only_unread["code_last_push"]))
        # No repositories at all is null, not "unknown": there was nothing to read.
        self.assertIsNone(q.normalize(row(code_repos=[]), NOW)["code_status"])
        self.assertIsNone(q.normalize(row(), NOW)["code_status"])
        partly = q.normalize(row(code_repos=[{"repo": "o/a", "status": "not resolved"}, repo("o/b", "2026-10-29T00:00:00Z")]), NOW)
        self.assertEqual(("hot", "o/b"), (partly["code_status"], partly["code_repo"]))
        self.assertEqual({"repo": "o/a", "status": "not resolved", "pushed_at": None, "archived": None}, partly["code_repos"][0])

    def test_resolved_repo_without_a_push_date_is_rejected(self):
        result = self.merge("immunefi", [row(code_repos=[{"repo": "owner/repo", "status": "resolved", "archived": False}])])
        self.assertEqual(0, result["accepted"])

    def test_code_status_ranks_hot_then_unknown_then_cold(self):
        self.merge("immunefi", [
            row(program="Cold", program_url="https://immunefi.com/bug-bounty/cold/", code_repos=[repo("owner/c", "2025-01-01T00:00:00Z")]),
            row(program="Unknown", program_url="https://immunefi.com/bug-bounty/unknown/", code_repos=[{"repo": "owner/u", "status": "not resolved"}]),
            row(program="Hot", program_url="https://immunefi.com/bug-bounty/hot/", code_repos=[repo("owner/h", "2026-10-29T00:00:00Z")]),
        ], checked_at=NOW)
        picked, _ = q.select(self.path, "repo", 5)
        self.assertEqual({"Hot": "hot", "Unknown": "unknown", "Cold": "cold"}, {x["program"]: x["code_status"] for x in picked})
        self.assertEqual(["Hot", "Unknown", "Cold"], [x["program"] for x in picked])

    def test_payout_evidence_outranks_a_fresher_program_without_it(self):
        self.merge("immunefi", [
            row(program="Fresh", program_url="https://immunefi.com/bug-bounty/fresh/",
                code_repos=[repo("owner/h", "2026-10-29T00:00:00Z")]),
            row(program="Paid", program_url="https://immunefi.com/bug-bounty/paid/",
                code_repos=[repo("owner/c", "2025-01-01T00:00:00Z")],
                payout_signal={"payout_evidence_source": "https://example.com/payout"}),
        ], checked_at=NOW)
        picked, _ = q.select(self.path, "repo", 5)
        self.assertEqual(["Paid", "Fresh"], [x["program"] for x in picked])

    def test_stored_repo_readings_survive_a_sweep_that_did_not_look_them_up(self):
        self.merge("immunefi", [row(code_repos=[repo("owner/repo", "2026-10-29T00:00:00Z")])], checked_at=NOW)
        self.merge("immunefi", [row()], checked_at="2026-12-20T00:00:00Z")
        kept = json.loads(self.path.read_text())["opportunities"][0]
        self.assertEqual(("warm", "2026-10-29T00:00:00Z"), (kept["code_status"], kept["code_last_push"]))

    def test_safe_harbor_is_null_unless_the_source_states_it(self):
        self.assertIsNone(q.normalize(row())["safe_harbor"])
        self.assertIs(False, q.normalize(row(safe_harbor=False))["safe_harbor"])
        self.assertIs(True, q.normalize(row(safe_harbor=True))["safe_harbor"])

    def test_malformed_safe_harbor_is_rejected(self):
        for bad in ("yes", 1, {"ok": True}):
            result = self.merge("immunefi", [row(safe_harbor=bad)])
            self.assertEqual(0, result["accepted"], bad)

    def test_stated_safe_harbor_survives_a_sweep_that_does_not_state_it(self):
        self.merge("immunefi", [row(safe_harbor=True)])
        self.merge("immunefi", [row()])
        self.assertIs(True, json.loads(self.path.read_text())["opportunities"][0]["safe_harbor"])

    def safe_harbor_queue(self):
        self.merge("immunefi", [
            row(program="Yes", program_url="https://immunefi.com/bug-bounty/yes/", safe_harbor=True),
            row(program="No", program_url="https://immunefi.com/bug-bounty/no/", safe_harbor=False),
            row(program="Unstated", program_url="https://immunefi.com/bug-bounty/unstated/"),
        ])

    def test_require_safe_harbor_never_returns_a_null_or_false_row(self):
        self.safe_harbor_queue()
        unfiltered = sorted(x["program"] for x in q.select(self.path, "repo", 5)[0])
        self.assertEqual(["No", "Unstated", "Yes"], unfiltered)
        filtered, _ = q.select(self.path, "repo", 5, require_safe_harbor=True)
        self.assertEqual(["Yes"], [x["program"] for x in filtered])

    def test_next_cli_states_the_safe_harbor_filter_on_stderr(self):
        self.safe_harbor_queue()
        argv = ["opportunity_queue.py", "next", "--queue", str(self.path), "--scanner", "repo", "--limit", "5", "--require-safe-harbor"]
        out, err = io.StringIO(), io.StringIO()
        with mock.patch.object(sys, "argv", argv), contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            self.assertEqual(0, q.main())
        self.assertIn("safe_harbor filter on", err.getvalue())
        self.assertEqual(["Yes"], [x["program"] for x in json.loads(out.getvalue())])


class ArchivedNeedsEveryRepo(unittest.TestCase):
    def test_archived_only_when_every_repository_resolved_and_archived(self):
        now = "2026-11-01T00:00:00Z"
        resolved_archived = {"repo": "a/a", "status": "resolved", "pushed_at": "2020-01-01T00:00:00Z", "archived": True}
        unread = {"repo": "b/b", "status": "not resolved", "pushed_at": None, "archived": None}
        self.assertEqual(q.code_fields([resolved_archived], now)["code_status"], "archived")
        self.assertEqual(q.code_fields([resolved_archived, unread], now)["code_status"], "unknown")



class HuntStateEdgeCases(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.path = Path(self.tmp.name) / "queue.json"
        q.merge(self.path, {"source": "immunefi", "status": "ok", "checked_at": "2026-10-01T00:00:00Z", "opportunities": [row()]})
        self.id = json.loads(self.path.read_text())["opportunities"][0]["id"]

    def test_positive_hours_rejects_zero_negative_and_nan(self):
        for bad in ("0", "-1", "nan", "inf"):
            with self.assertRaises(Exception):
                q.positive_hours(bad)
        self.assertEqual(q.positive_hours("12"), 12.0)

    def test_resetting_to_queued_drops_the_stale_run_id_and_completed_at(self):
        q.set_state(self.path, self.id, "complete", run_id="run_1")
        q.set_state(self.path, self.id, "queued")
        row_now = json.loads(self.path.read_text())["opportunities"][0]
        self.assertNotIn("run_id", row_now)
        self.assertNotIn("completed_at", row_now)

    def test_an_unparseable_completed_at_falls_back_to_state_updated_at(self):
        q.set_state(self.path, self.id, "complete", run_id="run_1")
        doc = json.loads(self.path.read_text())
        doc["opportunities"][0]["completed_at"] = "not-a-date"
        doc["opportunities"][0]["state_updated_at"] = "2020-01-01T00:00:00Z"
        self.path.write_text(json.dumps(doc))
        # 2020 completion is far past the 30-day window, so the repo is selectable again
        out = io.StringIO()
        with contextlib.redirect_stdout(out), mock.patch.object(sys, "argv", ["opportunity_queue", "next", "--queue", str(self.path), "--scanner", "repo"]):
            code = q.main()
        self.assertEqual(code, 0)
        self.assertEqual(len(json.loads(out.getvalue())), 1)

    def test_next_defaults_ledger_and_tracker_to_the_queue_folder(self):
        # a submitted tracker row next to the queue is found without --tracker
        (self.path.parent / "submission-queue.json").write_text(json.dumps(
            {"submissions": [{"repo": "owner/repo", "status": "submitted"}]}))
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err), mock.patch.object(sys, "argv", ["opportunity_queue", "next", "--queue", str(self.path), "--scanner", "repo"]):
            code = q.main()
        self.assertEqual(code, 0)
        self.assertEqual(json.loads(out.getvalue()), [])
        self.assertIn("submitted", err.getvalue())

    def test_a_wrong_shape_queue_exits_2_without_a_traceback(self):
        for body in ("[]", "{not json"):
            self.path.write_text(body)
            out, err = io.StringIO(), io.StringIO()
            with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err), mock.patch.object(sys, "argv", ["opportunity_queue", "next", "--queue", str(self.path), "--scanner", "repo"]):
                code = q.main()
            self.assertEqual(code, 2, body)
            self.assertEqual(out.getvalue(), "")
            self.assertIn("opportunity queue", err.getvalue())
            self.assertNotIn("Traceback", err.getvalue())


if __name__ == "__main__":
    unittest.main()
