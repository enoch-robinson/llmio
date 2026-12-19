#!/usr/bin/env python3
"""Score local labeled PII benchmarks. Never emit sample text or matched values."""
import argparse
import ast
from collections import Counter, defaultdict
from hashlib import sha256
import json
import math
import os
from pathlib import Path
import re
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[2]
ZH = dict(email="EMAIL", phone="PHONE", bank_card="CARD", id_number="ID", passport="PASSPORT")
FINANCE = dict(email="EMAIL", phone_number="PHONE", credit_card_number="CARD",
               passport_number="PASSPORT", iban="IBAN", ssn="SSN", api_key="API_KEY", password="SECRET")


def records(path, select=None):
    if path.suffix == ".jsonl":
        with path.open() as f:
            for n, line in enumerate(f, 1):
                row = json.loads(line)
                if not select or select.search(row["text"]):
                    yield n, row["text"], row["entities"], ZH
    else:
        import duckdb
        db = duckdb.connect(config={"threads": "1"})
        data = db.execute("SELECT generated_text, pii_spans FROM read_parquet(?)", [str(path)])
        for n, (text, spans) in enumerate(data.fetchall(), 1):
            if not select or select.search(text):
                yield n, text, ast.literal_eval(spans), FINANCE
        db.close()


def corpus(paths, output, select=None):
    seen = set()
    sources = []
    for path in paths:
        for n, text, spans, classes in records(path, select):
            key = sha256(text.encode()).digest()
            if key in seen:
                continue
            seen.add(key)
            gold = {kind: [] for kind in classes.values()}
            for span in spans:
                a, b = span["start"], span["end"]
                if not 0 <= a < b <= len(text) or span.get("text", text[a:b]) != text[a:b]:
                    raise ValueError(f"invalid annotation: {path.name}:{n}")
                kind = classes.get(span.get("type", span.get("label")))
                if kind:
                    gold[kind].append(text[a:b])
            print(json.dumps(dict(text=text, gold=gold), ensure_ascii=False), file=output)
            sources.append((path.stem, n, len(text.splitlines()), path.stem))
    return sources


# Pinned egemma files contain no real credentials. Use the digest to prevent
# silently mixing the context train split into the blind evaluation.
EGEMMA = {
    "ec9407535b0979e83936b0afa91e5c17667de6118ade76bf88cc780bdd3f24e9": "context-dev",
    "dd02011234c60b909024d1e6c4ca75301a43ddc2b56de776a9070813e0b1cf9a": "context-test",
    "88f779dfc5c23ab4051deeac900ddce4af79e524388ccdd3a5a434f8bb682d13": "providers",
    "dec8bca4a8fc9187ace3c783789b3959ee25909300d0cf9a11aae3e8de558649": "providers",
    "d6c9a6e075bfe9164ad8da04ff454f0aea038d72c5a0714eb100cee8cfe34888": "lookalikes",
    "329457b33c316573e7e75e92ae30d555bf20490995fa117ce4cae186fb0361c5": "sentences",
}


def credential_corpus(paths, output, split):
    files = {sha256(p.read_bytes()).hexdigest(): p for p in paths}
    required = {k: v for k, v in EGEMMA.items() if v != "sentences" or split == "reserve"}
    if files.keys() != required.keys() or len(paths) != len(files):
        raise ValueError(f"expected the {len(required)} pinned egemma JSONL files")
    seen, templates, previous_values, sources = set(), set(), set(), []
    for digest, source in required.items():
        if split == "dev" and source != "context-dev":
            continue
        prior = (split == "reserve" and source != "sentences") or (
            split == "holdout" and source == "context-dev")
        with files[digest].open() as f:
            for n, line in enumerate(f, 1):
                row = json.loads(line)
                text = row["text"]
                spans = row["secrets"] if source == "lookalikes" else row["spans"]
                if not prior and source == "lookalikes" and any(s["type"] != "token" for s in spans):
                    continue
                template, values = text, []
                for s in sorted(spans, key=lambda s: s["start"], reverse=True):
                    a, b = s["start"], s["end"]
                    if not 0 <= a < b <= len(text) or s.get("value", text[a:b]) != text[a:b]:
                        raise ValueError(f"invalid annotation: {source}:{n}")
                    values.append(text[a:b])
                    template = template[:a] + "<credential>" + template[b:]
                if text in seen:
                    continue
                seen.add(text)
                if prior:
                    templates.add(template)
                    previous_values.update(values)
                    continue
                if template in templates or (split == "reserve" and not previous_values.isdisjoint(values)):
                    continue
                # Only the provider subset explicitly targets API keys.
                gold = {"CREDENTIAL": values}
                if source == "providers":
                    gold["API_KEY"] = values
                print(json.dumps(dict(text=text, gold=gold), ensure_ascii=False), file=output)
                sources.append((files[digest].stem, n, len(text.splitlines()), source))
    return sources


# Project Bastion log-pii-synthetic v0.2, test split only. SECRET is
# category-agnostic: don't map it to a specific provider or API_KEY.
def log_corpus(paths, output):
    digest = "c9eb7cb237a92b99cce792d3365da56875070ed18b2859c60ea3b8e5e137388f"
    if len(paths) != 1 or sha256(paths[0].read_bytes()).hexdigest() != digest:
        raise ValueError("expected the pinned Project Bastion v0.2 test.jsonl")
    path = paths[0]
    sources = []
    with path.open() as f:
        for n, line in enumerate(f, 1):
            row = json.loads(line)
            text = row["text"]
            if row["split"] != "test" or not text:
                raise ValueError(f"invalid test row {n}")
            values = []
            for a, b, kind in row["spans"]:
                if not 0 <= a < b <= len(text):
                    raise ValueError(f"invalid annotation: {path.name}:{n}")
                if kind == "SECRET":
                    values.append(text[a:b])
            print(json.dumps(dict(text=text, gold={"CREDENTIAL": values}), ensure_ascii=False), file=output)
            sources.append((path.stem, n, len(text.splitlines()), "bastion"))
    return sources


def interval(success, total):
    if not total:
        return "—"
    z = 1.959964
    p = success / total
    delta = z * math.sqrt(p * (1 - p) / total + z*z / (4*total*total))
    center, scale = p + z*z / (2*total), 100 / (1 + z*z / total)
    return f"{100*p:.2f} [{max(0, center-delta)*scale:.2f}, {(center+delta)*scale:.2f}]"


def unique_object(pairs):
    obj = dict(pairs)
    if len(obj) != len(pairs):
        raise ValueError("duplicate object key")
    return obj


# Built-in kinds reachable with TestPrivacyCorpus's policy(), plus CREDENTIAL.
# CREDENTIAL_EXACT and API_KEY_EXACT are generated by the Go scorer and must
# not be supplied explicitly. INFRA requires Infrastructure to be enabled.
LOCAL_CATEGORIES = frozenset(
    set(ZH.values()) | set(FINANCE.values()) | {
        "CREDENTIAL", "DB_PASSWORD", "TOKEN", "PRIVATE_KEY", "PASSWORD", "MAC",
        "ADDRESS", "BIRTHDAY", "PERSON", "PLATE", "USCC",
    }
)


def local_corpus(paths, output):
    """One text or request per row. Only explicitly annotated categories are scored."""
    sources = []
    seen = set()
    for index, path in enumerate(paths, 1):
        group = f"local-{index}"
        with path.open(encoding="utf-8") as f:
            for n, line in enumerate(f, 1):
                try:
                    row = json.loads(line, object_pairs_hook=unique_object)
                    gold = row["gold"]
                    if ("text" in row) == ("request" in row) or not isinstance(gold, dict) or not gold:
                        raise ValueError
                    if "request" in row:
                        request = row["request"]
                        if not isinstance(request, dict) or not request:
                            raise ValueError
                        text = json.dumps(request, ensure_ascii=False, allow_nan=False)
                        normalized = dict(request=request, gold=gold)
                    else:
                        text = row["text"]
                        if not isinstance(text, str) or not text:
                            raise ValueError
                        normalized = dict(text=text, gold=gold)
                    # The Go scorer checks request labels against decoded scalar
                    # values, including nested JSON inside tool arguments.
                    for kind, values in gold.items():
                        if kind not in LOCAL_CATEGORIES or not isinstance(values, list) or any(
                            not isinstance(v, str) or not v or ("text" in row and v not in text) for v in values
                        ):
                            raise ValueError
                    digest = sha256(text.encode()).digest()
                except (ValueError, TypeError, KeyError, RecursionError):
                    raise SystemExit(f"Invalid local annotation at {group}:{n}") from None
                identity = ("request" in row, digest)
                if identity in seen:
                    raise SystemExit(f"Duplicate document at {group}:{n}")
                seen.add(identity)
                print(json.dumps(normalized, sort_keys="text" in row), file=output)
                sources.append((group, n, len(text.splitlines()), group))
    return sources


ERROR_METRICS = ("FP", "FN", "Visible", "Rejected", "false_documents")


def check_regression(baseline, current):
    if baseline["input"] != current["input"] or baseline["scores"].keys() != current["scores"].keys():
        raise SystemExit("Incompatible corpus, categories or detection settings")
    regressions = []
    for section in ("scores", "documents"):
        if (section in baseline) != (section in current):
            raise SystemExit("Incompatible per-document settings")
        for group, scores in current.get(section, {}).items():
            old = baseline[section].get(group, {})
            for metric in ERROR_METRICS:
                if scores.get(metric, 0) > old.get(metric, 0):
                    regressions.append(f"{group} {metric}: {old.get(metric, 0)} -> {scores[metric]}")
    if regressions:
        raise SystemExit("Detection regressions:\n" + "\n".join(regressions))

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("paths", nargs="+", type=Path)
    pinned = parser.add_mutually_exclusive_group()
    pinned.add_argument("--local", action="store_true", help="score local JSONL with text or request and gold category lists")
    pinned.add_argument("--bastion", action="store_true", help="score the pinned v0.2 synthetic log test split")
    pinned.add_argument("--egemma", choices=["dev", "holdout", "reserve"], help="score the pinned credential files")
    parser.add_argument("--misses", type=Path, help="record only source row numbers and missed classes")
    parser.add_argument("--select", help="only score documents matching this local regex; keep original row numbers")
    parser.add_argument("--credential-scope", choices=["expanded", "focused"], default="expanded",
                        help="request credential scope (default: expanded; personal=true)")
    parser.add_argument("--unlabeled-credentials", action="store_true",
                        help="legacy compatibility only; does not enable request detection")
    parser.add_argument("--hex-fields", default="",
                        help="legacy comma-separated field names; does not enable request detection")
    parser.add_argument("--per-document", action="store_true", help="also gate each document by input position")
    gate = parser.add_mutually_exclusive_group()
    gate.add_argument("--write-baseline", type=Path, help="save aggregate regression counts, never sample values")
    gate.add_argument("--baseline", type=Path, help="fail on additional errors by source and category")
    args = parser.parse_args()
    if args.per_document and not (args.write_baseline or args.baseline):
        parser.error("--per-document requires --write-baseline or --baseline")
    try:
        select = re.compile(args.select) if args.select is not None else None
    except re.error as err:
        parser.error(f"invalid --select: {err}")
    totals = defaultdict(Counter)
    documents = {}
    misses = []
    with tempfile.TemporaryDirectory() as folder:
        path = Path(folder) / "input.jsonl"
        with path.open("w") as f:
            if (args.egemma or args.bastion or args.local) and select:
                parser.error("--select is only supported for the multilingual corpus")
            if args.local:
                sources = local_corpus(args.paths, f)
            elif args.bastion:
                sources = log_corpus(args.paths, f)
            elif args.egemma:
                sources = credential_corpus(args.paths, f, args.egemma)
            else:
                sources = corpus(args.paths, f, select)
        if args.egemma:
            print(f"egemma {args.egemma}: {len(sources)} distinct documents.\n")
        if not sources:
            parser.error("no matching documents")
        if select:
            print(f"Subset only: {len(sources)} distinct documents.\n")
        print(f"credential_scope={args.credential_scope}, personal=true\n")
        if args.unlabeled_credentials or args.hex_fields:
            print("Legacy unlabeled/hex settings do not enable request detection.\n")
        identity = dict(sha256=sha256(path.read_bytes()).hexdigest(), unlabeled=args.unlabeled_credentials,
                        hex_fields=args.hex_fields)
        if args.credential_scope == "focused":
            identity["credential_scope"] = args.credential_scope
        run = subprocess.run(["go", "test", "-count=1", "-v", "./privacy", "-run", "^TestPrivacyCorpus$"],
                             env=dict(os.environ, LLMIO_TEST_PRIVACY_CORPUS=str(path),
                                      LLMIO_TEST_CREDENTIAL_SCOPE=args.credential_scope,
                                      LLMIO_TEST_HEX_FIELDS=args.hex_fields,
                                      LLMIO_TEST_UNLABELED_CREDENTIALS=str(int(args.unlabeled_credentials))), cwd=ROOT,
                             stdout=subprocess.PIPE, text=True)
        if run.returncode:
            raise SystemExit(run.stdout[-1000:])
        scores = (json.loads(row[6:]) for row in run.stdout.splitlines() if row.startswith("SCORE "))
        for position, ((source, n, lines, group), result) in enumerate(zip(sources, scores, strict=True), 1):
            for kind, score in result.items():
                negative = not (score["TP"] or score["FN"] or score.get("Rejected"))
                if args.per_document:
                    errors = {metric: score[metric] for metric in ERROR_METRICS if score.get(metric)}
                    if errors:
                        documents[f"{group}#{position}/{kind}"] = errors
                totals[group, kind].update(score, documents=1, lines=lines, negatives=int(negative),
                                           false_documents=int(negative and score["FP"] > 0))
                if score["FN"]:
                    misses.append(dict(source=source, row=n, kind=kind, missed=score["FN"]))
    if args.misses:
        with args.misses.open("w") as f:
            for miss in misses:
                print(json.dumps(miss), file=f)
    if args.egemma or args.bastion:
        for (source, kind), c in sorted(totals.items()):
            if kind == "CREDENTIAL":
                print(f"{source}: {c['Rejected']} rejected / {c['documents']} documents")
        print()
    print("| 来源 | 文档 | 类别 | TP | FP | FN | 原值可见 | 拒绝 | 精确率 % [95% CI] | 召回率 % [95% CI] | FP/千行 | 误报文档/负样本 |")
    print("| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |")
    for (source, kind), c in sorted(totals.items()):
        tp, fp, fn = c["TP"], c["FP"], c["FN"]
        print(f"| {source} | {c['documents']} | {kind} | {tp} | {fp} | {fn} | {c['Visible']} | {c['Rejected']} |",
              interval(tp, tp+fp), "|", interval(tp, tp+fn), "|", f"{1000*fp/c['lines']:.2f} |",
              f"{c['false_documents']}/{c['negatives']} |")
    report = dict(input=identity, scores={f"{g}/{k}": c for (g, k), c in totals.items()})
    if args.per_document:
        report["documents"] = documents
    if args.write_baseline:
        args.write_baseline.write_text(json.dumps(report, indent=2, sort_keys=True) + "\n")
    if args.baseline:
        check_regression(json.loads(args.baseline.read_text()), report)


if __name__ == "__main__":
    main()
