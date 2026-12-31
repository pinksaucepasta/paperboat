//go:build js && wasm

package main

import (
	"context"
	"encoding/json"
	"errors"
	"syscall/js"
	"time"
)

// maximumRequestBytes fits a full place's records with twice as many removed ones, and a recording's segment file.
const maximumRequestBytes = 64 << 20

func main() {
	state := &engine{}
	expose("paperboatEnvironmentVault", func(input string) (any, error) {
		var r request
		if len(input) > maximumRequestBytes || json.Unmarshal([]byte(input), &r) != nil {
			return nil, errors.New("Invalid ENV operation.")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		return state.run(ctx, r)
	})
	// For the worker alone, which seals the keys with this browser's own key; it passes neither on to the page.
	expose("paperboatEnvironmentVaultKeep", func(string) (any, error) { return state.keep() })
	expose("paperboatEnvironmentVaultRestore", func(input string) (any, error) { return true, state.restore([]byte(input)) })
	select {}
}

// expose makes one function of the worker's global scope: a string in, a promise of a JSON reply out.
func expose(name string, work func(string) (any, error)) {
	js.Global().Set(name, js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) != 1 || args[0].Type() != js.TypeString {
			return js.Null()
		}
		input := args[0].String()
		executor := js.FuncOf(func(_ js.Value, callbacks []js.Value) any {
			resolve := callbacks[0]
			go func() {
				result := map[string]any{}
				if data, err := work(input); err != nil {
					result["error"] = err.Error()
					if errors.Is(err, errVaultChanged) {
						result["locked"] = true
					}
					if wrong := wrongSecret(""); errors.As(err, &wrong) {
						result["refused"] = true
					}
				} else {
					result["data"] = data
				}
				raw, _ := json.Marshal(result)
				resolve.Invoke(string(raw))
			}()
			return nil
		})
		promise := js.Global().Get("Promise").New(executor)
		executor.Release()
		return promise
	}))
}
