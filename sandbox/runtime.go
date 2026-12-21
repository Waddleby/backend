// Package sandbox runs a single synchronous transformation per fresh WASM
// instance. Only the compiled engine is shared across jobs.
package sandbox

import (
	"context"
	_ "embed"
	"encoding/json/v2"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

// qjs.wasm is the unmodified QuickJS-NG guest in github.com/fastschema/qjs
// v0.0.6. See QJS-LICENSE and QUICKJS-LICENSE.
//
//go:embed qjs.wasm
var wasm []byte

var errInvalid = errors.New("invalid program or output")

//go:embed visuals.js
var visuals string

type engine struct {
	rt       wazero.Runtime
	compiled wazero.CompiledModule
}

var compile = sync.OnceValues(func() (*engine, error) {
	ctx := context.Background()
	rt := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfig().WithMemoryLimitPages(512).WithCloseOnContextDone(true))
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, rt); err != nil {
		return nil, err
	}
	// Satisfy the guest ABI without permitting a callback into application code.
	if _, err := rt.NewHostModuleBuilder("env").NewFunctionBuilder().WithFunc(func(uint32, uint64, uint32, uint32) uint64 { return 0 }).Export("jsFunctionProxy").Instantiate(ctx); err != nil {
		return nil, err
	}
	m, err := rt.CompileModule(ctx, wasm)
	return &engine{rt, m}, err
})

// Execute supplies JSON by value. No files, environment, network, timers,
// credentials, host objects or HTML rendering are provided to the guest.
func execute(parent context.Context, body string, input any) ([]byte, error) {
	if body == "" || len(body) > 16000 || strings.ContainsRune(body, 0) {
		return nil, errInvalid
	}
	data, err := json.Marshal(input)
	if err != nil || len(data) > 256<<10 {
		return nil, errInvalid
	}
	quoted, err := json.Marshal(string(data))
	if err != nil {
		return nil, err
	}
	e, err := compile()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, 750*time.Millisecond)
	defer cancel()
	m, err := e.rt.InstantiateModule(ctx, e.compiled, wazero.NewModuleConfig().WithName("").WithStartFunctions())
	if err != nil {
		return nil, err
	}
	defer func() { _ = m.Close(context.Background()) }()
	call := func(name string, args ...uint64) (uint64, error) {
		fn := m.ExportedFunction(name)
		if fn == nil {
			return 0, errInvalid
		}
		result, err := fn.Call(ctx, args...)
		if err != nil {
			return 0, err
		}
		if len(result) != 1 {
			return 0, errInvalid
		}
		return result[0], nil
	}
	runtime, err := call("New_QJS", 12<<20, 256<<10, 0, 0)
	if err != nil || runtime == 0 {
		return nil, errInvalid
	}
	js, err := call("QJS_GetContext", runtime)
	if err != nil || js == 0 {
		return nil, errInvalid
	}
	src := "JSON.stringify((function(){\n" + visuals + "\nreturn (function({input,state,action,sources,tasks,commitments,files,now,preview}){\n" + body + "\n})(JSON.parse(" + string(quoted) + "))})())"
	ptr, err := call("malloc", uint64(len(src)+1))
	if err != nil || ptr == 0 || !m.Memory().WriteString(uint32(ptr), src+"\x00") {
		return nil, errInvalid
	}
	opt, err := call("QJS_CreateEvalOption", ptr, 0, 0, 0, 8)
	if err != nil || opt == 0 {
		return nil, errInvalid
	}
	val, err := call("QJS_Eval", js, opt)
	if err != nil {
		return nil, err
	}
	packed, err := call("QJS_ToCString", js, val)
	if err != nil || packed == 0 {
		return nil, errInvalid
	}
	// The guest returns a pointer to (address << 32 | byteCount).
	pair, ok := m.Memory().ReadUint64Le(uint32(packed))
	size := uint32(pair)
	if !ok || size == 0 || size > 32<<10 {
		return nil, errInvalid
	}
	raw, ok := m.Memory().Read(uint32(pair>>32), size)
	if !ok {
		return nil, errInvalid
	}
	return append([]byte(nil), raw...), nil
}
