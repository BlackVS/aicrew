package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"

	"github.com/BlackVS/aicrew/internal/bodykeys"
)

// The rule for a body's field names is bodykeys's: aicrew-agent holds the
// body of a model's attempt step to it too. keysMessage is what the operator
// and member routes answer to errKeys. TestBodyTypesHaveExactKeys shows that
// every body's type spells its fields in fieldShape.
var (
	errKeys    = bodykeys.ErrKeys
	fieldShape = bodykeys.Shape
)

const keysMessage = bodykeys.Message

// decodeStrict decodes b, exactly one JSON value, into v. It is the one
// reader of a route's JSON body. encoding/json keeps the last of repeated
// fields, a null leaving the one before it, and matches a field without
// regard to case, so a body could say one thing and be read as another: such
// a body is errKeys. A key that Decode took is a field's name but for its
// case, so one inside fieldShape is the field's own spelling. A body that is
// also refused for another reason, such as an unknown field, gets that
// reason.
func decodeStrict(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		return errors.New("one JSON object expected")
	}
	// After Decode, which bounds the nesting.
	return bodykeys.Check(b)
}
