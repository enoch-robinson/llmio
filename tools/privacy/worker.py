#!/usr/bin/env python3
"""Local-only LLMIO detector. No model downloads, text logging or TCP listener."""
import csv
import io
import json
import os
import re
import shutil
import socketserver
import subprocess
import threading
from http.server import BaseHTTPRequestHandler
from pathlib import Path

SOCKET = os.environ["LLMIO_PRIVACY_SOCKET"]
LANG = os.getenv("LLMIO_OCR_LANG", "eng")
MIN_CONF = float(os.getenv("LLMIO_OCR_MIN_CONF", "60"))
TESSERACT = shutil.which("tesseract")
MODEL = os.getenv("LLMIO_NER_MODEL")
nlp = None
if MODEL:
    # Only explicitly provided local model directories are accepted.
    import spacy

    # Only opt in for models with an independent NER head. Shared embeddings
    # or entity rulers need the normal full pipeline.
    path = Path(MODEL).resolve(strict=True)
    if os.getenv("LLMIO_NER_STANDALONE") == "1":
        config = spacy.util.load_config(path / "config.cfg")
        pipes = config["components"]
        ner = pipes.get("ner", {})
        if (ner.get("factory") != "ner" or "entity_ruler" in pipes or
                "Listener" in str(ner) or "transformer" in pipes):
            raise ValueError("standalone mode requires an independent NER head")
        nlp = spacy.load(path, exclude=[p for p in pipes if p != "ner"])
    else:
        nlp = spacy.load(path)
    if not ({"ner", "entity_ruler"} & set(nlp.pipe_names)):
        raise ValueError("model has no entity pipeline")


def entities(raw):
    if nlp is None:
        raise ValueError
    text = raw.decode("utf-8")
    if raw.isascii():
        offsets = range(len(text) + 1)
    else:
        offsets = [0]
        for c in text:
            offsets.append(offsets[-1] + len(c.encode("utf-8")))
    result = []
    for item in nlp(text).ents:
        kind = re.sub("[^A-Z_]", "_", item.label_.upper())[:32]
        # spaCy returns hard entity labels rather than calibrated scores.
        result.append(dict(start=offsets[item.start_char], end=offsets[item.end_char],
                           kind=kind, score=1.0))
    return {"entities": result, "complete": True}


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
    "/health": (lambda _: {"ner": nlp is not None, "ocr": bool(TESSERACT)}, 16, threading.BoundedSemaphore(1)),
    "/ner": (entities, 1024, threading.BoundedSemaphore(4)),
    "/ocr": (recognize, 24 << 20, threading.BoundedSemaphore(2)),
}

if __name__ == "__main__":
    if not nlp and not TESSERACT:
        raise SystemExit("configure LLMIO_NER_MODEL or install tesseract")
    os.umask(0o177)
    with Server(SOCKET, Handler) as server:
        try:
            server.serve_forever()
        finally:
            os.unlink(SOCKET)
