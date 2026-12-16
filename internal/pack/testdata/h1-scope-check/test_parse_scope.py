"""Run: python3 -B -m unittest test_parse_scope -v"""
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

HELPER = str(Path(__file__).resolve().parents[4] / "examples" / "security" / "skills" / "h1-scope-check" / "parse_scope.py")

HEADER = "identifier,asset_type,eligible_for_submission,eligible_for_bounty,max_severity,instruction\n"


def run(csv_text):
    with tempfile.NamedTemporaryFile("w", suffix=".csv", delete=False, encoding="utf-8") as fh:
        fh.write(csv_text)
        path = fh.name
    try:
        p = subprocess.run([sys.executable, "-B", HELPER, path], capture_output=True, text=True)
        return p.returncode, (json.loads(p.stdout) if p.stdout.strip() else None), p.stderr
    finally:
        os.unlink(path)


class ParseScope(unittest.TestCase):
    def test_splits_on_eligible_for_submission(self):
        csv_text = HEADER + (
            "example.com,URL,true,true,critical,\n"
            "status.example.com,URL,false,false,none,Server-side DoS is out of scope\n"
        )
        code, out, err = run(csv_text)
        self.assertEqual(code, 0, err)
        self.assertEqual([e["identifier"] for e in out["in_scope"]], ["example.com"])
        self.assertEqual([e["identifier"] for e in out["out_of_scope"]], ["status.example.com"])
        self.assertEqual(out["counts"], {"in_scope": 1, "out_of_scope": 1, "skipped": 0})

    def test_keeps_bounty_severity_and_instruction_per_entry(self):
        csv_text = HEADER + "customers.example.com,URL,true,false,high,DoS out of scope here\n"
        _, out, _ = run(csv_text)
        e = out["in_scope"][0]
        self.assertEqual(e["eligible_for_bounty"], "false")
        self.assertEqual(e["max_severity"], "high")
        self.assertEqual(e["instruction"], "DoS out of scope here")

    def test_quoted_commas_and_newlines_are_one_record(self):
        csv_text = HEADER + '"a.com","URL",true,true,high,"line one, with comma\nline two"\n'
        code, out, err = run(csv_text)
        self.assertEqual(code, 0, err)
        self.assertEqual(out["counts"]["in_scope"], 1)
        self.assertIn("line two", out["in_scope"][0]["instruction"])

    def test_empty_or_missing_eligibility_is_out_of_scope(self):
        csv_text = HEADER + "a.com,URL,,true,high,\nb.com,URL,TRUE,true,high,\n"
        _, out, _ = run(csv_text)
        self.assertEqual([e["identifier"] for e in out["out_of_scope"]], ["a.com"])
        self.assertEqual([e["identifier"] for e in out["in_scope"]], ["b.com"])

    def test_a_row_with_no_identifier_is_skipped_not_in_scope(self):
        csv_text = HEADER + ",URL,true,true,high,\n"
        _, out, _ = run(csv_text)
        self.assertEqual(out["counts"], {"in_scope": 0, "out_of_scope": 0, "skipped": 1})

    def test_missing_file_fails_cleanly(self):
        p = subprocess.run([sys.executable, "-B", HELPER, "/no/such/file.csv"], capture_output=True, text=True)
        self.assertEqual(p.returncode, 1)
        self.assertIn("cannot read", p.stderr)


if __name__ == "__main__":
    unittest.main()
