package auth

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

var fast = Argon2Params{Memory: 1024, Time: 1, Threads: 1}

func TestPasswordHashing(t *testing.T) {
	h, err := HashPassword("correct horse battery", fast)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=1024,t=1,p=1$") {
		t.Fatalf("hash %s", h)
	}
	ok, rehash, err := VerifyPassword("correct horse battery", h, fast)
	if err != nil || !ok || rehash {
		t.Fatalf("verify: ok=%v rehash=%v err=%v", ok, rehash, err)
	}
	if ok, _, _ := VerifyPassword("wrong horse battery", h, fast); ok {
		t.Fatal("wrong password accepted")
	}
	if _, rehash, _ := VerifyPassword("correct horse battery", h, DefaultArgon2); !rehash {
		t.Error("weaker parameters must ask for a rehash")
	}
	h2, _ := HashPassword("correct horse battery", fast)
	if h == h2 {
		t.Error("salt must differ")
	}
	for _, bad := range []string{"", "plain", "$argon2i$v=19$m=1,t=1,p=1$AA$AA", "$argon2id$v=19$m=x$AA$AA"} {
		if _, _, err := VerifyPassword("x", bad, fast); err == nil {
			t.Errorf("malformed hash %q accepted", bad)
		}
	}
}

func TestPasswordPolicy(t *testing.T) {
	for pw, ok := range map[string]bool{
		"short":                  false,
		"twelve chars":           true,
		"ünïcödé-zwölf":          true,
		strings.Repeat("a", 128): true,
		strings.Repeat("a", 129): false,
		strings.Repeat("ä", 12):  true,
	} {
		if err := ValidatePassword(pw); (err == nil) != ok {
			t.Errorf("%q: err %v", pw, err)
		}
	}
}

func TestTokens(t *testing.T) {
	s, h, err := NewToken(KindSession)
	if err != nil {
		t.Fatal(err)
	}
	p, _, _ := NewToken(KindPersonal)
	if !strings.HasPrefix(s, SessionPrefix) || !strings.HasPrefix(p, PersonalPrefix) {
		t.Fatalf("prefixes %s %s", s, p)
	}
	if !LooksLikeToken(s) || !LooksLikeToken(p) || LooksLikeToken("cct_short") || LooksLikeToken("Bearer x") {
		t.Error("LooksLikeToken")
	}
	if string(HashToken(s)) != string(h) || len(h) != 32 {
		t.Error("hash mismatch")
	}
}

func TestPermissions(t *testing.T) {
	member := Principal{TenantRole: TenantMember}
	admin := Principal{TenantRole: TenantAdmin}
	owner := Principal{TenantRole: TenantOwner}
	if member.Can(UserManage) || !admin.Can(UserManage) || admin.Can(TenantManage) || !owner.Can(TenantManage) {
		t.Error("tenant permissions")
	}
	if !member.Can(ProjectCreate) {
		t.Error("members create projects")
	}
	cases := []struct {
		role ProjectRole
		perm Permission
		want bool
	}{
		{"", ProjectRead, false},
		{ProjectViewer, WorkflowRead, true},
		{ProjectViewer, WorkflowRun, false},
		{ProjectViewer, CredentialUse, false},
		{ProjectRunner, ExecutionCancel, true},
		{ProjectRunner, WorkflowWrite, false},
		{ProjectEditor, CredentialUse, true},
		{ProjectEditor, ProjectManage, false},
		{ProjectAdmin, ProjectManage, true},
	}
	for _, c := range cases {
		if got := member.CanInProject(c.role, c.perm); got != c.want {
			t.Errorf("member as %q: %s = %v", c.role, c.perm, got)
		}
	}
	if !admin.CanInProject("", ProjectManage) {
		t.Error("tenant admins act as project admin")
	}
}

func TestLimiter(t *testing.T) {
	now := time.Unix(0, 0)
	l := NewLimiter(3, time.Minute)
	l.now = func() time.Time { return now }
	for range 3 {
		if !l.Allowed("k") {
			t.Fatal("blocked too early")
		}
		l.Fail("k")
	}
	if l.Allowed("k") {
		t.Fatal("not blocked after 3 failures")
	}
	if !l.Allowed("other") {
		t.Fatal("keys must be independent")
	}
	now = now.Add(time.Minute)
	if !l.Allowed("k") {
		t.Fatal("window did not expire")
	}
	l.Fail("k")
	l.Reset("k")
	if !l.Allowed("k") {
		t.Fatal("reset")
	}
}

func TestAgentScope(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	agent := func(caps []Capability, wfs ...uuid.UUID) Principal {
		return Principal{TenantRole: TenantMember, TokenKind: KindAgent, Scope: &AgentScope{ProjectID: uuid.New(), Capabilities: caps, Workflows: wfs}}
	}
	inv := agent([]Capability{CapInvoke}, a)
	for _, tc := range []struct {
		p    Principal
		role ProjectRole
		perm Permission
		want bool
	}{
		{inv, ProjectAdmin, WorkflowRun, true},
		{inv, ProjectAdmin, WorkflowWrite, false}, // not granted by invoke
		{inv, ProjectViewer, WorkflowRun, false},  // the issuer lacks it
		{agent([]Capability{CapAuthor}), ProjectEditor, WorkflowWrite, true},
		{agent([]Capability{CapAuthor}), ProjectEditor, WorkflowPublish, false},
		{agent([]Capability{CapAuthor, CapInvoke}), ProjectAdmin, CredentialUse, false},
		{agent([]Capability{CapDiagnose}), ProjectAdmin, ExecutionCancel, false},
	} {
		if got := tc.p.CanInProject(tc.role, tc.perm); got != tc.want {
			t.Errorf("%v as %s: %s = %v", tc.p.Scope.Capabilities, tc.role, tc.perm, got)
		}
	}
	if inv.Can(ProjectCreate) || inv.Can(UserManage) {
		t.Error("agent tokens have no tenant permissions")
	}
	if !inv.MayInvoke(a) || inv.MayInvoke(b) || inv.MayUseWorkflow(b) || !inv.LimitedToWorkflows() {
		t.Error("invoke list not applied")
	}
	if wide := agent([]Capability{CapInvoke, CapDiagnose}, a); !wide.MayUseWorkflow(b) || wide.MayInvoke(b) || wide.LimitedToWorkflows() {
		t.Error("diagnose reads every workflow, invoke stays limited")
	}
	if (Principal{}).MayInvoke(b) != true || !LooksLikeToken("cca_"+strings.Repeat("A", 43)) {
		t.Error("people and token format")
	}
}

func TestActScope(t *testing.T) {
	act := Principal{TenantRole: TenantMember, TokenKind: KindAgent, Scope: &AgentScope{ProjectID: uuid.New(),
		Capabilities: []Capability{CapAct}, ActTypes: []string{"http.request@1"}, ActCredentials: []string{"shop"}}}
	for _, tc := range []struct {
		typ   string
		creds []string
		want  bool
	}{
		{"http.request@1", nil, true},
		{"http.request@1", []string{"shop"}, true},
		{"http.request@1", []string{"shop", "other"}, false},
		{"email.send@1", nil, false},
	} {
		if got := act.MayActWith(tc.typ, tc.creds); got != tc.want {
			t.Errorf("%s %v = %v", tc.typ, tc.creds, got)
		}
	}
	if !act.CanInProject(ProjectEditor, CredentialUse) || act.CanInProject(ProjectEditor, WorkflowRun) || act.CanInProject(ProjectViewer, CredentialUse) {
		t.Error("act grants credential:use (if the issuer has it), not workflow:run")
	}
	empty := Principal{Scope: &AgentScope{Capabilities: []Capability{CapAct}}}
	noAct := Principal{Scope: &AgentScope{Capabilities: []Capability{CapInvoke}, ActTypes: []string{"http.request@1"}}}
	if empty.MayActWith("http.request@1", nil) || noAct.MayActWith("http.request@1", nil) || !(Principal{}).MayActWith("x.y@1", []string{"z"}) {
		t.Error("empty lists allow nothing, act is required, people have no lists")
	}

	for _, tc := range []struct {
		in  NewAgentToken
		act bool
		ok  bool
	}{
		{NewAgentToken{ActTypes: []string{"http.request@1"}}, false, false},
		{NewAgentToken{ActTypes: []string{"not a type"}}, true, false},
		{NewAgentToken{ActCredentials: []string{""}}, true, false},
		{NewAgentToken{ActTypes: []string{"b.x@1", "a.x@1", "b.x@1"}, ActCredentials: []string{"c"}}, true, true},
	} {
		types, _, err := actLists(tc.in, tc.act)
		if (err == nil) != tc.ok {
			t.Errorf("%+v: %v", tc.in, err)
		}
		if tc.ok && strings.Join(types, ",") != "a.x@1,b.x@1" {
			t.Errorf("not sorted and deduplicated: %v", types)
		}
	}
}
