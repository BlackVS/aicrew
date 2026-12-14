// Package redact removes credentials from text that is shown or kept:
// the known token shapes, a signed JSON Web Token, and exact secrets the
// caller names. Redaction by shape is best-effort; the exact secrets are
// what a caller knows it sent or received.
package redact

import (
	"regexp"
	"strings"
)

// TokenShapes are the known token shapes (4.3): aicrew's operator,
// architect, session, proof, handle and introspection credentials, aimem's
// tokens and receipts, forge tokens (a GitHub installation token is ghs_)
// and provider keys.
var TokenShapes = regexp.MustCompile(`(aop_|aar_|ast1_|acp1_|acs1_|amr1_|aicrew_introspect_|aimem_[a-z]+_|ghp_|gho_|ghs_|ghu_|github_pat_|glpat-|sk-ant-|sk-)[A-Za-z0-9_.\-]{8,}`)

// JWTShape is a JSON Web Token: a base64url JSON header (which starts
// "eyJ"), its claims and a signature.
var JWTShape = regexp.MustCompile(`eyJ[A-Za-z0-9_-]*\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*`)

// Marker replaces what is removed.
const Marker = "[redacted]"

// Text is s without the exact secrets, then without the known token
// shapes and JWTs.
func Text(s string, exact ...string) string {
	for _, e := range exact {
		if e != "" {
			s = strings.ReplaceAll(s, e, Marker)
		}
	}
	s = TokenShapes.ReplaceAllString(s, Marker)
	return JWTShape.ReplaceAllString(s, Marker)
}
