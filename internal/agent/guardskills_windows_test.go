package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// Windows' own spellings of one path: a \\?\ prefix, trailing dots and
// spaces, and a short (8.3) name, against a real directory.
func TestGuardSkillsWindowsPaths(t *testing.T) {
	home := t.TempDir()
	skills := filepath.Join(home, ".claude", "skills")
	if err := os.MkdirAll(skills, 0o755); err != nil {
		t.Fatal(err)
	}
	e := guardEnv{dir: home, root: home, protected: []string{filepath.ToSlash(skills)},
		env: func(string) string { return "" }}
	for _, cmd := range []string{
		`Remove-Item \\?\` + skills + ` -Recurse`,
		`Remove-Item \\.\` + skills + ` -Recurse`,
		`Set-Content -Path .claude\skills.\f -Value x`,
		`Set-Content -Path ".claude\skills \f" -Value x`,
		`Remove-Item .claude. -Recurse`,
		`Remove-Item ` + home[:2] + `.claude -Recurse`,
		`Remove-Item \\localhost\` + home[:1] + `$` + home[2:] + `\.claude -Recurse`,
		`Remove-Item \\127.0.0.1\` + home[:1] + `$` + home[2:] + `\.claude -Recurse`,
		`Remove-Item \\?\UNC\localhost\` + home[:1] + `$` + home[2:] + `\.claude -Recurse`,
	} {
		if r := e.skillsRefusal("powershell", cmd); r.what == "" {
			t.Errorf("%s passed", cmd)
		}
	}
	// The normalized value itself (external return 1, finding 5): an
	// administrative share behind \\?\UNC\ is the drive path.
	drive := home[:1] + `$` + home[2:]
	for _, x := range []string{`\\?\UNC\localhost\` + drive, `\\localhost\` + drive, `\\?\` + home} {
		if got := skillsDevicePath(x, home); !skillsSamePath(slashPath(got), filepath.ToSlash(home)) {
			t.Errorf("%s normalized to %s, not %s", x, got, home)
		}
	}
	in, _ := windows.UTF16PtrFromString(home + `\.claude`)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetShortPathName(in, &buf[0], uint32(len(buf)))
	short := windows.UTF16ToString(buf[:n])
	if err != nil || strings.EqualFold(short, home+`\.claude`) {
		t.Skip("no short names on this volume")
	}
	if r := e.skillsRefusal("powershell", `Remove-Item `+short+`\skills -Recurse`); r.what == "" {
		t.Errorf("the short name %s passed", short)
	}
	// A home given by its short name protects the long one as well.
	byShort := e
	byShort.protected = []string{filepath.ToSlash(short + `\skills`)}
	if r := byShort.skillsRefusal("powershell", `Remove-Item `+skills+` -Recurse`); r.what == "" {
		t.Errorf("the long name passed against a short protected %s", short)
	}
}
