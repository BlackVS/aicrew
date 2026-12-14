package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/BlackVS/aicrew/internal/forge"
)

// A project's forge identity on this hub (task 01a27321-3c50): the account
// or GitHub App the hub's own forge reads use for one project. The store
// keeps its public parts and the name of the file that holds its secret;
// the secret itself never enters the store, its audit or a receipt
// (package forgeident writes and reads the file).

const (
	opSetForgeIdentity    = "forge_identity.set"
	opRemoveForgeIdentity = "forge_identity.remove"
)

// The kinds of identity.
const (
	IdentityToken = "token"
	IdentityApp   = "github-app"
)

// ForgeIdentity is a project's identity as stored.
type ForgeIdentity struct {
	ProjectID      string    `json:"project_id"`
	Forge          string    `json:"forge"`
	Host           string    `json:"host"`
	Kind           string    `json:"kind"`
	Account        string    `json:"account,omitempty"`
	AppID          int64     `json:"app_id,omitempty"`
	InstallationID int64     `json:"installation_id,omitempty"`
	Generation     int64     `json:"generation"`
	File           string    `json:"file"`
	SetAt          time.Time `json:"set_at"`
	SetBy          string    `json:"set_by"`
}

// ForgeIdentityInput is what a set records: public parts and the secret's
// file name, never the secret.
type ForgeIdentityInput struct {
	ProjectID      string `json:"project_id"`
	Forge          string `json:"forge"`
	Host           string `json:"host"`
	Kind           string `json:"kind"`
	Account        string `json:"account,omitempty"`
	AppID          int64  `json:"app_id,omitempty"`
	InstallationID int64  `json:"installation_id,omitempty"`
	File           string `json:"file"`
}

// IdentityFilePattern is the shape of a secret file's name: the project's
// digest, the generation and a random part, so no user text forms a path
// and a name is never reused.
var IdentityFilePattern = regexp.MustCompile(`^[0-9a-f]{16}\.[1-9][0-9]{0,18}\.[0-9a-f]{16}$`)

var accountPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._\[\]-]{0,127}$`)

// schemaV41 holds the projects' forge identities.
var schemaV41 = []string{
	`CREATE TABLE forge_identities (
		project_id      TEXT PRIMARY KEY,
		forge           TEXT NOT NULL,
		host            TEXT NOT NULL,
		kind            TEXT NOT NULL,
		account         TEXT NOT NULL DEFAULT '',
		app_id          INTEGER NOT NULL DEFAULT 0,
		installation_id INTEGER NOT NULL DEFAULT 0,
		generation      INTEGER NOT NULL,
		file            TEXT NOT NULL UNIQUE,
		set_at          TEXT NOT NULL,
		set_by          TEXT NOT NULL
	)`,
}

func (in ForgeIdentityInput) validate() error {
	if !refPattern.MatchString(in.ProjectID) {
		return fmt.Errorf("%w: project %q", ErrInvalid, in.ProjectID)
	}
	switch forge.Kind(in.Forge) {
	case forge.GitHub, forge.Gitea, forge.GitLab:
	default:
		return fmt.Errorf("%w: forge %q is not github, gitea or gitlab", ErrInvalid, in.Forge)
	}
	if h, err := forge.NormalizeHost(in.Host); err != nil || h != in.Host {
		return fmt.Errorf("%w: host %q is not a normalized forge host", ErrInvalid, in.Host)
	}
	switch in.Kind {
	case IdentityToken:
		if !accountPattern.MatchString(in.Account) || in.AppID != 0 || in.InstallationID != 0 {
			return fmt.Errorf("%w: a token identity names its account (1-128 letters, digits, '.', '_', '-', '[', ']') and no app", ErrInvalid)
		}
	case IdentityApp:
		if forge.Kind(in.Forge) != forge.GitHub {
			return fmt.Errorf("%w: an app identity is for GitHub only", ErrInvalid)
		}
		if in.AppID <= 0 || in.InstallationID <= 0 || in.Account != "" {
			return fmt.Errorf("%w: an app identity names a positive app ID and installation ID and no account", ErrInvalid)
		}
	default:
		return fmt.Errorf("%w: identity kind %q is not token or github-app", ErrInvalid, in.Kind)
	}
	if !IdentityFilePattern.MatchString(in.File) {
		return fmt.Errorf("%w: secret file name %q", ErrInvalid, in.File)
	}
	return nil
}

// SetForgeIdentity records the project's identity, replacing any earlier
// one, with the next generation. Operator only. The file it names must
// already hold the secret: the caller writes the file first and removes the
// earlier one after this commits.
func (s *Store) SetForgeIdentity(ctx context.Context, c Caller, key string, in ForgeIdentityInput) (ForgeIdentity, error) {
	var out ForgeIdentity
	err := s.run(ctx, c, command{
		op: opSetForgeIdentity, scope: in.ProjectID, key: key, input: in, authorize: requireOperator,
		validate: in.validate,
		apply: func(ctx context.Context, tx *sql.Tx, now time.Time) (any, error) {
			var gen int64
			err := tx.QueryRowContext(ctx, `SELECT generation FROM forge_identities WHERE project_id = ?`, in.ProjectID).Scan(&gen)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, fmt.Errorf("set forge identity: %w", err)
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO forge_identities (project_id, forge, host, kind, account, app_id, installation_id,
				   generation, file, set_at, set_by) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				 ON CONFLICT (project_id) DO UPDATE SET forge = excluded.forge, host = excluded.host,
				   kind = excluded.kind, account = excluded.account, app_id = excluded.app_id,
				   installation_id = excluded.installation_id, generation = excluded.generation,
				   file = excluded.file, set_at = excluded.set_at, set_by = excluded.set_by`,
				in.ProjectID, in.Forge, in.Host, in.Kind, in.Account, in.AppID, in.InstallationID, gen+1, in.File,
				formatTime(now), c.id); err != nil {
				return nil, fmt.Errorf("set forge identity: %w", err)
			}
			return getForgeIdentity(ctx, tx, in.ProjectID)
		},
	}, &out)
	return out, err
}

type forgeIdentityRemove struct {
	ProjectID string `json:"project_id"`
}

// RemoveForgeIdentity deletes the project's identity; ErrNotFound when it
// has none. Operator only. The caller removes the file after this commits.
func (s *Store) RemoveForgeIdentity(ctx context.Context, c Caller, key, projectID string) (ForgeIdentity, error) {
	var out ForgeIdentity
	err := s.run(ctx, c, command{
		op: opRemoveForgeIdentity, scope: projectID, key: key, input: forgeIdentityRemove{projectID},
		authorize: requireOperator,
		validate: func() error {
			if !refPattern.MatchString(projectID) {
				return fmt.Errorf("%w: project %q", ErrInvalid, projectID)
			}
			return nil
		},
		apply: func(ctx context.Context, tx *sql.Tx, _ time.Time) (any, error) {
			id, err := getForgeIdentity(ctx, tx, projectID)
			if err != nil {
				return nil, err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM forge_identities WHERE project_id = ?`, projectID); err != nil {
				return nil, fmt.Errorf("remove forge identity: %w", err)
			}
			return id, nil
		},
	}, &out)
	return out, err
}

// ForgeIdentities lists every project's identity, or the one project's
// when projectID is not "". Operator only.
func (s *Store) ForgeIdentities(ctx context.Context, c Caller, projectID string) ([]ForgeIdentity, error) {
	if err := requireOperator(c); err != nil {
		return nil, err
	}
	return s.forgeIdentities(ctx, projectID)
}

// ForgeIdentityOf is the project's identity for the hub's own use, which
// no route reaches; ErrNotFound when it has none.
func (s *Store) ForgeIdentityOf(ctx context.Context, projectID string) (ForgeIdentity, error) {
	var out ForgeIdentity
	err := s.snapshot(ctx, func(q querier) error {
		var err error
		out, err = getForgeIdentity(ctx, q, projectID)
		return err
	})
	return out, err
}

// ForgeIdentityFiles are the secret file names the store's rows name.
func (s *Store) ForgeIdentityFiles(ctx context.Context) (map[string]bool, error) {
	ids, err := s.forgeIdentities(ctx, "")
	if err != nil {
		return nil, err
	}
	files := make(map[string]bool, len(ids))
	for _, id := range ids {
		files[id.File] = true
	}
	return files, nil
}

func (s *Store) forgeIdentities(ctx context.Context, projectID string) ([]ForgeIdentity, error) {
	var out []ForgeIdentity
	err := s.snapshot(ctx, func(q querier) error {
		rows, err := q.QueryContext(ctx, `SELECT `+forgeIdentityColumns+` FROM forge_identities
			WHERE ? = '' OR project_id = ? ORDER BY project_id`, projectID, projectID)
		if err != nil {
			return fmt.Errorf("read forge identities: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			id, err := scanForgeIdentity(rows)
			if err != nil {
				return err
			}
			out = append(out, id)
		}
		return rows.Err()
	})
	return out, err
}

const forgeIdentityColumns = `project_id, forge, host, kind, account, app_id, installation_id, generation, file, set_at, set_by`

func getForgeIdentity(ctx context.Context, q querier, projectID string) (ForgeIdentity, error) {
	id, err := scanForgeIdentity(q.QueryRowContext(ctx,
		`SELECT `+forgeIdentityColumns+` FROM forge_identities WHERE project_id = ?`, projectID))
	if errors.Is(err, sql.ErrNoRows) {
		return ForgeIdentity{}, fmt.Errorf("%w: no forge identity is set for project %s", ErrNotFound, projectID)
	}
	return id, err
}

func scanForgeIdentity(r interface{ Scan(...any) error }) (ForgeIdentity, error) {
	var id ForgeIdentity
	var at string
	if err := r.Scan(&id.ProjectID, &id.Forge, &id.Host, &id.Kind, &id.Account, &id.AppID, &id.InstallationID,
		&id.Generation, &id.File, &at, &id.SetBy); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return id, err
		}
		return id, fmt.Errorf("read forge identity: %w", err)
	}
	t, err := parseTime(at)
	if err != nil {
		return id, fmt.Errorf("read forge identity: %w", err)
	}
	id.SetAt = t
	return id, nil
}
