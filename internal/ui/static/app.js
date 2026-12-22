// cocon review view (ADR 0033): approvals, workflows and executions, audit
// log. It only calls the public /v1 API with the person's session token.
// The DOM is built with textContent only: data must never become markup.
import { lineDiff, hunks, changed } from "./diff.js";
import { pretty, shortId, when, ago } from "./format.js";

const TOKEN = "cocon.token";
const PROJECT = "cocon.project";
const TENANT = "cocon.tenant";

// --- API --------------------------------------------------------------------

class ApiError extends Error {
  constructor(status, code, message) {
    super(message);
    this.status = status;
    this.code = code;
  }
}

async function api(method, path, body) {
  const headers = {};
  const token = sessionStorage.getItem(TOKEN);
  if (token) headers.Authorization = "Bearer " + token;
  if (body !== undefined) headers["Content-Type"] = "application/json";
  const res = await fetch(path, { method, headers, body: body === undefined ? undefined : JSON.stringify(body) });
  const text = await res.text();
  let data = null;
  try { data = text ? JSON.parse(text) : null; } catch { data = null; }
  if (res.status === 401 && path !== "/v1/auth/login") {
    sessionStorage.removeItem(TOKEN);
    go("#/login");
    throw new ApiError(401, "unauthenticated", "Please log in again.");
  }
  if (!res.ok) throw new ApiError(res.status, data?.code ?? "", data?.message ?? `HTTP ${res.status}`);
  return { status: res.status, data };
}
const get = (path) => api("GET", path).then((r) => r.data);

// --- DOM helpers ------------------------------------------------------------

// h creates an element. attrs: class, href, on<event>, other attributes;
// children: nodes, strings (as text) or arrays; null/false are skipped.
function h(tag, attrs, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs ?? {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (k === "class") el.className = v;
    else if (k === "value") el.value = v;
    else el.setAttribute(k, v === true ? "" : String(v));
  }
  append(el, children);
  return el;
}
function append(el, children) {
  for (const c of children.flat(Infinity)) {
    if (c === null || c === undefined || c === false) continue;
    el.append(c instanceof Node ? c : document.createTextNode(String(c)));
  }
}
// fill replaces el's children (arrays are flattened, unlike replaceChildren).
function fill(el, ...children) {
  el.replaceChildren();
  append(el, children);
  return el;
}
const main = () => document.getElementById("main");
function show(...children) {
  const m = main();
  m.replaceChildren();
  append(m, children);
}
const badge = (status) => h("span", { class: "badge s-" + status }, status);
const json = (v) => h("pre", null, pretty(v));
const errorBox = (e) => h("div", { class: "notice error" }, e.message ?? String(e));
const link = (href, text) => h("a", { href }, text);
function go(hash) {
  if (location.hash === hash) route();
  else location.hash = hash;
}
function table(headers, rows, onRow) {
  return h("table", null,
    h("thead", null, h("tr", null, headers.map((t) => h("th", null, t)))),
    h("tbody", null, rows.length ? rows.map((r, i) => h("tr", onRow ? { class: "clickable", onclick: () => onRow(i) } : null, r.map((c) => h("td", null, c))))
      : h("tr", null, h("td", { colspan: headers.length, class: "muted" }, "Nothing here yet."))));
}
function diffView(before, after) {
  const ops = lineDiff(pretty(before), pretty(after));
  if (!changed(ops)) return h("p", { class: "muted" }, "No changes.");
  return h("div", { class: "diff" }, hunks(ops).map((o) =>
    o.op === "…" ? h("div", { class: "skip" }, `  … ${o.count} unchanged line${o.count === 1 ? "" : "s"}`)
      : h("div", { class: o.op === "+" ? "add" : o.op === "-" ? "del" : "" }, o.op + " " + o.text)));
}

// --- session state ----------------------------------------------------------

const session = { me: null, projects: [], tokens: new Map(), pending: 0 };

async function loadSession() {
  if (session.me) return;
  session.me = await get("/v1/me");
  session.projects = (await get("/v1/projects")).items ?? [];
}
function currentProject(pid) {
  if (pid) sessionStorage.setItem(PROJECT, pid);
  const id = pid ?? sessionStorage.getItem(PROJECT);
  return session.projects.find((p) => p.id === id) ?? session.projects[0];
}
// tokenName returns an agent token's name (cached per project).
async function tokenNames(pid) {
  if (!session.tokens.has(pid)) {
    const names = new Map();
    try {
      for (const t of (await get(`/v1/projects/${pid}/agent-tokens`)).items ?? []) names.set(t.id, t.name);
    } catch { /* not allowed to list tokens: show IDs */ }
    session.tokens.set(pid, names);
  }
  return session.tokens.get(pid);
}
async function refreshPending(pid) {
  try {
    const r = await get(`/v1/projects/${pid}/approvals?status=pending&limit=100`);
    session.pending = (r.items ?? []).length;
  } catch { session.pending = 0; }
}

function renderTop(project, section) {
  const top = document.getElementById("top");
  top.hidden = false;
  const select = h("select", { "aria-label": "Project", onchange: (e) => go(`#/p/${e.target.value}/${section || "approvals"}`) },
    session.projects.map((p) => {
      const o = h("option", { value: p.id }, p.name);
      o.selected = p.id === project?.id;
      return o;
    }));
  const nav = (name, label, extra) => h("a", { href: `#/p/${project?.id}/${name}`, class: section === name ? "active" : "" }, label, extra);
  top.replaceChildren(
    h("span", { class: "brand" }, "cocon"),
    session.projects.length ? select : null,
    project ? h("nav", null,
      nav("approvals", "Approvals", session.pending ? h("span", { class: "count" }, session.pending) : null),
      nav("workflows", "Workflows"),
      nav("audit", "Audit log")) : null,
    link("/ui/next/", "Preview new UI"),
    h("span", { class: "spacer" }),
    h("span", { class: "muted" }, session.me?.email ?? ""),
    h("button", { onclick: logout }, "Log out"));
}

async function logout() {
  try { await api("POST", "/v1/auth/logout"); } catch { /* the token may be gone already */ }
  sessionStorage.removeItem(TOKEN);
  session.me = null;
  go("#/login");
}

// --- pages ------------------------------------------------------------------

function loginPage() {
  document.getElementById("top").hidden = true;
  const err = h("div");
  const tenant = h("input", { name: "tenant", required: true, autocomplete: "organization", value: localStorage.getItem(TENANT) ?? "" });
  const email = h("input", { name: "email", type: "email", required: true, autocomplete: "username" });
  const password = h("input", { name: "password", type: "password", required: true, autocomplete: "current-password" });
  const form = h("form", { class: "login panel", onsubmit: async (e) => {
    e.preventDefault();
    err.replaceChildren();
    try {
      const { data } = await api("POST", "/v1/auth/login", { tenant: tenant.value.trim(), email: email.value.trim(), password: password.value });
      sessionStorage.setItem(TOKEN, data.token);
      localStorage.setItem(TENANT, tenant.value.trim());
      session.me = null;
      go("#/");
    } catch (e) {
      err.replaceChildren(errorBox(e));
    }
  } },
  h("h1", null, "Log in to cocon"),
  h("label", null, "Tenant", tenant), h("label", null, "Email", email), h("label", null, "Password", password),
  h("button", { class: "primary", type: "submit" }, "Log in"), err);
  show(form);
  (tenant.value ? email : tenant).focus();
}

const statuses = ["pending", "approved", "failed", "rejected", "expired", "all"];

async function approvalsPage(pid, status = "pending") {
  const names = await tokenNames(pid);
  const q = status === "all" ? "" : `&status=${status}`;
  const r = await get(`/v1/projects/${pid}/approvals?limit=100${q}`);
  const items = r.items ?? [];
  if (status === "pending") session.pending = items.length;
  renderTop(currentProject(pid), "approvals");
  show(h("h1", null, "Approvals"),
    h("div", { class: "tabs" }, statuses.map((s) => h("a", { href: `#/p/${pid}/approvals/${s}`, class: s === status ? "active" : "" }, s))),
    table(["Status", "Action", "Workflow", "Requested by", "Requested", "Expires"], items.map((a) => [
      badge(a.status), a.action, a.summary?.key || a.summary?.name || (a.summary?.workflows ?? []).filter((w) => w.draft !== "unchanged").map((w) => w.key).join(", "),
      names.get(a.tokenId) ?? shortId(a.tokenId), ago(a.createdAt), a.status === "pending" ? ago(a.expiresAt) : "",
    ]), (i) => go(`#/a/${items[i].id}`)),
    h("p", { class: "muted" }, "Agents' actions that an approval policy gates wait here for a person (ADR 0031)."));
}

async function approvalPage(id) {
  const a = await get(`/v1/approvals/${id}`);
  const pid = a.projectId;
  currentProject(pid);
  const names = await tokenNames(pid);
  renderTop(currentProject(pid), "approvals");
  const s = a.summary ?? {};
  const parts = [
    h("p", null, link(`#/p/${pid}/approvals/pending`, "← Approvals")),
    h("h1", null, `${a.action[0].toUpperCase()}${a.action.slice(1)} request `, badge(a.status)),
    h("div", { class: "panel" }, h("dl", { class: "meta" },
      h("dt", null, "Requested by"), h("dd", null, `${names.get(a.tokenId) ?? shortId(a.tokenId)} (agent token ${shortId(a.tokenId)})`),
      h("dt", null, "Requested"), h("dd", null, `${when(a.createdAt)} (${ago(a.createdAt)})`),
      a.status === "pending" ? [h("dt", null, "Expires"), h("dd", null, `${when(a.expiresAt)} (${ago(a.expiresAt)})`)] : null,
      s.key || s.name ? [h("dt", null, "Workflow"), h("dd", null, link(`#/w/${a.workflowId}`, `${s.name ?? ""}${s.key ? ` (${s.key})` : ""}`))] : null,
      s.message ? [h("dt", null, "Message"), h("dd", null, s.message)] : null,
      h("dt", null, "Request"), h("dd", null, h("code", null, `${a.method} ${a.path}`)),
      a.decidedAt ? [h("dt", null, "Decided"), h("dd", null, `${when(a.decidedAt)}${a.comment ? ` — “${a.comment}”` : ""}`)] : null)),
  ];
  try {
    parts.push(...await approvalChanges(a));
  } catch (e) {
    parts.push(h("h2", null, "Changes"), errorBox(e));
  }
  if (a.status === "pending") parts.push(decisionForm(a));
  if (a.resultStatus) parts.push(h("h2", null, `Result (HTTP ${a.resultStatus})`), json(a.result));
  show(parts);
}

// approvalChanges shows what approving would do.
async function approvalChanges(a) {
  const s = a.summary ?? {};
  if (a.action === "publish") {
    const wf = await get(`/v1/workflows/${a.workflowId}`);
    const before = s.publishedVersionId ? (await get(`/v1/workflows/${a.workflowId}/versions/${encodeURIComponent(s.publishedVersionId)}`)).definition : {};
    const out = [h("h2", null, s.publishedVersionId ? "Published version → draft" : "New workflow (nothing published yet)")];
    if (a.status === "pending" && wf.draftRevision !== s.draftRevision) {
      out.push(h("div", { class: "notice" }, `The draft changed since the request (revision ${s.draftRevision} → ${wf.draftRevision}). Approving will fail as stale; the agent has to ask again.`));
    }
    if (a.status === "pending" && (wf.publishedVersionId ?? "") !== (s.publishedVersionId ?? "")) {
      out.push(h("div", { class: "notice" }, "The published version changed since the request. Approving will fail as stale."));
    }
    if (s.evidence) out.unshift(...evidenceView(s.evidence));
    if (wf.issues?.length) out.push(h("div", { class: "notice" }, `Validation: ${wf.issues.map((i) => i.message ?? pretty(i)).join("; ")}`));
    out.push(diffView(before, wf.draft));
    return out;
  }
  if (a.action === "deploy") {
    const out = [h("h2", null, "Plan"), table(["Workflow", "Draft", "Publish", "Activation", "Issues"], (s.workflows ?? []).map((e) => [
      e.key, e.draft, e.publish ?? "", e.activation ?? "", (e.issues ?? []).length ? `${e.issues.length}` : "",
    ]))];
    if (a.request?.workflows) {
      const current = new Map(((await get(`/v1/projects/${a.projectId}/export`)).items ?? []).filter((w) => w.key).map((w) => [w.key, w.definition]));
      for (const w of a.request.workflows) {
        out.push(h("h2", null, `${w.key}${current.has(w.key) ? ": current draft → requested" : " (new)"}`), diffView(current.get(w.key) ?? {}, w.definition));
      }
    }
    return out;
  }
  if (a.action === "run") {
    return [h("h2", null, "Run input"), a.request ? json(a.request.input ?? {}) : h("p", { class: "muted" }, `${s.inputBytes ?? 0} bytes (removed after the decision).`)];
  }
  return [h("h2", null, "Summary"), json(s)];
}

// evidenceView shows what speaks for publishing (ADR 0045 step 3): the
// traces the workflow was made from and the fixtures cocon ran.
function evidenceView(ev) {
  const succeeded = ev.traces.filter((t) => t.status === "succeeded").length;
  const passed = ev.fixtures.filter((f) => f.passed).length;
  const out = [h("h2", null, ev.task ? `Evidence: the task “${ev.task}”` : "Evidence")];
  if (ev.task) {
    out.push(h("p", null, `Agents did this task step by step; the workflow was made from ${ev.traces.length} trace${ev.traces.length === 1 ? "" : "s"}, ${succeeded} succeeded.`),
      table(["Outcome", "Trace", "Ended", "Note", "Calls"], ev.traces.map((t) => [
        badge(t.status), h("code", null, t.id), t.endedAt ? ago(t.endedAt) : "", t.note ?? "",
        (t.executions ?? []).map((id, i) => [i ? " " : null, link(`#/e/${id}`, String(i + 1))]),
      ])));
  }
  out.push(ev.fixtures.length ? h("p", null, `cocon ran ${ev.fixtures.length} fixture${ev.fixtures.length === 1 ? "" : "s"} against this draft when the agent asked: ${passed} passed.`)
    : h("div", { class: "notice" }, "The agent sent no fixtures with the request."));
  if (ev.fixtures.length) {
    out.push(table(["Result", "Fixture", "Data", "Details"], ev.fixtures.map((f) => [
      badge(f.passed ? "passed" : "failed"), f.executionId ? link(`#/e/${f.executionId}`, f.name) : f.name,
      f.recorded ? "as recorded in its trace" : f.trace ? "edited after the trace" : "written by the agent",
      f.error || (f.failed ?? []).join(", "),
    ])));
  }
  return out;
}

function decisionForm(a) {
  const comment = h("textarea", { placeholder: "Comment (optional, shown to the agent)", maxlength: 1000 });
  const status = h("div");
  const decide = async (verb) => {
    for (const b of buttons) b.disabled = true;
    status.replaceChildren(h("p", { class: "muted" }, verb === "approve" ? "Approving… cocon now runs the request as the agent." : "Rejecting…"));
    try {
      await api("POST", `/v1/approvals/${a.id}/${verb}`, { comment: comment.value });
      await refreshPending(a.projectId);
      route();
    } catch (e) {
      status.replaceChildren(errorBox(e));
      for (const b of buttons) b.disabled = false;
    }
  };
  const buttons = [
    h("button", { class: "primary", onclick: () => decide("approve") }, "Approve"),
    h("button", { class: "danger", onclick: () => decide("reject") }, "Reject"),
  ];
  return h("div", null, h("h2", null, "Decision"), h("div", { class: "panel" }, comment, h("div", { class: "row" }, buttons), status));
}

async function workflowsPage(pid) {
  const items = (await get(`/v1/projects/${pid}/workflows`)).items ?? [];
  renderTop(currentProject(pid), "workflows");
  show(h("h1", null, "Workflows"),
    table(["Name", "Key", "Published", "Active", "Draft updated"], items.map((w) => [
      [w.name, w.regression ? [" ", badge("regressed")] : null], w.key ?? "", w.publishedVersionId ? "yes" : "no", w.active ? "yes" : "no", ago(w.draftUpdatedAt ?? w.updatedAt),
    ]), (i) => go(`#/w/${items[i].id}`)));
}

async function workflowPage(id, cursor) {
  const wf = await get(`/v1/workflows/${id}`);
  currentProject(wf.projectId);
  renderTop(currentProject(wf.projectId), "workflows");
  const [state, execs] = await Promise.all([
    get(`/v1/workflows/${id}/state`).catch((e) => ({ error: e })),
    get(`/v1/workflows/${id}/executions?limit=25${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ""}`),
  ]);
  const items = execs.items ?? [];
  show(
    h("p", null, link(`#/p/${wf.projectId}/workflows`, "← Workflows")),
    h("h1", null, wf.name, wf.key ? h("span", { class: "muted" }, `  ${wf.key}`) : null),
    wf.regression ? regressionNotice(wf) : null,
    h("div", { class: "panel" }, h("dl", { class: "meta" },
      h("dt", null, "Published"), h("dd", null, wf.publishedVersionId ? h("code", null, wf.publishedVersionId) : "not published"),
      h("dt", null, "Active"), h("dd", null, activeControl(wf)),
      wf.task ? [h("dt", null, "Agent task"), h("dd", null, wf.task)] : null,
      h("dt", null, "Draft revision"), h("dd", null, String(wf.draftRevision)))),
    h("h2", null, "State"),
    state.error ? errorBox(state.error) : state.version === 0 ? h("p", { class: "muted" }, "No state saved yet.")
      : h("div", null, h("p", { class: "muted" }, `Version ${state.version}, saved ${ago(state.updatedAt)}`,
        state.executionId ? [" by execution ", link(`#/e/${state.executionId}`, shortId(state.executionId))] : " by a person"), json(state.state)),
    h("h2", null, "Executions"),
    table(["Status", "Mode", "Started", "Finished", "Execution"], items.map((e) => [
      badge(e.status), e.mode, when(e.createdAt), e.finishedAt ? ago(e.finishedAt) : "", h("code", null, shortId(e.id)),
    ]), (i) => go(`#/e/${items[i].id}`)),
    execs.nextCursor ? h("p", null, link(`#/w/${id}/${encodeURIComponent(execs.nextCursor)}`, "Older executions →")) : null);
}

// regressionNotice explains the flag of a failing crystallized workflow
// (ADR 0045 step 4), with a button to clear it without a new version.
function regressionNotice(wf) {
  const { since, executionId, failures } = wf.regression;
  const status = h("span");
  const button = h("button", {
    onclick: async () => {
      button.disabled = true;
      try {
        await api("DELETE", `/v1/workflows/${wf.id}/regression`);
        route();
      } catch (e) {
        status.replaceChildren(errorBox(e));
        button.disabled = false;
      }
    },
  }, "Clear the flag");
  return h("div", { class: "notice" },
    h("p", null, badge("regressed"), ` ${ago(since)}, after ${failures === 1 ? "a failed run" : `${failures} failed runs in a row`}: `, link(`#/e/${executionId}`, shortId(executionId)),
      `. Agents are told to do “${wf.task}” step by step again. The workflow stays published; publishing a new version clears the flag.`),
    h("div", { class: "row" }, button, h("span", { class: "muted" }, "if the workflow was not the cause, e.g. after an outage"), status));
}

// activeControl shows whether the workflow's triggers are live, with a
// button to switch them; activating needs a published version. A project
// policy may hold the change for approval (202).
function activeControl(wf) {
  const status = h("span");
  const verb = wf.active ? "deactivate" : "activate";
  const button = h("button", {
    class: wf.active ? "danger" : "primary",
    disabled: !wf.active && !wf.publishedVersionId,
    title: !wf.active && !wf.publishedVersionId ? "Publish a version first" : "",
    onclick: async () => {
      button.disabled = true;
      status.replaceChildren(h("span", { class: "muted" }, wf.active ? " Deactivating…" : " Activating…"));
      try {
        const r = await api("POST", `/v1/workflows/${wf.id}/${verb}`);
        if (r.status === 202 && r.data?.approval?.id) {
          status.replaceChildren(" Held for approval: ", link(`#/a/${r.data.approval.id}`, shortId(r.data.approval.id)));
          return;
        }
        route();
      } catch (e) {
        status.replaceChildren(errorBox(e));
        button.disabled = false;
      }
    },
  }, wf.active ? "Deactivate" : "Activate");
  return h("span", { class: "row" }, wf.active ? "yes " : "no ", button, status);
}

async function executionPage(id) {
  const ex = await get(`/v1/executions/${id}`);
  const wf = await get(`/v1/workflows/${ex.workflowId}`).catch(() => null);
  if (wf) currentProject(wf.projectId);
  renderTop(currentProject(wf?.projectId), "workflows");
  const runs = ex.nodeRuns ?? [];
  const detail = h("div");
  const openRun = async (r) => {
    detail.replaceChildren(h("p", { class: "muted" }, "Loading…"));
    try {
      const q = r.scope ? `?scope=${encodeURIComponent(r.scope)}` : "";
      const d = await get(`/v1/executions/${id}/node-runs/${encodeURIComponent(r.nodeId)}${q}`);
      fill(detail, h("h2", null, `Node ${r.nodeId}${r.scope ? ` (${r.scope})` : ""}`),
        d.pruned ? h("p", { class: "muted" }, "Outputs were removed by the retention policy.") : null,
        Object.entries(d.outputs ?? {}).map(([port, items]) => [h("h3", null, `${port} (${items.length} items)`), json(items)]),
        d.attempts?.length ? [h("h3", null, "Attempts"), json(d.attempts)] : null);
    } catch (e) {
      detail.replaceChildren(errorBox(e));
    }
  };
  show(
    h("p", null, wf ? link(`#/w/${wf.id}`, `← ${wf.name}`) : null),
    h("h1", null, "Execution ", h("code", null, shortId(ex.id)), " ", badge(ex.status)),
    h("div", { class: "panel" }, h("dl", { class: "meta" },
      h("dt", null, "Mode"), h("dd", null, ex.mode),
      h("dt", null, "Started"), h("dd", null, when(ex.createdAt)),
      ex.finishedAt ? [h("dt", null, "Finished"), h("dd", null, when(ex.finishedAt))] : null,
      ex.retryOf ? [h("dt", null, "Retry of"), h("dd", null, link(`#/e/${ex.retryOf}`, shortId(ex.retryOf)))] : null,
      ex.errorWorkflow ? [h("dt", null, "Error workflow"), h("dd", null, ex.errorWorkflow.status, ex.errorWorkflow.executionId ? [" ", link(`#/e/${ex.errorWorkflow.executionId}`, shortId(ex.errorWorkflow.executionId))] : null)] : null)),
    ex.error ? [h("h2", null, "Error"), json(ex.error)] : null,
    ex.stateAfter ? [h("h2", null, "Saved workflow state"), json(ex.stateAfter)] : null,
    h("h2", null, "Node runs"),
    table(["Node", "Status", "Items out", "Attempt", "Error"], runs.map((r) => [
      r.nodeId + (r.scope ? ` (${r.scope})` : ""), badge(r.status),
      Object.entries(r.itemCounts ?? {}).map(([p, n]) => `${p}: ${n}`).join(", "), String(r.attempt ?? ""),
      r.error ? (r.error.message ?? pretty(r.error)) : "",
    ]), (i) => openRun(runs[i])),
    h("p", { class: "muted" }, "Select a node run to see its output."),
    detail);
}

const vias = ["all", "api", "mcp", "approval", "engine"];

async function auditPage(pid, via = "all", cursor) {
  const names = await tokenNames(pid);
  const q = new URLSearchParams({ limit: "50" });
  if (via !== "all") q.set("via", via);
  if (cursor) q.set("cursor", cursor);
  const r = await get(`/v1/projects/${pid}/audit?${q}`);
  const items = r.items ?? [];
  renderTop(currentProject(pid), "audit");
  const who = (e) => e.tokenKind === "system" ? "cocon" : e.tokenKind === "agent" ? `agent ${names.get(e.tokenId) ?? shortId(e.tokenId)}`
    : e.userId === session.me?.id ? "you" : `person ${shortId(e.userId)}`;
  const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
  show(h("h1", null, "Audit log"),
    h("div", { class: "tabs" }, vias.map((v) => h("a", { href: `#/p/${pid}/audit/${v}`, class: v === via ? "active" : "" }, v))),
    table(["Time", "Who", "Via", "Action", "Targets", "Result"], items.map((e) => [
      h("span", { class: "nowrap" }, when(e.createdAt)), h("span", { class: "nowrap" }, who(e)), e.via, e.action,
      Object.entries(e.targets ?? {}).map(([k, v]) => `${k}=${uuid.test(v) ? shortId(v) : v.startsWith("sha256:") ? v.slice(0, 19) : v}`).join(" "),
      e.status === 202 && (e.targets?.location ?? "").startsWith("/v1/approvals/")
        ? [h("span", { class: "badge s-pending" }, "held"), " for approval"]
        : e.status ? [badge(e.status < 400 ? "succeeded" : "failed"), ` ${e.status}${e.errorCode ? ` ${e.errorCode}` : ""}`] : e.finishedAt ? "" : badge("running"),
    ])),
    r.nextCursor ? h("p", null, link(`#/p/${pid}/audit/${via}/${encodeURIComponent(r.nextCursor)}`, "Older entries →")) : null,
    h("p", { class: "muted" }, "Every agent request and every change by a person, written before it runs, and what cocon flags on its own (via engine). Request bodies are not stored (ADR 0030)."));
}

// --- router -----------------------------------------------------------------

let refreshTimer = 0;

async function route() {
  clearInterval(refreshTimer);
  const parts = location.hash.replace(/^#\/?/, "").split("/").map(decodeURIComponent);
  if (parts[0] === "login") return loginPage();
  if (!sessionStorage.getItem(TOKEN)) return go("#/login");
  try {
    await loadSession();
    const [kind, id, section, arg, arg2] = parts;
    switch (kind) {
      case "a": return await approvalPage(id);
      case "w": return await workflowPage(id, section);
      case "e": return await executionPage(id);
      case "p": {
        currentProject(id);
        if (session.pending === 0 || section !== "approvals") await refreshPending(id);
        if (section === "workflows") return await workflowsPage(id);
        if (section === "audit") return await auditPage(id, arg, arg2);
        await approvalsPage(id, arg);
        if (!arg || arg === "pending") refreshTimer = setInterval(() => { if (!document.hidden) approvalsPage(id, "pending").catch(() => {}); }, 15000);
        return;
      }
      default: {
        const p = currentProject();
        if (!p) {
          renderTop(null, "");
          return show(h("h1", null, "No projects"), h("p", { class: "muted" }, "You are not a member of any project yet."));
        }
        return go(`#/p/${p.id}/approvals`);
      }
    }
  } catch (e) {
    if (e.status === 401) return;
    show(errorBox(e));
  }
}

window.addEventListener("hashchange", route);
route();
