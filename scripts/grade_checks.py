#!/usr/bin/env python3
"""Grade an answer against the checks in an answer key written by gensynth.
A check passes when one line of the answer matches its regex and contains its number
(commas allowed: 38,808 == 38808).
usage: scripts/grade_checks.py data/synth/swift_truth.json runs/swift-*/report.md"""
import json, re, sys

def numbers(line):
    return {int(m.replace(",", "")) for m in re.findall(r"\d[\d,]*\d|\d", line)}

key = json.load(open(sys.argv[1]))
for path in sys.argv[2:]:
    text = open(path).read()
    text = text[text.find("## Answer"):] if "## Answer" in text else text
    lines = text.splitlines()
    passed, failed = [], []
    for c in key["checks"]:
        rx = re.compile(c["re"])
        ok = any(rx.search(l) and (c.get("value") is None or c["value"] in numbers(l)) for l in lines)
        (passed if ok else failed).append(c["name"])
    print(f"{path}: {len(passed)}/{len(key['checks'])}")
    for f in failed:
        print(f"   missed: {f}")
