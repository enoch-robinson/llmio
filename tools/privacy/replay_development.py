#!/usr/bin/env python3
"""Replay 13 synthetic development tasks offline with cached Go dependencies."""
from collections import Counter
import json
import os
from pathlib import Path
import re
import subprocess

ROOT = Path(__file__).resolve().parents[2]
PROBE = Path(__file__).resolve().with_name("testdata") / "replay_development.go"


def dump(value):
    return json.dumps(value, ensure_ascii=False, separators=(",", ":"))


def msg(content, role="user"):
    return dict(role=role, content=content)


def tool(args, result):
    function = dict(name="run", arguments=dump(args))
    call = dict(id="call_1", type="function", function=function)
    return [dict(role="assistant", tool_calls=[call]),
            dict(role="tool", tool_call_id="call_1", content=result)]


history = [msg("const token='if';"), msg("Check the gift fixture.", "assistant")]
for i in range(60):
    history.append(msg(f"Round {i}: review diff for if (flag) {{ return gift; }}"))
    history.append(msg(f"Step {i}: compare latest test output and update fixtures.", "assistant"))

# «...» marks a sensitive occurrence, not part of the input.
cases = {
    "token-js": [msg("const token='if';"), msg("diff if gift")],
    "token-go": [msg('token := "if"'), msg("if ok { return gift }")],
    "seed-tool": [msg("Run the fixture")] + tool({"seed": "test"}, "latest test"),
    "copy-if": [msg("password='«if»';"), msg("«if»"), msg("diff gift"), msg("show «if» here")],
    "copy-unicode": [msg("password = '«if»'"), msg("caféif if中 _if if2 diff gift «if»")],
    "stdout": [msg("Explain this output")] + tool({"cmd": "make test"}, "seed=test\nlatest test passed\nexit 0"),
    "source": [msg("const password = '«violet88»';\nconst api_key = '«demoKey472»';\nreturn config;")],
    "auth-tool": [msg("Run integration")] + tool({"auth": {"password": "«violet88»", "api_key": "«demoKey472»"}}, "status ok"),
    "bearer": [msg("Authorization: Bearer «protocolOnly»\nGET /health")],
    "dedicated": [msg('const client_secret = "«csExample67»"; const access_token = "«atExample98»";')],
    "clean": [msg("Review diff, gift and latest test. Keep dev@example.test unchanged.")],
    "generic-real": [msg("const token = '«opaqueSession047»';"), msg("Use «opaqueSession047» here.")],
    "history": history + [msg("Review last patch A")],
}

# Known trade-offs in the evidence baseline, not targets for future policies.
EXPANDED_EXTRA = {"token-js": 4, "token-go": 3, "seed-tool": 3,
                  "copy-if": 2, "copy-unicode": 6, "history": 182}
REQUIRED = {"copy-if": 3, "copy-unicode": 2, "source": 2, "auth-tool": 2,
            "bearer": 1, "dedicated": 2, "generic-real": 2}


def prepare(messages):
    spans = set()
    raw = bytearray()
    for i, part in enumerate(re.split("«([^«»]+)»", dump(dict(model="m", messages=messages)))):
        start = len(raw)
        raw.extend(part.encode())
        if i % 2:
            spans.add((start, len(raw)))
    return raw.decode(), spans


def replay(scope):
    policy = dict(name="test", mode="enforce", secrets=True, personal=False, credential_scope=scope)
    # The last two rows are adjacent for LCP; B does not count as a task.
    inputs = [prepare(messages) for messages in cases.values()]
    inputs.append(prepare(history + [msg("Review last patch B")]))
    raw, gold = zip(*inputs)
    if len(cases) != 13 or next(reversed(cases)) != "history":
        raise ValueError("expected 13 development tasks ending with history")
    payload = dict(Config=dict(policies=[policy], retention_days=30), Cases=raw)
    env = dict(os.environ, GOPROXY="off", GONOPROXY="none", GOWORK="off", GOFLAGS="-mod=readonly")
    result = subprocess.run(["go", "run", str(PROBE)], cwd=ROOT, input=dump(payload).encode(),
                            env=env, stdout=subprocess.PIPE, check=True)
    rows = [json.loads(line) for line in result.stdout.splitlines()]
    if len(rows) != len(raw):
        raise RuntimeError("unexpected result count")
    print(scope, "exact-visible masked/required extra restored rejected bytes-in/out")
    total = Counter()
    failed = False
    for name, original, expected, row in zip(cases, raw, gold, rows):
        if row["Rejected"]:
            print(name, "FAIL rejected:", row["Rejected"])
            total["reject"] += 1
            failed = True
            continue
        spans = row["Spans"] or []
        hits = expected.intersection(map(tuple, spans))
        extra = len(spans) - len(hits)
        exact = row["Rebuilt"] and extra == 0
        want_extra = EXPANDED_EXTRA.get(name, 0) if scope == "expanded" else 0
        want_hits = set() if scope == "focused" and name == "generic-real" else expected
        ok = (row["Rebuilt"] and row["Restored"] and len(expected) == REQUIRED.get(name, 0)
              and hits == want_hits and extra == want_extra)
        failed |= not ok
        size = len(original.encode())
        print(name, int(exact), f"{len(hits)}/{len(expected)}", extra, int(row["Restored"]),
              0, size, row["Bytes"], "OK" if ok else "FAIL")
        total.update(exact=exact, masked=len(hits), required=len(expected), extra=extra,
                     restored=row["Restored"], reject=0, inBytes=size, outBytes=row["Bytes"])
    print(dict(total))
    if any(row["Rejected"] for row in rows[-2:]):
        print("history LCP unavailable: rejected")
        failed = True
    else:
        a, b = (text.encode() for text in raw[-2:])
        prefix = next((i for i, (x, y) in enumerate(zip(a, b)) if x != y), min(len(a), len(b)))
        print("history LCP in/out", prefix, rows[-1]["LCP"])
    return failed


if __name__ == "__main__":
    failures = [replay(scope) for scope in ("focused", "expanded")]
    raise SystemExit(int(any(failures)))
