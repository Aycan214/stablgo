#!/bin/sh
# projects.sh TOOL PROJECT, inside a container: reads /real/PROJECT, writes to /out.
# A tool that takes one file at a time gets them one by one.
tool=$1; p=$2; D=/real/$p; mkdir -p /out/$tool; o=/out/$tool/$p
FILES=$(find $D -type f -name '*.sql' | sort | tr '\n' ' ')
case $tool in
  stablgo) cmd="stablgo $D --no-tui --pg-version 17 --output-format json --output-file -" ;;
  squawk) cmd="squawk --reporter json --pg-version 17 $FILES" ;;
  eugene) mkdir -p $o.d; cmd="for f in $FILES; do n=\$(echo \$f | md5sum | cut -c1-12); eugene lint -f json \$f > $o.d/\$n.json 2>>$o.d.err; done" ;;
  pml) printf '[migrations]\npaths = ["%s"]\n[output]\nformats = ["sarif"]\ndir = "/out/pml/%s.d"\n' $D $p > /tmp/$p.toml; cmd="pg-migration-lint -c /tmp/$p.toml --format sarif" ;;
  pgrubic) cmd="pgrubic lint --workers 2 --config lint.target-postgres-version=17 $D" ;;
  safemigrate) cmd="safemigrate-lint --format json $FILES" ;;
  pmsl) cmd="postgres-migration-safety-lint --json --no-color $D" ;;
  pgfence) cmd="pgfence analyze --output json --min-pg-version 17 --ci $FILES" ;;
  migrationpilot) mkdir -p $o.d; cmd="for f in $FILES; do n=\$(echo \$f | md5sum | cut -c1-12); migrationpilot analyze \$f --format json --pg-version 17 --offline --no-config > $o.d/\$n.json 2>>$o.d.err; done" ;;
  locklint) cmd="locklint check $D --format json --pg 17 --no-config" ;;
  lockguard) cmd="pg-lockguard lint $FILES --pg-version 17 --format json" ;;
  migrationguard) cmd="migration-guard $D --format json" ;;
  migratesafe) cmd="migrate-safe lint -json $FILES" ;;
esac
s=$(date +%s%N); timeout 900 sh -c "$cmd" > $o.txt 2> $o.err; echo $? > $o.rc; e=$(date +%s%N); echo $(( (e-s)/1000000 )) > $o.ms
