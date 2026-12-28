#!/usr/bin/env python3
"""Local-only LLMIO OCR worker. No model downloads, text logging or TCP listener."""
import csv
import io
import json
import os
import shutil
import socketserver
import subprocess
import threading
from http.server import BaseHTTPRequestHandler

SOCKET = os.environ["LLMIO_PRIVACY_SOCKET"]
LANG = os.getenv("LLMIO_OCR_LANG", "eng")
MIN_CONF = float(os.getenv("LLMIO_OCR_MIN_CONF", "60"))
TESSERACT = shutil.which("tesseract")

def recognize(raw):
    if not TESSERACT:
        raise ValueError
    run = subprocess.run(
        [TESSERACT, "stdin", "stdout", "-l", LANG, "--psm", "6", "-c", "tessedit_create_tsv=1"],
        input=raw, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
        check=True, timeout=4, env={**os.environ, "OMP_THREAD_LIMIT": "1"},
    )
    rows = csv.DictReader(io.StringIO(run.stdout.decode()), delimiter="\t",
                          quoting=csv.QUOTE_NONE)
    # Group words by line: one token can cover multiple OCR word boxes.
    lines = {}
    for row in rows:
        if row["level"] != "5":
            continue
        if not row["text"] or float(row["conf"]) < MIN_CONF:
            raise ValueError
        key = tuple(row[k] for k in ("page_num", "block_num", "par_num", "line_num"))
        x, y, w, h = (int(row[k]) for k in ("left", "top", "width", "height"))
        lines.setdefault(key, []).append((x, y, x + w, y + h, row["text"]))
    boxes = []
    for line in lines.values():
        left, top, right, bottom, words = zip(*line)
        text = " ".join(words)
        if len(words) > 1:
            text += "\n" + "".join(words)
        boxes.append(dict(x=min(left), y=min(top), w=max(right)-min(left),
                          h=max(bottom)-min(top), text=text))
    return {"boxes": boxes, "complete": bool(boxes)}


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        try:
            fn, limit, slots = routes[self.path]
            size = int(self.headers["Content-Length"])
            if not 0 < size <= limit or not slots.acquire(False):
                raise ValueError
            try:
                data = self.rfile.read(size)
                if len(data) != size:
                    raise ValueError
                body = json.dumps(fn(data)).encode()
                if len(body) > 1 << 20:
                    raise ValueError
            finally:
                slots.release()
        except Exception:
            self.send_response(503)
            self.end_headers()
            return
        self.send_response(200)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


class Server(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True

    def handle_error(self, *args):
        pass


routes = {
    "/health": (lambda _: {"ocr": bool(TESSERACT)}, 16, threading.BoundedSemaphore(1)),
    "/ocr": (recognize, 24 << 20, threading.BoundedSemaphore(2)),
}

if __name__ == "__main__":
    if not TESSERACT:
        raise SystemExit("install tesseract")
    os.umask(0o177)
    with Server(SOCKET, Handler) as server:
        try:
            server.serve_forever()
        finally:
            os.unlink(SOCKET)
