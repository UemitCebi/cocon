package api

import (
	"net/http"

	"cocon.xebi.io/internal/auth"
)

// createAgentToken issues an agent token for a project (ADR 0029); the
// secret is returned once.
func (h *handlers) createAgentToken(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	project, err := pathID(r, "id")
	var in auth.NewAgentToken
	if err == nil {
		err = decode(r, &in)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	secret, t, err := h.auth.CreateAgentToken(r.Context(), p, project, in)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, struct {
		auth.AgentToken
		Secret string `json:"token"`
	}{t, secret})
}

func (h *handlers) listAgentTokens(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	project, err := pathID(r, "id")
	var ts []auth.AgentToken
	if err == nil {
		ts, err = h.auth.ListAgentTokens(r.Context(), p, project)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, items(ts))
}

func (h *handlers) revokeAgentToken(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	project, err := pathID(r, "id")
	if err == nil {
		id, perr := pathID(r, "tokenId")
		if err = perr; err == nil {
			err = h.auth.RevokeAgentToken(r.Context(), p, project, id)
		}
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
