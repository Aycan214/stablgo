#!/usr/bin/env bash
# Runs the comparison again. Needs Docker, git, Go and Python.
#
#   benchmarks/run.sh labelled             the 69 labelled migrations, all 13 tools
#   benchmarks/run.sh measured [first|second|third] [TOOL...]
#                                          PostgreSQL 17 says which migrations are dangerous
#   benchmarks/run.sh projects [TOOL...]   the SQL migrations of seven projects
#   benchmarks/run.sh code                 TypeScript and JavaScript: stablgo and pgfence
#   benchmarks/run.sh speed                595 migrations, five times
#
# Files and results go to ../stablgo-bench. The tools run without network.
set -euo pipefail
export MSYS_NO_PATHCONV=1
cd "$(dirname "$0")"
here=$(pwd -W 2>/dev/null || pwd)
mkdir -p ../../stablgo-bench/{bin,src,real,projects,code} && work=$(cd ../../stablgo-bench && (pwd -W 2>/dev/null || pwd))

node="pgfence migrationpilot locklint lockguard migrationguard squawk"
python="pgrubic safemigrate pmsl eugene pml"
go="migratesafe stablgo"

build() {
  (cd .. && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$work/bin/stablgo" .)
  for image in node py go; do docker build -q --platform linux/amd64 -t "stablgo-bench-$image" - < "docker/$image.Dockerfile" >/dev/null; done
}
image() {
  case " $node " in *" $1 "*) echo stablgo-bench-node; return ;; esac
  case " $python " in *" $1 "*) echo stablgo-bench-py; return ;; esac
  echo stablgo-bench-go
}
box() { # box TOOL args of docker run...
  local name; name=$(image "$1"); shift
  docker run --rm --network none --cpus 2 --entrypoint sh -v "$work/bin/stablgo:/usr/local/bin/stablgo:ro" -v "$here:/kit:ro" "$@"
}
clone() { # clone REPOSITORY NAME COMMIT FOLDER: only that folder, at a fixed commit
  [ -d "$work/src/$2/$4" ] && return
  git init -q "$work/src/$2"
  git -C "$work/src/$2" config core.longpaths true
  git -C "$work/src/$2" sparse-checkout set --no-cone "/$4/" /package-lock.json /pnpm-lock.yaml /yarn.lock
  git -C "$work/src/$2" fetch -q --depth 1 --filter=blob:none "https://github.com/$1.git" "$3"
  git -C "$work/src/$2" -c advice.detachedHead=false checkout -q FETCH_HEAD
}
collect() { # collect NAME FOLDER: the files a project really runs, without the "down" halves
  python - "$work/src/$1/$2" "$work/real/$1" "$work/src/$1" <<'PY'
import os, re, shutil, sys
src, out = sys.argv[1:3]
for folder, _, files in os.walk(src):
    for f in files:
        rel = os.path.relpath(os.path.join(folder, f), src)
        keep = f.endswith('.sql') and not re.search(r'(^|\.)down\.sql$', f) or f in ('migration_lock.toml', '_journal.json')
        if keep and 'testdata' not in rel:
            to = os.path.join(out, rel.replace(' ', '_'))  # most of the tools get a list of names
            os.makedirs(os.path.dirname(to), exist_ok=True)
            text = open(os.path.join(folder, f), 'rb').read()
            text = re.split(rb'(?m)^--\s*\+goose Down', text)[0]
            # "squawk-ignore" and the like: the test is about what a tool sees
            text = re.sub(rb'(?i)\b(squawk|eugene|pgfence|locklint|migrationpilot|migration-guard|stablgo|atlas)([-: ]+)(ignore|disable|nolint)', rb'accepted', text)
            open(to, 'wb').write(text)
for f in ('package-lock.json', 'pnpm-lock.yaml', 'yarn.lock'):  # they say which version of Prisma runs the files
    if os.path.exists(f'{sys.argv[3]}/{f}'): shutil.copyfile(f'{sys.argv[3]}/{f}', f'{out}/{f}')
PY
}

labelled() {
  python cases.py "$work/labelled"
  for tools in "$node" "$python" "$go"; do
    (for t in $tools; do box "$t" -v "$work/labelled/work:/work:ro" -v "$work/labelled/out:/out" "$(image "$t")" /kit/labelled.sh "$t"; done) &
  done
  wait
  python score.py "$work/labelled/out" "$work/labelled/cases.json" -v
}
fetch() {
  while read -r set repository name commit folder _; do
    [ "$set" = "${1:-known}" ] || continue
    (clone "$repository" "$name" "$commit" "$folder" && { [ -d "$work/real/$name" ] || collect "$name" "$folder"; }) &
  done < projects.txt
  wait
}
names() { awk -v set="$1" '$1 == set { print $3 }' projects.txt; }
projects() {
  fetch
  for t in "${@:-stablgo}"; do
    for p in $(names known); do
      box "$t" -v "$work/real:/real:ro" -v "$work/projects:/out" "$(image "$t")" /kit/projects.sh "$t" "$p"
    done
  done
  python score_projects.py "$work/projects"
}
measured() {
  local set=${1:-third}; shift || true
  fetch "$set"
  docker build -q --platform linux/amd64 -t stablgo-bench-truth - < docker/truth.Dockerfile >/dev/null
  sh measured/truth.sh "$work" $(names "$set")
  for t in ${@:-$node $python $go}; do
    box "$t" -v "$work/real:/real:ro" -v "$work/projects:/out" "$(image "$t")" -c "for p in $(names "$set" | tr '\n' ' '); do sh /kit/projects.sh $t \$p; done" &
    while [ "$(jobs -rp | wc -l)" -ge 4 ]; do sleep 1; done
  done
  wait
  PYTHONPATH=. python measured/score.py "$work/projects" "$work/truth" $(names "$set")
}
speed() {
  fetch
  box squawk -v "$work/real:/real:ro" stablgo-bench-node /kit/speed.sh
}
code() {
  while read -r repository name commit folder library; do
    clone "$repository" "$name" "$commit" "${folder%%/*}"  # migrations import code from around them
    box stablgo -v "$work/src/$name:/src:ro" -v "$work/code:/out" stablgo-bench-go -c "stablgo /src/$folder --output-format json --output-file /out/$name.stablgo.json >/dev/null 2>&1; true"
    box pgfence -v "$work/src/$name:/src:ro" -v "$work/code:/out" stablgo-bench-node -c "pgfence analyze --output json --format $library --ci \$(find /src/$folder -name '*.ts' -o -name '*.js' | sort) > /out/$name.pgfence.json 2>/dev/null; true"
  done <<'LIST'
Infisical/infisical infisical 076869083be693d6bfa24e249424a16f025c557e backend/src/db/migrations knex
ToolJet/ToolJet tooljet 68a7ffc8242b783ffac4fe6ac59a3aa7b8bbe489 server/migrations typeorm
outline/outline outline f607eaaab00d587db7849832f006b946c4a6d67c server/migrations sequelize
immich-app/immich immich 9da137a349df0447495708be1635920b1178417f server/src/schema/migrations kysely
directus/directus directus a7420163e1ffb83d82946797fd870a9fff8e8f57 api/src/database/migrations knex
LIST
  python score_code.py "$work/code"
}

what=${1:-}; shift || true
case "$what" in
  labelled|measured|projects|code|speed) build; "$what" "$@" ;;
  *) sed -n '2,12p' run.sh; exit 2 ;;
esac
