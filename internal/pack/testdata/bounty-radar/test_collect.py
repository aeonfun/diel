import sys
from pathlib import Path

# The helpers ship inside the skill; their tests stay here so an install never copies them.
sys.path.insert(0, str(Path(__file__).resolve().parents[4] / "examples" / "security" / "skills" / "bounty-radar"))

import contextlib
import datetime as dt
import io
import json
import os
import subprocess
import tempfile
import unittest
from unittest import mock

import collect
import opportunity_queue


# What `git ls-remote` would report, so the tests never touch the network.
REFS = {
    "fuellabs/fuel-core": ("master", {"master", "v0.8.1", "v0.9.0"}, True),
    "babylonlabs-io/vigilante": ("main", {"main", "release/v0.24.x", "release/v0.25.x"}, True),
    "starkware-libs/starknet-staking": ("main", {"main", "@staking/contracts-v1.0.1-dev.854"}, True),
}


class CollectTest(unittest.TestCase):
    def immunefi(self, fixture):
        old = collect.get_json, collect.remote_refs
        collect.get_json = lambda _: fixture
        collect.remote_refs = REFS.get
        try:
            return collect.immunefi()
        finally:
            collect.get_json, collect.remote_refs = old

    def test_immunefi_emits_separate_repo_contract_and_web_records(self):
        rows = self.immunefi([{
            "project": "Program",
            "slug": "program",
            "maxBounty": 1000,
            "isPaused": False,
            "assets": [
                {"type": "blockchain_dlt", "url": "https://github.com/owner/node"},
                {"type": "smart_contract", "url": "https://etherscan.io/address/0x1111111111111111111111111111111111111111"},
                {"type": "websites_and_applications", "url": "https://example.com"},
            ],
        }])
        self.assertEqual({"repo", "smart_contract", "web"}, {x["scope_type"] for x in rows})
        contract = next(x for x in rows if x["scope_type"] == "smart_contract")
        self.assertEqual("eth:0x1111111111111111111111111111111111111111", contract["target"])
        repo = next(x for x in rows if x["scope_type"] == "repo")
        self.assertEqual(("owner/node", "https://github.com/owner/node"), (repo["repo"], repo["target"]))

    def test_profile_github_url_is_never_scope(self):
        rows = self.immunefi([{
            "project": "Program",
            "slug": "program",
            "githubUrl": "https://github.com/owner/repo",
            "maxBounty": 1000,
            "isPaused": False,
            "assets": [{"type": "websites_and_applications", "url": "https://app.example.com"}],
        }])
        self.assertEqual(["web"], [x["scope_type"] for x in rows])
        self.assertIsNone(rows[0]["repo"])
        self.assertIn("github_profile=https://github.com/owner/repo", rows[0]["notes"])

    def test_file_level_assets_keep_their_paths(self):
        rows = self.immunefi([{
            "project": "Program",
            "slug": "program",
            "maxBounty": 1000,
            "isPaused": False,
            "assets": [
                {"type": "smart_contract", "url": "https://github.com/owner/repo/blob/main/src/Vault.sol"},
                {"type": "smart_contract", "url": "https://github.com/owner/repo/blob/main/src/Pool.sol"},
                {"type": "blockchain_dlt", "url": "https://github.com/owner/repo/tree/main/node/src"},
            ],
        }])
        contract = next(x for x in rows if x["scope_type"] == "smart_contract")
        self.assertEqual("owner/repo", contract["repo"])
        self.assertIsNone(contract["target"])
        self.assertEqual(["https://github.com/owner/repo/blob/main/src/Pool.sol", "https://github.com/owner/repo/blob/main/src/Vault.sol"], contract["targets"])
        code = next(x for x in rows if x["scope_type"] == "repo")
        self.assertIsNone(code["target"])
        self.assertEqual(["https://github.com/owner/repo/tree/main/node/src"], code["targets"])

    def test_branch_root_is_the_whole_repository(self):
        refs = ("main", {"main", "v1"}, True)
        self.assertEqual(("owner/repo", None, True, None), collect.github_asset("https://github.com/owner/repo", refs))
        self.assertEqual(("owner/repo", None, True, None), collect.github_asset("https://github.com/owner/repo/tree/main", refs))
        self.assertEqual(("owner/repo", None, False, None), collect.github_asset("https://github.com/owner/repo/tree/main/src", refs))
        self.assertEqual(("owner/repo", "v1", True, None), collect.github_asset("https://github.com/owner/repo/tree/v1", refs))

    def test_ref_with_a_slash_is_resolved_against_real_refs(self):
        refs = REFS["babylonlabs-io/vigilante"]
        self.assertEqual(("babylonlabs-io/vigilante", "release/v0.24.x", True, None), collect.github_asset("https://github.com/babylonlabs-io/vigilante/tree/release/v0.24.x", refs))
        self.assertEqual(("babylonlabs-io/vigilante", "release/v0.25.x", False, None), collect.github_asset("https://github.com/babylonlabs-io/vigilante/blob/release/v0.25.x/btcclient/client.go", refs))

    def test_encoded_ref_is_decoded(self):
        found = collect.github_asset("https://github.com/starkware-libs/starknet-staking/blob/%40staking/contracts-v1.0.1-dev.854/src/staking.cairo", REFS["starkware-libs/starknet-staking"])
        self.assertEqual(("starkware-libs/starknet-staking", "@staking/contracts-v1.0.1-dev.854", False, None), found)

    def test_deleted_branch_is_flagged_missing_but_a_sha_is_not(self):
        refs = ("master", {"master"}, True)
        self.assertEqual(("vechain/thor", "release", False, "ref_missing"), collect.github_asset("https://github.com/vechain/thor/blob/release/hayabusa/a.go", refs))
        self.assertEqual(("owner/repo", "0f47d33", False, None), collect.github_asset("https://github.com/owner/repo/blob/0f47d33/a.sol", refs))

    def test_failed_lookup_reuses_the_last_good_refs(self):
        fixture = [{"project": "P", "slug": "p", "maxBounty": 1, "isPaused": False, "assets": [
            {"type": "blockchain_dlt", "url": "https://github.com/babylonlabs-io/vigilante/tree/release/v0.24.x"},
            {"type": "blockchain_dlt", "url": "https://github.com/babylonlabs-io/vigilante/blob/main/README.md"},
        ]}]
        good = self.immunefi(fixture)
        old = collect.CACHED_REFS.copy()
        collect.CACHED_REFS.update(collect.cached_refs({"opportunities": good}))
        old_lookup = collect.remote_refs
        try:
            collect.remote_refs = lambda _: None
            collect.get_json = lambda _: fixture
            again = collect.immunefi()
        finally:
            collect.remote_refs = old_lookup
            collect.CACHED_REFS.clear()
            collect.CACHED_REFS.update(old)
        key = lambda rows: sorted((r["ref"] or "", r["target"] or "", tuple(r["targets"])) for r in rows)
        self.assertEqual(key(good), key(again))
        self.assertFalse(any("ref_unverified" in r["notes"] for r in again))

    def test_cache_never_confirms_a_missing_ref(self):
        url = "https://github.com/vechain/thor/blob/release/hayabusa/a.go"
        live = collect.github_asset(url, ("master", {"master"}, True))
        row = {"repo": "vechain/thor", "ref": live[1], "notes": [live[3], "default_branch=master"]}
        cached = collect.cached_refs({"opportunities": [row]})["vechain/thor"]
        self.assertEqual(("master", {"master"}, False), cached)
        self.assertEqual("ref_unverified", collect.github_asset(url, cached)[3])
        self.assertEqual("ref_unverified", collect.github_asset("https://github.com/vechain/thor/tree/release/v9.x", cached)[3])

    def test_release_tag_link_is_the_whole_repository_at_that_tag(self):
        self.assertEqual(("owner/repo", "v0.5.3", True, None), collect.github_asset("https://github.com/owner/repo/releases/tag/v0.5.3", ("main", {"main", "v0.5.3"}, True)))

    def test_unreadable_repository_keeps_the_first_segment_unverified(self):
        self.assertEqual(("owner/repo", "abc1234", False, "ref_unverified"), collect.github_asset("https://github.com/owner/repo/blob/abc1234/src/A.sol"))
        rows = self.immunefi([{"project": "P", "slug": "p", "maxBounty": 1, "isPaused": False, "assets": [{"type": "smart_contract", "url": "https://github.com/gone/repo/blob/main/src/A.sol"}]}])
        self.assertIn("ref_unverified", rows[0]["notes"])

    def test_pinned_version_is_kept_on_the_row(self):
        rows = self.immunefi([{
            "project": "Program",
            "slug": "program",
            "maxBounty": 1000,
            "isPaused": False,
            "assets": [
                {"type": "blockchain_dlt", "url": "https://github.com/fuellabs/fuel-core/tree/v0.8.1"},
                {"type": "blockchain_dlt", "url": "https://github.com/fuellabs/fuel-core/tree/v0.9.0"},
                {"type": "smart_contract", "url": "https://github.com/fuellabs/sway-libs/blob/0f47d33/libs/src/ownership.sw"},
            ],
        }])
        repo = sorted((x["ref"], x["target"]) for x in rows if x["scope_type"] == "repo")
        self.assertNotIn("ref_unverified", rows[0]["notes"])
        self.assertEqual([("v0.8.1", "https://github.com/fuellabs/fuel-core"), ("v0.9.0", "https://github.com/fuellabs/fuel-core")], repo)
        contract = next(x for x in rows if x["scope_type"] == "smart_contract")
        self.assertEqual(("0f47d33", None), (contract["ref"], contract["target"]))

    def test_ended_contest_is_closed_whatever_its_name(self):
        for name in ("Attackathon | Fuel Network", "IOP | Paradex", "Bug Bounty Comp | Lido V3", "Some Program"):
            row = self.immunefi([{"project": name, "slug": "x", "maxBounty": 1, "isPaused": False, "launchDate": "2024-07-29T08:00:00.000Z", "endDate": "2024-11-06T12:01:06.194Z", "assets": []}])[0]
            self.assertEqual(("contest", "closed"), (row["kind"], row["status"]), name)
        ongoing = self.immunefi([{"project": "Bounty", "slug": "b", "maxBounty": 1, "isPaused": False, "launchDate": "2024-07-29T08:00:00.000Z", "assets": []}])[0]
        self.assertEqual(("ongoing", "active"), (ongoing["kind"], ongoing["status"]))

    def test_missing_kyc_is_unknown_not_false(self):
        row = self.immunefi([{"project": "P", "slug": "p", "maxBounty": 1, "isPaused": False, "assets": []}])[0]
        self.assertIsNone(row["kyc_required"])

    def test_access_and_kyc_are_recorded(self):
        row = self.immunefi([{"project": "Private", "slug": "private", "maxBounty": 1, "isPaused": False, "inviteOnly": True, "kyc": True, "assets": []}])[0]
        self.assertEqual(("invite_only", True), (row["access"], row["kyc_required"]))

    def test_undated_audit_competition_is_not_active(self):
        row = self.immunefi([{"project": "Audit Comp | Old", "slug": "old", "maxBounty": 1, "isPaused": False, "assets": []}])[0]
        self.assertEqual("contest", row["kind"])
        self.assertEqual("unknown", row["status"])

    def test_money_parser_handles_formatted_rewards(self):
        self.assertEqual(75000, collect.amount("$75,000"))

    def arkadiyt(self, programs, refs=None):
        refs = refs or {}
        old = collect.get_json, collect.remote_refs
        collect.get_json = lambda _: programs
        collect.remote_refs = refs.get
        try:
            return collect.arkadiyt()
        finally:
            collect.get_json, collect.remote_refs = old

    H1_PROGRAM = {
        "handle": "acme",
        "name": "Acme",
        "url": "https://hackerone.com/acme",
        "offers_bounties": True,
        "submission_state": "open",
        "targets": {"in_scope": [
            {"asset_identifier": "https://github.com/acme/api", "asset_type": "SOURCE_CODE", "eligible_for_bounty": True},
            {"asset_identifier": "github.com/acme/web", "asset_type": "SOURCE_CODE", "eligible_for_bounty": True},
            {"asset_identifier": "https://github.com/acme/legacy", "asset_type": "SOURCE_CODE", "eligible_for_bounty": False},
            {"asset_identifier": "https://github.com/acme/vault", "asset_type": "SMART_CONTRACT", "eligible_for_bounty": True},
            {"asset_identifier": "https://github.com/acme/mono/tree/main/pkg", "asset_type": "SOURCE_CODE", "eligible_for_bounty": True},
            {"asset_identifier": "https://example.com", "asset_type": "URL", "eligible_for_bounty": True},
        ]},
    }

    def test_arkadiyt_keeps_bounty_eligible_assets_including_non_repo(self):
        rows = self.arkadiyt([self.H1_PROGRAM], {"acme/mono": ("main", {"main"}, True)})
        # legacy is not eligible_for_bounty, so it is dropped. web is schemeless and still resolves.
        # example.com is paid but not a repo, so it is kept as a repo: null web row (SKILL.md step 5).
        self.assertEqual({"acme/api", "acme/web", "acme/vault", "acme/mono"}, {r["repo"] for r in rows if r["repo"]})
        web = next(r for r in rows if r["scope_type"] == "web")
        self.assertIsNone(web["repo"])
        self.assertEqual("https://example.com", web["target"])
        self.assertEqual(["https://example.com"], web["targets"])
        self.assertTrue(all(r["platform"] == "hackerone" and r["status"] == "active" for r in rows))

    def test_arkadiyt_maps_smart_contract_scope(self):
        rows = self.arkadiyt([self.H1_PROGRAM], {"acme/mono": ("main", {"main"}, True)})
        self.assertEqual("smart_contract", next(r for r in rows if r["repo"] == "acme/vault")["scope_type"])
        self.assertEqual("repo", next(r for r in rows if r["repo"] == "acme/api")["scope_type"])

    def test_arkadiyt_keeps_path_scope_off_the_whole_repo(self):
        rows = self.arkadiyt([self.H1_PROGRAM], {"acme/mono": ("main", {"main"}, True)})
        mono = next(r for r in rows if r["repo"] == "acme/mono")
        self.assertIsNone(mono["target"])
        self.assertEqual(["https://github.com/acme/mono/tree/main/pkg"], mono["targets"])
        self.assertEqual("https://github.com/acme/api", next(r for r in rows if r["repo"] == "acme/api")["target"])

    def test_arkadiyt_paused_program_is_paused(self):
        rows = self.arkadiyt([{**self.H1_PROGRAM, "submission_state": "paused"}], {"acme/mono": ("main", {"main"}, True)})
        self.assertTrue(rows and all(r["status"] == "paused" for r in rows))

    def test_arkadiyt_no_paying_rows_raises_rather_than_wiping(self):
        # Nothing paying, or a renamed field that reads as nothing paying, is a
        # miss: returning zero rows would make the merge drop every row.
        with self.assertRaises(RuntimeError):
            self.arkadiyt([{**self.H1_PROGRAM, "offers_bounties": False}])
        renamed = {k: v for k, v in self.H1_PROGRAM.items() if k != "offers_bounties"}
        renamed["offers_bounty"] = True
        with self.assertRaises(RuntimeError):
            self.arkadiyt([renamed])

    def test_arkadiyt_keeps_typed_scopes_with_spaces_in_their_name(self):
        prog = {**self.H1_PROGRAM, "targets": {"in_scope": [
            {"asset_identifier": "WordPress Core", "asset_type": "SOURCE_CODE", "eligible_for_bounty": True},
            {"asset_identifier": "Spotify SDK", "asset_type": "DOWNLOADABLE_EXECUTABLES", "eligible_for_bounty": True},
            {"asset_identifier": "Primary Assets", "asset_type": "OTHER", "eligible_for_bounty": True},
        ]}}
        targets = [x for r in self.arkadiyt([prog]) for x in (r.get("targets") or [])]
        self.assertIn("WordPress Core", targets)
        self.assertIn("Spotify SDK", targets)
        self.assertNotIn("Primary Assets", targets)

    def test_arkadiyt_program_with_only_freeform_scopes_keeps_a_fallback_row(self):
        # Tor's only paying scope is OTHER "Tor Browser": the label is dropped, but
        # the paying program stays in the queue as one program-level row, like immunefi().
        prog = {**self.H1_PROGRAM, "name": "Tor", "handle": "torproject", "targets": {"in_scope": [
            {"asset_identifier": "Tor Browser", "asset_type": "OTHER", "eligible_for_bounty": True},
            {"asset_identifier": "Other Assets", "asset_type": "OTHER", "eligible_for_bounty": True},
        ]}}
        rows = self.arkadiyt([prog])
        self.assertEqual(1, len(rows))
        row = rows[0]
        self.assertEqual(("Tor", None, None, "other"), (row["program"], row["repo"], row["target"], row["scope_type"]))
        self.assertNotIn("targets", row)

    def test_arkadiyt_fallback_row_needs_a_paying_program_with_a_named_asset(self):
        freeform = {"targets": {"in_scope": [{"asset_identifier": "Tor Browser", "asset_type": "OTHER", "eligible_for_bounty": True}]}}
        # A non-paying program gets no fallback row.
        with self.assertRaises(RuntimeError):
            self.arkadiyt([{**self.H1_PROGRAM, **freeform, "offers_bounties": False}])
        # A renamed eligible_for_bounty or asset_identifier leaves no named paying
        # asset, so the dump still yields zero rows and raises instead of wiping.
        renamed_eligible = {"targets": {"in_scope": [{"asset_identifier": "Tor Browser", "asset_type": "OTHER", "eligible": True}]}}
        renamed_identifier = {"targets": {"in_scope": [{"identifier": "Tor Browser", "asset_type": "OTHER", "eligible_for_bounty": True}]}}
        for prog in (renamed_eligible, renamed_identifier):
            with self.assertRaises(RuntimeError):
                self.arkadiyt([{**self.H1_PROGRAM, **prog}])

    def test_arkadiyt_failed_fetch_raises_so_main_records_a_miss(self):
        old = collect.get_json
        def boom(_):
            raise RuntimeError("feed down")
        collect.get_json = boom
        try:
            with self.assertRaises(RuntimeError):
                collect.arkadiyt()
        finally:
            collect.get_json = old

    def test_arkadiyt_non_list_or_empty_payload_raises_rather_than_wiping(self):
        # A 200 with an odd shape or an empty list must raise so main() records a
        # miss and the merge keeps existing rows, instead of returning zero rows.
        for bad in ([], {"programs": []}, {}, None):
            with self.assertRaises(RuntimeError):
                self.arkadiyt(bad)

    def test_arkadiyt_skips_freeform_labels_but_keeps_locators(self):
        prog = {**self.H1_PROGRAM, "targets": {"in_scope": [
            {"asset_identifier": "Any host or property owned by Acme", "asset_type": "OTHER", "eligible_for_bounty": True},
            {"asset_identifier": "Primary Assets", "asset_type": "OTHER", "eligible_for_bounty": True},
            {"asset_identifier": "com.acme.app", "asset_type": "GOOGLE_PLAY_APP_ID", "eligible_for_bounty": True},
            {"asset_identifier": "*.acme.com", "asset_type": "WILDCARD", "eligible_for_bounty": True},
        ]}}
        rows = self.arkadiyt([prog])
        targets = [x for r in rows for x in (r.get("targets") or [])]
        self.assertIn("com.acme.app", targets)
        self.assertIn("*.acme.com", targets)
        self.assertNotIn("Any host or property owned by Acme", targets)
        self.assertNotIn("Primary Assets", targets)

    def test_arkadiyt_maps_api_assets_to_api_and_app_ids_to_mobile(self):
        prog = {**self.H1_PROGRAM, "targets": {"in_scope": [
            {"asset_identifier": "api.acme.com", "asset_type": "API", "eligible_for_bounty": True},
            {"asset_identifier": "https://acme.com", "asset_type": "URL", "eligible_for_bounty": True},
            {"asset_identifier": "com.acme.app", "asset_type": "GOOGLE_PLAY_APP_ID", "eligible_for_bounty": True},
            {"asset_identifier": "1234567890", "asset_type": "APPLE_STORE_APP_ID", "eligible_for_bounty": True},
            {"asset_identifier": "https://testflight.apple.com/join/abc", "asset_type": "TESTFLIGHT", "eligible_for_bounty": True},
            {"asset_identifier": "9NBLGGH4NNS1", "asset_type": "WINDOWS_APP_STORE_APP_ID", "eligible_for_bounty": True},
            {"asset_identifier": "Acme Android APK", "asset_type": "OTHER_APK", "eligible_for_bounty": True},
            {"asset_identifier": "Acme iOS IPA", "asset_type": "OTHER_IPA", "eligible_for_bounty": True},
            {"asset_identifier": "Acme Router", "asset_type": "HARDWARE", "eligible_for_bounty": True},
        ]}}
        rows = {r["scope_type"]: r for r in self.arkadiyt([prog])}
        self.assertEqual({"api", "web", "mobile", "other"}, set(rows))
        self.assertEqual(["api.acme.com"], rows["api"]["targets"])
        self.assertEqual(["https://acme.com"], rows["web"]["targets"])
        self.assertEqual(
            ["1234567890", "9NBLGGH4NNS1", "Acme Android APK", "Acme iOS IPA", "com.acme.app", "https://testflight.apple.com/join/abc"],
            rows["mobile"]["targets"],
        )
        self.assertEqual(["Acme Router"], rows["other"]["targets"])
        self.assertTrue(all(r["repo"] is None for r in rows.values()))

    def test_arkadiyt_scope_types_are_ones_the_queue_accepts(self):
        # Every type the collector emits must pass opportunity_queue.normalize, or the merge rejects the row.
        prog = {**self.H1_PROGRAM, "targets": {"in_scope": self.H1_PROGRAM["targets"]["in_scope"] + [
            {"asset_identifier": "api.acme.com", "asset_type": "API", "eligible_for_bounty": True},
            {"asset_identifier": "com.acme.app", "asset_type": "GOOGLE_PLAY_APP_ID", "eligible_for_bounty": True},
        ]}}
        rows = self.arkadiyt([prog], {"acme/mono": ("main", {"main"}, True)})
        self.assertTrue({"api", "mobile"} <= {r["scope_type"] for r in rows})
        for row in rows:
            self.assertEqual(row["scope_type"], opportunity_queue.normalize(row)["scope_type"])


FIXTURES = Path(__file__).resolve().parent / "fixtures"
HP_LISTING = (FIXTURES / "hackenproof_programs_page1.html").read_text()
HP_DETAIL = (FIXTURES / "hackenproof_program_detail.html").read_text()


class HackenProofTest(unittest.TestCase):
    """The pages are HackenProof's own; nothing here touches the network or sleeps."""

    def setUp(self):
        self.old = collect.fetch_text, collect.time.sleep, collect.remote_refs, collect.hackenproof_listing
        self.sleeps = []
        self.requests = []
        collect.time.sleep = self.sleeps.append
        collect.remote_refs = lambda repo: ("main", {"main", "@staking/contracts-v1.0.1-dev.854"}, True)
        # The fixture is page 1 of 33; the sweep tests below present it as the whole listing.
        real = self.old[3]
        self.one_page = lambda page: (lambda r: (r[0], len(r[0]), None))(real(page))

    def tearDown(self):
        collect.fetch_text, collect.time.sleep, collect.remote_refs, collect.hackenproof_listing = self.old

    def serve(self, listing=HP_LISTING, detail=HP_DETAIL):
        def fetch(url):
            self.requests.append(url)
            return listing if url.endswith("/programs") or "?page=" in url else detail
        collect.fetch_text = fetch

    def test_listing_decodes_programs_total_and_next_page(self):
        programs, total, nxt = collect.hackenproof_listing(HP_LISTING)
        self.assertEqual((10, 325, 2), (len(programs), total, nxt))
        self.assertEqual("zmo-exchange", programs[0]["slug"])
        self.assertEqual("$250,000", next(p for p in programs if p["slug"] == "starknet-web-and-sc")["reward"])

    def test_a_listing_without_programs_raises(self):
        page = '<script type="application/json" id="__NUXT_DATA__">[{"a":1},"x"]</script>'
        with self.assertRaisesRegex(RuntimeError, "changed shape"):
            collect.hackenproof_listing(page)

    def test_a_program_record_missing_its_reward_raises(self):
        page = HP_LISTING.replace('"reward"', '"rewardX"')
        with self.assertRaisesRegex(RuntimeError, "changed shape"):
            collect.hackenproof_listing(page)

    def test_a_page_with_no_payload_raises(self):
        with self.assertRaisesRegex(RuntimeError, "no __NUXT_DATA__"):
            collect.hackenproof_listing("<html>blocked</html>")

    def test_scope_payload_rows_are_read_in_position_order(self):
        assets = collect.hackenproof_assets(HP_DETAIL)
        self.assertEqual(4, len(assets))
        self.assertEqual((
            "https://github.com/starkware-libs/starknet-staking/blob/%40staking/contracts-v1.0.1-dev.854/workspace/RewardSupplier.sol",
            "Smart Contract"), assets[0])
        self.assertEqual(("https://app.example.com", "Web"), assets[2])
        self.assertEqual(("com.example.app", "Mobile"), assets[3])

    def test_out_of_scope_and_blank_target_rows_are_excluded(self):
        assets = collect.hackenproof_assets(HP_DETAIL)
        targets = [t for t, _ in assets]
        self.assertNotIn("https://github.com/starkware-libs/excluded", targets)
        self.assertNotIn("", targets)

    def test_a_program_page_with_no_payload_raises(self):
        with self.assertRaisesRegex(RuntimeError, "no __NUXT_DATA__"):
            collect.hackenproof_assets("<html><a href='https://github.com/o/r'>x</a></html>")

    def test_a_program_page_whose_payload_lists_no_asset_is_empty(self):
        page = '<script type="application/json" id="__NUXT_DATA__">[[]]</script>'
        self.assertEqual([], collect.hackenproof_assets(page))

    def test_rows_carry_status_reward_and_payout_note(self):
        self.serve()
        collect.hackenproof_listing = self.one_page
        rows = collect.hackenproof(details=0)
        by = {r["program"]: r for r in rows}
        self.assertEqual(10, len(rows))
        self.assertTrue(all(r["platform"] == "hackenproof" and r["scope_type"] == "other" and r["repo"] is None for r in rows))
        self.assertEqual(250000, by["Starknet Web & SC"]["reward_ceiling"])
        self.assertEqual("active", by["Starknet Web & SC"]["status"])
        self.assertEqual("active", by["Starknet Blockchain/DLT"]["status"])
        self.assertIn("reward_paid_usd=11000", by["Starknet Blockchain/DLT"]["notes"])
        self.assertEqual("https://hackenproof.com/programs/starknet-web-and-sc", by["Starknet Web & SC"]["program_url"])
        self.assertEqual(["https://hackenproof.com/programs"], self.requests)

    def test_completed_activity_status_is_closed_whatever_the_date_math_says(self):
        self.serve()
        collect.hackenproof_listing = lambda page: ([{
            "slug": "finished-prog", "name": "Finished Prog", "state": "published",
            "reward": "$1,000", "rewardPaid": None, "isAudit": False, "isUnending": False,
            "activityStatus": {"name": "Completed", "downtime": None},
            "startDate": "01 Jan 2020", "endDate": "01 Jan 2099",
        }], 1, None)
        rows = collect.hackenproof(details=0)
        self.assertEqual("closed", rows[0]["status"])

    def test_the_richest_live_programs_get_their_scope(self):
        self.serve()
        collect.hackenproof_listing = self.one_page
        rows = collect.hackenproof(details=1)
        self.assertEqual(
            ["https://hackenproof.com/programs", "https://hackenproof.com/programs/starknet-web-and-sc"], self.requests)
        scoped = [r for r in rows if r["program"] == "Starknet Web & SC"]
        self.assertEqual({"repo", "smart_contract", "web", "other"}, {r["scope_type"] for r in scoped})
        repo = next(r for r in scoped if r["scope_type"] == "repo")
        self.assertEqual(("starkware-libs/starknet-staking", "@staking/contracts-v1.0.1-dev.854"), (repo["repo"], repo["ref"]))
        self.assertIsNone(repo["target"])  # only the listed paths are in scope, not the whole repository
        self.assertTrue(all(u.startswith("https://github.com/starkware-libs/") for r in scoped if r["repo"] for u in r["targets"]))
        # the copy button's text and the display label are never part of a target, and a
        # pinned file keeps its exact path
        self.assertTrue(all(" " not in u for r in scoped for u in r["targets"]))
        contract = next(r for r in scoped if r["scope_type"] == "smart_contract")
        self.assertEqual(
            ["https://github.com/starkware-libs/starknet-staking/blob/%40staking/contracts-v1.0.1-dev.854/workspace/RewardSupplier.sol"],
            contract["targets"])
        web = next(r for r in scoped if r["scope_type"] == "web")
        self.assertEqual("https://app.example.com", web["target"])
        self.assertNotIn("scope=unresolved", repo["notes"])
        self.assertIn("scope=unresolved", next(r for r in rows if r["program"] == "ZMO Exchange")["notes"])

    def test_the_sweep_is_paced(self):
        self.serve()
        collect.hackenproof_listing = self.one_page
        collect.hackenproof(details=2)
        self.assertEqual([collect.HACKENPROOF_PAUSE], self.sleeps)  # one pause between the two scope pages

    def test_a_listing_that_ends_short_is_a_miss_not_a_partial_ok(self):
        self.serve()
        real = self.old[3]
        collect.hackenproof_listing = lambda page: (real(page)[0], 325, None)
        with self.assertRaisesRegex(RuntimeError, "10 of 325"):
            collect.hackenproof(details=0)

    def test_a_failed_scope_page_is_a_miss_not_a_partial_ok(self):
        def fetch(url):
            if url.endswith("/programs"):
                return HP_LISTING
            raise RuntimeError("HTTP 429 from " + url)
        collect.fetch_text = fetch
        collect.hackenproof_listing = self.one_page
        with self.assertRaisesRegex(RuntimeError, "429"):
            collect.hackenproof(details=1)

    def test_an_empty_listing_is_a_miss(self):
        self.serve(listing='<script type="application/json" id="__NUXT_DATA__">[{"programs":1,"total_items":2,"next_page":3},[],0,null]</script>')
        with self.assertRaisesRegex(RuntimeError, "no programs"):
            collect.hackenproof(details=0)

    def test_pages_are_followed_with_a_pause_until_the_last(self):
        real = self.old[3]
        calls = []

        def listing(page):
            calls.append(page)
            return real(HP_LISTING)[0], 20, (2 if len(calls) == 1 else None)
        collect.hackenproof_listing = listing
        collect.fetch_text = lambda url: (self.requests.append(url) or HP_LISTING)
        rows = collect.hackenproof(details=0)
        self.assertEqual(20, len(rows))
        self.assertEqual(["https://hackenproof.com/programs", "https://hackenproof.com/programs?page=2"], self.requests)
        self.assertEqual([collect.HACKENPROOF_PAUSE], self.sleeps)

    def test_rows_are_accepted_by_the_queue(self):
        self.serve()
        collect.hackenproof_listing = self.one_page
        rows = collect.hackenproof(details=1)
        normalized = [opportunity_queue.normalize(row, "2026-10-20T00:00:00Z") for row in rows]
        self.assertEqual(len(rows), len(normalized))
        self.assertIn("repo", {r["scope_type"] for r in normalized})


class FetchTextTest(unittest.TestCase):
    def setUp(self):
        self.old = collect.urllib.request.urlopen, collect.time.sleep
        self.sleeps = []
        collect.time.sleep = self.sleeps.append

    def tearDown(self):
        collect.urllib.request.urlopen, collect.time.sleep = self.old

    def throttle(self, retry_after, then_ok):
        import io
        import urllib.error
        state = {"n": 0}

        class Ok:
            status = 200

            def __enter__(self):
                return self

            def __exit__(self, *a):
                return False

            def read(self):
                return b"<html>ok</html>"

        def urlopen(request, timeout=0):
            state["n"] += 1
            if then_ok and state["n"] > 1:
                return Ok()
            headers = {"Retry-After": retry_after} if retry_after is not None else {}
            raise urllib.error.HTTPError(request.full_url, 429, "Too Many Requests", headers, io.BytesIO(b""))
        collect.urllib.request.urlopen = urlopen
        return state

    def test_a_429_is_waited_out_for_the_time_the_server_names(self):
        state = self.throttle("7", then_ok=True)
        self.assertEqual("<html>ok</html>", collect.fetch_text("https://example.test/x"))
        self.assertEqual(([7], 2), (self.sleeps, state["n"]))

    def test_a_missing_or_huge_retry_after_is_bounded(self):
        self.throttle(None, then_ok=True)
        collect.fetch_text("https://example.test/x")
        self.throttle("99999", then_ok=True)
        collect.fetch_text("https://example.test/x")
        self.assertEqual([collect.RETRY_AFTER_DEFAULT, collect.RETRY_AFTER_MAX], self.sleeps)

    def test_a_server_that_keeps_throttling_ends_in_an_error_after_three_tries(self):
        state = self.throttle("1", then_ok=False)
        with self.assertRaisesRegex(RuntimeError, "HTTP 429"):
            collect.fetch_text("https://example.test/x")
        self.assertEqual(collect.ATTEMPTS, state["n"])


SALE = "GWvQinGBRa7ZUzhXY23MrLjdsx3KfRGxH8yXURBwrz1R"
VEST = "sxzuA7TuRvjVbrXkJUgrYq2hfjVf3RFd8WFaSxt2rYm"
BURN = "B2RFzpckwjtHXHMrPMKarg6Cj6xkSdT6mru4gJiJE87L"
NOW = dt.datetime(2026, 10, 27, tzinfo=dt.timezone.utc)


def row(**kw):
    base = {"platform": "hackerone", "program": "1win", "scope_type": "smart_contract", "repo": None, "notes": [],
            "targets": [f"https://solscan.io/account/{a}" for a in (SALE, VEST, BURN)]}
    base.update(kw)
    return base


def fake(table):
    calls = []

    def lookup(address):
        calls.append(address)
        if isinstance(table.get(address), Exception):
            raise table[address]
        return table.get(address, [])
    lookup.calls = calls
    return lookup


GOOD = "1win-token/1win-token-solana-programs"
AGG = "someone/h1_assets"


class ResolveContractSourcesTest(unittest.TestCase):
    def run_resolve(self, rows, table, **kw):
        look = fake(table)
        kw.setdefault("pause", 0)
        stats = collect.resolve_contract_sources(rows, lookup=look, now=NOW, **kw)
        return stats, look

    def test_onchain_addresses_reads_solscan_and_evm(self):
        got = collect.onchain_addresses([f"https://solscan.io/account/{SALE}", "https://etherscan.io/address/0xAbC0000000000000000000000000000000000001", "https://1win.com"])
        self.assertEqual(got, [SALE, "0xabc0000000000000000000000000000000000001"])

    def test_resolves_the_repo_that_declares_the_addresses(self):
        table = {a: [(GOOD, "Anchor.toml"), (AGG, "src/SMART_CONTRACT.txt")] for a in (SALE, VEST, BURN)}
        rows = [row()]
        stats, _ = self.run_resolve(rows, table)
        self.assertEqual(rows[0]["repo"], GOOD)
        self.assertEqual(stats["resolved"], 1)
        self.assertTrue(any("3/3 addresses" in n for n in rows[0]["notes"]))
        self.assertTrue(any(n.startswith("policy:") for n in rows[0]["notes"]))

    def test_an_aggregators_text_list_never_wins(self):
        table = {a: [(AGG, "src/SMART_CONTRACT.txt")] for a in (SALE, VEST, BURN)}
        rows = [row()]
        stats, _ = self.run_resolve(rows, table)
        self.assertIsNone(rows[0]["repo"])
        self.assertEqual(stats["unresolved"], 1)

    def test_a_tie_between_repos_leaves_the_row_alone(self):
        table = {SALE: [("a/one", "lib.rs")], VEST: [("b/two", "lib.rs")]}
        rows = [row(targets=[f"https://solscan.io/account/{SALE}", f"https://solscan.io/account/{VEST}"])]
        self.run_resolve(rows, table)
        self.assertIsNone(rows[0]["repo"])

    def test_the_repo_matching_more_addresses_wins(self):
        table = {SALE: [("a/one", "lib.rs"), ("b/two", "lib.rs")], VEST: [("a/one", "lib.rs")]}
        rows = [row(targets=[f"https://solscan.io/account/{SALE}", f"https://solscan.io/account/{VEST}"])]
        self.run_resolve(rows, table)
        self.assertEqual(rows[0]["repo"], "a/one")

    def test_a_single_mention_among_many_addresses_is_not_the_source(self):
        many = [f"https://solscan.io/account/{a}" for a in (SALE, VEST, BURN, "A" * 43)]
        rows = [row(targets=many)]
        self.run_resolve(rows, {SALE: [("stranger/fork", "lib.rs")]})
        self.assertIsNone(rows[0]["repo"])

    def test_a_failed_lookup_leaves_the_row_and_is_not_cached(self):
        cache = {}
        table = {a: RuntimeError("rate limited") for a in (SALE, VEST, BURN)}
        rows = [row()]
        stats, _ = self.run_resolve(rows, table, cache=cache)
        self.assertIsNone(rows[0]["repo"])
        self.assertEqual((stats["failed"], cache), (3, {}))

    def test_fresh_cache_skips_the_network_and_stale_cache_does_not(self):
        fresh = {a: {"checked": "2026-10-26T00:00:00Z", "hits": [[GOOD, "Anchor.toml"]]} for a in (SALE, VEST, BURN)}
        rows = [row()]
        stats, look = self.run_resolve(rows, {}, cache=fresh)
        self.assertEqual((rows[0]["repo"], look.calls, stats["cached"]), (GOOD, [], 3))
        stale = {a: {"checked": "2026-09-01T00:00:00Z", "hits": [[GOOD, "Anchor.toml"]]} for a in (SALE, VEST, BURN)}
        rows = [row()]
        _, look = self.run_resolve(rows, {}, cache=stale)
        self.assertEqual(len(look.calls), 3)
        self.assertIsNone(rows[0]["repo"])

    def test_lookup_limit_is_enforced(self):
        rows = [row()]
        _, look = self.run_resolve(rows, {}, limit=2)
        self.assertEqual(len(look.calls), 2)

    def test_only_contract_only_hackerone_rows_are_touched(self):
        table = {a: [(GOOD, "Anchor.toml")] for a in (SALE, VEST, BURN)}
        rows = [row(platform="immunefi"), row(scope_type="web"), row(repo="x/y")]
        stats, look = self.run_resolve(rows, table)
        self.assertEqual((look.calls, [r["repo"] for r in rows]), ([], [None, None, "x/y"]))



class ResolveGuardsTest(unittest.TestCase):
    def two_address_row(self):
        return row(targets=[f"https://solscan.io/account/{SALE}", f"https://solscan.io/account/{VEST}"])

    def test_one_hit_of_two_addresses_is_only_a_mention(self):
        rows = [self.two_address_row()]
        collect.resolve_contract_sources(rows, lookup=fake({SALE: [(GOOD, "Anchor.toml")]}), now=NOW, pause=0)
        self.assertIsNone(rows[0]["repo"])

    def test_two_hits_of_two_addresses_resolve(self):
        rows = [self.two_address_row()]
        table = {SALE: [(GOOD, "Anchor.toml")], VEST: [(GOOD, "Anchor.toml")]}
        collect.resolve_contract_sources(rows, lookup=fake(table), now=NOW, pause=0)
        self.assertEqual(rows[0]["repo"], GOOD)

    def test_no_token_skips_code_search_and_writes_no_cache(self):
        cache = os.path.join(tempfile.mkdtemp(), "bounty-radar", "source-map.json")
        with mock.patch.dict(os.environ, {"GH_TOKEN": "", "GITHUB_TOKEN": ""}), \
                mock.patch.object(collect, "search_code", side_effect=AssertionError("searched without a token")):
            detail = collect.resolve_into_cache([row()], Path(cache))
        self.assertIn("skipped: no GitHub token", detail)
        self.assertFalse(os.path.exists(cache))

    def test_a_failing_resolution_is_reported_not_raised(self):
        with mock.patch.dict(os.environ, {"GH_TOKEN": "t"}), \
                mock.patch.object(collect, "resolve_contract_sources", side_effect=KeyError("entry")):
            detail = collect.resolve_into_cache([row()], Path(tempfile.mkdtemp()) / "source-map.json")
        self.assertIn("source resolution failed", detail)


class CarryHeldRepoTest(unittest.TestCase):
    def test_an_unresolved_row_keeps_the_prior_repo_so_its_id_is_stable(self):
        rows = [row()]
        held = {collect.held_key(rows[0]): "owner/held"}
        look = fake({SALE: RuntimeError("rate limited")})
        stats = collect.resolve_contract_sources(rows, lookup=look, now=NOW, pause=0, held=held)
        self.assertEqual(rows[0]["repo"], "owner/held")
        self.assertEqual(stats["carried"], 1)
        self.assertEqual(stats["unresolved"], 0)

    def test_a_carried_row_gets_the_same_policy_note_as_a_resolved_one(self):
        rows = [row()]
        held = {collect.held_key(rows[0]): "owner/held"}
        collect.resolve_contract_sources(rows, lookup=fake({SALE: RuntimeError("rate limited")}), now=NOW, pause=0, held=held)
        notes = rows[0]["notes"]
        self.assertTrue(any(n.startswith("policy:") and "not named by the program" in n for n in notes), notes)
        self.assertTrue(any(n.startswith("source=carried") for n in notes), notes)

    def test_a_clean_no_match_lookup_drops_the_carried_repo(self):
        rows = [row()]
        held = {collect.held_key(rows[0]): "owner/stale"}
        stats = collect.resolve_contract_sources(rows, lookup=fake({}), now=NOW, pause=0, held=held)
        self.assertIsNone(rows[0]["repo"])
        self.assertEqual(stats["unresolved"], 1)
        self.assertEqual(stats["carried"], 0)

    def test_a_capped_lookup_still_carries(self):
        rows = [row()]
        held = {collect.held_key(rows[0]): "owner/held"}
        collect.resolve_contract_sources(rows, lookup=fake({}), now=NOW, pause=0, held=held, limit=0)
        self.assertEqual(rows[0]["repo"], "owner/held")

    def test_without_a_held_repo_an_unresolved_row_stays_null(self):
        rows = [row()]
        stats = collect.resolve_contract_sources(rows, lookup=fake({}), now=NOW, pause=0)
        self.assertIsNone(rows[0]["repo"])
        self.assertEqual(stats["unresolved"], 1)


class HeldRepoKeyTest(unittest.TestCase):
    """held_repos reads the prior queue; only a repo this skill resolved is carried."""

    def queue(self, rows):
        path = Path(tempfile.mkdtemp()) / "queue.json"
        path.write_text(json.dumps({"opportunities": rows}))
        return path

    def test_a_named_github_row_is_never_taken_by_a_contract_only_row(self):
        program = "https://hackerone.com/1win"
        named = {"platform": "hackerone", "program": "1win", "program_url": program, "scope_type": "smart_contract",
                 "repo": "1win/named-repo", "target": "", "notes": ["source=arkadiyt"]}
        contract = row(program_url=program, target="")
        held = collect.held_repos(self.queue([named]))
        self.assertNotIn(collect.held_key(contract), held)
        collect.resolve_contract_sources([contract], lookup=fake({SALE: RuntimeError("x")}), now=NOW, pause=0, held=held)
        self.assertIsNone(contract["repo"], "the named row's repo leaked onto the contract-only row")

    def test_a_repo_this_skill_resolved_is_held_for_its_own_row(self):
        program = "https://hackerone.com/1win"
        resolved = row(program_url=program, target="", repo=GOOD,
                       notes=["source=resolved via code search: 3/3 addresses in " + GOOD])
        contract = row(program_url=program, target="")
        held = collect.held_repos(self.queue([resolved]))
        self.assertEqual(held.get(collect.held_key(contract)), GOOD)

    def test_a_carried_row_stays_held_through_a_second_failed_lookup(self):
        program = "https://hackerone.com/1win"
        first = row(program_url=program, target="")
        held = {collect.held_key(first): GOOD}
        collect.resolve_contract_sources([first], lookup=fake({SALE: RuntimeError("x")}), now=NOW, pause=0, held=held)
        held = collect.held_repos(self.queue([first]))
        again = row(program_url=program, target="")
        collect.resolve_contract_sources([again], lookup=fake({SALE: RuntimeError("x")}), now=NOW, pause=0, held=held)
        self.assertEqual(again["repo"], GOOD, "a second failed lookup dropped the carried repo, so the id flips")

    def test_a_queue_that_is_a_json_list_is_ignored(self):
        path = Path(tempfile.mkdtemp()) / "queue.json"
        path.write_text("[1, 2]")
        self.assertEqual(collect.held_repos(path), {})


class ResolveIntoCacheMainTest(unittest.TestCase):
    def test_source_map_sets_detail_and_status_ok(self):
        with tempfile.TemporaryDirectory() as d, mock.patch.dict(os.environ, {"GH_TOKEN": "t"}), \
                mock.patch.object(collect, "search_code", return_value=[]), \
                mock.patch.object(collect.time, "sleep", lambda *a: None):
            cache = Path(d) / "bounty-radar" / "source-map.json"
            detail = collect.resolve_into_cache([row()], cache, None)
            self.assertIn("source resolution", detail)
            self.assertTrue(cache.exists())

    def test_an_unexpected_error_in_resolution_does_not_abort_the_sweep(self):
        import http.client
        with tempfile.TemporaryDirectory() as d, mock.patch.dict(os.environ, {"GH_TOKEN": "t"}), \
                mock.patch.object(collect, "arkadiyt", return_value=[row()]), \
                mock.patch.object(collect, "search_code", side_effect=http.client.IncompleteRead(b"")), \
                mock.patch.object(collect.time, "sleep", lambda *a: None):
            out = Path(d) / "out.json"
            queue = Path(d) / "queue.json"
            queue.write_text("[]")
            argv = ["collect.py", "arkadiyt", "--output", str(out), "--queue", str(queue), "--source-map", str(Path(d) / "map.json")]
            with mock.patch.object(sys, "argv", argv):
                code = collect.main()
            payload = json.loads(out.read_text())
        self.assertEqual(code, 0)
        self.assertEqual(payload["status"], "ok")
        self.assertEqual(len(payload["opportunities"]), 1)

    def test_a_row_resolved_this_sweep_gets_a_freshness_reading(self):
        contract = row(program_url="https://hackerone.com/1win", target="", scope_type="smart_contract")
        contract["targets"] = [f"https://solscan.io/account/{a}" for a in (SALE, VEST, BURN)]
        hits = {a: [(GOOD, "Anchor.toml")] for a in (SALE, VEST, BURN)}
        with tempfile.TemporaryDirectory() as d, mock.patch.dict(os.environ, {"GH_TOKEN": "t"}), \
                mock.patch.object(collect, "arkadiyt", return_value=[contract]), \
                mock.patch.object(collect, "search_code", side_effect=lambda a: hits[a]), \
                mock.patch.object(collect, "repo_freshness", side_effect=lambda r: {"pushed_at": "2026-10-30T00:00:00Z", "archived": False} if r == GOOD else None), \
                mock.patch.object(collect.time, "sleep", lambda *a: None):
            out = Path(d) / "out.json"
            argv = ["collect.py", "arkadiyt", "--output", str(out), "--source-map", str(Path(d) / "map.json"), "--freshness"]
            with mock.patch.object(sys, "argv", argv):
                code = collect.main()
            payload = json.loads(out.read_text())
        self.assertEqual(code, 0)
        rows = payload["opportunities"]
        self.assertEqual(rows[0]["repo"], GOOD)
        self.assertEqual([e["repo"] for e in rows[0]["code_repos"]], [GOOD])
        self.assertEqual(rows[0]["code_repos"][0]["status"], "resolved")

    def test_a_resolution_that_raises_anything_is_reported_in_detail(self):
        with mock.patch.dict(os.environ, {"GH_TOKEN": "t"}), \
                mock.patch.object(collect, "resolve_contract_sources", side_effect=AttributeError("x")):
            detail = collect.resolve_into_cache([row()], Path(tempfile.mkdtemp()) / "source-map.json")
        self.assertIn("source resolution failed", detail)


# What `gh api repos/<repo>` would report, so the tests never call GitHub.
PUSHES = {
    "owner/node": {"pushed_at": "2026-10-20T09:00:00Z", "archived": False},
    "owner/old": {"pushed_at": "2025-06-01T00:00:00Z", "archived": True},
}
PROGRAM = "https://immunefi.com/bug-bounty/p/"
OTHER_PROGRAM = "https://immunefi.com/bug-bounty/q/"


class FreshnessTest(unittest.TestCase):
    def setUp(self):
        self.old = collect.repo_freshness, collect.CACHED_REPOS.copy()
        collect.repo_freshness = PUSHES.get
        self.rows = [
            {"program_url": PROGRAM, "repo": "owner/node", "scope_type": "repo"},
            {"program_url": PROGRAM, "repo": "owner/gone", "scope_type": "repo"},
            {"program_url": PROGRAM, "repo": None, "scope_type": "web"},
            {"program_url": OTHER_PROGRAM, "repo": None, "scope_type": "other"},
        ]

    def tearDown(self):
        collect.repo_freshness = self.old[0]
        collect.CACHED_REPOS.clear()
        collect.CACHED_REPOS.update(self.old[1])

    def test_every_row_of_a_program_carries_each_in_scope_repo_reading(self):
        out = collect.code_freshness(self.rows)
        self.assertEqual([
            {"repo": "owner/gone", "status": "not resolved", "pushed_at": None, "archived": None},
            {"repo": "owner/node", "status": "resolved", "pushed_at": "2026-10-20T09:00:00Z", "archived": False},
        ], out[0]["code_repos"])
        self.assertEqual(out[0]["code_repos"], out[2]["code_repos"])
        self.assertEqual([], out[3]["code_repos"])

    def test_unreadable_repo_falls_back_to_the_queues_last_reading(self):
        queue = {"opportunities": [{"code_repos": [
            {"repo": "owner/gone", "status": "resolved", "pushed_at": "2026-01-02T00:00:00Z", "archived": False},
            {"repo": "x/y", "status": "not resolved", "pushed_at": None, "archived": None},
        ]}]}
        self.assertEqual({"owner/gone": {"pushed_at": "2026-01-02T00:00:00Z", "archived": False}}, collect.cached_freshness(queue))
        collect.CACHED_REPOS.update(collect.cached_freshness(queue))
        collect.repo_freshness = lambda repo: None
        entry = collect.code_freshness(self.rows)[0]["code_repos"][0]
        self.assertEqual(("owner/gone", "resolved", "2026-01-02T00:00:00Z"), (entry["repo"], entry["status"], entry["pushed_at"]))

    def test_a_gone_repo_overrides_a_cached_reading(self):
        # gh now says the repo is gone; the stale cached reading must not win.
        collect.CACHED_REPOS.update({"owner/node": {"pushed_at": "2026-01-02T00:00:00Z", "archived": False}})
        collect.repo_freshness = lambda repo: collect.GONE if repo == "owner/node" else None
        entry = next(e for e in collect.code_freshness(self.rows)[0]["code_repos"] if e["repo"] == "owner/node")
        self.assertEqual(("not resolved", None), (entry["status"], entry["pushed_at"]))

    def test_freshness_report_counts_live_cached_and_not_resolved(self):
        collect.CACHED_REPOS.update({"owner/gone": {"pushed_at": "2026-01-02T00:00:00Z", "archived": False}})
        collect.repo_freshness = lambda repo: PUSHES.get(repo) if repo == "owner/node" else None
        err = io.StringIO()
        with contextlib.redirect_stderr(err):
            collect.code_freshness(self.rows)
        self.assertIn("freshness: 1 live, 1 cached, 0 not resolved", err.getvalue())

    def test_repo_freshness_reads_gh_api_and_fails_closed(self):
        old_run = subprocess.run
        calls = []

        def answer(stdout=None, error=None):
            def run(args, **kwargs):
                calls.append(args)
                if error:
                    raise error
                return subprocess.CompletedProcess(args, 0, stdout=stdout, stderr="")
            return run

        try:
            real_freshness = self.old[0]
            subprocess.run = answer(stdout='{"pushed_at": "2026-10-20T09:00:00Z", "archived": false}')
            self.assertEqual(PUSHES["owner/node"], real_freshness("owner/node"))
            self.assertEqual(["gh", "api", "repos/owner/node", "--jq", "{pushed_at: .pushed_at, archived: .archived}"], calls[0])
            subprocess.run = answer(error=subprocess.CalledProcessError(1, "gh"))
            self.assertIsNone(real_freshness("owner/node"))
            for bad in ('[]', '{"pushed_at": null, "archived": false}', '{"pushed_at": "2026-10-20", "archived": "no"}'):
                subprocess.run = answer(stdout=bad)
                self.assertIsNone(real_freshness("owner/node"), bad)
        finally:
            subprocess.run = old_run


class RepoFreshnessNameTest(unittest.TestCase):
    def test_names_that_are_not_owner_and_name_never_reach_gh(self):
        for repo in ["owner/..", "owner/.", "../..", "owner/", "/name", "-bad/name", "owner/name/extra"]:
            with self.subTest(repo=repo), mock.patch.object(
                collect.subprocess, "run", side_effect=AssertionError("gh was called")
            ) as run:
                self.assertIsNone(collect.repo_freshness(repo))
                run.assert_not_called()


    def test_a_repository_github_says_is_gone_is_not_resolved_from_the_cache(self):
        missing = subprocess.CalledProcessError(1, "gh", stderr="gh: Not Found (HTTP 404)")
        with mock.patch.object(collect.subprocess, "run", side_effect=missing):
            self.assertIs(collect.repo_freshness("owner/gone"), collect.GONE)
        self.assertFalse(collect.readable(collect.GONE))

    def test_a_transient_failure_keeps_the_cached_reading(self):
        with mock.patch.object(collect.subprocess, "run", side_effect=subprocess.TimeoutExpired("gh", 30)):
            self.assertIsNone(collect.repo_freshness("owner/name"))

    def test_a_malformed_cached_row_is_ignored_instead_of_raising(self):
        queue = {"opportunities": [{"code_repos": [{"status": "resolved", "repo": "owner/name"}]}]}
        self.assertEqual(collect.cached_freshness(queue), {})

    def test_a_queue_that_is_a_list_reads_as_no_readings(self):
        self.assertEqual(collect.cached_freshness([1, 2]), {})


if __name__ == "__main__":
    unittest.main()
