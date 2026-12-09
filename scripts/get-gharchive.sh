#!/usr/bin/env bash
# Download one hour of public GitHub events from GH Archive (JSON lines) and
# compute the answer key for tasks/gharchive.txt.
#   data/gharchive/gh_25mb.jsonl             2015-01-01 15:00-16:00 UTC, 11,351 events, 26 MB
#   data/gharchive/ground_truth/truth.json   exact answers, used by scripts/grade_gh.py
set -euo pipefail
cd "$(dirname "$0")/.."
mkdir -p data/gharchive/raw data/gharchive/ground_truth
f=data/gharchive/raw/2015-01-01-15.json.gz
[ -f "$f" ] || curl -fL --retry 3 -o "$f" https://data.gharchive.org/2015-01-01-15.json.gz
gzip -dc "$f" | awk -v MAX=26214400 '{ s += length($0) + 1; if (s > MAX) exit; print }' > data/gharchive/gh_25mb.jsonl
wc -l < data/gharchive/gh_25mb.jsonl | xargs echo "events:"
python3 - <<'PY'
import json, collections
T, R, A, PR = (collections.Counter() for _ in range(4)); merged = nocommit = headnull = 0
for l in open("data/gharchive/gh_25mb.jsonl"):
    o = json.loads(l); t = o["type"]; p = o.get("payload", {})
    T[t] += 1; R[o["repo"]["name"]] += 1; A[o["actor"]["login"]] += 1
    if t == "PullRequestEvent":
        PR[p["action"]] += 1
        merged += p["action"] == "closed" and bool(p["pull_request"].get("merged"))
        headnull += p["pull_request"]["head"].get("repo") is None
    if t == "PushEvent" and not p.get("commits"):
        nocommit += 1
json.dump({"event_types": dict(T), "top_repos": R.most_common(5), "top_actors": A.most_common(3),
           "pr_actions": dict(PR), "pr_merged": merged, "push_no_commits": nocommit,
           "pr_head_repo_null": headnull, "records": sum(T.values())},
          open("data/gharchive/ground_truth/truth.json", "w"), indent=1)
print("wrote data/gharchive/ground_truth/truth.json")
PY
