package bodykeys

import (
	"errors"
	"testing"
)

// The rule itself, on a body that is JSON. aicrewd's decoder tests hold it
// state by state together with the decoder (internal/server, body_test.go).
func TestCheck(t *testing.T) {
	for in, odd := range map[string]bool{
		``: false, `null`: false, `{}`: false, `[]`: false, `"a"`: false, `7`: false,
		`{"a":1,"b":{"a":2},"c":[{"a":3},{"a":4}]}`: false,
		`{"\u0061":1}`:                       false,
		`{"a":1,"a":1}`:                      true,
		`{"a":1e999,"a":3}`:                  true,
		`{"a":1e999,"b":{"c":1,"c":1}}`:      true,
		`{"a":1e999,"b":-1e-999}`:            false,
		`{"a":1,"a":null}`:                   true,
		`{"a":null,"a":null}`:                true,
		`{"a":1,"\u0061":2}`:                 true,
		`{"A":1}`:                            true,
		`{"a":1,"A":2}`:                      true,
		`{"a-b":1}`:                          true,
		`{"":1}`:                             true,
		`{"a":{"b":{"c":1,"c":2}}}`:          true,
		`{"a":[{"b":1},{"b":1,"b":2}]}`:      true,
		`[{"a":1,"a":2}]`:                    true,
		`{"a":{"b":1},"a":{"b":1}}`:          true,
		"{\"tas\u212a\":1}":                  true,
		`{"a":"{\"b\":1,\"b\":2}","b":true}`: false,
	} {
		if got := errors.Is(Check([]byte(in)), ErrKeys); got != odd {
			t.Errorf("%s: refused %v, want %v", in, got, odd)
		}
	}
}
