import json
import os
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
SR = os.path.join(HERE, "..", "..", "..", "..", "examples", "security", "skills", "scanner-recall", "sr.py")


def write(path, data):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8") as f:
        f.write(data if isinstance(data, str) else json.dumps(data))


def adv(ghsa, **kw):
    a = {
        "ghsa_id": ghsa, "type": "reviewed", "severity": "medium", "summary": "Path traversal in extractor",
        "published_at": "2026-10-15T10:00:00Z", "withdrawn_at": None,
        "source_code_location": "https://github.com/o/r",
        "references": ["https://github.com/o/r/commit/" + "a" * 40],
        "vulnerabilities": [{"package": {"ecosystem": "pip", "name": "r"}}],
        "cwes": [{"cwe_id": "CWE-22", "name": "Path Traversal"}],
    }
    a.update(kw)
    return a


class Candidates(unittest.TestCase):
    def run_sr(self, advisories, *args, ledger=None):
        with tempfile.TemporaryDirectory() as root:
            path = os.path.join(root, "adv.json")
            write(path, advisories)
            if ledger is not None:
                write(os.path.join(root, "memory", "scanner-recall.json"), ledger)
            res = subprocess.run([sys.executable, "-B", SR, "candidates", "--advisories", path, "--state-root", root, *args],
                                 capture_output=True, text=True)
            return res.returncode, json.loads(res.stdout) if res.stdout.strip() else None

    def test_real_shapes_that_crashed_the_inline_filter(self):
        # 2026-10-15: one run treated references as dicts (TypeError: string
        # indices must be integers), another indexed an empty vulnerabilities
        # list (IndexError). Both shapes are normal API output.
        code, got = self.run_sr([
            adv("GHSA-qhrr-8q5h-9q3h", vulnerabilities=[]),
            adv("GHSA-wv6g-x823-wx9m", vulnerabilities=None, references=None),
            adv("GHSA-mm27-mwq9-fr5g", references=[{"url": "https://github.com/o/r/commit/" + "b" * 40}],
                vulnerabilities=[{"package": None}, {"package": {"ecosystem": "Go", "name": "m"}}]),
        ])
        self.assertEqual(code, 0)
        self.assertEqual([c["ghsa"] for c in got["candidates"]], ["GHSA-qhrr-8q5h-9q3h", "GHSA-mm27-mwq9-fr5g"])
        self.assertEqual(got["candidates"][0]["ecosystems"], [])
        self.assertEqual(got["candidates"][1]["fix_commits"], ["b" * 40])
        self.assertEqual(got["candidates"][1]["ecosystems"], ["go"])
        self.assertEqual(got["skipped"]["no_fix_commit"], 1)

    def test_filters_ledger_withdrawn_foreign_commits_and_ecosystems(self):
        code, got = self.run_sr([
            adv("GHSA-fr26-jjhm-638c"),
            adv("GHSA-2222-3333-4444", withdrawn_at="2026-10-15T00:00:00Z"),
            # A commit in another repo (a dependency's fix) is not this advisory's fix.
            adv("GHSA-5555-6666-7777", references=["https://github.com/other/dep/commit/" + "c" * 40]),
            adv("GHSA-8888-9999-cccc", vulnerabilities=[{"package": {"ecosystem": "npm", "name": "x"}}]),
            adv("GHSA-ffff-gggg-hhhh", references=[
                "https://github.com/o/r/pull/12/commits/" + "d" * 40,
                "https://github.com/O/R/commit/" + "d" * 7,
                "https://nvd.nist.gov/vuln/detail/CVE-2026-1",
            ]),
        ], "--ecosystems", "pip, go", ledger=[{"ghsa": "GHSA-fr26-jjhm-638c", "result": "miss"}])
        self.assertEqual(code, 0)
        self.assertEqual([c["ghsa"] for c in got["candidates"]], ["GHSA-ffff-gggg-hhhh"])
        self.assertEqual(got["candidates"][0]["fix_commits"], ["d" * 40])
        self.assertEqual(got["candidates"][0]["repo"], "o/r")
        self.assertEqual(got["candidates"][0]["cwes"], ["CWE-22"])
        self.assertEqual(got["skipped"], {"withdrawn": 1, "not_reviewed": 0, "in_ledger": 1, "no_fix_commit": 1, "ecosystem": 1})

    def test_repo_from_commit_when_source_location_is_not_github(self):
        code, got = self.run_sr([adv("GHSA-jjjj-mmmm-pppp", source_code_location="", references=[
            "https://github.com/a/b.git", "https://github.com/a/b/commit/" + "e" * 12])])
        self.assertEqual(code, 0)
        self.assertEqual(got["candidates"][0]["repo"], "a/b")
        self.assertEqual(got["candidates"][0]["fix_commits"], ["e" * 12])

    def test_explicit_ghsa_is_kept_even_when_measured(self):
        one = adv("GHSA-fr26-jjhm-638c")
        code, got = self.run_sr(one, "--ghsa", "ghsa-fr26-jjhm-638c", ledger=[{"ghsa": "GHSA-fr26-jjhm-638c"}])
        self.assertEqual(code, 0)
        self.assertEqual(len(got["candidates"]), 1)
        self.assertTrue(got["candidates"][0]["in_ledger"])
        code, got = self.run_sr([one], "--ghsa", "not-an-id")
        self.assertEqual(code, 2)

    def test_limit_keeps_api_order(self):
        rows = [adv("GHSA-%s-2222-3333" % k) for k in ("cccc", "ffff", "gggg")]
        code, got = self.run_sr(rows, "--limit", "2")
        self.assertEqual(code, 0)
        self.assertEqual(got["total"], 3)
        self.assertEqual([c["ghsa"] for c in got["candidates"]], ["GHSA-cccc-2222-3333", "GHSA-ffff-2222-3333"])

    def test_bad_input_exits_2(self):
        # gh api's error text mixed in by 2>&1, an API error object, a broken ledger.
        for data in ("gh: Not Found (HTTP 404)\n[]", {"message": "Bad credentials"}):
            code, got = self.run_sr(data)
            self.assertEqual(code, 2, data)
            self.assertIn("error", got)
        code, got = self.run_sr([adv("GHSA-cccc-2222-3333")], ledger={"ghsa": "x"})
        self.assertEqual(code, 2)


if __name__ == "__main__":
    unittest.main()
