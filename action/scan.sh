#!/usr/bin/env bash
# Runs stablgo and saves its exit code; the action's last step applies it, so
# the comment and the code-scanning upload happen even when the gate fails.
set -uo pipefail

out="$RUNNER_TEMP/stablgo-report"
rm -rf "$out"
mkdir -p "$out"

args=(check)
# Without a path, stablgo uses .stablgo.yml or the whole checkout.
[ -n "${INPUT_PATH:-}" ] && args+=("$INPUT_PATH")
base="${INPUT_BASE:-}"
if [ "$base" = auto ]; then
  base=""
  if [ -n "${GITHUB_BASE_REF:-}" ]; then
    if git -C "${GITHUB_WORKSPACE:-.}" merge-base "origin/$GITHUB_BASE_REF" HEAD >/dev/null 2>&1; then
      base="origin/$GITHUB_BASE_REF"
    else
      echo "::notice::Checking every migration: the target branch is not in this checkout. Use actions/checkout with fetch-depth: 0 to check only what the pull request changes."
    fi
  fi
fi
[ -n "$base" ] && args+=(--base "$base")
[ -n "${INPUT_PG_VERSION:-}" ] && args+=(--pg-version "$INPUT_PG_VERSION")
[ -n "${INPUT_LANG:-}" ] && args+=(--lang "$INPUT_LANG")
case "${INPUT_FAIL_ON:-}" in
  "" | none) ;;
  *) args+=(--fail-on "$INPUT_FAIL_ON") ;;
esac
[ "${INPUT_TRACE:-}" = true ] && args+=(--trace)
formats=json,markdown
[ "${INPUT_SARIF:-}" = true ] && formats=json,markdown,sarif
annotate="${INPUT_ANNOTATIONS:-false}"
if [ "$annotate" = auto ]; then
  # Public repositories get the same from code scanning.
  annotate=$(jq -r '.repository.private // false' "${GITHUB_EVENT_PATH:-/dev/null}" 2>/dev/null || echo false)
  [ "${INPUT_SARIF:-}" = true ] || annotate=true
fi
[ "$annotate" = true ] && formats="$formats,github"
read -r -a extra <<< "${INPUT_ARGS:-}"

cd "${GITHUB_WORKSPACE:-.}" || exit 2
stablgo "${args[@]}" --output-format "$formats" --output-dir "$out" ${extra[@]+"${extra[@]}"}
code=$?

{
  echo "exit-code=$code"
  echo "report-dir=$out"
  echo "base=$base"
  if [ -f "$out/stablgo-report.json" ]; then
    echo "score=$(jq -r '.readiness.score' "$out/stablgo-report.json")"
    echo "verdict=$(jq -r '.readiness.verdict' "$out/stablgo-report.json")"
  fi
  [ -f "$out/stablgo-report.md" ] && echo "markdown=$out/stablgo-report.md"
  [ -f "$out/stablgo-report.sarif" ] && echo "sarif=$out/stablgo-report.sarif"
} >> "$GITHUB_OUTPUT"
exit 0
