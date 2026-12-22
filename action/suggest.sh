#!/usr/bin/env bash
# Writes the fixes as comments on the lines of the pull request. Comments that
# are there from an earlier run are not repeated.
set -euo pipefail

pr=$(jq -r '.pull_request.number // empty' "$GITHUB_EVENT_PATH")
commit=$(jq -r '.pull_request.head.sha // empty' "$GITHUB_EVENT_PATH")
[ -n "$pr" ] && [ -n "$commit" ] && [ -n "${BASE:-}" ] || exit 0

cd "${GITHUB_WORKSPACE:-.}"
review="$RUNNER_TEMP/stablgo-review.json"
args=(fix)
[ -n "${INPUT_PATH:-}" ] && args+=("$INPUT_PATH")
args+=(--base "$BASE" --review "$review")
[ -n "${INPUT_PG_VERSION:-}" ] && args+=(--pg-version "$INPUT_PG_VERSION")
[ -n "${INPUT_LANG:-}" ] && args+=(--lang "$INPUT_LANG")
stablgo "${args[@]}"

most=20
gh api "repos/$GITHUB_REPOSITORY/pulls/$pr/comments" --paginate --jq '.[].body' > "$RUNNER_TEMP/stablgo-posted.txt"
jq --rawfile posted "$RUNNER_TEMP/stablgo-posted.txt" --argjson most "$most" \
  '[.[] | (.body | capture("(?<mark><!-- stablgo-fix:[0-9a-f]+ -->)").mark) as $m | select($posted | contains($m) | not)][:$most]' \
  "$review" > "$review.new"
count=$(jq length "$review.new")
[ "$count" -gt 0 ] || { echo "No new suggestions"; exit 0; }

jq --arg commit "$commit" '{commit_id: $commit, event: "COMMENT", comments: .}' "$review.new" > "$review.post"
if gh api -X POST "repos/$GITHUB_REPOSITORY/pulls/$pr/reviews" --input "$review.post" > /dev/null; then
  echo "Posted $count suggestion(s) on pull request #$pr"
  exit 0
fi
# One line outside of the diff makes GitHub refuse the whole review.
for i in $(seq 0 $((count - 1))); do
  jq --arg commit "$commit" --argjson i "$i" '.[$i] + {commit_id: $commit}' "$review.new" > "$review.post"
  gh api -X POST "repos/$GITHUB_REPOSITORY/pulls/$pr/comments" --input "$review.post" > /dev/null || echo "::notice::A suggestion could not be posted"
done
