package api

import (
	"net/http"
	"time"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/auth"
	"cocon.xebi.io/internal/credential"
)

// Credential is a credential without its secrets. Secret values are
// write-only through the API (ADR 0018).
type Credential struct {
	ID        uuid.UUID `json:"id"`
	ProjectID uuid.UUID `json:"projectId"`
	Name      string    `json:"name"`
	Type      string    `json:"type"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func toCredential(m credential.Meta) Credential {
	return Credential{ID: m.ID, ProjectID: m.ProjectID, Name: m.Name, Type: m.Type, CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt}
}

func (h *handlers) listCredentials(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	project, err := pathID(r, "id")
	if err == nil {
		_, err = h.auth.Authorize(r.Context(), p, project, auth.CredentialUse)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	ms, err := h.vault.List(r.Context(), p.TenantID, project)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out := make([]Credential, len(ms))
	for i, m := range ms {
		out[i] = toCredential(m)
	}
	writeJSON(w, http.StatusOK, items(out))
}

func (h *handlers) createCredential(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	project, err := pathID(r, "id")
	if err == nil {
		_, err = h.auth.Authorize(r.Context(), p, project, auth.CredentialWrite)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var in struct {
		Name string         `json:"name"`
		Type string         `json:"type"`
		Data map[string]any `json:"data"`
	}
	if err := decode(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	if in.Name == "" || len(in.Name) > 100 {
		h.fail(w, r, &badRequest{msg: "name is required (at most 100 characters)"})
		return
	}
	m, err := h.vault.Create(r.Context(), p.TenantID, project, in.Name, in.Type, in.Data)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, toCredential(m))
}

// credentialFor loads a credential's metadata and checks perm in its project.
func (h *handlers) credentialFor(r *http.Request, p auth.Principal, perm auth.Permission) (credential.Meta, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return credential.Meta{}, err
	}
	m, err := h.vault.Get(r.Context(), p.TenantID, id)
	if err != nil {
		return credential.Meta{}, err
	}
	if _, err := h.auth.Authorize(r.Context(), p, m.ProjectID, perm); err != nil {
		return credential.Meta{}, err
	}
	return m, nil
}

func (h *handlers) updateCredential(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	m, err := h.credentialFor(r, p, auth.CredentialWrite)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var in struct {
		Name *string        `json:"name"`
		Data map[string]any `json:"data"`
	}
	if err := decode(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	if in.Name != nil {
		if *in.Name == "" || len(*in.Name) > 100 {
			h.fail(w, r, &badRequest{msg: "name must be 1 to 100 characters"})
			return
		}
		if err := h.vault.Rename(r.Context(), p.TenantID, m.ID, *in.Name); err != nil {
			h.fail(w, r, err)
			return
		}
	}
	if in.Data != nil {
		if err := h.vault.Update(r.Context(), p.TenantID, m.ID, in.Data); err != nil {
			h.fail(w, r, err)
			return
		}
	}
	if m, err = h.vault.Get(r.Context(), p.TenantID, m.ID); err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toCredential(m))
}

func (h *handlers) deleteCredential(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	m, err := h.credentialFor(r, p, auth.CredentialWrite)
	if err == nil {
		err = h.vault.Delete(r.Context(), p.TenantID, m.ID)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handlers) listCredentialTypes(w http.ResponseWriter, _ *http.Request, _ auth.Principal) {
	writeJSON(w, http.StatusOK, items(h.registry.CredentialTypes()))
}

func (h *handlers) listNodeTypes(w http.ResponseWriter, _ *http.Request, _ auth.Principal) {
	writeJSON(w, http.StatusOK, items(h.registry.Descriptions()))
}
