import io
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

if __package__:
    from .evaluate import check_regression, local_corpus, main
else:
    from evaluate import check_regression, local_corpus, main


class RegressionTest(unittest.TestCase):
    def test_credential_scope_reports(self):
        with tempfile.TemporaryDirectory() as directory, patch("subprocess.run") as run:
            path = Path(directory) / "cases.jsonl"
            path.write_text('{"text":"demo","gold":{"CREDENTIAL":[]}}\n')
            report = Path(directory) / "report.json"
            run.return_value.returncode = 0
            run.return_value.stdout = 'SCORE {"CREDENTIAL":{"TP":0,"FP":0,"FN":0,"Visible":0}}\n'
            reports = {}
            for scope in (None, "expanded", "focused"):
                argv = ["evaluate.py", "--local", str(path), "--write-baseline", str(report)]
                if scope:
                    argv.extend(["--credential-scope", scope])
                with patch("sys.argv", argv), patch("sys.stdout", new_callable=io.StringIO) as output:
                    main()
                expected = scope or "expanded"
                self.assertIn(f"credential_scope={expected}, personal=true", output.getvalue())
                self.assertEqual(run.call_args.kwargs["env"]["LLMIO_TEST_CREDENTIAL_SCOPE"], expected)
                reports[scope] = json.loads(report.read_text())
            self.assertEqual(reports[None], reports["expanded"])
            self.assertEqual(set(reports[None]["input"]), {"sha256", "credential_scope"})
            self.assertEqual(reports[None]["input"]["credential_scope"], "expanded")
            self.assertEqual(reports["focused"]["input"], dict(reports[None]["input"], credential_scope="focused"))
            with self.assertRaisesRegex(SystemExit, "Incompatible"):
                check_regression(reports[None], reports["focused"])

    def test_request_keeps_structure_and_order(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "requests.jsonl"
            request = {"messages": [{"role": "tool", "content": '{"password":"demo-only"}'}],
                       "metadata": {"request_id": 1923000000000000002}}
            row = {"request": request, "gold": {"CREDENTIAL": ["demo-only"], "CARD": []}}
            path.write_text(json.dumps(row))
            normalized = io.StringIO()
            local_corpus([path], normalized)
            result = json.loads(normalized.getvalue())
            self.assertEqual(result, row)
            self.assertEqual(list(result["request"]), list(request))
            for bad in (dict(row, text="demo-only"), dict(row, request=[]), dict(row, request={})):
                path.write_text(json.dumps(bad))
                with self.assertRaisesRegex(SystemExit, "Invalid local annotation"):
                    local_corpus([path], io.StringIO())
            # A normal JSON dict decoder silently discards the first value.
            path.write_text('{"request":{"content":"demo-only","content":"ok"},"gold":{"CREDENTIAL":[]}}')
            with self.assertRaisesRegex(SystemExit, "Invalid local annotation"):
                local_corpus([path], io.StringIO())

    def test_errors_cannot_move_between_documents(self):
        group = {"input": {"sha256": "same"}, "scores": {"local-1/CARD": {"FN": 1}}}
        before = dict(group, documents={"local-1#1/CARD": {"FN": 1}})
        after = dict(group, documents={"local-1#2/CARD": {"FN": 1}})
        with self.assertRaisesRegex(SystemExit, "local-1#2/CARD FN: 0 -> 1"):
            check_regression(before, after)
        with self.assertRaisesRegex(SystemExit, "Incompatible"):
            check_regression(before, group)
        check_regression(before, dict(group, documents={}))
        check_regression(group, group)

    def test_local_annotations(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "private-name.jsonl"
            row = {"text": "password = 'demo-only'", "gold": {"CREDENTIAL": ["demo-only"], "CARD": []}}
            path.write_text(json.dumps(row))
            normalized = io.StringIO()
            self.assertEqual(local_corpus([path], normalized), [("local-1", 1, 1, "local-1")])
            self.assertEqual(json.loads(normalized.getvalue()), row)
            for invalid in ({"CREDENTIAL": ["wrong"]}, {"CREDENTAL": []}, {"CARD": "demo-only"}, {}):
                path.write_text(json.dumps(dict(row, gold=invalid)))
                with self.assertRaisesRegex(SystemExit, "^Invalid local annotation at local-1:1$"):
                    local_corpus([path], io.StringIO())

    def test_local_categories_match_go_builtins(self):
        valid = {
            "ADDRESS", "API_KEY", "BIRTHDAY", "CARD", "CREDENTIAL", "DB_PASSWORD",
            "EMAIL", "IBAN", "ID", "MAC", "PASSPORT", "PASSWORD", "PERSON",
            "PHONE", "PLATE", "PRIVATE_KEY", "SECRET", "SSN", "TOKEN", "USCC",
        }
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "categories.jsonl"
            for kind in sorted(valid):
                row = {"text": "demo", "gold": {kind: []}}
                path.write_text(json.dumps(row))
                normalized = io.StringIO()
                self.assertEqual(local_corpus([path], normalized), [("local-1", 1, 1, "local-1")], kind)
                self.assertEqual(json.loads(normalized.getvalue()), row)
            for kind in ("INFRA", "MIXED", "REDACTED", "CREDENTAL", "CARD_TYPE",
                         "CREDENTIAL_EXACT", "API_KEY_EXACT", ""):
                path.write_text(json.dumps({"text": "demo", "gold": {kind: []}}))
                with self.assertRaisesRegex(SystemExit, "^Invalid local annotation at local-1:1$"):
                    local_corpus([path], io.StringIO())
