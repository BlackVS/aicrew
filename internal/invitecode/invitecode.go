// Package invitecode is the invitation code's text form
// (docs/ONBOARDING-CONTRACT.md, "Invitations"), shared by the store, which
// issues codes and keeps their digests, and the agent's client, which
// checks a typed code before it spends an invitation attempt on it.
//
// A code is 26 random Crockford base32 characters (130 bits) followed by two
// check characters, shown in groups of four: XXXX-XXXX-...-XXXX. Crockford
// base32 has no I, L, O or U, and parsing accepts common confusions (O as 0,
// I and L as 1), any case, and optional separators.
//
// The check is Crockford's check value, the body read as a base-32 number
// modulo 37, in a two-character spelling: the value 0..36 is written as two
// characters of the alphabet (Checksum), where Crockford's own spelling uses
// one symbol from an extended set whose * ~ $ = a shell would change. Since
// 37 is prime and larger than the alphabet, every code that differs from a
// valid one in exactly one character is refused, and so is every swap of
// two different neighbouring characters of the body or of the two check
// characters. A swap of the last body character with the first check
// character is not guaranteed to be caught, nor are two or more mistakes
// (about one in 37 passes). The check guards against typing mistakes only;
// the code's secrecy rests on the body.
package invitecode

import (
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
)

const (
	Alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	BodyLen  = 26 // 26 characters × 5 bits = 130 random bits
	CheckLen = 2
)

// ErrMalformed is a code with a character outside the alphabet, the wrong
// length or check characters that do not match.
var ErrMalformed = errors.New("invitation code is malformed")

// Generate returns a new code in its grouped display form.
func Generate() (string, error) {
	var raw [BodyLen]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate invitation code: %w", err)
	}
	body := make([]byte, BodyLen)
	for i, b := range raw {
		body[i] = Alphabet[b&31] // 256 is a multiple of 32: uniform
	}
	full := string(body) + Checksum(string(body))
	var groups []string
	for i := 0; i < len(full); i += 4 {
		groups = append(groups, full[i:min(i+4, len(full))])
	}
	return strings.Join(groups, "-"), nil
}

// Normalize returns the code's canonical form (upper case, no separators,
// confusions mapped) after checking its alphabet, length and checksum.
func Normalize(code string) (string, error) {
	var b strings.Builder
	for _, r := range strings.ToUpper(code) {
		switch r {
		case '-', ' ':
			continue
		case 'O':
			r = '0'
		case 'I', 'L':
			r = '1'
		}
		if r > 127 || !strings.ContainsRune(Alphabet, r) {
			return "", fmt.Errorf("%w: it has an invalid character", ErrMalformed)
		}
		b.WriteRune(r)
	}
	norm := b.String()
	if len(norm) != BodyLen+CheckLen {
		return "", fmt.Errorf("%w: it has the wrong length", ErrMalformed)
	}
	if Checksum(norm[:BodyLen]) != norm[BodyLen:] {
		// A pair above 36, which Checksum never writes, lands here too, and
		// so does a code issued before this check (its pair matches about
		// once in 1024).
		return "", fmt.Errorf("%w: its check characters do not match; retype it, or ask the operator "+
			"for a new code if it was issued before this version", ErrMalformed)
	}
	return norm, nil
}

// Checksum is the body's Crockford check value (the body as a base-32
// number, modulo 37) written as two characters of the alphabet: the value
// divided by 32, then its remainder. The first is therefore 0 or 1. A body
// with a byte outside the alphabet has no check: "".
func Checksum(body string) string {
	v := 0
	for i := range len(body) {
		d := strings.IndexByte(Alphabet, body[i])
		if d < 0 {
			return ""
		}
		v = (v*32 + d) % 37
	}
	return string([]byte{Alphabet[v/32], Alphabet[v%32]})
}
