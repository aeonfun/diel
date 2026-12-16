import datetime as dt
import re
import sys
import tempfile
import unittest
from pathlib import Path

# The helper ships inside the skill; its tests stay here so an install never copies them.
sys.path.insert(0, str(Path(__file__).resolve().parents[4] / "examples" / "security" / "skills" / "patch-rewards"))

import prp


class NewRankTest(unittest.TestCase):
    def setUp(self):
        self.dir = Path(tempfile.mkdtemp())
        self.ledger = self.dir / "memory" / "patch-rewards" / "ledger.json"
        self.state = self.ledger.parent
        self.state.mkdir(parents=True)
        prp.atomic_write(self.state / "scope.json", {"targets": [
            {"name": "libvpx", "tier": 1, "area": prp.PARSERS, "multiplier": 3},
            {"name": "Tink", "tier": 1, "area": "Other essential libraries", "multiplier": 2},
            {"name": "WordPress", "tier": 1, "area": "Popular CMS platforms", "multiplier": 2},
            {"name": "Chromium", "tier": 1, "area": "Open source foundations of Chrome and Android", "multiplier": 2},
            {"name": "ntp", "repo": "ntp-project/ntp", "tier": 1, "area": "x", "multiplier": 2},
            {"name": "busy", "repo": "o/busy", "tier": 1, "area": "x", "multiplier": 2},
            {"name": "fresh", "repo": "o/fresh", "tier": 1, "area": "x", "multiplier": 2},
        ]})
        prp.atomic_write(self.state / "projects.json", {
            "webmproject/libvpx": {"name": "libvpx", "last_hunted": "2026-10-29", "outcome": "crowded"},
            "tink-crypto/tink-cc": {"name": "Tink", "last_hunted": "2026-09-01", "outcome": "nothing_found"},
            "chromium": {"last_hunted": "2026-09-01", "outcome": "no_build"},
            "ntp-project/ntp": {"last_hunted": "2026-09-01", "outcome": "inactive"},
            "o/busy": {"last_hunted": "2026-09-01", "outcome": "inactive"},
        })
        self.queries = []

    def fake(self, query):
        self.queries.append(query)
        data = {}
        for alias, owner, name in re.findall(r'(r\d+): repository\(owner: "([^"]+)", name: "([^"]+)"\)', query):
            new = 50 if name == "busy" else 5
            data[alias] = {"pushedAt": "2026-10-28T00:00:00Z", "isArchived": False, "primaryLanguage": {"name": "C++"},
                           "defaultBranchRef": {"target": {"recent": {"totalCount": 30}, "fresh": {"totalCount": new}}}}
        for alias in re.findall(r'(c\d+): search', query):
            data[alias] = {"issueCount": 0}
            data["m" + alias[1:]] = {"issueCount": 10}
        return {"data": data}

    def rank(self, day=dt.date(2026, 10, 30)):
        old, prp.graphql = prp.graphql, self.fake
        try:
            return prp.rank(self.ledger, day, {"languages": set(), "cooldown_days": 30, "per_project": 1, "top": 10})
        finally:
            prp.graphql = old

    def test_homepage_rows_borrow_the_recorded_repo(self):
        out = self.rank()
        names = {r["name"]: r for r in out["ranked"]}
        self.assertNotIn("libvpx", names)  # hunted yesterday: cooldown, not "never hunted"
        self.assertEqual(names["Tink"]["repo"], "tink-crypto/tink-cc")
        self.assertEqual(names["Tink"]["why"]["last_outcome"], "nothing_found")
        self.assertIn('repository(owner: "tink-crypto", name: "tink-cc")', self.queries[1])
        self.assertEqual(out["excluded"]["cooldown"], 1)

    def test_dead_projects_stay_off_for_90_days(self):
        out = self.rank()
        names = [r["name"] for r in out["ranked"]]
        self.assertNotIn("Chromium", names)  # no_build: no early return
        self.assertNotIn("ntp", names)  # inactive, 5 new commits
        self.assertIn("busy", names)  # inactive but 50 new commits: back early
        self.assertEqual(out["excluded"]["dead"], 2)
        self.assertEqual(out["bonus"], {"merge_by": "2026-12-01", "days_left": 32})
        later = [r["name"] for r in self.rank(dt.date(2026, 12, 15))["ranked"]]
        self.assertIn("Chromium", later)
        self.assertIsNone(self.rank(dt.date(2026, 12, 15))["bonus"])

    def test_web_area_gets_no_memory_bonus_on_unknown_language(self):
        day = dt.date(2026, 10, 30)
        wp = prp.value({"tier": 1, "multiplier": 2, "area": "Popular CMS platforms"}, day)
        lib = prp.value({"tier": 1, "multiplier": 2, "area": "Other essential libraries"}, day)
        self.assertGreater(lib, wp)
        self.assertEqual(wp, prp.value({"tier": 1, "multiplier": 1}, day))

    def test_lookup_finds_homepage_row_by_recorded_repo(self):
        row = prp.lookup(self.state / "scope.json", "https://github.com/tink-crypto/tink-cc")
        self.assertEqual((row["name"], row["repo"]), ("Tink", "tink-crypto/tink-cc"))
        self.assertIsNone(prp.lookup(self.state / "scope.json", "mozilla/nss"))

    def test_project_touch_warns_when_repo_is_unlinked(self):
        out = prp.project_touch(self.ledger, "mozilla/nss", {"outcome": "no_build"})
        self.assertIn("warning", out)
        out = prp.project_touch(self.ledger, "mozilla/nss", {"name": "Mozilla NSS"})
        self.assertNotIn("warning", out)
        self.assertNotIn("warning", prp.project_touch(self.ledger, "ntp-project/ntp", {"outcome": "inactive"}))


class WaitingCardTest(unittest.TestCase):
    def test_waiting_line_is_carded_when_soon_or_changed(self):
        ledger = Path(tempfile.mkdtemp()) / "memory" / "patch-rewards" / "ledger.json"
        carded = ledger.parent / "claims-carded.json"
        prp.upsert(ledger, {"id": "p1", "project": "expat", "repo": "o/expat", "tier": 2, "state": "merged",
                            "merged_at": "2026-10-01T00:00:00Z"})
        self.assertTrue(prp.due(ledger, dt.date(2026, 10, 5), carded)["card_waiting"])  # first time: changed
        self.assertFalse(prp.due(ledger, dt.date(2026, 10, 6), carded)["card_waiting"])  # same set, far off
        soon = prp.due(ledger, dt.date(2026, 10, 27), carded)
        self.assertTrue(soon["card_waiting"])  # eligible within 7 days
        self.assertEqual(soon["waiting_soon"], ["p1"])
        prp.upsert(ledger, {"id": "p2", "project": "zstd", "repo": "o/zstd", "tier": 2, "state": "merged",
                            "merged_at": "2026-10-06T00:00:00Z"})
        self.assertTrue(prp.due(ledger, dt.date(2026, 10, 7), carded)["card_waiting"])  # a new claim joined


class NudgeTest(unittest.TestCase):
    def setUp(self):
        self.ledger = Path(tempfile.mkdtemp()) / "memory" / "patch-rewards" / "ledger.json"
        for i, ms in (("quiet", False), ("fresh", False), ("asked", False), ("racing", True)):
            url = f"https://github.com/o/{i}/pull/1"
            prp.upsert(self.ledger, {"id": i, "project": i, "repo": f"o/{i}", "state": "pr_open", "pr_url": url,
                                     "memory_safety": ms})
        prp.upsert(self.ledger, {"id": "done", "project": "d", "repo": "o/d", "state": "merged",
                                 "pr_url": "https://github.com/o/d/pull/1"})
        me, them, bot = {"login": "me", "type": "User"}, {"login": "maint", "type": "User"}, {"login": "ci[bot]", "type": "Bot"}
        self.api = {
            "quiet": ("2026-10-01T00:00:00Z", [(bot, "2026-10-20T00:00:00Z")], []),
            "fresh": ("2026-10-01T00:00:00Z", [(me, "2026-10-25T00:00:00Z")], []),
            "asked": ("2026-10-01T00:00:00Z", [(me, "2026-10-02T00:00:00Z")], [(them, "2026-10-28T00:00:00Z")]),
            "racing": ("2026-10-20T00:00:00Z", [], []),
        }

    def fake(self, url):
        repo = url.split("/repos/o/")[1].split("/")[0]
        created, comments, reviews = self.api[repo]
        if "/comments" in url:
            return [{"user": u, "created_at": a} for u, a in comments]
        if "/reviews" in url:
            return [{"user": u, "submitted_at": a} for u, a in reviews]
        return {"user": {"login": "me"}, "created_at": created, "state": "open", "merged_at": None}

    def test_nudges(self):
        old, prp.get_json = prp.get_json, self.fake
        try:
            out = {n["id"]: n for n in prp.nudges(self.ledger, dt.date(2026, 10, 30))}
        finally:
            prp.get_json = old
        self.assertEqual(set(out), {"quiet", "asked", "racing"})
        self.assertEqual(out["quiet"]["kind"], "bump")  # a bot comment is not an answer
        self.assertEqual(out["quiet"]["days_quiet"], 29)
        self.assertEqual(out["asked"]["kind"], "reply")
        self.assertEqual((out["racing"]["kind"], out["racing"]["merge_by_days_left"]), ("bump", 32))

    def test_nudges_carded_once(self):
        carded = self.ledger.parent / "nudges-carded.json"
        old, prp.get_json = prp.get_json, self.fake
        try:
            first = {n["id"]: n["new"] for n in prp.nudges(self.ledger, dt.date(2026, 10, 30), carded)}
            second = {n["id"]: n["new"] for n in prp.nudges(self.ledger, dt.date(2026, 10, 30), carded)}
            self.api["asked"][2].append(({"login": "maint", "type": "User"}, "2026-10-29T12:00:00Z"))
            third = {n["id"]: n["new"] for n in prp.nudges(self.ledger, dt.date(2026, 10, 30), carded)}
        finally:
            prp.get_json = old
        self.assertTrue(all(first.values()))
        self.assertFalse(any(second.values()))
        self.assertTrue(third["asked"])  # a newer maintainer message is news again


class ProjectNullTest(unittest.TestCase):
    def test_null_clears_outcome_and_date(self):
        ledger = Path(tempfile.mkdtemp()) / "patch-rewards" / "ledger.json"
        ledger.parent.mkdir(parents=True)
        prp.project_touch(ledger, "gcc", {"outcome": "no_build", "skip_reason": "mac"})
        row = prp.project_touch(ledger, "gcc", {"outcome": None, "last_hunted": None})["gcc"]
        self.assertNotIn("outcome", row)
        self.assertNotIn("last_hunted", row)
        self.assertEqual(row["skip_reason"], "mac")
        self.assertIn("last_hunted", prp.project_touch(ledger, "gcc", {"outcome": "nothing_found"})["gcc"])


if __name__ == "__main__":
    unittest.main()
