package auth

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"cocon.xebi.io/internal/store/sqlcgen"
	"cocon.xebi.io/internal/workflow"
)

// MaxAgentWorkflows bounds the invoke list of an agent token.
const MaxAgentWorkflows = 100

// MaxActEntries bounds each act list (node types, credential names) of an
// agent token.
const MaxActEntries = 100

// AgentToken describes an agent token (ADR 0029); the secret is shown once,
// on creation.
type AgentToken struct {
	ID           uuid.UUID    `json:"id"`
	Name         string       `json:"name"`
	ProjectID    uuid.UUID    `json:"projectId"`
	IssuerID     uuid.UUID    `json:"issuerId"`
	IssuerEmail  string       `json:"issuerEmail,omitempty"`
	Capabilities []Capability `json:"capabilities"`
	Workflows    []uuid.UUID  `json:"workflows"`
	// ActTypes and ActCredentials limit act (ADR 0045); empty: none.
	ActTypes       []string   `json:"actTypes,omitempty"`
	ActCredentials []string   `json:"actCredentials,omitempty"`
	CreatedAt      time.Time  `json:"createdAt"`
	ExpiresAt      *time.Time `json:"expiresAt,omitempty"`
	LastUsedAt     *time.Time `json:"lastUsedAt,omitempty"`
}

// NewAgentToken is the request to issue an agent token.
type NewAgentToken struct {
	Name         string       `json:"name"`
	Capabilities []Capability `json:"capabilities"`
	// Workflows limits invoke to these workflows of the project; empty
	// means every published workflow.
	Workflows []uuid.UUID `json:"workflows"`
	// ActTypes are the node types act may run ("http.request@1") and
	// ActCredentials the credential names it may use; empty means none,
	// so whoever issues the token lists them (ADR 0045).
	ActTypes       []string   `json:"actTypes"`
	ActCredentials []string   `json:"actCredentials"`
	ExpiresAt      *time.Time `json:"expiresAt"`
}

// CreateAgentToken issues an agent token for a project. Only people issue
// agent tokens, and only with capabilities whose permissions they hold in
// the project.
func (s *Service) CreateAgentToken(ctx context.Context, p Principal, projectID uuid.UUID, in NewAgentToken) (string, AgentToken, error) {
	if p.IsAgent() {
		return "", AgentToken{}, ErrForbidden
	}
	role, err := s.Authorize(ctx, p, projectID, ProjectRead)
	if err != nil {
		return "", AgentToken{}, err
	}
	in.Name = strings.TrimSpace(in.Name)
	switch {
	case in.Name == "" || len(in.Name) > 100:
		return "", AgentToken{}, invalid("name is required (at most 100 characters)")
	case len(in.Capabilities) == 0:
		return "", AgentToken{}, invalid("capabilities: at least one of invoke, diagnose, author, act")
	case in.ExpiresAt != nil && !in.ExpiresAt.After(time.Now()):
		return "", AgentToken{}, invalid("expiresAt must be in the future")
	case len(in.Workflows) > MaxAgentWorkflows:
		return "", AgentToken{}, invalid("workflows: at most %d", MaxAgentWorkflows)
	}
	for _, c := range in.Capabilities {
		if !ValidCapability(string(c)) {
			return "", AgentToken{}, invalid("capabilities: unknown capability %q (invoke, diagnose, author, act)", c)
		}
	}
	caps := make([]string, 0, len(in.Capabilities))
	for _, c := range Capabilities { // stable order, duplicates dropped
		if !slices.Contains(in.Capabilities, c) {
			continue
		}
		for _, perm := range capabilityPerms[c] {
			if !p.CanInProject(role, perm) {
				return "", AgentToken{}, ErrForbidden
			}
		}
		caps = append(caps, string(c))
	}
	slices.SortFunc(in.Workflows, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	in.Workflows = slices.Compact(in.Workflows)
	if len(in.Workflows) > 0 && !slices.Contains(caps, string(CapInvoke)) {
		return "", AgentToken{}, invalid("workflows limit invoke; add the invoke capability or leave them out")
	}
	actTypes, actCreds, err := actLists(in, slices.Contains(caps, string(CapAct)))
	if err != nil {
		return "", AgentToken{}, err
	}
	secret, hash, err := NewToken(KindAgent)
	if err != nil {
		return "", AgentToken{}, err
	}
	var row sqlcgen.InsertAgentTokenRow
	err = s.store.InTenant(ctx, p.TenantID, func(q *sqlcgen.Queries) error {
		if len(in.Workflows) > 0 {
			found, err := q.ProjectWorkflowIDs(ctx, sqlcgen.ProjectWorkflowIDsParams{ProjectID: projectID, Ids: in.Workflows})
			if err != nil {
				return err
			}
			if len(found) != len(in.Workflows) {
				return invalid("workflows: every workflow must belong to the project")
			}
		}
		row, err = q.InsertAgentToken(ctx, sqlcgen.InsertAgentTokenParams{ID: uuid.Must(uuid.NewV7()), TenantID: p.TenantID,
			UserID: p.UserID, Name: in.Name, TokenHash: hash, ExpiresAt: optTime(in.ExpiresAt),
			ProjectID: pgtype.UUID{Bytes: projectID, Valid: true}, Capabilities: caps, Workflows: in.Workflows,
			ActTypes: actTypes, ActCredentials: actCreds})
		return err
	})
	if err != nil {
		return "", AgentToken{}, mapErr(err)
	}
	t := agentToken(row.ID, row.UserID, "", row.Name, row.CreatedAt, row.ExpiresAt, row.LastUsedAt, projectID, row.Capabilities, row.Workflows)
	t.ActTypes, t.ActCredentials = row.ActTypes, row.ActCredentials
	return secret, t, nil
}

// actLists checks and normalizes the act lists of a token request: sorted,
// without duplicates, and only with the act capability.
func actLists(in NewAgentToken, act bool) (types, creds []string, err error) {
	if !act {
		if len(in.ActTypes) > 0 || len(in.ActCredentials) > 0 {
			return nil, nil, invalid("actTypes and actCredentials limit act; add the act capability or leave them out")
		}
		return nil, nil, nil
	}
	if len(in.ActTypes) > MaxActEntries || len(in.ActCredentials) > MaxActEntries {
		return nil, nil, invalid("actTypes, actCredentials: at most %d each", MaxActEntries)
	}
	for _, t := range in.ActTypes {
		if _, err := workflow.ParseTypeRef(t); err != nil {
			return nil, nil, invalid("actTypes: %v", err)
		}
	}
	for _, c := range in.ActCredentials {
		if c == "" || len(c) > 200 {
			return nil, nil, invalid("actCredentials: credential names have 1 to 200 characters")
		}
	}
	types, creds = slices.Compact(slices.Sorted(slices.Values(in.ActTypes))), slices.Compact(slices.Sorted(slices.Values(in.ActCredentials)))
	if types == nil {
		types = []string{}
	}
	if creds == nil {
		creds = []string{}
	}
	return types, creds, nil
}

// ListAgentTokens lists a project's active agent tokens: all of them for
// project admins, otherwise the caller's own.
func (s *Service) ListAgentTokens(ctx context.Context, p Principal, projectID uuid.UUID) ([]AgentToken, error) {
	if p.IsAgent() {
		return nil, ErrForbidden
	}
	user, err := s.tokenOwnerFilter(ctx, p, projectID)
	if err != nil {
		return nil, err
	}
	var rows []sqlcgen.ListAgentTokensRow
	err = s.store.InTenant(ctx, p.TenantID, func(q *sqlcgen.Queries) (err error) {
		rows, err = q.ListAgentTokens(ctx, sqlcgen.ListAgentTokensParams{ProjectID: pgtype.UUID{Bytes: projectID, Valid: true}, UserID: user})
		return err
	})
	out := make([]AgentToken, len(rows))
	for i, r := range rows {
		out[i] = agentToken(r.ID, r.UserID, r.IssuerEmail, r.Name, r.CreatedAt, r.ExpiresAt, r.LastUsedAt, projectID, r.Capabilities, r.Workflows)
		out[i].ActTypes, out[i].ActCredentials = r.ActTypes, r.ActCredentials
	}
	return out, err
}

// RevokeAgentToken revokes an agent token of a project: any for project
// admins, otherwise only the caller's own.
func (s *Service) RevokeAgentToken(ctx context.Context, p Principal, projectID, id uuid.UUID) error {
	if p.IsAgent() {
		return ErrForbidden
	}
	user, err := s.tokenOwnerFilter(ctx, p, projectID)
	if err != nil {
		return err
	}
	return s.store.InTenant(ctx, p.TenantID, func(q *sqlcgen.Queries) error {
		n, err := q.RevokeAgentToken(ctx, sqlcgen.RevokeAgentTokenParams{ID: id, ProjectID: pgtype.UUID{Bytes: projectID, Valid: true}, UserID: user})
		if err == nil && n == 0 {
			return ErrNotFound
		}
		return err
	})
}

// tokenOwnerFilter returns uuid.Nil (all tokens) for project admins and the
// caller's ID otherwise.
func (s *Service) tokenOwnerFilter(ctx context.Context, p Principal, projectID uuid.UUID) (uuid.UUID, error) {
	role, err := s.Authorize(ctx, p, projectID, ProjectRead)
	if err != nil {
		return uuid.Nil, err
	}
	if p.CanInProject(role, ProjectManage) {
		return uuid.Nil, nil
	}
	return p.UserID, nil
}

func agentToken(id, issuer uuid.UUID, email, name string, created time.Time, expires, used pgtype.Timestamptz,
	project uuid.UUID, caps []string, wfs []uuid.UUID) AgentToken {
	t := AgentToken{ID: id, Name: name, ProjectID: project, IssuerID: issuer, IssuerEmail: email, CreatedAt: created,
		ExpiresAt: timePtr(expires), LastUsedAt: timePtr(used), Workflows: wfs}
	if t.Workflows == nil {
		t.Workflows = []uuid.UUID{}
	}
	for _, c := range caps {
		t.Capabilities = append(t.Capabilities, Capability(c))
	}
	return t
}
