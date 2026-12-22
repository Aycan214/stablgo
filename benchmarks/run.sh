#!/usr/bin/env bash
# Runs the comparison again. Needs Docker, git, Go and Python.
#
#   benchmarks/run.sh labelled             the 69 labelled migrations, all 13 tools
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
  git -C "$work/src/$2" sparse-checkout set --no-cone "/$4/"
  git -C "$work/src/$2" fetch -q --depth 1 --filter=blob:none "https://github.com/$1.git" "$3"
  git -C "$work/src/$2" -c advice.detachedHead=false checkout -q FETCH_HEAD
}
collect() { # collect NAME FOLDER: the files a project really runs, without the "down" halves
  python - "$work/src/$1/$2" "$work/real/$1" <<'PY'
import os, shutil, sys
src, out = sys.argv[1:]
for folder, _, files in os.walk(src):
    for f in files:
        rel = os.path.relpath(os.path.join(folder, f), src)
        keep = f.endswith('.sql') and not f.endswith('.down.sql') or f in ('migration_lock.toml', '_journal.json')
        if keep and 'testdata' not in rel:
            to = os.path.join(out, rel.replace(' ', '_'))  # most of the tools get a list of names
            os.makedirs(os.path.dirname(to), exist_ok=True)
            shutil.copyfile(os.path.join(folder, f), to)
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
sql_projects="calcom langfuse documenso coder lobechat mattermost supabase"
fetch() {
  while read -r repository name commit folder; do
    clone "$repository" "$name" "$commit" "$folder"
    [ -d "$work/real/$name" ] || collect "$name" "$folder"
  done <<'LIST'
calcom/cal.com calcom ae027bb70e694e2d2c44569f398d6cbcee0389b1 packages/prisma/migrations
langfuse/langfuse langfuse 81d8f1a8f1ce6abc662c46ad8d706c47f40f0991 packages/shared/prisma/migrations
documenso/documenso documenso 9ffe6f6dddc080e511b3dfac22e9de7f7d1f28b5 packages/prisma/migrations
coder/coder coder e6d67b2e767ed1d334293de911c19a9302ab7d28 coderd/database/migrations
lobehub/lobe-chat lobechat 0d85fb60de234c3cf84415102e648088ad3031e8 packages/database/migrations
mattermost/mattermost mattermost ce3ae467bf9b8bc403226f4570d538c9cf0c71cb server/channels/db/migrations
supabase/supabase supabase 5b7b08442cf0a3cfad7befe35df6f16dc01fed3f supabase/migrations
LIST
}
projects() {
  fetch
  for t in "${@:-stablgo}"; do
    for p in $sql_projects; do
      box "$t" -v "$work/real:/real:ro" -v "$work/projects:/out" "$(image "$t")" /kit/projects.sh "$t" "$p"
    done
  done
  python score_projects.py "$work/projects"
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
  labelled|projects|code|speed) build; "$what" "$@" ;;
  *) sed -n '2,10p' run.sh; exit 2 ;;
esac
