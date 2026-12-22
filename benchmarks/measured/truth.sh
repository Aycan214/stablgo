#!/bin/sh
# truth.sh WORK PROJECT...: labels the projects with PostgreSQL 17, four at a time.
work=$1; shift; here=$(cd "$(dirname "$0")" && (pwd -W 2>/dev/null || pwd)); export MSYS_NO_PATHCONV=1
mkdir -p "$work/truth"
one() {
  n=stablgo-truth-$1
  docker rm -f $n >/dev/null 2>&1
  docker run -d --rm --name $n --network none --tmpfs /var/lib/postgresql/data -e POSTGRES_HOST_AUTH_METHOD=trust pgvector/pgvector:pg17 -c fsync=off >/dev/null
  until docker exec $n pg_isready -q -h 127.0.0.1 -U postgres; do sleep 1; done
  docker run --rm --network container:$n -e TRUTH_DB="host=127.0.0.1 user=postgres" -v "$work:/work" -v "$here:/kit:ro" stablgo-bench-truth python /kit/truth.py /work/real/$1 /work/truth/$1.json $(awk -v p="$1" '$3 == p { print $6 }' "$here/../projects.txt")
  docker rm -f $n >/dev/null
}
for p in "$@"; do one $p & i=$((i + 1)); [ $((i % 4)) = 0 ] && wait; done; wait
