#!/usr/bin/env bash
# Download the BGL (BlueGene/L) log from Loghub and cut the 25 MB test slice
# used in the README results.
#
#   data/bgl_25mb.log                labels removed (what Claude sees)
#   data/ground_truth/labels.tsv     line number -> alert label ("-" = normal)
#   data/ground_truth/answer_key.txt (written later by: datamap index + this script's last step)
#
# Source: Loghub, https://github.com/logpai/loghub (Zenodo record 8196385).
# The data is not redistributed in this repository.
set -euo pipefail
cd "$(dirname "$0")/.."
mkdir -p data/raw data/ground_truth

if [ ! -f data/raw/BGL.log ]; then
  echo "downloading BGL.zip (57 MB)..."
  curl -fL --retry 3 -o data/raw/BGL.zip "https://zenodo.org/api/records/8196385/files/BGL.zip/content"
  unzip -o -q data/raw/BGL.zip -d data/raw
fi

echo "cutting 25 MB slice from line 3,520,001..."
rm -f data/bgl_25mb.log data/ground_truth/labels.tsv
sed -n '3520001,3720000p' data/raw/BGL.log | awk -v MAX=26214400 '
  { line = substr($0, index($0, " ") + 1); s += length(line) + 1
    if (s > MAX) exit
    print line > "data/bgl_25mb.log"
    print NR "\t" $1 > "data/ground_truth/labels.tsv" }'

ls -l data/bgl_25mb.log
wc -l < data/bgl_25mb.log | xargs echo "lines:"
echo "alert labels in the slice:"
awk -F'\t' '$2 != "-" { c[$2]++ } END { for (k in c) print "  " c[k], k }' data/ground_truth/labels.tsv | sort -rn
