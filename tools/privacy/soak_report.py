#!/usr/bin/env python3
"""Check completeness and summarize one tools/privacy/soak.py experiment."""
import argparse
import json
from pathlib import Path
from statistics import median


def report(folder):
    config = json.loads((folder / "experiment.json").read_text())
    rows = [json.loads(line) for line in (folder / "samples.jsonl").read_text().splitlines()]
    workers = [32] if config["smoke"] else [1, 32, 128]
    rounds = 1 if config["smoke"] else 5
    modes = ("original", "off", "enforce")
    expected = {(w, r, m, fixed) for w in workers for r in range(1, rounds + 1)
                for fixed in (False, True) for m in (modes[1:] if fixed else modes)}
    seen = set()
    fingerprints = set()
    for s in rows:
        key = s["workers"], s["round"], s["mode"], s["offered"] > 0
        if key in seen or key not in expected:
            raise ValueError(f"duplicate or unexpected phase: {key}")
        seen.add(key)
        fingerprints.add((s["clean_sha"], s["hit_sha"], s["warm_s"], s["procs"], s["sqlite"]))
    if len(fingerprints) > 1:
        raise ValueError("inconsistent input or runtime settings")
    print(f"phases: {len(seen)}/{len(expected)}; failures: {sum(not s['passed'] for s in rows)}")
    valid = True
    for mode in modes:
        group = [s for s in rows if s["mode"] == mode]
        if not group:
            continue

        def total(field):
            return sum(s[field] for s in group)

        requests = total("total")
        missing = requests - total("logs")
        audit_gap = (requests if mode == "enforce" else 0) - total("audits")
        tokens = 3 * requests - total("tokens")
        unexplained = missing - total("queue_errors")
        print(f"{mode}: requests={requests} upstream={total('upstream')} http_errors={total('http_errors')} "
              f"missing_logs={missing} missing_tokens={tokens} queue_errors={total('queue_errors')} "
              f"unexplained_logs={unexplained} missing_audits={audit_gap} "
              f"unexplained_audits={audit_gap-total('audit_lost')} "
              f"max_drain_s={max(s['drain_s'] for s in group):.3f}")
        if any(not s["passed"] or not s["drained"] or s["http_errors"] or
               s["upstream"] != s["total"] or s["logs"] != s["total"] or
               s["tokens"] != 3 * s["total"] or s["audit_lost"] or
               s["audits"] != (s["total"] if mode == "enforce" else 0) for s in group):
            valid = False
    if seen != expected or config["smoke"]:
        print("incomplete or smoke experiment; no throughput verdict")
        return False
    for w in workers:
        def typical(mode, metric, rate=0):
            values = [s[metric] for s in rows if s["mode"] == mode and
                      s["workers"] == w and s["offered"] == rate]
            if len(values) != rounds:
                raise ValueError(f"missing or mismatched offered rate: {w} {mode} {rate}")
            return median(values)

        original, off, enforce = (typical(m, "qps") for m in modes)
        rate = round(0.7 * off)
        p99 = typical("enforce", "p99_us", rate) - typical("off", "p99_us", rate)
        print(f"workers={w}: original/off/enforce={original:.1f}/{off:.1f}/{enforce:.1f} QPS "
              f"off regression={1-off/original:.2%} enforce/off={enforce/off:.2%} "
              f"at {rate} QPS p99 delta={p99} us")
        if off < 0.99 * original or enforce < 0.9 * off or p99 > 1000:
            valid = False
    return valid


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path)
    raise SystemExit(0 if report(parser.parse_args().directory) else 1)
