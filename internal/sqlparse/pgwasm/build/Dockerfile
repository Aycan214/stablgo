# Builds libpg_query_18.wasm and memory.wasm. The recipe follows
# github.com/wasilibs/go-pgquery (MIT), which only has PostgreSQL 17.
#
#   docker build --output type=local,dest=out internal/sqlparse/pgwasm/build
#
# The base image and the sources are pinned, so the result can be reproduced.
FROM ghcr.io/webassembly/wasi-sdk:wasi-sdk-34@sha256:52595085a0ffbaf574d8d678a9aa81305f0b3af81c639291f15bc7713e42848e AS build
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates git wabt && rm -rf /var/lib/apt/lists/*

# pg_query_go carries libpg_query's C sources in one flat folder.
RUN git init -q /src && cd /src && git remote add origin https://github.com/pganalyze/pg_query_go \
 && git fetch -q --depth 1 origin 2e189a3ccc6011cf0d401f894592f0a77701facb && git checkout -q FETCH_HEAD
WORKDIR /src/parser
COPY compat.h stubs /tmp/stubs/
ENV TARGET="--target=wasm32-wasip1-threads --sysroot=/opt/wasi-sdk/share/wasi-sysroot -pthread"
RUN ls *.c | xargs -P 4 -n 1 sh -c '$CC -c $TARGET -I/tmp/stubs -include compat.h -Iinclude -Iinclude/postgres -fstack-protector -std=gnu99 -O3 \
  -Wno-unknown-warning-option -Wno-macro-redefined -mllvm -wasm-enable-sjlj -mllvm -wasm-use-legacy-eh=false \
  -D_WASI_EMULATED_PROCESS_CLOCKS -D_WASI_EMULATED_MMAN -D_WASI_EMULATED_SIGNAL -D_WASI_EMULATED_GETPID -DPLATFORM_DEFAULT_WAL_SYNC_METHOD=WAL_SYNC_METHOD_OPEN_DSYNC "$0" || { echo "FAILED $0"; exit 255; }'
# Only what stablgo calls is exported.
RUN $CC -o /tmp/raw.wasm $TARGET -mexec-model=reactor -lsetjmp -lwasi-emulated-process-clocks -lwasi-emulated-mman -lwasi-emulated-signal -lwasi-emulated-getpid \
  -Wl,--shared-memory -Wl,--import-memory -Wl,--export-memory -Wl,--max-memory=4294967296 -Wl,-z,stack-size=1048576 -Wl,--gc-sections -Wl,--strip-all *.o \
  -Wl,--export=malloc -Wl,--export=free -Wl,--export=pg_query_init \
  -Wl,--export=pg_query_parse_protobuf -Wl,--export=pg_query_free_protobuf_parse_result \
  -Wl,--export=pg_query_scan -Wl,--export=pg_query_free_scan_result \
  -Wl,--export=pg_query_deparse_protobuf -Wl,--export=pg_query_free_deparse_result \
  -Wl,--export=__wasm_init_tls -Wl,--export=__stack_pointer -Wl,--export=__tls_size -Wl,--export=__tls_align
# No wasm-opt: binaryen 125 crashes on this file with -O2 and -O3, and clang has
# optimized it already.
RUN mkdir /out && cp /tmp/raw.wasm /out/libpg_query_18.wasm \
 && pages=$(wasm-objdump -x /out/libpg_query_18.wasm | grep -oE 'initial=[0-9]+' | head -1 | grep -oE '[0-9]+') \
 && printf '(module (memory (export "memory") %s 65536 shared))' "$pages" > /tmp/memory.wat && wat2wasm --enable-threads /tmp/memory.wat -o /out/memory.wasm

FROM scratch
COPY --from=build /out/ /
