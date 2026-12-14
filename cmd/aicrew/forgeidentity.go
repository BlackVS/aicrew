package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"

	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/privatefile"
)

// aicrew forge-identity: a project's forge identity on this hub, the
// account or GitHub App aicrewd's own forge reads use (task 01a27321-3c50).
// The secret is read from an owner-only file or from standard input when
// that is a pipe, never from an argument or a terminal, and no answer
// carries it back.

const forgeIdentityUsage = `usage:
  aicrew forge-identity set    --project PROJECT --forge github|gitea|gitlab --host HOST
                               --kind token --account ACCOUNT --secret-file PATH|-
  aicrew forge-identity set    --project PROJECT --forge github --host HOST
                               --kind github-app --app-id N --installation-id N --secret-file PATH|-
  aicrew forge-identity show   [--project PROJECT]
  aicrew forge-identity remove --project PROJECT

--secret-file names an owner-only file holding the token, or the app's
private key in PEM; - reads it from standard input, which must be a pipe or
a file, not a terminal.
` + connUsage

// maxSecretRead bounds the secret read; aicrewd applies the exact limits.
const maxSecretRead = 16 << 10

// errTerminal refuses a secret typed at a terminal.
var errTerminal = errors.New("the secret is read from a file or a pipe, not from a terminal")

// runForgeIdentity is aicrew forge-identity: 0 on success, 1 on a failure,
// 2 on a usage error.
func runForgeIdentity(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	usage := func() int { fmt.Fprint(stderr, forgeIdentityUsage); return 2 }
	if len(args) < 1 {
		return usage()
	}
	verb := args[0]
	fs := flag.NewFlagSet("aicrew forge-identity "+verb, flag.ContinueOnError)
	fs.SetOutput(stderr)
	cn := addConn(fs)
	project := fs.String("project", "", "the aimem project ID")
	forgeKind := fs.String("forge", "", "github, gitea or gitlab")
	host := fs.String("host", "", "the forge's host name, with an optional port")
	kind := fs.String("kind", "", "token or github-app")
	account := fs.String("account", "", "the account the token belongs to")
	appID := fs.Int64("app-id", 0, "the GitHub App's ID")
	installation := fs.Int64("installation-id", 0, "the app's installation ID")
	secretFile := fs.String("secret-file", "", "an owner-only file with the secret, or - for standard input")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return usage()
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	switch verb {
	case "set":
		ok := *project != "" && *forgeKind != "" && *host != "" && *secretFile != ""
		switch *kind {
		case "token":
			ok = ok && allowedFlags(set, "project", "forge", "host", "kind", "account", "secret-file") && *account != ""
		case "github-app":
			ok = ok && allowedFlags(set, "project", "forge", "host", "kind", "app-id", "installation-id", "secret-file") &&
				*appID > 0 && *installation > 0
		default:
			ok = false
		}
		if !ok {
			return usage()
		}
	case "show":
		if !allowedFlags(set, "project") {
			return usage()
		}
	case "remove":
		if !allowedFlags(set, "project") || *project == "" {
			return usage()
		}
	default:
		return usage()
	}
	var secret []byte
	if verb == "set" {
		var err error
		if secret, err = readSecret(*secretFile, stdin); err != nil {
			return failed(stderr, err)
		}
	}
	cl, ok := cn.connect(stderr)
	if !ok {
		return 1
	}
	out := json.NewEncoder(stdout)
	out.SetIndent("", "  ")
	switch verb {
	case "set":
		var id opapi.ForgeIdentity
		err := cl.Post(ctx, opapi.ForgeIdentitySetPath, opapi.ForgeIdentitySetRequest{ProjectID: *project,
			Forge: *forgeKind, Host: *host, Kind: *kind, Account: *account, AppID: *appID,
			InstallationID: *installation, Secret: string(secret)}, &id)
		if err != nil {
			return failed(stderr, err)
		}
		_ = out.Encode(id)
	case "show":
		var ids []opapi.ForgeIdentity
		q := url.Values{}
		if *project != "" {
			q.Set("project", *project)
		}
		if err := cl.Get(ctx, opapi.ForgeIdentitiesPath, q, &ids); err != nil {
			return failed(stderr, err)
		}
		_ = out.Encode(ids)
	case "remove":
		var id opapi.ForgeIdentity
		if err := cl.Post(ctx, opapi.ForgeIdentityRemovePath, opapi.ForgeIdentityRemoveRequest{ProjectID: *project}, &id); err != nil {
			return failed(stderr, err)
		}
		_ = out.Encode(id)
	}
	return 0
}

// readSecret reads the secret from an owner-only file, or from stdin when
// path is "-" and stdin is not a terminal. Its errors never quote the
// content.
func readSecret(path string, stdin io.Reader) ([]byte, error) {
	var r io.Reader
	if path == "-" {
		if f, ok := stdin.(*os.File); ok {
			if info, err := f.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
				return nil, errTerminal
			}
		}
		r = stdin
	} else {
		if err := privatefile.Check(path); err != nil {
			return nil, fmt.Errorf("the secret file: %w", err)
		}
		f, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("the secret file: %w", err)
		}
		defer f.Close()
		r = f
	}
	b, err := io.ReadAll(io.LimitReader(r, maxSecretRead+1))
	switch {
	case err != nil:
		return nil, fmt.Errorf("read the secret: %w", err)
	case len(b) > maxSecretRead:
		return nil, fmt.Errorf("the secret is longer than %d bytes", maxSecretRead)
	}
	return b, nil
}
