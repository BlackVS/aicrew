package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// WithheldNotice replaces a text that could not be redacted: the home's
// forge tokens are known only from agent.json and the credential files it
// names, and without them a text could carry a token out.
const WithheldNotice = "This text was withheld because the member home's settings or credentials could not be read."

// errWithheld is an operation's failure for a text it could not redact,
// worded as the notice, so it names no path and no credential.
var errWithheld = errors.New(WithheldNotice)

// redactor removes the home's forge tokens from a text, as read once for
// one operation (a brief, a host call, a run, a record, a command), so
// every piece of that operation is redacted against the same tokens. A
// redactor that could not be built, or never was (the zero value),
// withholds every text that is not empty.
type redactor struct {
	// built is false for the zero value, which no operation has read.
	built    bool
	withheld bool
	toks     []string
}

// loadRedactor reads the home's forge tokens. It fails, with the cause,
// when agent.json cannot be read (after the reader's retry), when it is
// absent while creds/ holds a file, or when a credential file it names
// cannot be read: each of those could leave a token in a text. A home
// with no document and no credential file has nothing to redact.
func loadRedactor(home string) (redactor, error) {
	doc, found, err := readAgentDoc(home)
	if err != nil {
		return redactor{built: true, withheld: true}, err
	}
	if !found {
		if held, err := credsHoldAFile(home); err != nil || held {
			if err == nil {
				err = errors.New("agent.json is absent while creds/ holds a file")
			}
			return redactor{built: true, withheld: true}, err
		}
		return redactor{built: true}, nil
	}
	r := redactor{built: true}
	for host, e := range doc.forgeEntries() {
		if e.File == "" {
			continue
		}
		_, tok, err := forgeTokenFor(home, doc, host)
		if err != nil {
			return redactor{built: true, withheld: true}, fmt.Errorf("the forge credential for %s: %w", host, err)
		}
		if tok != "" {
			r.toks = append(r.toks, tok)
		}
	}
	return r, nil
}

// homeRedactor is loadRedactor for an operation that passes the notice on
// in place of a text it cannot redact.
func homeRedactor(home string) redactor {
	r, _ := loadRedactor(home)
	return r
}

// credsHoldAFile reports whether the home's creds/ directory has an entry.
func credsHoldAFile(home string) (bool, error) {
	ents, err := os.ReadDir(filepath.Join(home, "creds"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return len(ents) > 0, err
}

// forge is s without the home's forge tokens, or the notice.
func (r redactor) forge(s string) string {
	if s == "" {
		return s
	}
	if r.withheld || !r.built {
		return WithheldNotice
	}
	for _, t := range r.toks {
		s = strings.ReplaceAll(s, t, redacted)
	}
	return s
}

// text is s without the home's forge tokens and the known token shapes, or
// the notice, which has no token shape (TestWithheldNotice).
func (r redactor) text(s string) string {
	return tokenShapes.ReplaceAllString(r.forge(s), "[redacted]")
}
