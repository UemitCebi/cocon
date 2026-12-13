package api

import (
	"encoding/json"
	"fmt"
	"net/http"

	"cocon.xebi.io/internal/auth"
)

// maxRetentionDays bounds the retention settings (100 years).
const maxRetentionDays = 36500

func (h *handlers) getTenant(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	t, err := h.store.Tenant(r.Context(), p.TenantID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// updateTenant changes the retention policy (ADR 0024). A field that is
// absent stays; null keeps that data forever.
func (h *handlers) updateTenant(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if !p.Can(auth.TenantManage) {
		h.fail(w, r, auth.ErrForbidden)
		return
	}
	var in struct {
		DataRetentionDays      json.RawMessage `json:"dataRetentionDays"`
		ExecutionRetentionDays json.RawMessage `json:"executionRetentionDays"`
		AuditRetentionDays     json.RawMessage `json:"auditRetentionDays"`
	}
	if err := decode(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	t, err := h.store.Tenant(r.Context(), p.TenantID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	ret := t.Retention
	for name, f := range map[string]struct {
		raw json.RawMessage
		dst **int
	}{"dataRetentionDays": {in.DataRetentionDays, &ret.DataDays}, "executionRetentionDays": {in.ExecutionRetentionDays, &ret.ExecutionDays},
		"auditRetentionDays": {in.AuditRetentionDays, &ret.AuditDays}} {
		if f.raw == nil { // absent
			continue
		}
		var v *int
		if err := json.Unmarshal(f.raw, &v); err != nil || (v != nil && (*v < 1 || *v > maxRetentionDays)) {
			h.fail(w, r, &badRequest{msg: fmt.Sprintf("%s must be null or a number of days from 1 to %d", name, maxRetentionDays)})
			return
		}
		*f.dst = v
	}
	out, err := h.store.SetRetention(r.Context(), p.TenantID, ret)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
