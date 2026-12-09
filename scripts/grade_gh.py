#!/usr/bin/env python3
"""Grade answers to tasks/gharchive.txt against data/gharchive/ground_truth/truth.json.
usage: scripts/grade_gh.py runs/*/report.md"""
import json, re, sys, pathlib

truth = json.load(open(pathlib.Path(__file__).resolve().parent.parent / "data/gharchive/ground_truth/truth.json"))

def num_after(text, name, window=80):
    """First number (commas allowed) within `window` chars after `name`."""
    m = re.search(re.escape(name) + r"[^0-9\n]{0,%d}?([\d][\d,]*)" % window, text, re.I)
    return int(m.group(1).replace(",", "")) if m else None

def grade(path):
    t = open(path).read()
    t = t[t.find("## Answer"):] if "## Answer" in t else t
    score, out = 0, []
    # 1. event types: exact count (14 points)
    exact = [k for k, v in truth["event_types"].items() if num_after(t, k) == v]
    score += len(exact); out.append(f"event types exact {len(exact)}/14")
    # 2. top repos: name present (5) ; rank-5 tie accepts either repo with 30
    repos = [r for r, _ in truth["top_repos"][:4]]
    hits = sum(1 for r in repos if r.lower() in t.lower())
    hits += 1 if ("sakai-mirror/melete" in t or "candelorimarco/kernel_msm" in t) else 0
    score += hits; out.append(f"top repos {hits}/5")
    # 3. top actors (3)
    a = sum(1 for u, _ in truth["top_actors"] if u.lower() in t.lower())
    score += a; out.append(f"top users {a}/3")
    # 4. PR actions + merged (4)
    pr = sum(1 for k, v in truth["pr_actions"].items() if num_after(t, k, 30) == v)
    mg = 1 if num_after(t, "merged", 40) == truth["pr_merged"] or re.search(r"\b%d\b[^.\n]{0,40}merged" % truth["pr_merged"], t, re.I) else 0
    score += pr + mg; out.append(f"PR actions {pr}/3 merged {mg}/1")
    # 5. anomalies (3): PublicEvent rare, pushes without commits, PR head repo null
    an = 0
    an += 1 if re.search(r"PublicEvent", t) else 0
    an += 1 if re.search(r"(no|zero|0|empty|without)[^.\n]{0,20}commits", t, re.I) else 0
    an += 1 if re.search(r"head[._ ]repo|deleted (fork|repo)|null[^.\n]{0,30}repo|repo[^.\n]{0,30}null", t, re.I) else 0
    score += an; out.append(f"anomalies {an}/3")
    return score, out

for p in sys.argv[1:]:
    s, o = grade(p)
    print(f"{p}: {s}/29  (" + ", ".join(o) + ")")
