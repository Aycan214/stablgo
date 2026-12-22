#!/usr/bin/env bash
# Tests the extension in a real VS Code with settings of its own, so yours stay
# as they are. Needs `code` (or CODE) and a built stablgo (STABLGO).
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
code=${CODE:-code}
work=$(mktemp -d)
mkdir -p "$work/project/db" "$work/user/User"
printf -- '-- +goose Up\nCREATE TABLE orders (id bigint PRIMARY KEY, total int);\n' > "$work/project/db/00001_orders.sql"
printf -- '-- +goose Up\nCREATE INDEX orders_total ON orders (total);\nALTER TABLE orders ADD COLUMN note text;\n' > "$work/project/db/00002_index.sql"
native() { if command -v cygpath > /dev/null; then cygpath -m "$1"; else echo "$1"; fi; }
printf '{"stablgo.path": "%s", "security.workspace.trust.enabled": false, "telemetry.telemetryLevel": "off", "update.mode": "none", "extensions.autoUpdate": false}' "$(native "$STABLGO")" > "$work/user/User/settings.json"
"$code" --user-data-dir "$(native "$work/user")" --extensions-dir "$(native "$work/extensions")" --disable-workspace-trust --skip-welcome --skip-release-notes --disable-gpu \
  --extensionDevelopmentPath="$(native "$here")" --extensionTestsPath="$(native "$here/test/run.js")" "$(native "$work/project")" > "$work/log.txt" 2>&1 || true
cat "$work/project/result.txt" || { tail -20 "$work/log.txt"; exit 1; }
tail -1 "$work/project/result.txt" | grep -qx OK
