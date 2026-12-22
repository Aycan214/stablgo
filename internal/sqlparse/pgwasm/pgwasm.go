// Package pgwasm runs PostgreSQL's own SQL parser (libpg_query) as WebAssembly
// inside the binary, so stablgo needs no CGO and no PostgreSQL install.
//
// The WebAssembly files are built by build/Dockerfile (see
// THIRD_PARTY_NOTICES.md). The host is our own because compiling the module
// takes a moment, and only a host that sets wazero's compilation cache can skip
// that on every run but the first.
package pgwasm

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/wasilibs/wazero-helpers/allocator"
)

// GrammarVersion is the PostgreSQL major version whose grammar is embedded.
// Syntax added in later versions does not parse and must be reported as not
// analyzed, never skipped.
const GrammarVersion = 18

//go:embed libpg_query_18.wasm
var parserWASM []byte

//go:embed memory.wasm
var memoryWASM []byte

// CacheDirEnv overrides where the compiled parser is cached; "off" disables
// the cache.
const CacheDirEnv = "STABLGO_CACHE_DIR"

// SyntaxError is PostgreSQL's own message for SQL it cannot parse.
type SyntaxError struct {
	Message string
	// Cursor is the 1-based character (not byte) position, 0 if unknown.
	Cursor int
}

func (e *SyntaxError) Error() string { return e.Message }

type engine struct {
	rt       wazero.Runtime
	compiled wazero.CompiledModule
	root     api.Module
	rootMu   sync.Mutex // the root module's calls share one stack

	poolMu sync.Mutex
	pool   []*instance
}

var (
	once    sync.Once
	shared  *engine
	initErr error
)

func get() (*engine, error) {
	once.Do(func() { shared, initErr = start(cacheDir()) })
	return shared, initErr
}

// cacheDir returns the folder for the compiled parser, or "" for no cache.
func cacheDir() string {
	switch v := strings.TrimSpace(os.Getenv(CacheDirEnv)); v {
	case "":
	case "off":
		return ""
	default:
		return v
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(base, "stablgo", "wasm")
}

func start(cache string) (*engine, error) {
	ctx := experimental.WithMemoryAllocator(context.Background(), allocator.NewNonMoving())
	cfg := wazero.NewRuntimeConfig().
		// Debug info only improves WebAssembly stack traces, but wazero reads
		// it back from the cache eight bytes at a time, one system call each:
		// a cached start then takes longer than compiling again.
		WithDebugInfoEnabled(false).
		WithCoreFeatures(api.CoreFeaturesV2 | experimental.CoreFeaturesThreads | experimental.CoreFeaturesExceptionHandling)
	if cache != "" {
		// A cache that can't be used (read-only home in CI) only costs time.
		if c, err := wazero.NewCompilationCacheWithDir(cache); err == nil {
			cfg = cfg.WithCompilationCache(c)
		}
	}
	e, err := instantiate(ctx, wazero.NewRuntimeWithConfig(ctx, cfg))
	if err != nil && cache != "" {
		// A damaged cache entry must not take the tool down.
		return start("")
	}
	return e, err
}

func instantiate(ctx context.Context, rt wazero.Runtime) (*engine, error) {
	fail := func(err error) (*engine, error) {
		rt.Close(ctx)
		return nil, fmt.Errorf("start the SQL parser: %w", err)
	}
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, rt); err != nil {
		return fail(err)
	}
	compiled, err := rt.CompileModule(ctx, parserWASM)
	if err != nil {
		return fail(err)
	}
	if _, err := rt.InstantiateWithConfig(ctx, memoryWASM, wazero.NewModuleConfig().WithName("env")); err != nil {
		return fail(err)
	}
	root, err := rt.InstantiateModule(ctx, compiled, moduleConfig().WithStartFunctions("_initialize"))
	if err != nil {
		return fail(err)
	}
	return &engine{rt: rt, compiled: compiled, root: root}, nil
}

// moduleConfig gives the module a clock and nothing else: no files, no
// environment, no output.
func moduleConfig() wazero.ModuleConfig {
	return wazero.NewModuleConfig().WithName("").WithSysNanotime().WithStdout(io.Discard).WithStderr(io.Discard)
}

// instance is one parser thread. All instances share one linear memory.
type instance struct {
	mod api.Module
	mem api.Memory
	fn  map[string]api.Function
}

func (e *engine) newInstance() (*instance, error) {
	ctx := context.Background()
	tlsSize := e.root.ExportedGlobal("__tls_size").Get()
	tlsAlign := e.root.ExportedGlobal("__tls_align").Get()
	// The stack sits at the bottom of memory, so the root module's initial
	// stack pointer is also the stack's size.
	size := tlsSize + tlsAlign + e.root.ExportedGlobal("__stack_pointer").Get()

	e.rootMu.Lock()
	res, err := e.root.ExportedFunction("malloc").Call(ctx, size)
	e.rootMu.Unlock()
	if err != nil {
		return nil, err
	}
	base := uint64(uint32(res[0]))
	if base == 0 {
		return nil, errMemory
	}
	mod, err := e.rt.InstantiateModule(ctx, e.compiled, moduleConfig().WithStartFunctions())
	if err != nil {
		return nil, err
	}
	tls := (base + tlsAlign - 1) &^ (tlsAlign - 1)
	if _, err := mod.ExportedFunction("__wasm_init_tls").Call(ctx, tls); err != nil {
		return nil, err
	}
	sp, ok := mod.ExportedGlobal("__stack_pointer").(api.MutableGlobal)
	if !ok {
		return nil, errors.New("the parser module has no writable stack pointer")
	}
	sp.Set((base + size) &^ 15)

	in := &instance{mod: mod, mem: mod.Memory(), fn: map[string]api.Function{}}
	_, err = in.call("pg_query_init")
	return in, err
}

func (e *engine) take() (*instance, error) {
	e.poolMu.Lock()
	if n := len(e.pool); n > 0 {
		in := e.pool[n-1]
		e.pool = e.pool[:n-1]
		e.poolMu.Unlock()
		return in, nil
	}
	e.poolMu.Unlock()
	return e.newInstance()
}

func (e *engine) put(in *instance) {
	e.poolMu.Lock()
	e.pool = append(e.pool, in)
	e.poolMu.Unlock()
}

var errMemory = errors.New("the SQL parser ran out of memory or returned an invalid address")

func (in *instance) call(name string, args ...uint64) (uint64, error) {
	if strings.HasPrefix(name, "pg_query_") {
		// wazero copies the whole stack of a function whenever PostgreSQL
		// prepares to catch an error, and a stack that one deep statement has
		// made big stays big. A new function starts with a small one.
		delete(in.fn, name)
	}
	f := in.fn[name]
	if f == nil {
		if f = in.mod.ExportedFunction(name); f == nil {
			return 0, fmt.Errorf("the parser module has no function %q", name)
		}
		in.fn[name] = f
	}
	res, err := f.Call(context.Background(), args...)
	if err != nil || len(res) == 0 {
		return 0, err
	}
	return res[0], nil
}

// Parse returns the parse tree of sql as a pg_query.ParseResult protobuf.
func Parse(sql string) ([]byte, error) {
	return run(sql, "pg_query_parse_protobuf", "pg_query_free_protobuf_parse_result")
}

// Scan returns the tokens of sql as a pg_query.ScanResult protobuf.
func Scan(sql string) ([]byte, error) {
	return run(sql, "pg_query_scan", "pg_query_free_scan_result")
}

// run calls a libpg_query function whose result is
//
//	struct { size_t len; char *data; char *stderr_buffer; PgQueryError *error; }
func run(sql, parse, free string) ([]byte, error) {
	if strings.IndexByte(sql, 0) >= 0 {
		// The C parser would stop at the NUL and silently ignore the rest.
		return nil, &SyntaxError{Message: "the SQL contains a NUL byte"}
	}
	e, err := get()
	if err != nil {
		return nil, err
	}
	in, err := e.take()
	if err != nil {
		return nil, fmt.Errorf("start a parser thread: %w", err)
	}
	out, err := in.run(sql, parse, free)
	var syntax *SyntaxError
	if err == nil || errors.As(err, &syntax) {
		// After any other failure (a trap) the instance's stack may be
		// corrupt, so it is dropped instead of reused.
		e.put(in)
	}
	return out, err
}

// Deparse turns a pg_query.ParseResult protobuf back into SQL.
func Deparse(tree []byte) (string, error) {
	e, err := get()
	if err != nil {
		return "", err
	}
	in, err := e.take()
	if err != nil {
		return "", fmt.Errorf("start a parser thread: %w", err)
	}
	out, err := in.deparse(tree)
	var syntax *SyntaxError
	if err == nil || errors.As(err, &syntax) {
		e.put(in)
	}
	return out, err
}

// deparse calls a function that takes struct { size_t len; char *data; } and
// returns struct { char *query; PgQueryError *error; }.
func (in *instance) deparse(tree []byte) (string, error) {
	var ptrs [3]uint64 // data, argument, result
	for i, size := range []uint64{uint64(len(tree) + 1), 8, 8} {
		p, err := in.call("malloc", size)
		if err != nil || p == 0 {
			return "", errors.Join(errMemory, err)
		}
		ptrs[i] = p
	}
	data, arg, res := uint32(ptrs[0]), uint32(ptrs[1]), uint32(ptrs[2])
	if !in.mem.Write(data, tree) || !in.mem.WriteUint32Le(arg, uint32(len(tree))) || !in.mem.WriteUint32Le(arg+4, data) {
		return "", errMemory
	}
	if _, err := in.call("pg_query_deparse_protobuf", ptrs[2], ptrs[1]); err != nil {
		return "", fmt.Errorf("the SQL deparser crashed: %w", err)
	}
	query, ok1 := in.mem.ReadUint32Le(res)
	errPtr, ok2 := in.mem.ReadUint32Le(res + 4)
	if !ok1 || !ok2 {
		return "", errMemory
	}
	var out string
	var outErr error
	if errPtr != 0 {
		_, outErr = in.readError(errPtr)
	} else {
		out, outErr = in.cString(query)
	}
	if _, err := in.call("pg_query_free_deparse_result", ptrs[2]); err != nil {
		return "", err
	}
	for _, p := range ptrs {
		if _, err := in.call("free", p); err != nil {
			return "", err
		}
	}
	return out, outErr
}

const resultSize = 16

func (in *instance) run(sql, parse, free string) ([]byte, error) {
	input, err := in.call("malloc", uint64(len(sql)+1))
	if err != nil {
		return nil, err
	}
	res, err := in.call("malloc", resultSize)
	if err != nil {
		return nil, err
	}
	if input == 0 || res == 0 || !in.mem.WriteString(uint32(input), sql) || !in.mem.WriteByte(uint32(input)+uint32(len(sql)), 0) {
		return nil, errMemory
	}
	if _, err := in.call(parse, res, input); err != nil {
		return nil, fmt.Errorf("the SQL parser crashed: %w", err)
	}
	out, readErr := in.read(uint32(res))
	if _, err := in.call(free, res); err != nil {
		return nil, err
	}
	for _, p := range []uint64{res, input} {
		if _, err := in.call("free", p); err != nil {
			return nil, err
		}
	}
	return out, readErr
}

func (in *instance) read(res uint32) ([]byte, error) {
	head, ok := in.mem.Read(res, resultSize)
	if !ok {
		return nil, errMemory
	}
	size, data, errPtr := binary.LittleEndian.Uint32(head), binary.LittleEndian.Uint32(head[4:]), binary.LittleEndian.Uint32(head[12:])
	if errPtr != 0 {
		return in.readError(errPtr)
	}
	buf, ok := in.mem.Read(data, size)
	if !ok {
		return nil, errMemory
	}
	return bytes.Clone(buf), nil
}

// readError reads struct { char *message, *funcname, *filename; int lineno,
// cursorpos; char *context; }.
func (in *instance) readError(ptr uint32) ([]byte, error) {
	msgPtr, ok1 := in.mem.ReadUint32Le(ptr)
	cursor, ok2 := in.mem.ReadUint32Le(ptr + 16)
	if !ok1 || !ok2 {
		return nil, errMemory
	}
	msg, err := in.cString(msgPtr)
	if err != nil {
		return nil, err
	}
	return nil, &SyntaxError{Message: msg, Cursor: max(0, int(int32(cursor)))}
}

func (in *instance) cString(ptr uint32) (string, error) {
	if ptr == 0 {
		return "", nil
	}
	var b []byte
	for {
		c, ok := in.mem.ReadByte(ptr)
		if !ok {
			return "", errMemory
		}
		if c == 0 {
			return string(b), nil
		}
		b = append(b, c)
		ptr++
	}
}
