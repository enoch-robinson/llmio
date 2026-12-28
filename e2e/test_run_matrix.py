import tempfile
import unittest
import urllib.error
from unittest.mock import patch

if __package__:
    from . import run_matrix as rm
else:
    import run_matrix as rm


@patch.object(rm.time, "sleep")
@patch.object(rm, "http")
@patch.object(rm.subprocess, "Popen")
class StubStartTest(unittest.TestCase):
    def setUp(self):
        workdir = tempfile.TemporaryDirectory()
        self.addCleanup(workdir.cleanup)
        self.stub = rm.Stub(workdir.name)

    def test_refused_then_ready(self, popen, http, sleep):
        proc = popen.return_value
        proc.poll.return_value = None
        http.side_effect = [urllib.error.URLError(ConnectionRefusedError()), (200, "")]
        self.stub.start()
        self.assertEqual(http.call_count, 2)
        sleep.assert_called_once()
        proc.terminate.assert_not_called()

    def test_never_ready_reaps_child(self, popen, http, sleep):
        proc = popen.return_value
        proc.poll.return_value = None
        http.side_effect = urllib.error.URLError(ConnectionRefusedError())
        with self.assertRaises(RuntimeError):
            self.stub.start()
        self.assertEqual(http.call_count, 60)
        proc.terminate.assert_called_once()
        proc.wait.assert_called_once()

    def test_unexpected_error_is_not_retried(self, popen, http, sleep):
        proc = popen.return_value
        proc.poll.return_value = None
        for error in (urllib.error.URLError(PermissionError()), ValueError("invalid response")):
            with self.subTest(error=error):
                http.side_effect = error
                with self.assertRaises(type(error)) as caught:
                    self.stub.start()
                self.assertIs(caught.exception, error)
                sleep.assert_not_called()
                proc.terminate.assert_called_once()
                proc.wait.assert_called_once()
                proc.reset_mock()


if __name__ == "__main__":
    unittest.main()
