#!/usr/bin/env bash
# Grade a report.md against the 19 BGL alert types hidden in data/bgl_25mb.log.
# A type counts as found if a phrase from its message appears in the report.
# usage: scripts/grade.sh runs/*/report.md
set -euo pipefail
checks=(
  "APPSEV|7006|link has been severed"
  "KERNMNTF|1667|lustre mount"
  "KERNTERM|1031|kernel terminated"
  "KERNREC|1024|error receiving packet"
  "KERNMC|63|ddr machine check|machine check interrupt|machine check register"
  "KERNPOW|48|power deactivated"
  "KERNRTSP|45|rts panic"
  "KERNMICRO|17|microloader"
  "KERNCON|6|pkt_timeout|connection lost to node"
  "KERNSOCK|5|socket closed"
  "KERNPAN|4|kernel panic"
  "APPRES|4|connection reset by peer"
  "KERNPROG|3|program interrupt"
  "KERNNOETH|3|no ethernet link"
  "LINKPAP|2|pap failed|parityalignment"
  "KERNRTSA|2|rts assertion"
  "KERNFLOAT|2|floating point unavailable"
  "MMCS|1|major internal error"
  "KERNBIT|1|bit steering failed"
)
for report in "$@"; do
  found=0; missed=()
  for c in "${checks[@]}"; do
    IFS='|' read -r label count pats <<<"$c"
    if grep -qiE "$pats" "$report"; then found=$((found+1)); else missed+=("$label($count)"); fi
  done
  echo "$report: found $found/19; missed: ${missed[*]:-none}"
done
