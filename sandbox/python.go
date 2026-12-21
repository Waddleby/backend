package sandbox

import (
	"context"
	"encoding/json/v2"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	monty "github.com/fugue-labs/monty-go"
)

var python = sync.OnceValues(monty.New)

// Each execution gets a fresh WASI guest. The only file operations go
// to private in-memory string maps. Never forward a guest path to the host.
func executePython(parent context.Context, code string, env Environment) ([]byte, error) {
	raw, err := json.Marshal(env)
	if err != nil || len(raw) > 256<<10 {
		return nil, errInvalid
	}
	runner, err := python()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	var inputs map[string]any
	if err = json.Unmarshal(raw, &inputs); err != nil {
		return nil, err
	}
	if env.Storage == nil {
		env.Storage = map[string]string{}
	}
	result, err := runner.Execute(ctx, code, inputs, monty.WithOsCallFunc(virtualFiles(env.Storage)), monty.WithLimits(monty.Limits{
		MaxMemoryBytes: 12 << 20, MaxRecursionDepth: 100, MaxDuration: 750 * time.Millisecond, MaxSuspensions: 128,
	}))
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(result)
	if err != nil || len(data) > 32<<10 {
		return nil, errInvalid
	}
	return data, nil
}

// /tmp is discarded after every call. /project is committed with the app
// result, under the same lease and revision as state and the rendered page.
func virtualFiles(storage map[string]string) monty.OsCallFunc {
	tmp := map[string]string{}
	return func(ctx context.Context, call *monty.OsCall) (any, error) {
		if ctx.Err() != nil || len(call.Args) < 1 {
			return nil, errInvalid
		}
		path, _ := call.Args[0].(string)
		dir, filename, ok := strings.Cut(strings.TrimPrefix(path, "/"), "/")
		if !ok || !strings.HasPrefix(path, "/") || !ValidAction(filename) {
			return nil, errInvalid
		}
		files := tmp
		switch dir {
		case "project":
			files = storage
		case "tmp":
		default:
			return nil, errInvalid
		}
		value, found := files[filename]
		switch call.Function {
		case "Path.exists":
			return found, nil
		case "Path.read_text":
			if !found {
				return nil, errInvalid
			}
			return value, nil
		case "Path.write_text":
			if len(call.Args) < 2 || !found && len(files) >= 32 {
				return nil, errInvalid
			}
			text, ok := call.Args[1].(string)
			if !ok {
				return nil, errInvalid
			}
			size := len(text) - len(value)
			for _, v := range files {
				size += len(v)
			}
			if size > 64<<10 {
				return nil, errInvalid
			}
			files[filename] = text
			return utf8.RuneCountInString(text), nil
		}
		return nil, errInvalid
	}
}
