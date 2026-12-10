package invitecode

import (
	"crypto/sha256"
	"errors"
	"strings"
	"testing"
)

func TestGenerateNormalizeRoundTrip(t *testing.T) {
	seen := map[string]bool{}
	for range 50 {
		code, err := Generate()
		if err != nil {
			t.Fatal(err)
		}
		if len(code) != 34 || strings.Count(code, "-") != 6 {
			t.Fatalf("display form %q", code)
		}
		norm, err := Normalize(code)
		if err != nil || norm != strings.ReplaceAll(code, "-", "") || seen[norm] {
			t.Fatalf("%q: %q, %v", code, norm, err)
		}
		seen[norm] = true
		// Case, separators and the common confusions are accepted.
		loose := strings.NewReplacer("0", "o", "1", "l").Replace(strings.ToLower(strings.ReplaceAll(code, "-", " ")))
		if again, err := Normalize(loose); err != nil || again != norm {
			t.Fatalf("%q: %q, %v", loose, again, err)
		}
	}
}

// fixedBodies are bodies of 26 alphabet characters, chosen to cover each
// value of the first check character and repeated and neighbouring
// characters.
var fixedBodies = []string{
	"00000000000000000000000000",
	"ZZZZZZZZZZZZZZZZZZZZZZZZZZ",
	"0123456789ABCDEFGHJKMNPQRS",
	"TVWXYZ0123456789ABCDEFGHJK",
	"7H3KQ9ZX0MN4P2RTW8YBCEFG5V",
	"Q4M8XR2T6WCJ0YH5N9BEK3VZG2", // value 32: first check character 1
}

func fixedCodes(t *testing.T) []string {
	var codes []string
	first := map[byte]bool{}
	for _, b := range fixedBodies {
		c := b + Checksum(b)
		if _, err := Normalize(c); err != nil {
			t.Fatalf("%s: %v", c, err)
		}
		first[c[BodyLen]] = true
		codes = append(codes, c)
	}
	if !first['0'] || !first['1'] {
		t.Fatalf("the fixed codes do not cover both first check characters: %v", first)
	}
	return codes
}

// Crockford's check value of known bodies, computed apart from this code
// with big integers (Python: int("0123456789", 32) % 37 is 22, and the body
// Q4M8...VZG2 gives 32), in the two-character spelling.
func TestChecksumValue(t *testing.T) {
	if got := Checksum("0123456789"); got != "0P" {
		t.Fatalf("Checksum = %s, want 0P (value 22)", got)
	}
	if got := Checksum("Q4M8XR2T6WCJ0YH5N9BEK3VZG2"); got != "10" {
		t.Fatalf("Checksum = %s, want 10 (value 32)", got)
	}
	if got := Checksum("00000000000000000000000000"); got != "00" {
		t.Fatalf("Checksum of zeros = %s", got)
	}
}

// Every code that differs from a valid one in exactly one character, and
// every swap of two different neighbours other than the last body character
// with the first check character, is refused (criterion 2).
func TestNormalizeRefusesEverySingleMistake(t *testing.T) {
	for _, c := range fixedCodes(t) {
		for i := range len(c) {
			for j := range len(Alphabet) {
				if Alphabet[j] == c[i] {
					continue
				}
				typo := c[:i] + string(Alphabet[j]) + c[i+1:]
				if _, err := Normalize(typo); !errors.Is(err, ErrMalformed) {
					t.Errorf("%s: substitution at %d accepted: %v", c, i, err)
				}
			}
			if i+1 == len(c) || c[i] == c[i+1] || i == BodyLen-1 {
				continue
			}
			swap := c[:i] + string(c[i+1]) + string(c[i]) + c[i+2:]
			if _, err := Normalize(swap); !errors.Is(err, ErrMalformed) {
				t.Errorf("%s: swap at %d accepted: %v", c, i, err)
			}
		}
	}
}

// A code issued before this check, with the two characters the earlier
// version took from the body's SHA-256, is refused with a sentence that
// names re-issuing and does not quote the code (criterion 4). The bodies'
// old pairs differ from their new ones.
func TestNormalizeRefusesACodeIssuedBefore(t *testing.T) {
	old := func(body string) string {
		h := sha256.Sum256([]byte(body))
		return string([]byte{Alphabet[h[0]>>3], Alphabet[(h[0]&7)<<2|h[1]>>6]})
	}
	for _, b := range fixedBodies {
		if old(b) == Checksum(b) {
			t.Fatalf("%s: the old and new pairs agree; choose another body", b)
		}
		_, err := Normalize(b + old(b))
		if !errors.Is(err, ErrMalformed) || !strings.Contains(err.Error(), "ask the operator for a new code") ||
			strings.Contains(err.Error(), b) {
			t.Errorf("%s: %v", b, err)
		}
	}
	if Checksum("0O") != "" {
		t.Error("a body outside the alphabet has a check")
	}
}

// A pair above 36, which Checksum never writes, is refused.
func TestNormalizeRefusesAPairAbove36(t *testing.T) {
	for _, b := range fixedBodies {
		for _, pair := range []string{"15", "1Z", "Z0", "20"} {
			if pair == Checksum(b) {
				continue
			}
			if _, err := Normalize(b + pair); !errors.Is(err, ErrMalformed) {
				t.Errorf("%s%s accepted: %v", b, pair, err)
			}
		}
	}
}

func TestNormalizeRefuses(t *testing.T) {
	norm := fixedCodes(t)[4]
	flip := func(i int) string {
		b := []byte(norm)
		b[i] = Alphabet[(strings.IndexByte(Alphabet, b[i])+1)%len(Alphabet)]
		return string(b)
	}
	for name, in := range map[string]string{
		"empty":         "",
		"short":         norm[:BodyLen+CheckLen-1],
		"long":          norm + "0",
		"invalid char":  norm[:5] + "U" + norm[6:],
		"non-ASCII":     norm[:5] + "é" + norm[6:],
		"body typo":     flip(3),
		"checksum typo": flip(BodyLen + 1),
	} {
		if _, err := Normalize(in); !errors.Is(err, ErrMalformed) {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := Normalize(in); err != nil && strings.Contains(err.Error(), norm) {
			t.Fatalf("%s: the error quotes the code", name)
		}
	}
}
