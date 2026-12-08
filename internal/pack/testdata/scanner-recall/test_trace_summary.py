import json
import subprocess
import tempfile
import unittest
from pathlib import Path


class TraceSummaryTests(unittest.TestCase):
    def test_records_task_context_without_child_content(self):
        with tempfile.TemporaryDirectory() as tmp:
            trace = Path(tmp) / "omp.jsonl"
            trace.write_text("\n".join(json.dumps(row) for row in [
                {"type": "tool_execution_start", "toolName": "task", "toolCallId": "a",
                 "args": {"context": "repo-scan:hunt\nprivate lead", "tasks": [{}, {}]}},
                {"type": "tool_execution_end", "toolName": "task", "toolCallId": "a", "isError": False,
                 "result": {"content": [{"text": "private lead"}]}},
            ]) + "\n")
            script = Path(__file__).resolve().parents[4] / "examples" / "security" / "skills" / "scanner-recall" / "sr.py"
            result = subprocess.run(["python3", str(script), "trace-summary", "--trace", str(trace)],
                                    check=True, capture_output=True, text=True)
            data = json.loads(result.stdout)
            self.assertEqual(data["task_calls"], [{"context": "repo-scan:hunt", "children": 2,
                                                    "ended": True, "errored": False}])
            self.assertNotIn("private lead", result.stdout)


if __name__ == "__main__":
    unittest.main()
