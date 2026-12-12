//go:build !wasip1

// Host-test adapter. The WebAssembly build uses the cliamp ABI.
package cliamp

import (
	"encoding/json"
	"errors"
)

var Handle func(string, json.RawMessage) (any, error)
var Call = func(op string, params, result any) error {
	return errors.New("host method unavailable in unit test: " + op)
}
