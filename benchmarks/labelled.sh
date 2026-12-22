#!/bin/sh
# Runs one tool on every labelled case, inside a container: /work holds the cases, /out gets the results.
tool=$1
mkdir -p /out/$tool
for D in /work/*/; do
  D=${D%/}; c=$(basename $D); F=$D/001_case.sql; o=/out/$tool/$c
  case $tool in
    stablgo) cmd="stablgo $D --no-tui --pg-version 17 --output-format json --output-file -" ;;
    squawk) cmd="squawk --reporter json --pg-version 17 $F" ;;
    eugene) cmd="eugene lint -f json $F" ;;
    pml) printf '[migrations]\npaths = ["%s"]\n[output]\nformats = ["sarif"]\ndir = "/out/pml/%s.d"\n' $D $c > /tmp/$c.toml
         cmd="pg-migration-lint -c /tmp/$c.toml --changed-files $F --format sarif" ;;
    pgrubic) cmd="pgrubic lint --config lint.target-postgres-version=17 $F" ;;
    safemigrate) cmd="safemigrate-lint --format json $F" ;;
    pmsl) cmd="postgres-migration-safety-lint --json --no-color $F" ;;
    pgfence) cmd="pgfence analyze --output json --format sql --min-pg-version 17 --ci $F" ;;
    migrationpilot) cmd="migrationpilot analyze $F --format json --pg-version 17 --offline --no-config --fail-on critical" ;;
    locklint) cmd="locklint check $F --format json --pg 17 --no-config" ;;
    lockguard) cmd="pg-lockguard lint $F --pg-version 17 --format json" ;;
    migrationguard) cmd="migration-guard $F --format json" ;;
    migratesafe) cmd="migrate-safe lint -json -schema $D/000_base.sql $F" ;;
  esac
  s=$(date +%s%N); sh -c "$cmd" > $o.txt 2> $o.err; echo $? > $o.rc; e=$(date +%s%N); echo $(( (e-s)/1000000 )) > $o.ms
done
