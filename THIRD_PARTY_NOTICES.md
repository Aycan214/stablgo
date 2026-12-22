# Third-party notices

stablgo includes the following third-party software, each under its own
license.

## Embedded WebAssembly

| Component | License | Source |
|---|---|---|
| libpg_query with the PostgreSQL 18 parser, as `internal/sqlparse/pgwasm/libpg_query_18.wasm` | BSD-3-Clause (libpg_query, upb), PostgreSQL License, MIT (utf8_range, wasi-libc, musl), BSD-2-Clause (xxHash) | https://github.com/pganalyze/pg_query_go |
| The recipe it is built with, in `internal/sqlparse/pgwasm/build` | MIT | https://github.com/wasilibs/go-pgquery |

The full license texts are in `internal/sqlparse/pgwasm/LICENSES.txt`.

## Go modules compiled into the stablgo binary

| Module | Version | License |
|---|---|---|
| github.com/atotto/clipboard | v0.1.4 | BSD-3-Clause |
| github.com/aymanbagabas/go-osc52/v2 | v2.0.1 | MIT |
| github.com/charmbracelet/bubbles | v1.0.0 | MIT |
| github.com/charmbracelet/bubbletea | v1.3.10 | MIT |
| github.com/charmbracelet/colorprofile | v0.4.1 | MIT |
| github.com/charmbracelet/lipgloss | v1.1.0 | MIT |
| github.com/charmbracelet/x/ansi | v0.11.6 | MIT |
| github.com/charmbracelet/x/cellbuf | v0.0.15 | MIT |
| github.com/charmbracelet/x/term | v0.2.2 | MIT |
| github.com/clipperhouse/displaywidth | v0.9.0 | MIT |
| github.com/clipperhouse/stringish | v0.1.1 | MIT |
| github.com/clipperhouse/uax29/v2 | v2.5.0 | MIT |
| github.com/dlclark/regexp2/v2 | v2.11.0 | MIT |
| github.com/dop251/goja | v0.0.0-20261220122146-9812e7653544 | MIT |
| github.com/erikgeiser/coninput | v0.0.0-20211004153227-1c3628e74d0f | MIT |
| github.com/evanw/esbuild | v0.28.2 | MIT |
| github.com/go-sourcemap/sourcemap | v2.1.3 | BSD-2-Clause |
| github.com/google/pprof | v0.0.0-20230207041349-798e818bf904 | Apache-2.0 |
| github.com/lucasb-eyer/go-colorful | v1.3.0 | MIT |
| github.com/mattn/go-isatty | v0.0.20 | MIT |
| github.com/mattn/go-localereader | v0.0.1 | MIT |
| github.com/mattn/go-runewidth | v0.0.19 | MIT |
| github.com/muesli/ansi | v0.0.0-20230316100256-276c6243b2f6 | MIT |
| github.com/muesli/cancelreader | v0.2.2 | MIT |
| github.com/muesli/termenv | v0.16.0 | MIT |
| github.com/pganalyze/pg_query_go/v18 | v18.1.0 | BSD-3-Clause |
| github.com/rivo/uniseg | v0.4.7 | MIT |
| github.com/tetratelabs/wazero | v1.12.0 | Apache-2.0 |
| github.com/wasilibs/wazero-helpers | v0.0.0-20250123031827-cd30c44769bb | MIT |
| github.com/xo/terminfo | v0.0.0-20220910002029-abceb7e1c41e | MIT |
| golang.org/x/sys | v0.50.0 | BSD-3-Clause |
| golang.org/x/term | v0.48.0 | BSD-3-Clause |
| golang.org/x/text | v0.45.0 | BSD-3-Clause |
| google.golang.org/protobuf | v1.36.12 | BSD-3-Clause |
