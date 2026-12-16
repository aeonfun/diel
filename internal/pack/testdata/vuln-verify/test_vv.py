import json
import os
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
VV = os.path.join(HERE, "..", "..", "..", "..", "examples", "security", "skills", "vuln-verify", "vv.py")


def run(*args):
    env = {k: v for k, v in os.environ.items() if k != "DIEL_RUN_ID"}
    res = subprocess.run([sys.executable, "-B", VV, *args], capture_output=True, text=True, env=env)
    return res.returncode, json.loads(res.stdout)


def write(path, data):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8") as f:
        f.write(data if isinstance(data, str) else json.dumps(data))


def git(repo, *args):
    subprocess.run(["git", "-C", repo, "-c", "user.email=t@users.noreply.github.com", "-c", "user.name=t", *args], check=True, capture_output=True)


CONFIRMED = {
    "repo": "o/r", "file": "app.py", "symbol": "handler", "attack_class": "path-file",
    "verdict": "confirmed", "head_sha": "a" * 40,
    "threat_model": {"attacker": "unauthenticated client", "boundary": "writes outside upload dir"},
    "poc": {"path": "tests/vv_poc_x.py", "command": "pytest tests/vv_poc_x.py",
            "output": "AssertionError: wrote /tmp/x", "bug_marker": "VV-BUG-REPRODUCED"},
    "untouched_ok": True,
    "disprover": {"verdict": "could_not_refute", "reason": "reachable by default"},
    "fail_pass": {"unpatched": "bug_shown", "patched": "bug_gone"},
    "patch": "memory/skills/vuln-verify/patches/x.patch",
}

# A vulnerable one-file app, a PoC that prints the bug_marker only when the
# flaw fires, and a patch that removes it. make_confirmed_repo wires them into
# a git clone so `record` can re-run the fail->pass for real.
VULN_APP = 'import sys\n\n\ndef handler(arg):\n    if "../" in arg:\n        return "ESCAPED"\n    return "ok"\n\n\nif __name__ == "__main__":\n    print(handler(sys.argv[1]))\n'
POC_SH = '#!/bin/sh\nout=$(python3 app.py "../../etc/passwd")\nif [ "$out" = "ESCAPED" ]; then echo "VV-BUG-REPRODUCED path traversal"; fi\n'
FIX_PATCH = (
    "--- a/app.py\n+++ b/app.py\n@@ -2,6 +2,6 @@\n \n \n def handler(arg):\n"
    '-    if "../" in arg:\n-        return "ESCAPED"\n+    if "../" in arg:\n+        return "blocked"\n     return "ok"\n'
)


def make_confirmed_repo(repo):
    git(repo, "init", "-q")
    write(os.path.join(repo, "app.py"), VULN_APP)
    git(repo, "add", "-A")
    git(repo, "commit", "-q", "-m", "init")
    base = subprocess.run(["git", "-C", repo, "rev-parse", "HEAD"], capture_output=True, text=True).stdout.strip()
    write(os.path.join(repo, "poc.sh"), POC_SH)
    return base


class Leads(unittest.TestCase):
    def test_gathers_open_leads_best_first_and_skips_verified(self):
        with tempfile.TemporaryDirectory() as root:
            write(os.path.join(root, "memory/findings-ledger.json"), [
                {"repo": "o/r", "file": "a.py", "symbol": "f", "attack_class": "xss", "verdict": "plausible", "confidence": "low"},
                {"repo": "o/r", "file": "b.py", "symbol": "g", "attack_class": "ssrf", "verdict": "confirmed", "confidence": "high"},
            ])
            write(os.path.join(root, "memory/skills/scanner-recall/leads.json"), [
                {"repo": "o/s", "file": "c.py", "symbol": "h", "attack_class": "path-file", "verdict": "confirmed", "confidence": "high"},
                {"repo": "o/t", "file": "d.py", "symbol": "i", "attack_class": "path-file", "status": "fixed upstream"},
            ])
            write(os.path.join(root, "memory/variant-candidates.json"), [
                {"repo": "o/u", "file": "e.ftl", "symbol": "j", "attack_class": "xss", "confidence": "medium"},
            ])
            write(os.path.join(root, "memory/skills/vuln-verify/verdicts.json"), [{"key": "o/u|e.ftl|j|xss"}])
            code, got = run("leads", "--state-root", root)
            self.assertEqual(code, 0)
            self.assertEqual([l["repo"] for l in got["leads"]], ["o/s", "o/r"])
            self.assertEqual(got["leads"][0]["source"], "scanner-recall")
            code, got = run("leads", "--state-root", root, "--repo", "O/R")
            self.assertEqual([l["file"] for l in got["leads"]], ["a.py"])

    def test_nothing_to_settle_marks_a_clean_skip(self):
        # A run whose requested lead was already settled stopped with no
        # disprover task and no skip marker, and the engine failed it on
        # required_tool_work. --mark-empty writes the marker.
        skipped_path = "memory/skills/vuln-verify/skipped.json"
        with tempfile.TemporaryDirectory() as root:
            done = {"repo": "o/r", "file": "a.py", "symbol": "f", "attack_class": "xss",
                    "verdict": "plausible", "report_key": "mk-done"}
            open_lead = dict(done, file="b.py", report_key="mk-open")
            write(os.path.join(root, "memory/findings-ledger.json"), [done, open_lead])
            write(os.path.join(root, "memory/skills/vuln-verify/verdicts.json"), [{"key": "o/r|a.py|f|xss"}])
            rid = "run_20261105T120000Z_vuln-verify_aaaaaa"

            # without --mark-empty nothing is written
            code, got = run("leads", "--state-root", root, "--key", "mk-done")
            self.assertEqual(code, 0)
            self.assertNotIn("skipped", got)
            self.assertFalse(os.path.exists(os.path.join(root, skipped_path)))
            # a skip needs a run id to file it under
            self.assertEqual(run("leads", "--state-root", root, "--key", "mk-done", "--mark-empty")[0], 2)

            for key in ("mk-done", "O/R|a.py|f|xss"):
                code, got = run("leads", "--state-root", root, "--key", key, "--mark-empty", "--run-id", rid)
                self.assertEqual((code, got["skipped"]), (0, True), key)
                self.assertEqual(got["reason"], f"requested lead {key.lower()} is not open")
            with open(os.path.join(root, skipped_path)) as f:
                rows = json.load(f)
            self.assertEqual([(r["run_id"], r["key"]) for r in rows], [(rid, "o/r|a.py|f|xss")], "one row per run")

            # an open requested lead, or any open lead without --key, is no skip
            for extra in (("--key", "mk-open"), ("--key", "o/r|b.py|f|xss"), ()):
                code, got = run("leads", "--state-root", root, "--mark-empty", "--run-id", rid + "b", *extra)
                self.assertNotIn("skipped", got, extra)
                self.assertEqual([l["file"] for l in got["leads"]], ["b.py"])

            # no open lead at all, or none for the requested repo
            code, got = run("leads", "--state-root", root, "--repo", "o/x", "--mark-empty", "--run-id", rid + "c")
            self.assertEqual((code, got["skipped"], got["reason"]), (0, True, "no open leads for o/x"))
            write(os.path.join(root, "memory/skills/vuln-verify/verdicts.json"),
                  [{"key": "o/r|a.py|f|xss"}, {"key": "o/r|b.py|f|xss"}])
            code, got = run("leads", "--state-root", root, "--mark-empty", "--run-id", rid + "d")
            self.assertEqual((code, got["skipped"], got["reason"], got["leads"]), (0, True, "no open leads", []))


LEAD = {"repo": "example-org/py-widget", "file": "widget/session/_session.py", "symbol": "_handle_inputs",
         "attack_class": "path-file", "verdict": "confirmed", "confidence": "high"}
LEAD_KEY = "example-org/py-widget|widget/session/_session.py|_handle_inputs|path-file"
OTHER = {"repo": "o/r", "file": "a.py", "symbol": "f", "attack_class": "xss", "verdict": "plausible", "confidence": "low"}


def event(root, run_id, status="completed", success=False, reason="refusal", error=None):
    """The engine's committed record of a vuln-verify run."""
    if error is None:
        error = "provider refused: omp exit 1: Refusal (cyber): blocked" if reason == "refusal" else "omp exit 1: boom"
    write(os.path.join(root, "memory/events", run_id + ".json"), {
        "run_id": run_id, "skill": "vuln-verify", "status": status, "skill_success": success,
        "attempt_log": [{"provider": "anthropic", "reason": reason}], "error": error,
    })


class Parking(unittest.TestCase):
    """A refused run writes no verdict, so its lead stays on top of leads and
    a schedule would retry it forever. Two refusals in a row park it."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = self.tmp.name
        write(os.path.join(self.root, "memory/skills/scanner-recall/leads.json"), [LEAD])
        write(os.path.join(self.root, "memory/findings-ledger.json"), [OTHER])

    def tearDown(self):
        self.tmp.cleanup()

    def claim(self, run_id, key=LEAD_KEY, *extra):
        return run("claim", "--state-root", self.root, "--key", key, "--run-id", run_id, *extra)

    def test_parks_after_two_refusals_and_only_a_forced_explicit_lead_runs(self):
        self.assertEqual(self.claim("run_20261015T194500Z_vuln-verify_aaaaaa")[0], 0)
        event(self.root, "run_20261015T194500Z_vuln-verify_aaaaaa")
        code, got = run("leads", "--state-root", self.root)
        self.assertEqual(code, 0)
        self.assertEqual(got["leads"][0]["key"], LEAD_KEY, "one refusal does not park")
        self.assertEqual(got["parked"], [])

        code, got = self.claim("run_20261015T201100Z_vuln-verify_bbbbbb")
        self.assertEqual((code, got["refusals"], got["parked"]), (0, 1, False))
        event(self.root, "run_20261015T201100Z_vuln-verify_bbbbbb")
        code, got = run("leads", "--state-root", self.root)
        self.assertEqual([l["file"] for l in got["leads"]], ["a.py"], "auto-pick moves on to the next lead")
        self.assertEqual(len(got["parked"]), 1)
        parked = got["parked"][0]
        self.assertEqual((parked["key"], parked["refusals"]), (LEAD_KEY, 2))
        self.assertEqual(parked["refused_runs"], ["run_20261015T194500Z_vuln-verify_aaaaaa", "run_20261015T201100Z_vuln-verify_bbbbbb"])

        # An explicit lead that is parked is a skip: nothing is claimed, so
        # the skip is no new refusal, and the run writes only skipped.json.
        code, got = self.claim("run_20261015T204500Z_vuln-verify_cccccc")
        self.assertEqual((code, got["refusals"], got["parked"], got["skipped"]), (1, 2, True, True))
        self.assertEqual(got["reason"], "lead parked after 2 refusals")
        with open(os.path.join(self.root, "memory/skills/vuln-verify/attempts.json")) as f:
            rows = json.load(f)
        self.assertEqual([r["run_id"] for r in rows], ["run_20261015T194500Z_vuln-verify_aaaaaa", "run_20261015T201100Z_vuln-verify_bbbbbb"])
        with open(os.path.join(self.root, "memory/skills/vuln-verify/skipped.json")) as f:
            skipped = json.load(f)
        self.assertEqual([(r["key"], r["run_id"], len(r["refused_runs"])) for r in skipped], [(LEAD_KEY, "run_20261015T204500Z_vuln-verify_cccccc", 2)])
        self.assertEqual(run("leads", "--state-root", self.root)[1]["parked"][0]["refusals"], 2, "a skip does not reset the count")

        # Forced, it runs; claim says so.
        code, got = self.claim("run_20261015T204500Z_vuln-verify_cccccc", LEAD_KEY, "--force")
        self.assertEqual((code, got["refusals"], got["parked"], got["forced"]), (0, 2, True, True))
        with open(os.path.join(self.root, "memory/skills/vuln-verify/attempts.json")) as f:
            rows = json.load(f)
        self.assertEqual([r.get("outcome") for r in rows], ["refused", "refused", None], "ended runs are stamped")
        self.assertTrue(all(r["key"] == LEAD_KEY for r in rows))

        code, got = run("leads", "--state-root", self.root, "--park-after", "3")
        self.assertEqual(got["leads"][0]["key"], LEAD_KEY, "park_after is configurable")

    def test_only_ended_refused_runs_count(self):
        self.claim("run_20261015T194500Z_vuln-verify_aaaaaa")
        event(self.root, "run_20261015T194500Z_vuln-verify_aaaaaa")
        # Refused without the opt-in prefix: the attempt log still says so.
        self.claim("run_20261015T201100Z_vuln-verify_bbbbbb")
        event(self.root, "run_20261015T201100Z_vuln-verify_bbbbbb", error="omp exit 1: Refusal (cyber): blocked")
        self.claim("run_20261015T204500Z_vuln-verify_cccccc", LEAD_KEY, "--force")
        event(self.root, "run_20261015T204500Z_vuln-verify_cccccc", status="running", error="")
        code, got = run("leads", "--state-root", self.root)
        self.assertEqual(got["parked"][0]["refusals"], 2, "a run still going is not counted")
        # A run that got past the refusal (it failed later, or succeeded)
        # resets the count.
        event(self.root, "run_20261015T204500Z_vuln-verify_cccccc", reason="", error="omp exit 1: boom")
        code, got = run("leads", "--state-root", self.root)
        self.assertEqual(got["parked"], [])
        self.assertEqual(got["leads"][0]["key"], LEAD_KEY)

    def test_a_verdict_settles_a_parked_lead(self):
        for rid in ["run_20261015T194500Z_vuln-verify_aaaaaa", "run_20261015T201100Z_vuln-verify_bbbbbb"]:
            self.claim(rid)
            event(self.root, rid)
        write(os.path.join(self.root, "memory/skills/vuln-verify/verdicts.json"), [{"key": LEAD_KEY}])
        code, got = run("leads", "--state-root", self.root)
        self.assertEqual((got["parked"], [l["file"] for l in got["leads"]]), ([], ["a.py"]))

    def test_claim_needs_a_lead_key_and_a_run_id(self):
        self.assertEqual(run("claim", "--state-root", self.root, "--key", LEAD_KEY)[0], 2)
        self.assertEqual(self.claim("run_x", key="example-org/py-widget")[0], 2)
        self.assertEqual(self.claim("../../etc/passwd")[0], 2)
        self.assertFalse(os.path.exists(os.path.join(self.root, "memory/skills/vuln-verify/attempts.json")))


class Cite(unittest.TestCase):
    def test_file_symbol_and_line(self):
        with tempfile.TemporaryDirectory() as repo:
            write(os.path.join(repo, "app.py"), "def handler():\n    pass\n")
            self.assertEqual(run("cite", "--repo-dir", repo, "--file", "app.py", "--symbol", "App.handler", "--line", "2")[0], 0)
            code, got = run("cite", "--repo-dir", repo, "--file", "app.py", "--symbol", "missing", "--line", "9")
            self.assertEqual(code, 1)
            self.assertEqual(len(got["problems"]), 2)
            self.assertEqual(run("cite", "--repo-dir", repo, "--file", "nope.py")[0], 1)
            self.assertEqual(run("cite", "--repo-dir", repo, "--file", "../etc/passwd")[0], 2)


class Untouched(unittest.TestCase):
    def test_only_the_poc_path_may_change(self):
        with tempfile.TemporaryDirectory() as repo:
            git(repo, "init", "-q")
            write(os.path.join(repo, "app.py"), "x = 1\n")
            git(repo, "add", "-A")
            git(repo, "commit", "-q", "-m", "init")
            base = subprocess.run(["git", "-C", repo, "rev-parse", "HEAD"], capture_output=True, text=True).stdout.strip()
            write(os.path.join(repo, "tests/vv_poc_x.py"), "assert True\n")
            code, got = run("untouched", "--repo-dir", repo, "--base", base, "--allow", "tests/vv_poc_*")
            self.assertEqual(code, 0, got)
            self.assertEqual(got["allowed_changes"], ["tests/vv_poc_x.py"])
            write(os.path.join(repo, "app.py"), "x = 2\n")
            code, got = run("untouched", "--repo-dir", repo, "--base", base, "--allow", "tests/vv_poc_*")
            self.assertEqual(code, 1)
            self.assertEqual(got["edited_outside_allow"], ["app.py"])


class Record(unittest.TestCase):
    def test_confirmed_needs_every_proof(self):
        with tempfile.TemporaryDirectory() as root:
            for drop in ("threat_model", "poc", "fail_pass", "patch", "untouched_ok"):
                rec = dict(CONFIRMED)
                del rec[drop]
                self.assertEqual(run("record", "--state-root", root, json.dumps(rec))[0], 1, drop)
            refuted = dict(CONFIRMED, disprover={"verdict": "refuted", "reason": "needs admin"})
            self.assertEqual(run("record", "--state-root", root, json.dumps(refuted))[0], 1)
            no_flip = dict(CONFIRMED, fail_pass={"unpatched": "bug_shown", "patched": "bug_shown"})
            self.assertEqual(run("record", "--state-root", root, json.dumps(no_flip))[0], 1)
            self.assertFalse(os.path.exists(os.path.join(root, "memory/skills/vuln-verify/verdicts.json")))

    def test_upserts_and_settles_the_ledger_row(self):
        with tempfile.TemporaryDirectory() as root, tempfile.TemporaryDirectory() as repo:
            base = make_confirmed_repo(repo)
            write(os.path.join(root, "memory/findings-ledger.json"), [
                {"fingerprint": "o/r|path-file|app.py|handler|x", "verdict": "plausible"},
                {"fingerprint": "other", "verdict": "plausible"},
            ])
            rec = dict(CONFIRMED, fingerprint="o/r|path-file|app.py|handler|x", head_sha=base,
                       poc=dict(CONFIRMED["poc"], path="poc.sh", command="sh poc.sh"), patch=FIX_PATCH)
            code, got = run("record", "--state-root", root, "--repo-dir", repo, json.dumps(rec))
            self.assertEqual(code, 0, got)
            self.assertTrue(got["ledger_updated"])
            # the verdict carries the engine's own re-run, not just the model's strings
            with open(os.path.join(root, "memory/skills/vuln-verify/verdicts.json")) as f:
                saved = json.load(f)[0]
            self.assertTrue(saved["reexec"]["reran"])
            self.assertTrue(saved["reexec"]["unpatched"]["marker_present"])
            self.assertFalse(saved["reexec"]["patched"]["marker_present"])
            rejected = {"repo": "o/r", "file": "app.py", "symbol": "handler", "attack_class": "path-file",
                        "verdict": "rejected", "head_sha": "b" * 40, "reason": "fixed upstream",
                        "disprover": {"verdict": "refuted", "reason": "guard present at HEAD"}}
            self.assertEqual(run("record", "--state-root", root, json.dumps(rejected))[0], 0)
            with open(os.path.join(root, "memory/skills/vuln-verify/verdicts.json")) as f:
                rows = json.load(f)
            self.assertEqual([r["verdict"] for r in rows], ["rejected"])
            with open(os.path.join(root, "memory/findings-ledger.json")) as f:
                ledger = json.load(f)
            self.assertEqual([r["verdict"] for r in ledger], ["confirmed", "plausible"])

    def test_confirmed_needs_repo_dir_to_reexecute(self):
        with tempfile.TemporaryDirectory() as root, tempfile.TemporaryDirectory() as repo:
            base = make_confirmed_repo(repo)
            rec = dict(CONFIRMED, head_sha=base,
                       poc=dict(CONFIRMED["poc"], path="poc.sh", command="sh poc.sh"), patch=FIX_PATCH)
            # shape is valid, but without --repo-dir the PoC cannot be re-run
            code, got = run("record", "--state-root", root, json.dumps(rec))
            self.assertEqual(code, 1, got)
            self.assertFalse(os.path.exists(os.path.join(root, "memory/skills/vuln-verify/verdicts.json")))

    def test_confirmed_refused_when_poc_does_not_reproduce(self):
        with tempfile.TemporaryDirectory() as root, tempfile.TemporaryDirectory() as repo:
            base = make_confirmed_repo(repo)
            # a PoC that never prints the marker: a fabricated / wishful confirm
            write(os.path.join(repo, "poc.sh"), '#!/bin/sh\necho "looks fine, nothing to see"\n')
            rec = dict(CONFIRMED, head_sha=base,
                       poc=dict(CONFIRMED["poc"], path="poc.sh", command="sh poc.sh"), patch=FIX_PATCH)
            code, got = run("record", "--state-root", root, "--repo-dir", repo, json.dumps(rec))
            self.assertEqual(code, 1, got)
            self.assertTrue(any("bug_marker absent" in p for p in got["problems"]), got)

    def test_confirmed_refused_when_patch_does_not_fix(self):
        with tempfile.TemporaryDirectory() as root, tempfile.TemporaryDirectory() as repo:
            base = make_confirmed_repo(repo)
            noop = "--- a/app.py\n+++ b/app.py\n@@ -1,2 +1,2 @@\n-import sys\n+import sys  # noop\n \n"
            rec = dict(CONFIRMED, head_sha=base,
                       poc=dict(CONFIRMED["poc"], path="poc.sh", command="sh poc.sh"), patch=noop)
            code, got = run("record", "--state-root", root, "--repo-dir", repo, json.dumps(rec))
            self.assertEqual(code, 1, got)
            self.assertTrue(any("still present after the patch" in p for p in got["problems"]), got)

    def test_confirmed_needs_bug_marker(self):
        with tempfile.TemporaryDirectory() as root, tempfile.TemporaryDirectory() as repo:
            base = make_confirmed_repo(repo)
            poc = {k: v for k, v in CONFIRMED["poc"].items() if k != "bug_marker"}
            rec = dict(CONFIRMED, head_sha=base, poc=dict(poc, path="poc.sh", command="sh poc.sh"), patch=FIX_PATCH)
            code, got = run("record", "--state-root", root, "--repo-dir", repo, json.dumps(rec))
            self.assertEqual(code, 1, got)
            self.assertTrue(any("bug_marker" in p for p in got["problems"]), got)

    def test_bad_head_sha_keeps_tracked_edits_and_dirty_clone_is_refused(self):
        with tempfile.TemporaryDirectory() as root, tempfile.TemporaryDirectory() as repo:
            make_confirmed_repo(repo)
            write(os.path.join(repo, "app.py"), VULN_APP + "# operator edit\n")
            rec = dict(CONFIRMED, head_sha="b" * 40,
                       poc=dict(CONFIRMED["poc"], path="poc.sh", command="sh poc.sh"), patch=FIX_PATCH)
            code, got = run("record", "--state-root", root, "--repo-dir", repo, json.dumps(rec))
            self.assertEqual(code, 1, got)
            self.assertTrue(any("tracked uncommitted changes" in p for p in got["problems"]), got)
            with open(os.path.join(repo, "app.py")) as f:
                self.assertIn("# operator edit", f.read())
            # a clean clone with a bad head_sha fails the reset and is left where it was
            git(repo, "checkout", "--", ".")
            head = subprocess.run(["git", "-C", repo, "rev-parse", "HEAD"], capture_output=True, text=True).stdout
            code, got = run("record", "--state-root", root, "--repo-dir", repo, json.dumps(rec))
            self.assertEqual(code, 1, got)
            self.assertTrue(any("could not reset" in p for p in got["problems"]), got)
            self.assertEqual(head, subprocess.run(["git", "-C", repo, "rev-parse", "HEAD"], capture_output=True, text=True).stdout)

    def test_workspace_as_repo_dir_is_refused(self):
        with tempfile.TemporaryDirectory() as root:
            base = make_confirmed_repo(root)
            rec = dict(CONFIRMED, head_sha=base,
                       poc=dict(CONFIRMED["poc"], path="poc.sh", command="sh poc.sh"), patch=FIX_PATCH)
            code, got = run("record", "--state-root", root, "--repo-dir", root, json.dumps(rec))
            self.assertEqual(code, 1, got)
            self.assertTrue(any("overlaps it" in p for p in got["problems"]), got)

    def test_relative_patch_path_reads_from_state_root(self):
        with tempfile.TemporaryDirectory() as root, tempfile.TemporaryDirectory() as repo:
            base = make_confirmed_repo(repo)
            write(os.path.join(root, CONFIRMED["patch"]), FIX_PATCH)
            rec = dict(CONFIRMED, head_sha=base,
                       poc=dict(CONFIRMED["poc"], path="poc.sh", command="sh poc.sh"))
            env = {k: v for k, v in os.environ.items() if k != "DIEL_RUN_ID"}
            # run from inside the clone, where the relative path does not exist
            res = subprocess.run([sys.executable, "-B", os.path.abspath(VV), "record", "--state-root", root,
                                  "--repo-dir", repo, json.dumps(rec)],
                                 capture_output=True, text=True, env=env, cwd=repo)
            got = json.loads(res.stdout)
            self.assertEqual(res.returncode, 0, got)
            self.assertTrue(got["ok"], got)

    def test_every_verdict_needs_the_disprover_reply(self):
        # Runs that recorded a rejection or needs_env with no disprover task
        # were failed by the engine on required_tool_work after the run. record
        # now refuses them while the run can still call the task.
        base = {"repo": "o/r", "file": "a.py", "symbol": "f", "attack_class": "xss", "head_sha": "d" * 40,
                "reason": "no boundary crossed", "missing": "a FreeBSD VM"}
        with tempfile.TemporaryDirectory() as root:
            for verdict in ("rejected", "needs_env"):
                rec = dict(base, verdict=verdict)
                code, got = run("record", "--state-root", root, json.dumps(rec))
                self.assertEqual(code, 1, verdict)
                self.assertTrue(any("disprover" in p for p in got["problems"]), got)
                for bad in ({"verdict": "could_not_refute", "reason": " "}, {"verdict": "maybe", "reason": "x"}, "refuted"):
                    code, got = run("record", "--state-root", root, json.dumps(dict(rec, disprover=bad)))
                    self.assertEqual(code, 1, (verdict, bad))
                rec["disprover"] = {"verdict": "refuted", "reason": "admin-only setting"}
                self.assertEqual(run("record", "--state-root", root, json.dumps(rec))[0], 0, verdict)
                with open(os.path.join(root, "memory/skills/vuln-verify/verdicts.json")) as f:
                    self.assertEqual([r["verdict"] for r in json.load(f)], [verdict], "only the record with the reply landed")
            # a confirmed record without the reply is refused before any re-run
            rec = {k: v for k, v in CONFIRMED.items() if k != "disprover"}
            code, got = run("record", "--state-root", root, json.dumps(rec))
            self.assertEqual(code, 1)
            self.assertTrue(any("every verdict needs disprover" in p for p in got["problems"]), got)

    def test_needs_env_names_what_is_missing(self):
        with tempfile.TemporaryDirectory() as root:
            rec = {"repo": "o/r", "file": "a.c", "attack_class": "memory", "verdict": "needs_env", "head_sha": "c" * 40,
                   "disprover": {"verdict": "could_not_refute", "reason": "no PoC to re-run; path reachable"}}
            self.assertEqual(run("record", "--state-root", root, json.dumps(rec))[0], 1)
            rec["missing"] = "a FreeBSD VM"
            self.assertEqual(run("record", "--state-root", root, json.dumps(rec))[0], 0)


if __name__ == "__main__":
    unittest.main()
