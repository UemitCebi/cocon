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

// Principal is the authenticated caller of a request.
type Principal struct {
	TenantID   uuid.UUID
	UserID     uuid.UUID
	TokenID    uuid.UUID
	TokenKind  TokenKind
	TenantRole TenantRole
}

// Can reports whether the principal has a tenant permission.
func (p Principal) Can(perm Permission) bool {
	return slices.Contains(tenantPerms[p.TenantRole], perm)
}

// IsTenantAdmin reports whether the principal administers the tenant; tenant
// owners and admins act as project admin in every project.
func (p Principal) IsTenantAdmin() bool {
	return p.TenantRole == TenantOwner || p.TenantRole == TenantAdmin
}

// CanInProject reports whether the principal has perm in a project where its
// membership role is role ("" for no membership).
func (p Principal) CanInProject(role ProjectRole, perm Permission) bool {
	if p.IsTenantAdmin() {
		role = ProjectAdmin
	}
	return slices.Contains(projectPerms[role], perm)
}
