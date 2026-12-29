// Package bodykeys is the one rule for the field names of a JSON body that
// aicrewd takes: every object, at any depth, names a field once and spells it
// as the route does. aicrewd holds every body to it (internal/server), and
// aicrew-agent every body of an attempt step that a model wrote, before it
// reads the body or writes it again (internal/agent): encoding/json keeps the
// last of repeated fields and matches a field without regard to case, so
// either could take a body for something else than it says.
package bodykeys

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
)

// ErrKeys refuses a body in which an object names a field twice or spells
// one in another way than the route does.
var ErrKeys = errors.New("a field is named twice or spelled in another way")

// Message is the sentence of a refusal for ErrKeys. It repeats no key, since
// a key is the caller's text.
const Message = "The body names a field twice, or spells one in another way."

// Shape is how every field of every body is spelled.
var Shape = regexp.MustCompile(`^[a-z0-9_]+$`)

// Check walks the first JSON value of b and refuses an object, at any depth,
// that has a key twice or one outside Shape. Escapes are read before the
// comparison. b must have been decoded or validated before, which bounds its
// nesting; a walk by tokens does not. A number is not converted, so one that
// no float64 holds does not end the walk before a repeat behind it.
func Check(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	return walk(dec)
}

func walk(dec *json.Decoder) error {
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
			if seen[key] || !Shape.MatchString(key) {
				return ErrKeys
			}
			seen[key] = true
		}
		if err := walk(dec); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return err
}
