package agent

import (
	"os"
	"path"
	"regexp"
	"strings"

	"golang.org/x/sys/windows"
)

// systemPath is p (cleaned, absolute, forward slashes) as Windows reads it:
// a \\?\ or \\.\ prefix removed, the trailing dots and spaces of each name
// dropped, and a short (8.3) name of an existing directory read as its long
// name. These spellings reach the same file, so the skills rule compares
// this form.
func systemPath(p string) string {
	for _, pre := range []string{"//?/", "//./"} {
		if strings.HasPrefix(p, pre) {
			if a, ok := absPath(p[len(pre):]); ok {
				p = a
			}
		}
	}
	parts := strings.Split(p, "/")
	for i, s := range parts {
		if i > 0 && s != "." && s != ".." {
			parts[i] = strings.TrimRight(s, ". ")
		}
	}
	p = path.Clean(strings.Join(parts, "/"))
	if !strings.Contains(p, "~") {
		return p
	}
	// The longest existing prefix gives its long name; the rest is kept.
	for dir, rest := p, ""; dir != "" && dir != "/" && !strings.HasSuffix(dir, ":/"); {
		if long, ok := longPath(dir); ok {
			if a, ok := absPath(long + rest); ok {
				return a
			}
			return p
		}
		i := strings.LastIndex(dir, "/")
		if i < 0 {
			break
		}
		dir, rest = dir[:i], dir[i:]+rest
	}
	return p
}

// adminShare matches a path through a local disk's administrative share:
// \\localhost\C$\x, \\127.0.0.1\C$\x, \\?\UNC\localhost\C$\x.
var adminShare = regexp.MustCompile(`(?i)^[/\\]{2}(?:\?[/\\]UNC[/\\])?([^/\\]+)[/\\]([a-z])\$([/\\].*)?$`)

// windowsDrivePath is x with Windows' other spellings of a local path made
// plain: a local administrative share as its drive, and a drive-relative
// path (C:x) resolved from dir when dir is on that drive.
func windowsDrivePath(x, dir string) string {
	if m := adminShare.FindStringSubmatch(x); m != nil {
		host, _ := os.Hostname()
		if h := strings.ToLower(m[1]); h == "localhost" || h == "127.0.0.1" || h == "." || strings.EqualFold(h, host) {
			return m[2] + ":/" + strings.TrimLeft(m[3], `/\`)
		}
	}
	if len(x) >= 2 && x[1] == ':' && isLetter(x[0]) && (len(x) == 2 || x[2] != '/' && x[2] != '\\') {
		if d, ok := absPath(dir); ok && strings.EqualFold(d[:1], x[:1]) {
			return d + "/" + x[2:]
		}
	}
	return x
}

func longPath(p string) (string, bool) {
	in, err := windows.UTF16PtrFromString(strings.ReplaceAll(p, "/", `\`))
	if err != nil {
		return "", false
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetLongPathName(in, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 || int(n) > len(buf) {
		return "", false
	}
	return slashPath(windows.UTF16ToString(buf[:n])), true
}
