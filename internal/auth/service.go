package auth

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"cocon.xebi.io/internal/audit"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/sqlcgen"
)

// Errors returned by the service; the API maps them to status codes.
var (
	ErrUnauthenticated = errors.New("authentication required")
	ErrInvalidLogin    = errors.New("invalid tenant, email or password")
	ErrRateLimited     = errors.New("too many failed attempts, try again later")
	ErrForbidden       = errors.New("permission denied")
	ErrNotFound        = errors.New("not found")
	ErrConflict        = errors.New("already exists")
)

// InvalidError is a validation error with a message for the client.
type InvalidError struct{ Msg string }

func (e *InvalidError) Error() string { return e.Msg }

func invalid(format string, args ...any) error {
	return &InvalidError{Msg: fmt.Sprintf(format, args...)}
}

// User is a user as returned by the API.
type User struct {
	ID          uuid.UUID  `json:"id"`
	Email       string     `json:"email"`
	DisplayName string     `json:"displayName"`
	TenantRole  TenantRole `json:"tenantRole"`
	Disabled    bool       `json:"disabled"`
	HasPassword bool       `json:"hasPassword"`
	CreatedAt   time.Time  `json:"createdAt"`
}

// Token describes an API token without its secret.
type Token struct {
	ID         uuid.UUID  `json:"id"`
	Kind       TokenKind  `json:"kind"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"createdAt"`
	ExpiresAt  *time.Time `json:"expiresAt,omitempty"`
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
}

// Project is a project with the caller's role in it.
type Project struct {
	ID        uuid.UUID   `json:"id"`
	Name      string      `json:"name"`
	Role      ProjectRole `json:"role"`
	CreatedAt time.Time   `json:"createdAt"`
	// NotifyWorkflowID is the workflow started when a workflow of the
	// project is flagged as regressed (ADR 0045).
	NotifyWorkflowID *uuid.UUID `json:"notifyWorkflowId"`
}

// ProjectOf returns a stored project with the caller's role.
func ProjectOf(p sqlcgen.Project, role ProjectRole) Project {
	out := Project{ID: p.ID, Name: p.Name, Role: role, CreatedAt: p.CreatedAt}
	if p.NotifyWorkflowID.Valid {
		id := uuid.UUID(p.NotifyWorkflowID.Bytes)
		out.NotifyWorkflowID = &id
	}
	return out
}

// Member is a project membership.
type Member struct {
	UserID      uuid.UUID   `json:"userId"`
	Email       string      `json:"email"`
	DisplayName string      `json:"displayName"`
	Role        ProjectRole `json:"role"`
}

// Service implements authentication and the user, token and membership
// operations behind the API.
type Service struct {
	store   *store.Store
	params  Argon2Params
	limiter *Limiter
	hashSem chan struct{} // bounds concurrent argon2 hashing (64 MiB each)
	dummy   func() string // hash compared for unknown users
}

// NewService returns a service with the default argon2 parameters.
func NewService(st *store.Store) *Service { return NewServiceWith(st, DefaultArgon2) }

// NewServiceWith returns a service with custom argon2 parameters (tests).
func NewServiceWith(st *store.Store, p Argon2Params) *Service {
	s := &Service{store: st, params: p, limiter: NewLimiter(10, 15*time.Minute),
		hashSem: make(chan struct{}, max(2, runtime.NumCPU()))}
	s.dummy = sync.OnceValue(func() string {
		h, _ := HashPassword("dummy-password-for-timing", p)
		return h
	})
	return s
}

func (s *Service) hash(ctx context.Context, pw string) (string, error) {
	if err := s.acquire(ctx); err != nil {
		return "", err
	}
	defer func() { <-s.hashSem }()
	return HashPassword(pw, s.params)
}

func (s *Service) verify(ctx context.Context, pw, hash string) (ok, rehash bool, err error) {
	if err := s.acquire(ctx); err != nil {
		return false, false, err
	}
	defer func() { <-s.hashSem }()
	return VerifyPassword(pw, hash, s.params)
}

func (s *Service) acquire(ctx context.Context) error {
	select {
	case s.hashSem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// NormalizeEmail lower-cases and validates an email address.
func NormalizeEmail(email string) (string, error) {
	e := strings.ToLower(strings.TrimSpace(email))
	a, err := mail.ParseAddress(e)
	if err != nil || a.Address != e {
		return "", invalid("invalid email address")
	}
	return e, nil
}

// --- authentication -----------------------------------------------------------

// Login checks the password and returns a new session token.
func (s *Service) Login(ctx context.Context, tenantSlug, email, password string) (secret string, expires time.Time, err error) {
	email = strings.ToLower(strings.TrimSpace(email))
	key := tenantSlug + "\x00" + email
	if !s.limiter.Allowed(key) {
		return "", time.Time{}, ErrRateLimited
	}
	fail := func() (string, time.Time, error) {
		s.limiter.Fail(key)
		return "", time.Time{}, ErrInvalidLogin
	}
	var tenantID uuid.UUID
	err = s.store.Admin(ctx, func(q *sqlcgen.Queries) error {
		t, err := q.GetTenantBySlug(ctx, tenantSlug)
		tenantID = t.ID
		return err
	})
	var u sqlcgen.User
	if err == nil {
		err = s.store.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
			u, err = q.GetUserByEmail(ctx, email)
			return err
		})
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", time.Time{}, err
	}
	if err != nil || !u.PasswordHash.Valid || u.DisabledAt.Valid {
		// Same work as a real check, so timing does not reveal the reason.
		_, _, _ = s.verify(ctx, password, s.dummy())
		return fail()
	}
	ok, rehash, err := s.verify(ctx, password, u.PasswordHash.String)
	if err != nil {
		return "", time.Time{}, err
	}
	if !ok {
		return fail()
	}
	s.limiter.Reset(key)
	if rehash {
		if h, err := s.hash(ctx, password); err == nil {
			_ = s.store.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
				return q.SetPassword(ctx, sqlcgen.SetPasswordParams{ID: u.ID, PasswordHash: pgtype.Text{String: h, Valid: true}})
			})
		}
	}
	expires = time.Now().Add(SessionTTL)
	secret, _, err = s.issue(ctx, tenantID, u.ID, KindSession, "login", &expires)
	return secret, expires, err
}

// Authenticate resolves a bearer token to its principal.
func (s *Service) Authenticate(ctx context.Context, secret string) (Principal, error) {
	if !LooksLikeToken(secret) {
		return Principal{}, ErrUnauthenticated
	}
	o, err := s.store.AuthenticateToken(ctx, HashToken(secret))
	if errors.Is(err, store.ErrTokenNotFound) {
		return Principal{}, ErrUnauthenticated
	}
	if err != nil {
		return Principal{}, err
	}
	// Best effort, throttled to once a minute by the query.
	_ = s.store.InTenant(ctx, o.TenantID, func(q *sqlcgen.Queries) error { return q.TouchToken(ctx, o.TokenID) })
	return principalOf(o)
}

// TokenPrincipal returns the principal of a token by ID, as Authenticate
// would for its secret now: revoked or expired tokens and disabled users
// are ErrUnauthenticated. Approved agent requests are replayed with it
// (ADR 0031).
func (s *Service) TokenPrincipal(ctx context.Context, tenantID, tokenID uuid.UUID) (Principal, error) {
	o, err := s.store.ActiveTokenOwner(ctx, tenantID, tokenID)
	if errors.Is(err, store.ErrTokenNotFound) {
		return Principal{}, ErrUnauthenticated
	}
	if err != nil {
		return Principal{}, err
	}
	return principalOf(o)
}

func principalOf(o store.TokenOwner) (Principal, error) {
	pr := Principal{TenantID: o.TenantID, UserID: o.UserID, TokenID: o.TokenID,
		TokenKind: TokenKind(o.Kind), TenantRole: TenantRole(o.TenantRole)}
	if pr.TokenKind == KindAgent {
		if o.ProjectID == nil || len(o.Capabilities) == 0 {
			return Principal{}, ErrUnauthenticated // the table's check makes this impossible
		}
		pr.Scope = &AgentScope{ProjectID: *o.ProjectID, Workflows: o.Workflows, ActTypes: o.ActTypes, ActCredentials: o.ActCredentials}
		for _, c := range o.Capabilities {
			pr.Scope.Capabilities = append(pr.Scope.Capabilities, Capability(c))
		}
	}
	return pr, nil
}

// Logout revokes the token used for the request.
func (s *Service) Logout(ctx context.Context, p Principal) error {
	return s.store.InTenant(ctx, p.TenantID, func(q *sqlcgen.Queries) error {
		_, err := q.RevokeToken(ctx, sqlcgen.RevokeTokenParams{ID: p.TokenID, UserID: p.UserID})
		return err
	})
}

func (s *Service) issue(ctx context.Context, tenantID, userID uuid.UUID, kind TokenKind, name string, expires *time.Time) (string, Token, error) {
	secret, hash, err := NewToken(kind)
	if err != nil {
		return "", Token{}, err
	}
	var row sqlcgen.InsertTokenRow
	err = s.store.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		row, err = q.InsertToken(ctx, sqlcgen.InsertTokenParams{ID: uuid.Must(uuid.NewV7()), TenantID: tenantID, UserID: userID,
			Kind: string(kind), Name: name, TokenHash: hash, ExpiresAt: optTime(expires)})
		return err
	})
	if err != nil {
		return "", Token{}, err
	}
	return secret, Token{ID: row.ID, Kind: kind, Name: row.Name, CreatedAt: row.CreatedAt,
		ExpiresAt: timePtr(row.ExpiresAt), LastUsedAt: timePtr(row.LastUsedAt)}, nil
}

// --- bootstrap ---------------------------------------------------------------

// BootstrapInput describes a new tenant and its owner (cocon admin bootstrap).
type BootstrapInput struct {
	Slug, Name, Email string
	// Password, if set, becomes the owner's password (else the owner logs in
	// only after setting one with the printed token).
	Password string
	// Project, if set, names a first project with the owner as its admin.
	Project string
	// TokenTTL is the lifetime of the printed personal API token.
	TokenTTL time.Duration
}

// BootstrapResult is what BootstrapWith created.
type BootstrapResult struct {
	TenantID, UserID uuid.UUID
	ProjectID        uuid.UUID // uuid.Nil without BootstrapInput.Project
	Token            string
}

// Bootstrap creates a tenant and its owner without a password and returns a
// personal API token valid for ttl.
func (s *Service) Bootstrap(ctx context.Context, slug, name, email string, ttl time.Duration) (tenantID, userID uuid.UUID, secret string, err error) {
	r, err := s.BootstrapWith(ctx, BootstrapInput{Slug: slug, Name: name, Email: email, TokenTTL: ttl})
	return r.TenantID, r.UserID, r.Token, err
}

// BootstrapWith creates a tenant, its owner (optionally with a password) and
// optionally a first project, and returns a personal API token. Inputs are
// validated before anything is created; it fails if the tenant exists.
func (s *Service) BootstrapWith(ctx context.Context, in BootstrapInput) (BootstrapResult, error) {
	var r BootstrapResult
	email, err := NormalizeEmail(in.Email)
	if err != nil {
		return r, err
	}
	var hash pgtype.Text
	if in.Password != "" {
		if err := ValidatePassword(in.Password); err != nil {
			return r, invalid("%s", err.Error())
		}
		h, err := s.hash(ctx, in.Password)
		if err != nil {
			return r, err
		}
		hash = pgtype.Text{String: h, Valid: true}
	}
	project := strings.TrimSpace(in.Project)
	if in.Project != "" && (project == "" || len(project) > 100) {
		return r, invalid("project name is required (at most 100 characters)")
	}
	err = s.store.Admin(ctx, func(q *sqlcgen.Queries) error {
		if _, err := q.GetTenantBySlug(ctx, in.Slug); err == nil {
			return fmt.Errorf("tenant %q %w", in.Slug, ErrConflict)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		t, err := q.CreateTenant(ctx, sqlcgen.CreateTenantParams{ID: uuid.Must(uuid.NewV7()), Slug: in.Slug, Name: in.Name})
		r.TenantID = t.ID
		return err
	})
	if err != nil {
		return BootstrapResult{}, mapErr(err)
	}
	err = s.store.InTenant(ctx, r.TenantID, func(q *sqlcgen.Queries) error {
		u, err := q.CreateUser(ctx, sqlcgen.CreateUserParams{ID: uuid.Must(uuid.NewV7()), TenantID: r.TenantID, Email: email,
			PasswordHash: hash, TenantRole: string(TenantOwner)})
		r.UserID = u.ID
		return err
	})
	if err != nil {
		return BootstrapResult{}, mapErr(err)
	}
	if project != "" {
		owner := Principal{TenantID: r.TenantID, UserID: r.UserID, TokenKind: KindPersonal, TenantRole: TenantOwner}
		pr, err := s.CreateProject(ctx, owner, project)
		if err != nil {
			return BootstrapResult{}, err
		}
		r.ProjectID = pr.ID
	}
	expires := time.Now().Add(in.TokenTTL)
	r.Token, _, err = s.issue(ctx, r.TenantID, r.UserID, KindPersonal, "bootstrap", &expires)
	return r, err
}

// --- the caller --------------------------------------------------------------

// Me returns the caller's user.
func (s *Service) Me(ctx context.Context, p Principal) (User, error) {
	return s.getUser(ctx, p.TenantID, p.UserID)
}

// ChangePassword sets the caller's password. The current password is
// required once one is set. Other sessions of the user are revoked.
func (s *Service) ChangePassword(ctx context.Context, p Principal, current, next string) error {
	if p.IsAgent() {
		return ErrForbidden
	}
	if err := ValidatePassword(next); err != nil {
		return invalid("%s", err.Error())
	}
	var u sqlcgen.User
	if err := s.store.InTenant(ctx, p.TenantID, func(q *sqlcgen.Queries) (err error) {
		u, err = q.GetUser(ctx, p.UserID)
		return err
	}); err != nil {
		return mapErr(err)
	}
	if u.PasswordHash.Valid {
		ok, _, err := s.verify(ctx, current, u.PasswordHash.String)
		if err != nil {
			return err
		}
		if !ok {
			return invalid("current password is wrong")
		}
	}
	h, err := s.hash(ctx, next)
	if err != nil {
		return err
	}
	keep := uuid.Nil
	if p.TokenKind == KindSession {
		keep = p.TokenID
	}
	return s.store.InTenant(ctx, p.TenantID, func(q *sqlcgen.Queries) error {
		if err := q.SetPassword(ctx, sqlcgen.SetPasswordParams{ID: p.UserID, PasswordHash: pgtype.Text{String: h, Valid: true}}); err != nil {
			return err
		}
		return q.RevokeSessions(ctx, sqlcgen.RevokeSessionsParams{UserID: p.UserID, Keep: keep})
	})
}

// CreateToken creates a personal API token for the caller.
func (s *Service) CreateToken(ctx context.Context, p Principal, name string, expires *time.Time) (string, Token, error) {
	if p.IsAgent() {
		return "", Token{}, ErrForbidden
	}
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 100 {
		return "", Token{}, invalid("name is required (at most 100 characters)")
	}
	if expires != nil && !expires.After(time.Now()) {
		return "", Token{}, invalid("expiresAt must be in the future")
	}
	return s.issue(ctx, p.TenantID, p.UserID, KindPersonal, name, expires)
}

// ListTokens lists the caller's active personal tokens.
func (s *Service) ListTokens(ctx context.Context, p Principal) ([]Token, error) {
	if p.IsAgent() {
		return nil, ErrForbidden
	}
	var rows []sqlcgen.ListPersonalTokensRow
	err := s.store.InTenant(ctx, p.TenantID, func(q *sqlcgen.Queries) (err error) {
		rows, err = q.ListPersonalTokens(ctx, p.UserID)
		return err
	})
	out := make([]Token, len(rows))
	for i, r := range rows {
		out[i] = Token{ID: r.ID, Kind: TokenKind(r.Kind), Name: r.Name, CreatedAt: r.CreatedAt,
			ExpiresAt: timePtr(r.ExpiresAt), LastUsedAt: timePtr(r.LastUsedAt)}
	}
	return out, err
}

// RevokeToken revokes one of the caller's tokens.
func (s *Service) RevokeToken(ctx context.Context, p Principal, id uuid.UUID) error {
	if p.IsAgent() {
		return ErrForbidden
	}
	return s.store.InTenant(ctx, p.TenantID, func(q *sqlcgen.Queries) error {
		n, err := q.RevokeToken(ctx, sqlcgen.RevokeTokenParams{ID: id, UserID: p.UserID})
		if err == nil && n == 0 {
			return ErrNotFound
		}
		return err
	})
}

// --- users -------------------------------------------------------------------

// ListUsers lists the tenant's users (user:manage).
func (s *Service) ListUsers(ctx context.Context, p Principal) ([]User, error) {
	if !p.Can(UserManage) {
		return nil, ErrForbidden
	}
	var rows []sqlcgen.User
	err := s.store.InTenant(ctx, p.TenantID, func(q *sqlcgen.Queries) (err error) {
		rows, err = q.ListUsers(ctx)
		return err
	})
	out := make([]User, len(rows))
	for i, r := range rows {
		out[i] = toUser(r)
	}
	return out, err
}

// NewUser is the input of CreateUser.
type NewUser struct {
	Email       string     `json:"email"`
	DisplayName string     `json:"displayName"`
	TenantRole  TenantRole `json:"tenantRole"`
	Password    string     `json:"password"`
}

// CreateUser adds a user to the tenant (user:manage; owners only grant owner).
func (s *Service) CreateUser(ctx context.Context, p Principal, in NewUser) (User, error) {
	if !p.Can(UserManage) {
		return User{}, ErrForbidden
	}
	email, err := NormalizeEmail(in.Email)
	if err != nil {
		return User{}, err
	}
	if in.TenantRole == "" {
		in.TenantRole = TenantMember
	}
	if !ValidTenantRole(string(in.TenantRole)) {
		return User{}, invalid("tenantRole must be owner, admin or member")
	}
	if in.TenantRole == TenantOwner && p.TenantRole != TenantOwner {
		return User{}, ErrForbidden
	}
	if err := ValidatePassword(in.Password); err != nil {
		return User{}, invalid("%s", err.Error())
	}
	h, err := s.hash(ctx, in.Password)
	if err != nil {
		return User{}, err
	}
	var u sqlcgen.User
	err = s.store.InTenant(ctx, p.TenantID, func(q *sqlcgen.Queries) (err error) {
		u, err = q.CreateUser(ctx, sqlcgen.CreateUserParams{ID: uuid.Must(uuid.NewV7()), TenantID: p.TenantID, Email: email,
			DisplayName: strings.TrimSpace(in.DisplayName), PasswordHash: pgtype.Text{String: h, Valid: true}, TenantRole: string(in.TenantRole)})
		return err
	})
	if err != nil {
		return User{}, mapErr(err)
	}
	return toUser(u), nil
}

// UserUpdate is the input of UpdateUser; nil fields stay unchanged.
type UserUpdate struct {
	DisplayName *string     `json:"displayName"`
	TenantRole  *TenantRole `json:"tenantRole"`
	Disabled    *bool       `json:"disabled"`
}

// UpdateUser changes a user (user:manage). Only owners change owners or grant
// the owner role; the tenant keeps at least one enabled owner; nobody
// disables themselves. Disabling revokes the user's sessions.
func (s *Service) UpdateUser(ctx context.Context, p Principal, id uuid.UUID, in UserUpdate) (User, error) {
	if !p.Can(UserManage) {
		return User{}, ErrForbidden
	}
	if in.TenantRole != nil && !ValidTenantRole(string(*in.TenantRole)) {
		return User{}, invalid("tenantRole must be owner, admin or member")
	}
	if in.Disabled != nil && *in.Disabled && id == p.UserID {
		return User{}, invalid("you cannot disable yourself")
	}
	var u sqlcgen.User
	err := s.store.InTenant(ctx, p.TenantID, func(q *sqlcgen.Queries) error {
		cur, err := q.GetUser(ctx, id)
		if err != nil {
			return err
		}
		touchesOwner := cur.TenantRole == string(TenantOwner) || (in.TenantRole != nil && *in.TenantRole == TenantOwner)
		if touchesOwner && (in.TenantRole != nil || in.Disabled != nil) && p.TenantRole != TenantOwner {
			return ErrForbidden
		}
		params := sqlcgen.UpdateUserParams{ID: id}
		if in.DisplayName != nil {
			params.DisplayName = pgtype.Text{String: strings.TrimSpace(*in.DisplayName), Valid: true}
		}
		if in.TenantRole != nil {
			params.TenantRole = pgtype.Text{String: string(*in.TenantRole), Valid: true}
		}
		if in.Disabled != nil {
			params.Disabled = pgtype.Bool{Bool: *in.Disabled, Valid: true}
		}
		if u, err = q.UpdateUser(ctx, params); err != nil {
			return err
		}
		if n, err := q.CountActiveOwners(ctx); err != nil {
			return err
		} else if n == 0 {
			return invalid("the tenant needs at least one enabled owner")
		}
		if u.DisabledAt.Valid {
			return q.RevokeSessions(ctx, sqlcgen.RevokeSessionsParams{UserID: id, Keep: uuid.Nil})
		}
		return nil
	})
	if err != nil {
		return User{}, mapErr(err)
	}
	return toUser(u), nil
}

func (s *Service) getUser(ctx context.Context, tenantID, id uuid.UUID) (User, error) {
	var u sqlcgen.User
	err := s.store.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		u, err = q.GetUser(ctx, id)
		return err
	})
	if err != nil {
		return User{}, mapErr(err)
	}
	return toUser(u), nil
}

// --- projects and members ------------------------------------------------------

// CreateProject creates a project (project:create); the caller becomes its admin.
func (s *Service) CreateProject(ctx context.Context, p Principal, name string) (Project, error) {
	if !p.Can(ProjectCreate) {
		return Project{}, ErrForbidden
	}
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 100 {
		return Project{}, invalid("name is required (at most 100 characters)")
	}
	var pr sqlcgen.Project
	err := s.store.InTenant(ctx, p.TenantID, func(q *sqlcgen.Queries) (err error) {
		pr, err = q.CreateProject(ctx, sqlcgen.CreateProjectParams{ID: uuid.Must(uuid.NewV7()), TenantID: p.TenantID, Name: name})
		if err != nil {
			return err
		}
		_, err = q.UpsertProjectMember(ctx, sqlcgen.UpsertProjectMemberParams{TenantID: p.TenantID, ProjectID: pr.ID,
			UserID: p.UserID, Role: string(ProjectAdmin)})
		return err
	})
	if err != nil {
		return Project{}, mapErr(err)
	}
	return ProjectOf(pr, ProjectAdmin), nil
}

// ListProjects lists the projects the caller can read: all for tenant
// admins, otherwise those with a membership.
func (s *Service) ListProjects(ctx context.Context, p Principal) ([]Project, error) {
	var out []Project
	err := s.store.InTenant(ctx, p.TenantID, func(q *sqlcgen.Queries) error {
		if p.IsTenantAdmin() {
			rows, err := q.ListProjects(ctx)
			for _, r := range rows {
				out = append(out, ProjectOf(r, ProjectAdmin))
			}
			return err
		}
		rows, err := q.ListProjectsForMember(ctx, p.UserID)
		for _, r := range rows {
			out = append(out, ProjectOf(sqlcgen.Project{ID: r.ID, Name: r.Name, CreatedAt: r.CreatedAt, NotifyWorkflowID: r.NotifyWorkflowID}, ProjectRole(r.MemberRole)))
		}
		return err
	})
	if p.IsAgent() {
		// An agent token sees only its project.
		out = slices.DeleteFunc(out, func(pr Project) bool { return pr.ID != p.Scope.ProjectID })
	}
	return out, err
}

// Authorize checks perm in a project. A project the caller cannot read is
// ErrNotFound, so its existence is not revealed; otherwise a missing
// permission is ErrForbidden. It returns the caller's effective role.
func (s *Service) Authorize(ctx context.Context, p Principal, projectID uuid.UUID, perm Permission) (ProjectRole, error) {
	if p.IsAgent() && p.Scope.ProjectID != projectID {
		return "", ErrNotFound
	}
	var role ProjectRole
	err := s.store.InTenant(ctx, p.TenantID, func(q *sqlcgen.Queries) error {
		if _, err := q.GetProject(ctx, projectID); err != nil {
			return err
		}
		audit.SetProject(ctx, projectID) // the request's audit event belongs to this project
		r, err := q.GetProjectRole(ctx, sqlcgen.GetProjectRoleParams{ProjectID: projectID, UserID: p.UserID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		role = ProjectRole(r)
		return nil
	})
	if err != nil {
		return "", mapErr(err)
	}
	if p.IsTenantAdmin() {
		role = ProjectAdmin
	}
	if !p.CanInProject(role, ProjectRead) {
		return "", ErrNotFound
	}
	if !p.CanInProject(role, perm) {
		return role, ErrForbidden
	}
	return role, nil
}

// ListMembers lists a project's members (project:read).
func (s *Service) ListMembers(ctx context.Context, p Principal, projectID uuid.UUID) ([]Member, error) {
	if _, err := s.Authorize(ctx, p, projectID, ProjectRead); err != nil {
		return nil, err
	}
	if p.IsAgent() {
		return nil, ErrForbidden // members are people's data, not an agent's business
	}
	var rows []sqlcgen.ListProjectMembersRow
	err := s.store.InTenant(ctx, p.TenantID, func(q *sqlcgen.Queries) (err error) {
		rows, err = q.ListProjectMembers(ctx, projectID)
		return err
	})
	out := make([]Member, len(rows))
	for i, r := range rows {
		out[i] = Member{UserID: r.UserID, Email: r.Email, DisplayName: r.DisplayName, Role: ProjectRole(r.Role)}
	}
	return out, err
}

// SetMember adds a user to a project or changes their role (project:manage).
func (s *Service) SetMember(ctx context.Context, p Principal, projectID, userID uuid.UUID, role ProjectRole) (Member, error) {
	if !ValidProjectRole(string(role)) {
		return Member{}, invalid("role must be admin, editor, runner or viewer")
	}
	if _, err := s.Authorize(ctx, p, projectID, ProjectManage); err != nil {
		return Member{}, err
	}
	var m Member
	err := s.store.InTenant(ctx, p.TenantID, func(q *sqlcgen.Queries) error {
		u, err := q.GetUser(ctx, userID)
		if err != nil {
			return err
		}
		if _, err := q.UpsertProjectMember(ctx, sqlcgen.UpsertProjectMemberParams{TenantID: p.TenantID, ProjectID: projectID,
			UserID: userID, Role: string(role)}); err != nil {
			return err
		}
		m = Member{UserID: u.ID, Email: u.Email, DisplayName: u.DisplayName, Role: role}
		return nil
	})
	return m, mapErr(err)
}

// RemoveMember removes a user from a project (project:manage).
func (s *Service) RemoveMember(ctx context.Context, p Principal, projectID, userID uuid.UUID) error {
	if _, err := s.Authorize(ctx, p, projectID, ProjectManage); err != nil {
		return err
	}
	return s.store.InTenant(ctx, p.TenantID, func(q *sqlcgen.Queries) error {
		n, err := q.DeleteProjectMember(ctx, sqlcgen.DeleteProjectMemberParams{ProjectID: projectID, UserID: userID})
		if err == nil && n == 0 {
			return ErrNotFound
		}
		return err
	})
}

// --- helpers -------------------------------------------------------------------

func toUser(u sqlcgen.User) User {
	return User{ID: u.ID, Email: u.Email, DisplayName: u.DisplayName, TenantRole: TenantRole(u.TenantRole),
		Disabled: u.DisabledAt.Valid, HasPassword: u.PasswordHash.Valid, CreatedAt: u.CreatedAt}
}

func mapErr(err error) error {
	var pgErr *pgconn.PgError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNotFound
	case errors.As(err, &pgErr) && pgErr.Code == "23505":
		return ErrConflict
	}
	return err
}

func optTime(t *time.Time) pgtype.Timestamptz {
	if t == nil {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: *t, Valid: true}
}

func timePtr(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	return &t.Time
}
