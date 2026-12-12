#!/usr/bin/env python3
"""Run the Linux loopback comparison. Each timed phase gets a fresh process and SQLite DB."""
import argparse
import fcntl
import hashlib
import json
import os
from pathlib import Path
import shutil
import statistics
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[2]
BASE = "8b3d8f1"
parser = argparse.ArgumentParser()
parser.add_argument("directory", type=Path)
parser.add_argument("--smoke", action="store_true", help="only check harness, short samples")
parser.add_argument("--cpus", default="0,1")
parser.add_argument("--resume", action="store_true", help="reuse pinned binaries and skip measured phases")
args = parser.parse_args()
out = args.directory.resolve()
out.mkdir(parents=True, exist_ok=True)
results = out / "samples.jsonl"
cpus = {int(i) for i in args.cpus.split(",")}
if not cpus or not cpus <= os.sched_getaffinity(0):
    raise SystemExit("select available logical CPUs with --cpus")
env = dict(os.environ, GOMAXPROCS=str(len(cpus)), DB_WAL="true", TMPDIR=str(out),
           LLMIO_SOAK_WARM="1" if args.smoke else "30",
           LLMIO_SOAK_SECONDS="3" if args.smoke else "180")
env.pop("LLMIO_PRIVACY_KEY_FILE", None)
lock = (out / ".lock").open("a")
fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
if not args.resume and (results.exists() or (out / "experiment.json").exists()):
    raise SystemExit("choose a fresh output directory")


def build():
    with tempfile.TemporaryDirectory(dir=out) as folder:
        base = Path(folder)
        archive = base / "original.tar"
        subprocess.run(["git", "archive", "-o", archive, BASE], cwd=ROOT, check=True)
        subprocess.run(["tar", "-xf", archive], cwd=base, check=True)
        shutil.copy(ROOT / "handler/privacy_soak_test.go", base / "handler")
        (base / "handler/privacy_soak_setup_test.go").write_text(
            'package handler\nimport "testing"\nfunc configureSoak(t *testing.T, mode string) {'
            'if mode!="original"{t.Fatal(mode)}}\nfunc soakAuditLost()uint64{return 0}\n')
        for name, root in [("original", base), ("current", ROOT)]:
            subprocess.run(["go", "test", "-c", "-tags=privacysoak", "-o",
                            out / f"{name}.test", "./handler"], cwd=root, check=True)


def phase(workers, mode, rnd, rate=0):
    key = (workers, mode, rnd, rate)
    if key in completed:
        return completed.pop(key)
    binary = "original" if mode == "original" else "current"
    label = f"{workers}-{mode}-{rnd}-{rate}"
    print("start", label, flush=True)
    if shutil.disk_usage(out).free < 6 << 30:
        raise SystemExit("less than 6 GiB free")
    log = out / (label + ".log")
    # Saturation may produce one queue-full diagnostic per request. Keep
    # the first examples and an exact total, not unbounded gigabytes of logs.
    line = None
    dropped = 0
    with log.open("w") as f, subprocess.Popen(
        ["taskset", "-c", args.cpus, out / f"{binary}.test",
         "-test.run=^TestGatewaySoak$", "-test.timeout=25m", "-test.v"],
        env=dict(env, LLMIO_SOAK_WORKERS=str(workers), LLMIO_SOAK_MODE=mode,
                 LLMIO_SOAK_RATE=str(rate)), cwd=out, stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT, text=True, errors="replace",
    ) as run:
        for row in run.stdout:
            if "log writer queue full" in row:
                dropped += 1
                if dropped > 5:
                    continue
            if row.startswith("SOAK "):
                line = row
            f.write(row)
        print("queue-full log errors:", dropped, file=f)
    if not line:
        raise SystemExit(f"phase failed before measurement: {log}")
    sample = json.loads(line[5:])
    sample.update(round=rnd, passed=run.returncode == 0, queue_errors=dropped)
    with results.open("a") as f:
        print(json.dumps(sample), file=f)
    print(label, "pass" if sample["passed"] else "FAIL", round(sample["qps"]),
          sample["p99_us"], "us", flush=True)
    return sample


# Pin the original test binaries and inputs across interruptions. A resumed
# experiment deliberately does not build against a changed working tree.
manifest = out / "experiment.json"
completed = {}
if args.resume:
    saved = json.loads(manifest.read_text())
    for row in results.read_text().splitlines():
        sample = json.loads(row)
        key = (sample["workers"], sample["mode"], sample["round"], sample["offered"])
        if key in completed:
            raise SystemExit("duplicate phase in samples.jsonl")
        completed[key] = sample
else:
    build()
config = dict(cpus=args.cpus, smoke=args.smoke, base=BASE,
              script=hashlib.sha256(Path(__file__).read_bytes()).hexdigest(),
              binaries={name: hashlib.sha256((out / name).read_bytes()).hexdigest()
                        for name in ("original.test", "current.test")})
if args.resume:
    if config != saved:
        raise SystemExit("experiment settings or binaries changed")
else:
    manifest.write_text(json.dumps(config, indent=2))
    results.touch(exist_ok=False)
rounds = 1 if args.smoke else 5
samples = []
for workers in ([32] if args.smoke else [1, 32, 128]):
    close_loop = []
    for rnd in range(1, rounds + 1):
        modes = ["original", "off", "enforce"]
        if rnd % 2 == 0:
            modes.reverse()
        for mode in modes:
            close_loop.append(phase(workers, mode, rnd))
    samples.extend(close_loop)
    rate = round(statistics.median(row["qps"] for row in close_loop if row["mode"] == "off") * 0.7)
    for rnd in range(1, rounds + 1):
        for mode in (["off", "enforce"] if rnd % 2 else ["enforce", "off"]):
            samples.append(phase(workers, mode, rnd, rate))
if completed:
    raise SystemExit("unexpected phases in samples.jsonl")
for name in ["original.test", "current.test"]:
    (out / name).unlink()
if not all(x["passed"] for x in samples):
    raise SystemExit("failed phases; inspect samples.jsonl")
