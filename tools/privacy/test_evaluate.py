import io
import json
from pathlib import Path
import tempfile
import unittest

if __package__:
    from .evaluate import check_regression, local_corpus
else:
    from evaluate import check_regression, local_corpus


class RegressionTest(unittest.TestCase):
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
