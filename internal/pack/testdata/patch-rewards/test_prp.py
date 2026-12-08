import datetime as dt
import json
import os
import re
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

# The helper ships inside the skill; its tests stay here so an install never copies them.
sys.path.insert(0, str(Path(__file__).resolve().parents[4] / "examples" / "security" / "skills" / "patch-rewards"))

import prp

SCOPE_MD = """# Patch Rewards Program Scope

## Tier 1

Package | Month Added | Area
------- | ----------- | ----
[libpng](https://github.com/pnggroup/libpng)                 | Prior to 1/2025 | Core infrastructure data parsers
[nginx](https://github.com/nginx/nginx)                      | Prior to 1/2025 | High-profile web and mail servers
[OpenSSL](https://www.openssl.org/)                          | Prior to 1/2025 | Other essential libraries

## Tier 2

-   [Projects integrated into OSS-Fuzz](https://github.com/google/oss-fuzz/tree/master/projects)
"""


class PrpTest(unittest.TestCase):
    def setUp(self):
        self.dir = Path(tempfile.mkdtemp())
        self.ledger = self.dir / "memory" / "patch-rewards" / "ledger.json"

    def add(self, **row):
        return prp.upsert(self.ledger, row)

    def test_scope_parses_tier1_with_multipliers(self):
        rows = prp.parse_scope(SCOPE_MD)
        self.assertEqual([r["name"] for r in rows], ["libpng", "nginx", "OpenSSL"])
        self.assertEqual(rows[0]["repo"], "pnggroup/libpng")
        self.assertEqual(rows[0]["multiplier"], 3)
        self.assertEqual(rows[1]["multiplier"], 2)
        self.assertIsNone(rows[2]["repo"])  # not on GitHub: matched by name only

    def test_oss_fuzz_parse_and_tier1_wins(self):
        projects = self.dir / "projects"
        for name, body in {
            "libpng": "language: c\nmain_repo: 'https://github.com/pnggroup/libpng.git'\n",
            "openssl": "language: c\nmain_repo: https://github.com/openssl/openssl\n",
            "old": "language: go\ndisabled: true\nmain_repo: https://github.com/o/old\n",
            "expat": 'language: c++\nmain_repo: "https://github.com/libexpat/libexpat"\n',
        }.items():
            (projects / name).mkdir(parents=True)
            (projects / name / "project.yaml").write_text(body)
        merged = prp.merge_scope(prp.parse_scope(SCOPE_MD), prp.parse_oss_fuzz(projects))
        by_name = {r["name"]: r for r in merged}
        self.assertEqual(by_name["libpng"]["tier"], 1)
        self.assertNotIn("openssl", by_name)  # same name as tier 1 OpenSSL
        self.assertEqual(by_name["OpenSSL"]["repo"], "openssl/openssl")  # borrowed from OSS-Fuzz
        self.assertEqual(by_name["expat"]["tier"], 2)
        self.assertEqual(by_name["expat"]["repo"], "libexpat/libexpat")
        self.assertEqual(by_name["expat"]["language"], "c++")
        self.assertFalse(by_name["expat"]["disabled"])
        self.assertTrue(by_name["old"]["disabled"])

    def test_upsert_rejects_bad_state_and_non_pr_urls(self):
        with self.assertRaises(SystemExit):
            self.add(id="a", state="won")
        with self.assertRaises(SystemExit):
            self.add(id="a", pr_url="https://github.com/o/r/issues/1")
        self.add(id="a", project="libpng", pr_url="https://github.com/pnggroup/libpng/pull/7", state="pr_open")
        self.add(id="b", pr_url="https://github.com/pnggroup/libpng/pull/7", title="same PR")
        rows = prp.load(self.ledger)["patches"]
        self.assertEqual(len(rows), 1)
        self.assertEqual(rows[0]["title"], "same PR")

    def test_windows_and_bonus(self):
        win = prp.windows({"merged_at": "2026-11-15T10:00:00Z", "tier": 1, "memory_safety": True, "area": prp.PARSERS})
        self.assertEqual(win["eligible_from"], "2026-12-15")
        self.assertEqual(win["expires"], "2027-11-15")
        self.assertEqual(win["multiplier"], 3)
        self.assertFalse(win["bonus_at_risk"])
        late = prp.windows({"merged_at": "2026-12-05T00:00:00Z", "tier": 1, "memory_safety": True, "area": "x"})
        self.assertEqual(late["multiplier"], 2)
        self.assertTrue(late["bonus_at_risk"])
        self.assertEqual(prp.windows({"merged_at": "2026-01-01", "tier": 2, "memory_safety": True})["multiplier"], 1)

    def test_due_waits_a_month_expires_after_a_year_and_batches_by_project(self):
        self.add(id="p1", project="libpng", tier=1, area=prp.PARSERS, memory_safety=True, state="merged",
                 merged_at="2026-08-01T00:00:00Z", category_estimate="S1")
        self.add(id="p2", project="libpng", tier=1, area=prp.PARSERS, state="merged", merged_at="2026-08-20T00:00:00Z")
        self.add(id="p3", project="expat", tier=2, state="merged", merged_at="2026-10-01T00:00:00Z")
        self.add(id="p4", project="zlib", tier=1, state="merged", merged_at="2025-09-01T00:00:00Z")
        self.add(id="p5", project="nginx", tier=1, state="pr_open")
        out = prp.due(self.ledger, dt.date(2026, 10, 14))
        self.assertEqual(out["quota_left"], 3)
        self.assertEqual(len(out["submit_now"]), 1)
        batch = out["submit_now"][0]
        self.assertEqual(batch["project"], "libpng")
        self.assertEqual(sorted(batch["patch_ids"]), ["p1", "p2"])
        self.assertEqual(batch["estimate_usd"], 7500 * 3 + 2000)
        self.assertEqual([w["id"] for w in out["waiting"]], ["p3"])
        self.assertEqual(out["expired"], ["p4"])

    def test_quota_is_three_per_calendar_month(self):
        ledger = prp.load(self.ledger)
        ledger["submissions"] = [
            {"id": f"s{i}", "status": "submitted", "submitted_at": f"2026-10-0{i + 1}T00:00:00Z", "patch_ids": []} for i in range(3)
        ] + [{"id": "old", "status": "rewarded", "submitted_at": "2026-09-30T00:00:00Z", "patch_ids": []},
             {"id": "d", "status": "drafted", "patch_ids": []}]
        prp.save(self.ledger, ledger)
        self.add(id="p1", project="libpng", tier=1, state="merged", merged_at="2026-08-01T00:00:00Z")
        out = prp.due(self.ledger, dt.date(2026, 10, 20))
        self.assertEqual(out["quota_used"], 3)
        self.assertEqual(out["submit_now"], [])
        self.assertEqual(out["next_month"][0]["project"], "libpng")
        self.assertEqual(prp.due(self.ledger, dt.date(2026, 11, 1))["quota_left"], 3)

    def test_render_and_mark(self):
        self.add(id="p1", project="libpng", tier=1, area=prp.PARSERS, state="merged", title="Bounds-checked chunk reader",
                 pr_url="https://github.com/pnggroup/libpng/pull/7", merged_at="2026-08-01T00:00:00Z", impact="Removes a class of OOB reads.",
                 category_estimate="S0", google_report="bigsleep-123")
        self.add(id="p2", project="nginx", tier=1, state="merged", merged_at="2026-08-01T00:00:00Z")
        with self.assertRaises(SystemExit):
            prp.render(self.ledger, ["p1", "p2"], self.dir / "x.md")
        sub = prp.render(self.ledger, ["p1"], self.dir / "out.md")
        text = (self.dir / "out.md").read_text()
        self.assertIn("https://github.com/pnggroup/libpng/pull/7", text)
        self.assertIn(prp.SUBMIT_URL, text)
        self.assertIn("Removes a class of OOB reads.", text)
        self.assertIn("High effort or complexity", text)
        self.assertIn("Almost certain to prevent major vulnerabilities", text)
        self.assertIn("bigsleep-123", text)
        prp.mark(self.ledger, sub["id"], "submitted", None)
        ledger = prp.load(self.ledger)
        self.assertEqual(prp.find(ledger, "p1")["state"], "submitted")
        prp.mark(self.ledger, sub["id"], "rewarded", "7500")
        self.assertEqual(prp.load(self.ledger)["submissions"][0]["amount_usd"], "7500")

    def test_track_merges_reverts_and_closes(self):
        self.add(id="m", state="pr_open", pr_url="https://github.com/o/r/pull/1")
        self.add(id="r", state="merged", pr_url="https://github.com/o/r/pull/2", merged_at="2026-08-01T00:00:00Z")
        self.add(id="c", state="pr_open", pr_url="https://github.com/o/r/pull/3")
        self.add(id="e", state="pr_open", pr_url="https://github.com/o/r/pull/4")
        pulls = {
            "1": {"merged_at": "2026-09-01T00:00:00Z", "merge_commit_sha": "aaaaaaaaaaaa", "state": "closed", "title": "Harden", "base": {"ref": "main"}},
            "2": {"merged_at": "2026-08-01T00:00:00Z", "merge_commit_sha": "bbbbbbbbbbbb", "state": "closed", "title": "Sandbox", "base": {"ref": "main"}},
            "3": {"merged_at": None, "state": "closed", "title": "x", "base": {"ref": "main"}},
        }
        commits = [{"sha": "f00", "html_url": "https://github.com/o/r/commit/f00",
                    "commit": {"message": 'Revert "Sandbox"\n\nThis reverts commit bbbbbbbbbbbb.'}}]

        def fake(url):
            if "/pulls/" in url:
                number = url.rsplit("/", 1)[1]
                if number not in pulls:
                    raise OSError("HTTP 502")
                return pulls[number]
            return commits if "since=2026-08-01" in url else []

        old, prp.get_json = prp.get_json, fake
        try:
            changes = prp.track(self.ledger)
        finally:
            prp.get_json = old
        states = {r["id"]: r["state"] for r in prp.load(self.ledger)["patches"]}
        self.assertEqual(states, {"m": "merged", "r": "reverted", "c": "closed", "e": "pr_open"})
        self.assertEqual({c["id"] for c in changes}, {"m", "r", "c"})
        self.assertIn("502", prp.find(prp.load(self.ledger), "e")["last_error"])

    def test_rank_scores_fresh_uncrowded_projects_and_learns_from_past_runs(self):
        state = self.ledger.parent
        targets = prp.parse_scope(SCOPE_MD) + [
            {"name": "expat", "repo": "libexpat/libexpat", "tier": 2, "multiplier": 1, "language": "c"},
            {"name": "old", "repo": "o/old", "tier": 2, "multiplier": 1, "disabled": True},
            {"name": "rusty", "repo": "o/rusty", "tier": 2, "multiplier": 1, "language": "rust"},
        ]
        prp.atomic_write(state / "scope.json", {"targets": targets})
        prp.atomic_write(state / "projects.json", {
            "NGINX/nginx": {"last_hunted": "2026-10-10", "outcome": "in_flight"},  # cooled down, small push
            "pnggroup/libpng": {"last_hunted": "2026-10-10", "outcome": "hardened"},  # cooled down, big push
            "GNOME/openssl": {"name": "OpenSSL", "blocked": True, "ai_policy": "BANNED"},  # found by name
            "ffmpeg/ffmpeg": {"google_report": "bigsleep-1", "name": "ffmpeg"},  # tier 1 by report
        })
        self.add(id="x", project="expat", repo="libexpat/libexpat", state="drafted")
        repos = {"pnggroup/libpng": (300, 45, "C"), "nginx/nginx": (90, 5, "C"), "o/rusty": (60, 60, "Rust"),
                 "ffmpeg/ffmpeg": (400, 400, "C"), "libexpat/libexpat": (10, 10, "C")}
        crowd = {"pnggroup/libpng": (6, 3), "ffmpeg/ffmpeg": (0, 40), "o/rusty": (0, 2)}
        queries = []

        def fake(query):
            queries.append(query)
            data = {}
            for alias, owner, name in re.findall(r'(r\d+): repository\(owner: "([^"]+)", name: "([^"]+)"\)', query):
                recent, new, lang = repos[f"{owner}/{name}"]
                data[alias] = {"pushedAt": "2026-10-13T00:00:00Z", "isArchived": False, "primaryLanguage": {"name": lang},
                               "defaultBranchRef": {"target": {"recent": {"totalCount": recent}, "fresh": {"totalCount": new}}}}
            for alias, repo in re.findall(r'(c\d+): search\(query: "repo:(\S+) ', query):
                data[alias] = {"issueCount": crowd[repo][0]}
                data["m" + alias[1:]] = {"issueCount": crowd[repo][1]}
            return {"data": data}

        old, prp.graphql = prp.graphql, fake
        try:
            out = prp.rank(self.ledger, dt.date(2026, 10, 14),
                           {"languages": {"c", "c++"}, "cooldown_days": 30, "per_project": 1, "top": 5})
        finally:
            prp.graphql = old
        self.assertEqual(out["signals"], "github")
        self.assertEqual(out["excluded"], {"disabled": 1, "blocked": 1, "open_patch": 1, "cooldown": 1, "language": 1})
        self.assertEqual([r["name"] for r in out["ranked"]], ["ffmpeg", "libpng"])
        self.assertEqual(out["ranked"][0]["why"]["factor"], 2)  # the Google report doubles it
        self.assertEqual(out["ranked"][1]["why"]["rival_prs"], 6)
        self.assertEqual(out["ranked"][1]["why"]["factor"], 0.4)  # hardened last time
        self.assertIn('since: "2026-10-10T00:00:00Z"', queries[1])  # new commits counted from the last hunt
        self.assertTrue((state / "rank.json").exists())

    def test_rank_without_token_keeps_static_order(self):
        prp.atomic_write(self.ledger.parent / "scope.json", {"targets": prp.parse_scope(SCOPE_MD)})

        def fail(query):
            raise RuntimeError("GH_TOKEN is not set")

        old, prp.graphql = prp.graphql, fail
        try:
            out = prp.rank(self.ledger, dt.date(2026, 10, 14), {"languages": set(), "cooldown_days": 30, "per_project": 1, "top": 5})
        finally:
            prp.graphql = old
        self.assertTrue(out["signals"].startswith("none"))
        self.assertEqual(out["ranked"][0]["name"], "libpng")  # parsers pay 3x until the merge deadline
        later = prp.value({"tier": 1, "multiplier": 3}, dt.date(2026, 12, 2))
        self.assertEqual(later, prp.value({"tier": 1, "multiplier": 2}, dt.date(2026, 12, 2)))
        # No memory-safety multiplier for a project in a memory-safe language.
        self.assertEqual(prp.value({"tier": 1, "multiplier": 2}, dt.date(2026, 10, 14), "PHP"), later)
        self.assertGreater(prp.value({"tier": 1, "multiplier": 2}, dt.date(2026, 10, 14), "C"), later)

    def test_cli_lookup_exit_code(self):
        prp.atomic_write(self.ledger.parent / "scope.json", {"targets": prp.parse_scope(SCOPE_MD)})
        self.assertEqual(prp.lookup(self.ledger.parent / "scope.json", "https://github.com/nginx/nginx")["tier"], 1)
        self.assertEqual(prp.lookup(self.ledger.parent / "scope.json", "openssl")["name"], "OpenSSL")
        self.assertIsNone(prp.lookup(self.ledger.parent / "scope.json", "foo/bar"))
        json.dumps(prp.due(self.ledger, dt.date(2026, 10, 14)))


GIT_ID = {"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.invalid", "GIT_COMMITTER_NAME": "t",
          "GIT_COMMITTER_EMAIL": "t@example.invalid", "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1"}


def run_git(cwd, *args):
    return subprocess.run(["git", "-C", str(cwd), *args], check=True, capture_output=True, text=True,
                          env={**os.environ, **GIT_ID}).stdout.strip()


def write_json(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    prp.atomic_write(path, value)


DRAFT = """# Draft: proj-bounds

- **channel:** GitHub PR to up/proj, base branch `main`. No CLA.
- **repo:** up/proj (default branch `main`)
- **base_sha:** see ledger

## Apply

```
git checkout -b proj-bounds BASE
git am --reset-author proj-bounds.patch
```

## PR title

`Bound the chunk reader`

## PR body

The chunk reader trusted the length field.

### Tests

All pass.

## Use of AI Tools

Prepared with an AI assistant and reviewed by me.

---
**For code review only.**

---

## Not for the PR (operator notes)

- Blind review: maintainer=merge, panel=reward S2 x1.
"""


class OperatorCommandsTest(unittest.TestCase):
    """hunt, merge-hunts and open-pr: the steps an operator used to do by hand."""

    def setUp(self):
        self.dir = Path(tempfile.mkdtemp())
        self.ledger = self.dir / "ws" / "memory" / "patch-rewards" / "ledger.json"
        # No run id, and git as on a CI runner: no global config, identity from the environment.
        clean = {k: v for k, v in os.environ.items() if k != prp.RUN_ENV}
        env = mock.patch.dict(os.environ, {**clean, **GIT_ID}, clear=True)
        env.start()
        self.addCleanup(env.stop)

    def patch_attr(self, name, value):
        old = getattr(prp, name)
        setattr(prp, name, value)
        self.addCleanup(setattr, prp, name, old)

    # ---------------------------------------------------------------- merge-hunts

    def test_merge3_keys_rows_by_id_and_keeps_main_state(self):
        base = {"patches": [{"id": "p", "state": "drafted", "last_checked": "2026-10-20T00:00:00Z"}], "tags": ["a"]}
        main = {"patches": [{"id": "p", "state": "pr_open", "pr_url": "https://github.com/o/r/pull/1",
                             "last_checked": "2026-10-21T00:00:00Z"}], "tags": ["a", "m"]}
        hunt = {"patches": [{"id": "p", "state": "closed", "last_checked": "2026-10-22T00:00:00Z"},
                            {"id": "n", "state": "drafted"}], "tags": ["h"]}
        conflicts = []
        out = prp.merge3(base, main, hunt, "ledger", conflicts)
        rows = {r["id"]: r for r in out["patches"]}
        self.assertEqual(list(rows), ["p", "n"])
        self.assertEqual(rows["p"]["state"], "pr_open")  # main's state wins
        self.assertEqual(rows["p"]["pr_url"], "https://github.com/o/r/pull/1")
        self.assertEqual(rows["p"]["last_checked"], "2026-10-22T00:00:00Z")  # later timestamp wins
        self.assertEqual(out["tags"], ["m", "h"])  # "a" removed by the hunt, both additions kept
        self.assertEqual({c["at"] for c in conflicts}, {"ledger.patches[p].state", "ledger.patches[p].last_checked"})

    def test_merge_hunts_folds_branches_with_one_merge_commit(self):
        repo = self.dir / "inst"
        repo.mkdir()
        run_git(repo, "init", "-q", "-b", "main")
        mem = repo / "memory"
        write_json(mem / "patch-rewards" / "ledger.json", {"version": 1, "submissions": [], "patches": [
            {"id": "p", "state": "drafted", "repo": "o/r"}]})
        write_json(mem / "patch-rewards" / "projects.json", {"o/r": {"last_hunted": "2026-10-01"}})
        write_json(mem / "cron-state.json", {"patch-rewards": {"last": "base"}})
        (mem / "logs").mkdir()
        (mem / "logs" / "2026-10-23.md").write_text("# log\n")
        run_git(repo, "add", "-A")
        run_git(repo, "commit", "-qm", "base")
        base = run_git(repo, "rev-parse", "HEAD")

        def hunt_branch(name, row, project):
            run_git(repo, "checkout", "-q", "-b", f"hunt/{name}", base)
            ledger = json.loads((mem / "patch-rewards" / "ledger.json").read_text())
            ledger["patches"].append(row)
            write_json(mem / "patch-rewards" / "ledger.json", ledger)
            projects = json.loads((mem / "patch-rewards" / "projects.json").read_text())
            projects[project] = {"last_hunted": "2026-10-23", "outcome": "staged"}
            write_json(mem / "patch-rewards" / "projects.json", projects)
            write_json(mem / "cron-state.json", {"patch-rewards": {"last": name}})
            with open(mem / "logs" / "2026-10-23.md", "a") as log:
                log.write(f"### patch-rewards\n- hunted {name}\n")
            (mem / "events").mkdir(exist_ok=True)
            (mem / "events" / f"run_{name}.json").write_text("{}\n")
            run_git(repo, "add", "-A")
            run_git(repo, "commit", "-qm", f"hunt {name}")
            run_git(repo, "update-ref", f"refs/remotes/origin/hunt/{name}", "HEAD")

        hunt_branch("zlib", {"id": "zlib-x", "state": "drafted"}, "madler/zlib")
        hunt_branch("icu", {"id": "icu-y", "state": "dropped"}, "unicode-org/icu")
        run_git(repo, "checkout", "-q", "main")
        prp.upsert(mem / "patch-rewards" / "ledger.json", {"id": "p", "state": "pr_open", "pr_url": "https://github.com/o/r/pull/9"})
        write_json(mem / "cron-state.json", {"patch-rewards": {"last": "main"}})
        with open(mem / "logs" / "2026-10-23.md", "a") as log:
            log.write("- main line\n")
        run_git(repo, "commit", "-qam", "record PR")

        out = prp.merge_hunts(repo, [], {"all": True, "fetch": False, "commit": True})
        self.assertEqual(sorted(out["merged"]), ["origin/hunt/icu", "origin/hunt/zlib"])
        ledger = json.loads((mem / "patch-rewards" / "ledger.json").read_text())
        rows = {r["id"]: r for r in ledger["patches"]}
        self.assertEqual(set(rows), {"p", "zlib-x", "icu-y"})
        self.assertEqual(rows["p"]["state"], "pr_open")
        projects = json.loads((mem / "patch-rewards" / "projects.json").read_text())
        self.assertEqual(set(projects), {"o/r", "madler/zlib", "unicode-org/icu"})
        self.assertEqual(json.loads((mem / "cron-state.json").read_text())["patch-rewards"]["last"], "main")
        log = (mem / "logs" / "2026-10-23.md").read_text()
        for line in ("- main line", "- hunted zlib", "- hunted icu"):
            self.assertIn(line, log)
        self.assertTrue((mem / "events" / "run_zlib.json").exists() and (mem / "events" / "run_icu.json").exists())
        self.assertEqual(len(run_git(repo, "rev-list", "--parents", "-n1", "HEAD").split()), 4)  # HEAD + 2 hunts + itself
        self.assertEqual(run_git(repo, "status", "--porcelain"), "")
        # The ledger keeps the helper's own layout, so the next prp.py write is a small diff.
        text = (mem / "patch-rewards" / "ledger.json").read_text()
        self.assertEqual(text, json.dumps(json.loads(text), indent=2, sort_keys=True) + "\n")
        again = prp.merge_hunts(repo, [], {"all": True, "fetch": False, "commit": True})
        self.assertEqual(again["merged"], [])
        self.assertEqual({s["why"] for s in again["skipped"]}, {"already merged"})

    def test_merge_hunts_refuses_a_dirty_tree(self):
        repo = self.dir / "dirty"
        repo.mkdir()
        run_git(repo, "init", "-q", "-b", "main")
        (repo / "a.json").write_text("{}\n")
        run_git(repo, "add", "-A")
        run_git(repo, "commit", "-qm", "base")
        (repo / "a.json").write_text('{"x": 1}\n')
        with self.assertRaises(SystemExit):
            prp.merge_hunts(repo, ["x"], {"all": False, "fetch": False, "commit": True})

    # ---------------------------------------------------------------- hunt

    def test_hunt_branches_and_dispatches(self):
        write_json(self.ledger.parent / "scope.json", {"targets": prp.parse_scope(SCOPE_MD)})
        calls = []

        def fake(method, path, body=None):
            calls.append((method, path, body))
            if path.endswith("git/ref/heads/main"):
                return {"object": {"sha": "abc"}}
            if method == "POST" and path.endswith("git/refs"):
                if body["ref"] in {"refs/heads/hunt/libpng", "refs/heads/hunt/nginx"}:
                    raise RuntimeError("gh api POST: Reference already exists (HTTP 422)")
                return {}
            if "/compare/" in path:
                return {"ahead_by": 3 if path.endswith("hunt/libpng") else 0}
            return None

        self.patch_attr("gh_api", fake)
        out = prp.hunt(self.ledger, ["libpng=pnggroup/libpng", "nginx/nginx", "ossl=OpenSSL", "x=foo/bar"],
                       {"repo": "o/inst", "base": "main", "workflow": "aeon.yml", "skill": "patch-rewards", "dry_run": False})
        by = {r["branch"]: r for r in out}
        self.assertIn("run merge-hunts first", by["hunt/libpng"]["error"])  # unmerged results are never reset
        self.assertEqual(by["hunt/nginx"]["branch_state"], "fast-forwarded")
        self.assertEqual(by["hunt/ossl"]["branch_state"], "created")
        self.assertIn("not in scope", by["hunt/x"]["error"])
        dispatches = [(b["ref"], b["inputs"]["var"]) for m, p, b in calls if p.endswith("/dispatches")]
        self.assertEqual(dispatches, [("hunt/nginx", "nginx/nginx"), ("hunt/ossl", "OpenSSL")])
        self.assertIn(("PATCH", "repos/o/inst/git/refs/heads/hunt/nginx", {"sha": "abc", "force": False}), calls)

        calls.clear()
        dry = prp.hunt(self.ledger, ["nginx/nginx"], {"repo": "o/inst", "base": "main", "workflow": "aeon.yml",
                                                      "skill": "patch-rewards", "dry_run": True})
        self.assertEqual(calls, [])
        self.assertTrue(dry[0]["dry_run"] and dry[0]["in_scope"])
        with self.assertRaises(SystemExit):
            prp.hunt(self.ledger, ["a=x/y", "a=z/w"], {"repo": "o/i", "base": "main", "workflow": "w", "skill": "s", "dry_run": True})
        with mock.patch.dict(os.environ, {prp.RUN_ENV: "run_1"}), self.assertRaises(SystemExit):
            prp.hunt(self.ledger, ["nginx/nginx"], {"repo": "o/i", "base": "main", "workflow": "w", "skill": "s", "dry_run": True})

    # ---------------------------------------------------------------- open-pr

    def test_parse_draft_keeps_project_headings_and_drops_operator_notes(self):
        draft = prp.parse_draft(DRAFT, "up/proj")
        self.assertEqual(draft["title"], "Bound the chunk reader")
        self.assertEqual(draft["base"], "main")
        self.assertEqual(draft["branch"], "proj-bounds")
        self.assertTrue(draft["body"].startswith("The chunk reader"))
        self.assertIn("## Use of AI Tools", draft["body"])
        self.assertIn("**For code review only.**", draft["body"])
        self.assertNotIn("panel", draft["body"])
        self.assertTrue(draft["body"].endswith("**For code review only.**\n"))
        self.assertEqual(prp.cla_author(draft, "acct <1+acct@u>", {}, None)[0], "acct <1+acct@u>")

    def test_author_follows_the_cla_rule(self):
        email_cla = prp.parse_draft("- **channel:** PR. Needs the new OpenSSL CLA.\n\n## PR body\nx\n", "o/r")
        self.assertIsNone(prp.cla_author(email_cla, "acct", {}, None)[0])  # never guessed
        self.assertEqual(prp.cla_author(email_cla, "acct", {}, "A B <a@b.c>")[0], "A B <a@b.c>")
        rule = prp.parse_draft("- **author:** cla_author (OpenSSL CLA is bound to the email)\n- CLA: OpenSSL\n", "o/r")
        self.assertEqual(prp.cla_author(rule, "acct", {"cla_author": "Operator <a@x.y>"}, None)[0], "Operator <a@x.y>")
        self.assertIsNone(prp.cla_author(rule, "acct", {}, None)[0])
        account = prp.parse_draft("- **author:** account\n- channel: needs the Adobe CLA\n", "o/r")
        self.assertEqual(prp.cla_author(account, "acct", {}, None)[0], "acct")
        assistant = prp.parse_draft("- **channel:** Unicode CLA required (cla-assistant prompts on the PR)\n", "o/r")
        self.assertEqual(prp.cla_author(assistant, "acct", {}, None)[0], "acct")

    def stage(self, upstream_moves=True):
        """An upstream repo, a staged patch with a placeholder author, a drafted ledger row."""
        host = self.dir / "gh"
        work = self.dir / "upwork"
        work.mkdir()
        run_git(work, "init", "-q", "-b", "main")
        (work / "reader.c").write_text("int read(void) { return 0; }\n")
        run_git(work, "add", "-A")
        run_git(work, "commit", "-qm", "base")
        base_sha = run_git(work, "rev-parse", "HEAD")
        run_git(work, "checkout", "-q", "-b", "fix")
        (work / "reader.c").write_text("int read(void) { return 1; }\n")
        subprocess.run(["git", "-C", str(work), "commit", "-qam", "Bound the chunk reader\n\nAssisted-by: omp:model"], check=True,
                       env={**os.environ, **GIT_ID, "GIT_AUTHOR_NAME": "operator", "GIT_AUTHOR_EMAIL": "operator@example.invalid"})
        ws = self.ledger.parent.parent.parent
        patch = ws / "memory" / "patch-rewards" / "patches" / "proj-bounds.patch"
        patch.parent.mkdir(parents=True)
        patch.write_text(run_git(work, "format-patch", "--stdout", f"{base_sha}..fix") + "\n")
        run_git(work, "checkout", "-q", "main")
        if upstream_moves:
            (work / "README").write_text("moved on\n")
            run_git(work, "add", "-A")
            run_git(work, "commit", "-qm", "unrelated")
        (host / "up").mkdir(parents=True)
        run_git(self.dir, "clone", "-q", "--bare", str(work), str(host / "up" / "proj.git"))
        (host / "acct").mkdir()
        run_git(self.dir, "init", "-q", "--bare", str(host / "acct" / "proj.git"))
        draft = ws / "memory" / "patch-rewards" / "drafts" / "proj-bounds.md"
        draft.parent.mkdir(parents=True)
        draft.write_text(DRAFT)
        (ws / "memory" / "skills" / "patch-rewards").mkdir(parents=True)
        (ws / "memory" / "skills" / "patch-rewards" / "config.md").write_text("github_login = acct   # PR account\nmax_open = 10\n")
        prp.upsert(self.ledger, {"id": "proj-bounds", "state": "drafted", "repo": "up/proj", "base_sha": base_sha,
                                 "draft": "memory/patch-rewards/drafts/proj-bounds.md",
                                 "patch_file": "memory/patch-rewards/patches/proj-bounds.patch"})
        self.patch_attr("GIT_HOST", str(host) + "/")
        return host

    def fake_api(self, login="acct"):
        calls = []

        def api(method, path, token, body=None):
            calls.append((method, path, body))
            if path == "users/acct":
                return {"id": 42}
            if path == "user":
                return {"login": login}
            if method == "GET" and "/pulls?" in path:
                return []
            if path.endswith("/forks"):
                return {"full_name": "acct/proj"}
            if method == "POST" and path.endswith("/pulls"):
                return {"html_url": "https://github.com/up/proj/pull/7", "number": 7}
            return {}

        self.patch_attr("api", api)
        return calls

    def opts(self, **kw):
        return {"run": False, "account": None, "token_env": "PRP_PR_TOKEN", "author": None, "title": None,
                "body_file": None, "base": None, "branch": None, "rebase": True, "workdir": str(self.dir / "open"), **kw}

    def test_open_pr_defaults_to_a_dry_run_that_writes_nothing(self):
        host = self.stage()
        calls = self.fake_api()
        before = self.ledger.read_text()
        plan = prp.open_pr(self.ledger, "proj-bounds", self.opts())
        self.assertTrue(plan["dry_run"])
        self.assertEqual(plan["blockers"], [])
        self.assertEqual(plan["author"], "acct <42+acct@users.noreply.github.com>")
        self.assertEqual((plan["account"], plan["base"], plan["branch"], plan["commits"]), ("acct", "main", "proj-bounds", 1))
        self.assertEqual([c[0] for c in calls], ["GET"])  # only the public user id lookup
        self.assertEqual(self.ledger.read_text(), before)
        self.assertFalse((self.dir / "open").exists())
        self.assertEqual(run_git(host / "acct" / "proj.git", "for-each-ref"), "")

    def test_open_pr_run_forks_pushes_opens_and_records(self):
        host = self.stage()
        calls = self.fake_api()
        os.environ["PRP_PR_TOKEN"] = "dummy-token"
        out = prp.open_pr(self.ledger, "proj-bounds", self.opts(run=True))
        self.assertEqual(out["pr_url"], "https://github.com/up/proj/pull/7")
        fork = host / "acct" / "proj.git"
        self.assertEqual(run_git(fork, "log", "-1", "--format=%an <%ae>|%cn <%ce>", "proj-bounds"),
                         "acct <42+acct@users.noreply.github.com>|acct <42+acct@users.noreply.github.com>")
        self.assertEqual(run_git(fork, "log", "--format=%s", "proj-bounds")[:22], "Bound the chunk reader")
        self.assertIn("unrelated", run_git(fork, "log", "--format=%s", "proj-bounds"))  # rebased on the moved base
        pulls = [b for m, p, b in calls if m == "POST" and p == "repos/up/proj/pulls"]
        self.assertEqual(len(pulls), 1)
        self.assertEqual(pulls[0]["head"], "acct:proj-bounds")
        self.assertEqual(pulls[0]["title"], "Bound the chunk reader")
        self.assertEqual(pulls[0]["body"], prp.parse_draft(DRAFT, "up/proj")["body"])
        self.assertNotIn("dummy-token", json.dumps(out))
        row = prp.find(prp.load(self.ledger), "proj-bounds")
        self.assertEqual((row["state"], row["pr_url"]), ("pr_open", "https://github.com/up/proj/pull/7"))
        # A second run finds the row no longer drafted and refuses.
        with self.assertRaises(SystemExit):
            prp.open_pr(self.ledger, "proj-bounds", self.opts(run=True))

    def test_open_pr_refuses_blockers_wrong_token_and_skill_runs(self):
        self.stage(upstream_moves=False)
        calls = self.fake_api(login="someone-else")
        os.environ["PRP_PR_TOKEN"] = "dummy-token"
        with self.assertRaises(SystemExit) as ctx:
            prp.open_pr(self.ledger, "proj-bounds", self.opts(run=True))
        self.assertIn("not acct", str(ctx.exception))
        with mock.patch.dict(os.environ, {prp.RUN_ENV: "run_1"}), self.assertRaises(SystemExit):
            prp.open_pr(self.ledger, "proj-bounds", self.opts(run=True))
        body = self.dir / "body.md"
        body.write_text("Fixes ICU-NNNNN\n")
        plan = prp.open_pr(self.ledger, "proj-bounds", self.opts(body_file=str(body), title="x \u2014 y"))
        self.assertEqual(len(plan["blockers"]), 2)  # placeholder in the body, dash in the title
        with self.assertRaises(SystemExit):
            prp.open_pr(self.ledger, "proj-bounds", self.opts(run=True, body_file=str(body)))
        self.assertFalse(any(m == "POST" for m, _, _ in calls))
        self.assertEqual(prp.find(prp.load(self.ledger), "proj-bounds")["state"], "drafted")


if __name__ == "__main__":
    unittest.main()
