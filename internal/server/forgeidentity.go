package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/BlackVS/aicrew/internal/forgeident"
	"github.com/BlackVS/aicrew/internal/opapi"
	"github.com/BlackVS/aicrew/internal/store"
)

// The projects' forge identities on this hub (task 01a27321-3c50): the
// operator sets, replaces, removes and shows them; the secret arrives in a
// set's body and leaves in no answer, log line or audit record. ForgeToken
// is the hub's own use of them, which no route reaches.

// openForgeIdentities opens the secrets' directory beside the store. A
// secret equal to one of aicrewd's own credential files is refused.
func (s *Server) openForgeIdentities() error {
	if s.cfg.StorePath == "" {
		return fmt.Errorf("store_path is required for the forge identities")
	}
	k, err := forgeident.Open(context.Background(), s.cfg.StorePath, s.store, nil, ownCredentialFiles(s.cfg))
	if err != nil {
		return err
	}
	s.forgeIDs = k
	return nil
}

// ownCredentialFiles are aicrewd's own credential files, which no forge
// identity's secret may equal.
func ownCredentialFiles(cfg Config) []string {
	own := []string{cfg.OperatorTokenFile}
	for _, h := range cfg.Hubs() {
		own = append(own, h.PeerTokenFile, h.RedemptionTokenFile, h.ReadTokenFile, h.TeamRegisterTokenFile, h.TeamReadTokenFile,
			h.BoardReadTokenFile, h.ReviewReadTokenFile)
	}
	return own
}

func (s *Server) registerForgeIdentities() {
	s.handle(http.MethodGet, opapi.ForgeIdentitiesPath, s.operator("forge_identity.show", s.showForgeIdentities))
	s.handle(http.MethodPost, opapi.ForgeIdentitySetPath, s.operator("forge_identity.set", s.setForgeIdentity))
	s.handle(http.MethodPost, opapi.ForgeIdentityRemovePath, s.operator("forge_identity.remove", s.removeForgeIdentity))
}

// ForgeIdentities is the hub's forge identities, for aicrewd's own forge
// reads.
func (s *Server) ForgeIdentities() *forgeident.Keeper { return s.forgeIDs }

func forgeIdentityOf(id store.ForgeIdentity, secret string) opapi.ForgeIdentity {
	return opapi.ForgeIdentity{ProjectID: id.ProjectID, Forge: id.Forge, Host: id.Host, Kind: id.Kind,
		Account: id.Account, AppID: id.AppID, InstallationID: id.InstallationID, Generation: id.Generation,
		SetAt: id.SetAt, SetBy: id.SetBy, Secret: secret}
}

func (s *Server) setForgeIdentity(w http.ResponseWriter, r *http.Request, op store.Caller) (string, string) {
	var req opapi.ForgeIdentitySetRequest
	if !adminBody(w, r, &req) {
		return opapi.CodeInvalid, ""
	}
	id, err := s.forgeIDs.Set(r.Context(), op, commandKey(), forgeident.SetInput{ProjectID: req.ProjectID,
		Forge: req.Forge, Host: req.Host, Kind: req.Kind, Account: req.Account, AppID: req.AppID,
		InstallationID: req.InstallationID, Secret: []byte(req.Secret)})
	switch {
	case errors.Is(err, forgeident.ErrNotCompared):
		adminRefuse(w, http.StatusInternalServerError, opapi.CodeInternal, forgeident.ErrNotCompared.Error())
		return opapi.CodeInternal, ""
	case errors.Is(err, forgeident.ErrSecretLeft):
		out := forgeIdentityOf(id, "present")
		out.Note = forgeident.ErrSecretLeft.Error()
		writeJSON(w, http.StatusOK, out)
		return "set_secret_left", id.ProjectID
	case err != nil:
		return adminFail(w, err), ""
	}
	writeJSON(w, http.StatusOK, forgeIdentityOf(id, "present"))
	return "set", id.ProjectID
}

func (s *Server) removeForgeIdentity(w http.ResponseWriter, r *http.Request, op store.Caller) (string, string) {
	var req opapi.ForgeIdentityRemoveRequest
	if !adminBody(w, r, &req) {
		return opapi.CodeInvalid, ""
	}
	id, err := s.forgeIDs.Remove(r.Context(), op, commandKey(), req.ProjectID)
	switch {
	case errors.Is(err, forgeident.ErrSecretLeft):
		out := forgeIdentityOf(id, "")
		out.Note = forgeident.ErrSecretLeft.Error()
		writeJSON(w, http.StatusOK, out)
		return "removed_secret_left", id.ProjectID
	case err != nil:
		return adminFail(w, err), ""
	}
	writeJSON(w, http.StatusOK, forgeIdentityOf(id, ""))
	return "removed", id.ProjectID
}

func (s *Server) showForgeIdentities(w http.ResponseWriter, r *http.Request, op store.Caller) (string, string) {
	project := r.URL.Query().Get("project")
	ids, err := s.forgeIDs.Show(r.Context(), op, project)
	if err != nil {
		return adminFail(w, err), ""
	}
	out := []opapi.ForgeIdentity{}
	for _, id := range ids {
		out = append(out, forgeIdentityOf(id.ForgeIdentity, id.Secret))
	}
	writeJSON(w, http.StatusOK, out)
	return "ok", project
}
