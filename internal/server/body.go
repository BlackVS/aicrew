package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
)

// errKeys refuses a body in which an object names a field twice or spells
// one in another way than the route does.
var errKeys = errors.New("a field is named twice or spelled in another way")

// keysMessage is what the operator and member routes answer to errKeys. It
// repeats no key, since a key is the caller's text.
const keysMessage = "The body names a field twice, or spells one in another way."

// fieldShape is how every field of every body is spelled
// (TestBodyTypesHaveExactKeys).
var fieldShape = regexp.MustCompile(`^[a-z0-9_]+$`)

// decodeStrict decodes b, exactly one JSON value, into v. It is the one
// reader of a route's JSON body. encoding/json keeps the last of repeated
// fields, a null leaving the one before it, and matches a field without
// regard to case, so a body could say one thing and be read as another: such
// a body is errKeys. A body that is also refused for another reason, such as
// an unknown field, gets that reason.
func decodeStrict(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		return errors.New("one JSON object expected")
	}
	// After Decode, which bounds the nesting; a walk by tokens does not.
	return exactKeys(json.NewDecoder(bytes.NewReader(b)))
}

// exactKeys walks the next value of dec and refuses an object, at any depth,
// that has a key twice or one outside fieldShape. A key that Decode took is a
// field's name but for its case, so one inside fieldShape is the field's own
// spelling. Escapes are read before the comparison.
func exactKeys(dec *json.Decoder) error {
	t, err := dec.Token()
	if err != nil {
		return err
	}
	open, ok := t.(json.Delim)
	if !ok {
		return nil
	}
	seen := map[string]bool{}
	for dec.More() {
		if open == '{' {
			k, err := dec.Token()
			if err != nil {
				return err
			}
			key, _ := k.(string)
			if seen[key] || !fieldShape.MatchString(key) {
				return errKeys
			}
			seen[key] = true
		}
		if err := exactKeys(dec); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return err
}
