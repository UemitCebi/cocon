package auth

import (
	"slices"

	"github.com/google/uuid"
)

// Permission is a permission string (ADR 0011, ADR 0019).
type Permission string

// Project permissions.
const (
	ProjectRead     Permission = "project:read"
	ProjectManage   Permission = "project:manage"
	WorkflowRead    Permission = "workflow:read"
	WorkflowWrite   Permission = "workflow:write"
	WorkflowPublish Permission = "workflow:publish"
	WorkflowRun     Permission = "workflow:run"
	ExecutionRead   Permission = "execution:read"
	ExecutionCancel Permission = "execution:cancel"
	ExecutionRetry  Permission = "execution:retry"
	ExecutionResume Permission = "execution:resume"
	CredentialUse   Permission = "credential:use"
	CredentialWrite Permission = "credential:write"
)

// Tenant permissions.
const (
	UserManage    Permission = "user:manage"
	ProjectCreate Permission = "project:create"
	TenantManage  Permission = "tenant:manage"
)

// TenantRole is a user's role in the tenant.
type TenantRole string

const (
	TenantOwner  TenantRole = "owner"
	TenantAdmin  TenantRole = "admin"
	TenantMember TenantRole = "member"
)

// ProjectRole is a user's role in a project.
type ProjectRole string

const (
	ProjectAdmin  ProjectRole = "admin"
	ProjectEditor ProjectRole = "editor"
	ProjectRunner ProjectRole = "runner"
	ProjectViewer ProjectRole = "viewer"
)

var (
	viewerPerms = []Permission{ProjectRead, WorkflowRead, ExecutionRead}
	runnerPerms = append(slices.Clone(viewerPerms), WorkflowRun, ExecutionCancel, ExecutionRetry, ExecutionResume)
	editorPerms = append(slices.Clone(runnerPerms), WorkflowWrite, WorkflowPublish, CredentialUse, CredentialWrite)
	adminPerms  = append(slices.Clone(editorPerms), ProjectManage)

	projectPerms = map[ProjectRole][]Permission{
		ProjectViewer: viewerPerms, ProjectRunner: runnerPerms, ProjectEditor: editorPerms, ProjectAdmin: adminPerms,
	}
	tenantPerms = map[TenantRole][]Permission{
		TenantOwner:  {UserManage, ProjectCreate, TenantManage},
		TenantAdmin:  {UserManage, ProjectCreate},
		TenantMember: {ProjectCreate},
	}
)

// ValidTenantRole reports whether r is a tenant role.
func ValidTenantRole(r string) bool { _, ok := tenantPerms[TenantRole(r)]; return ok }

// ValidProjectRole reports whether r is a project role.
func ValidProjectRole(r string) bool { _, ok := projectPerms[ProjectRole(r)]; return ok }

// Capability is a grant of an agent token (ADR 0029).
type Capability string

const (
	// CapInvoke runs published workflows.
	CapInvoke Capability = "invoke"
	// CapDiagnose reads workflows and executions.
	CapDiagnose Capability = "diagnose"
	// CapAuthor changes drafts and tests them.
	CapAuthor Capability = "author"
	// CapAct runs single nodes the agent chooses with project credentials
	// (ADR 0045), limited to the token's node types and credential names.
	CapAct Capability = "act"
)

// capabilityPerms are the project permissions a capability grants at most.
var capabilityPerms = map[Capability][]Permission{
	CapInvoke:   {ProjectRead, WorkflowRead, WorkflowRun, ExecutionRead},
	CapDiagnose: {ProjectRead, WorkflowRead, ExecutionRead},
	CapAuthor:   {ProjectRead, WorkflowRead, WorkflowWrite, ExecutionRead},
	CapAct:      {ProjectRead, ExecutionRead, CredentialUse},
}

// Capabilities lists the capabilities in a stable order.
var Capabilities = []Capability{CapInvoke, CapDiagnose, CapAuthor, CapAct}

// ValidCapability reports whether c is a capability.
func ValidCapability(c string) bool { _, ok := capabilityPerms[Capability(c)]; return ok }

// CapabilityPermissions returns the permissions a capability grants at most.
func CapabilityPermissions(c Capability) []Permission { return slices.Clone(capabilityPerms[c]) }

// AgentScope limits an agent token: one project, its capabilities, the
// workflows it may invoke (empty: all), and the node types and credential
// names it may act with (empty: none).
type AgentScope struct {
	ProjectID      uuid.UUID
	Capabilities   []Capability
	Workflows      []uuid.UUID
	ActTypes       []string
	ActCredentials []string
}

// Has reports whether the scope includes a capability.
func (s *AgentScope) Has(c Capability) bool { return slices.Contains(s.Capabilities, c) }

func (s *AgentScope) allows(perm Permission) bool {
	for _, c := range s.Capabilities {
		if slices.Contains(capabilityPerms[c], perm) {
			return true
		}
	}
	return false
}

// Principal is the authenticated caller of a request.
type Principal struct {
	TenantID   uuid.UUID
	UserID     uuid.UUID
	TokenID    uuid.UUID
	TokenKind  TokenKind
	TenantRole TenantRole
	// Scope is set for agent tokens.
	Scope *AgentScope
}

// IsAgent reports whether the caller uses an agent token.
func (p Principal) IsAgent() bool { return p.Scope != nil }

// Can reports whether the principal has a tenant permission. Agent tokens
// have none.
func (p Principal) Can(perm Permission) bool {
	return !p.IsAgent() && slices.Contains(tenantPerms[p.TenantRole], perm)
}

// MayUseWorkflow reports whether the caller may see and use a workflow
// beyond project permissions: an agent token with an invoke list and no
// project-wide reading capability is limited to the listed workflows.
func (p Principal) MayUseWorkflow(id uuid.UUID) bool {
	return !p.LimitedToWorkflows() || slices.Contains(p.Scope.Workflows, id)
}

// LimitedToWorkflows reports whether the caller is an agent token that may
// only see the workflows on its invoke list; project-wide views (export)
// are refused to it.
func (p Principal) LimitedToWorkflows() bool {
	s := p.Scope
	return s != nil && len(s.Workflows) > 0 && !s.Has(CapDiagnose) && !s.Has(CapAuthor)
}

// MayInvoke reports whether the caller may run a workflow: agent tokens
// need invoke and, with an invoke list, the workflow on it.
func (p Principal) MayInvoke(id uuid.UUID) bool {
	s := p.Scope
	if s == nil {
		return true
	}
	return s.Has(CapInvoke) && (len(s.Workflows) == 0 || slices.Contains(s.Workflows, id))
}

// MayActWith reports whether the caller may run a node of a type with
// these credential names as an agent action (ADR 0045): agent tokens need
// act and both on their lists; people need no lists.
func (p Principal) MayActWith(nodeType string, credentials []string) bool {
	s := p.Scope
	if s == nil {
		return true
	}
	if !s.Has(CapAct) || !slices.Contains(s.ActTypes, nodeType) {
		return false
	}
	for _, c := range credentials {
		if !slices.Contains(s.ActCredentials, c) {
			return false
		}
	}
	return true
}

// IsTenantAdmin reports whether the principal administers the tenant; tenant
// owners and admins act as project admin in every project.
func (p Principal) IsTenantAdmin() bool {
	return p.TenantRole == TenantOwner || p.TenantRole == TenantAdmin
}

// CanInProject reports whether the principal has perm in a project where its
// membership role is role ("" for no membership). An agent token has the
// intersection of its capabilities and its issuer's role; the project is
// checked by Authorize.
func (p Principal) CanInProject(role ProjectRole, perm Permission) bool {
	if p.IsTenantAdmin() {
		role = ProjectAdmin
	}
	if p.Scope != nil && !p.Scope.allows(perm) {
		return false
	}
	return slices.Contains(projectPerms[role], perm)
}
