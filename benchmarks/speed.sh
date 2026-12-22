#!/bin/sh
# Times four tools on Cal.com's 595 migrations, from the container's own disk.
mkdir -p /r && cp -r /real/calcom /r/ && cd /r
FILES=$(find /r/calcom -type f -name '*.sql' | sort | tr '\n' ' ')
export STABLGO_CACHE_DIR=/tmp/cache
t() { s=$(date +%s%N); sh -c "$2" >/dev/null 2>&1; e=$(date +%s%N); echo "$1 $(( (e-s)/1000000 )) ms"; }
stablgo="stablgo /r/calcom --pg-version 17 --output-format json --output-file -"
t "stablgo, first run" "$stablgo"
for i in 1 2 3 4 5; do
  t stablgo "$stablgo"
  t Squawk "squawk --reporter json --pg-version 17 $FILES"
  t LockLint "locklint check /r/calcom --format json --pg 17 --no-config"
  t pgfence "pgfence analyze --output json --min-pg-version 17 --ci $FILES"
done | sort -k1,1 -k2,2n | awk '{a[$1]=a[$1]" "$2} END {for (k in a) {split(a[k],v," "); print k": median "v[3]" ms ("a[k]" )"}}'
