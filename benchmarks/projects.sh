#!/bin/sh
# projects.sh TOOL PROJECT, inside a container: reads /real/PROJECT, writes to /out.
# A tool that takes one file at a time gets them one by one.
tool=$1; p=$2; D=/real/$p; mkdir -p /out/$tool; o=/out/$tool/$p
FILES=$(find $D -type f -name '*.sql' | sort | tr '\n' ' ')
case $tool in
  pml|pmsl) # these two don't look into folders: a/b.sql becomes a@b.sql
    F=/tmp/real/$p; mkdir -p $F
    for f in $FILES; do n=${f#$D/}; cp $f $F/$(echo $n | tr / @); done; D=$F ;;
esac
case $tool in
  stablgo) cmd="stablgo $D --no-tui --pg-version 17 --output-format json --output-file -" ;;
  squawk) cmd="squawk --reporter json --pg-version 17 $FILES" ;;
  eugene) mkdir -p $o.d; cmd="for f in $FILES; do n=\$(echo \$f | md5sum | cut -c1-12); eugene lint -f json \$f > $o.d/\$n.json 2>>$o.d.err; done" ;;
  pml) # it compares the changed files with the ones before, so every file is the changed one once
    printf '[migrations]\npaths = ["%s"]\n[output]\nformats = ["sarif"]\n' $D > /tmp/$p.toml
    cmd="ls $D | xargs -P 4 -I{} sh -c 'sed \"s#^formats.*#&\ndir = \\\"$o.d/{}\\\"#\" /tmp/$p.toml > /tmp/{}.toml; pg-migration-lint -c /tmp/{}.toml --changed-files $D/{} --format sarif'" ;;
  pgrubic) cmd="pgrubic lint --workers 2 --config lint.target-postgres-version=17 $D" ;;
  safemigrate) cmd="safemigrate-lint --format json $FILES" ;;
  pmsl) cmd="postgres-migration-safety-lint --json --no-color $D" ;;
  pgfence) cmd="pgfence analyze --output json --min-pg-version 17 --ci $FILES" ;;
  migrationpilot) mkdir -p $o.d; cmd="echo $FILES | tr ' ' '\n' | xargs -P 4 -I{} sh -c 'migrationpilot analyze {} --format json --pg-version 17 --offline --no-config > $o.d/\$(echo {} | md5sum | cut -c1-12).json 2>>$o.d.err'" ;;
  locklint) cmd="locklint check $D --format json --pg 17 --no-config" ;;
  lockguard) cmd="pg-lockguard lint $FILES --pg-version 17 --format json" ;;
  migrationguard) cmd="migration-guard $D --format json" ;;
  migratesafe) cmd="migrate-safe lint -json $FILES" ;;
esac
s=$(date +%s%N); timeout 900 sh -c "$cmd" > $o.txt 2> $o.err; echo $? > $o.rc; e=$(date +%s%N); echo $(( (e-s)/1000000 )) > $o.ms
