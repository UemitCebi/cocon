<script lang="ts">
  import { page } from "$app/state";
  import { poll } from "../lib/poll";
  import Workflows from "../lib/Workflows.svelte";
  import Execution from "../lib/Execution.svelte";
  import Access from "../lib/Access.svelte";
  import Credentials from "../lib/Credentials.svelte";
  import Audit from "../lib/Audit.svelte";
  import Settings from "../lib/Settings.svelte";
  import Approvals from "../lib/Approvals.svelte";
  import { onMount } from "svelte";
  import { api, key, clearSession, result, type Model } from "../lib/api";
  import { sections } from "../lib/navigation";
  import "../style.css";
  let theme = $state(localStorage.getItem("cocon.theme") || "system");
  let tenant = $state(localStorage.getItem("cocon.tenant") || "");
  let email = $state(""),
    password = $state(""),
    error = $state(""),
    busy = $state(false);
  let me = $state<Model["User"]>();
  let projects = $state<Model["Project"][]>([]);
  let selected = $state(sessionStorage.getItem("cocon.project") || "");
  let project = $derived(projects.find((p) => p.id === selected));
  let route = $derived(page.url.hash.slice(2).split("/"));
  let current = $derived(projects.find((p) => p.id === route[1]) ?? project);
  let count = $state("");
  $effect(() => {
    const id = current?.id;
    const locationKey = page.url.hash;
    count = "";
    if (current?.role !== "admin" || !id) return;
    let active = true;
    const stop = poll(
      async () => {
        const data = await result(
          api.GET("/v1/projects/{id}/approvals", {
            params: { path: { id }, query: { status: "pending", limit: 100 } },
          }),
        );
        if (active && locationKey === page.url.hash)
          count = data.items?.length
            ? String(data.items.length) + (data.nextCursor ? "+" : "")
            : "";
        return true;
      },
      10000,
      () => {
        count = "";
      },
    );
    return () => {
      active = false;
      stop();
    };
  });
  function links(role: string): Record<string, string> {
    return {
      ...(role === "admin"
        ? { tokens: "Agent tokens", policies: "Approval policies" }
        : {}),
      ...(["admin", "editor"].includes(role)
        ? { credentials: "Credentials" }
        : {}),
      ...(role === "admin"
        ? {
            members: "Members",
            settings: "Project settings",
            audit: "Audit log",
          }
        : {}),
      password: "Change password",
    };
  }
  let logged = $state(!!sessionStorage.getItem(key));
  $effect(() => {
    document.documentElement.dataset.theme = theme;
    localStorage.setItem("cocon.theme", theme);
  });
  onMount(() => {
    if (logged) void load();
  });
  async function load() {
    busy = true;
    error = "";
    try {
      if (!logged) {
        const login = await result(
          api.POST("/v1/auth/login", {
            body: { tenant: tenant.trim(), email: email.trim(), password },
          }),
        );
        sessionStorage.setItem(key, login.token);
        logged = true;
      }
      const [user, org, list] = await Promise.all([
        result(api.GET("/v1/me")),
        result(api.GET("/v1/tenant")),
        result(api.GET("/v1/projects")),
      ]);
      tenant = org.slug;
      localStorage.setItem("cocon.tenant", tenant);
      projects = list.items ?? [];
      choose(
        projects.find((p) => p.id === selected)?.id ?? projects[0]?.id ?? "",
      );
      me = user;
      if (
        !location.hash ||
        location.hash === "#/login" ||
        location.hash === "#/"
      )
        home(selected);
      else await translateLink();
    } catch (e) {
      error = String(e);
    } finally {
      password = "";
      busy = false;
    }
  }
  function home(id: string) {
    const target = projects.find((p) => p.id === id);
    if (target)
      location.replace(
        "#/p/" +
          id +
          "/" +
          (target.role === "admin" ? "approvals" : "workflows"),
      );
  }
  async function translateLink() {
    const [kind, id, extra] = location.hash.slice(2).split("/");
    if (kind === "oauth2") {
      const pending = sessionStorage.getItem("cocon.connect");
      sessionStorage.removeItem("cocon.connect");
      if (!pending)
        throw Error(
          "No connection pending. Return to Credentials and connect again.",
        );
      const attempt = JSON.parse(pending);
      try {
        await result(
          api.POST("/v1/oauth2/{id}/finish", {
            params: { path: { id: attempt.id } },
          }),
        );
      } finally {
        location.replace("#/p/" + attempt.pid + "/credentials");
      }
      return;
    }
    if (!id || !["a", "w", "e"].includes(kind)) return;
    const params = { path: { id } };
    if (kind === "a") {
      const a = await result(api.GET("/v1/approvals/{id}", { params }));
      location.replace("#/p/" + a.projectId + "/approvals/review/" + id);
      return;
    }
    const wid =
      kind === "w"
        ? id
        : (await result(api.GET("/v1/executions/{id}", { params }))).workflowId;
    const wf = await result(
      api.GET("/v1/workflows/{id}", { params: { path: { id: wid } } }),
    );
    location.replace(
      "#/p/" +
        wf.projectId +
        "/" +
        (kind === "w" ? "workflows/" : "executions/") +
        id +
        (kind === "w" && extra ? "/" + extra : ""),
    );
  }
  function choose(id: string) {
    selected = id;
    sessionStorage.setItem("cocon.project", id);
  }
  async function createProject() {
    const name = prompt("New project name")?.trim();
    if (!name) return;
    try {
      const data = await result(api.POST("/v1/projects", { body: { name } }));
      choose(data.id);
      location.hash = "/";
      await load();
    } catch (e) {
      error = String(e);
    }
  }
  async function logout() {
    try {
      await api.POST("/v1/auth/logout");
    } finally {
      clearSession();
    }
  }
</script>

{#snippet brand()}
  <div class="brand">
    <svg
      aria-hidden="true"
      width="32"
      height="32"
      viewBox="0 0 32 32"
      fill="none"
      stroke="currentColor"
      stroke-width="3"
    >
      <rect
        x="4"
        y="4"
        width="17"
        height="24"
        rx="8.5"
        transform="rotate(30 12 16)"
      /><rect
        x="11"
        y="4"
        width="17"
        height="24"
        rx="8.5"
        transform="rotate(30 20 16)"
      />
    </svg>cocon
  </div>
{/snippet}
{#snippet appearance()}
  <label>
    Appearance<select bind:value={theme}>
      <option value="system">System</option><option value="light">
        Light
      </option><option value="dark">Dark</option>
    </select>
  </label>
{/snippet}
{#if !me}
  <main class="welcome">
    <div class="card login">
      {@render brand()}
      <h1>{logged ? "Opening workspace" : "Sign in"}</h1>
      {#if error}<p role="alert">{error}</p>{/if}
      {#if !logged}
        <form
          onsubmit={(e) => {
            e.preventDefault();
            void load();
          }}
        >
          <label>
            Tenant<input
              bind:value={tenant}
              autocomplete="organization"
              required
            />
          </label>
          <label>
            Email<input
              type="email"
              bind:value={email}
              autocomplete="username"
              required
            />
          </label>
          <label>
            Password<input
              type="password"
              bind:value={password}
              autocomplete="current-password"
              required
            />
          </label>
          <button class="primary" disabled={busy}>
            {busy ? "Signing in…" : "Sign in"}
          </button>
        </form>
      {:else if error}<button onclick={load}>Try again</button><button
          onclick={logout}
        >
          Sign out
        </button>{/if}
      {@render appearance()}
    </div>
  </main>
{:else}
  <div class="shell">
    <aside>
      {@render brand()}
      <p>{tenant}</p>
      {#if project}
        <label>
          Project<select
            value={current?.id}
            onchange={(e) => {
              choose(e.currentTarget.value);
              home(selected);
            }}
          >
            {#each projects as p}<option value={p.id}>{p.name}</option>{/each}
          </select>
        </label>
        <nav aria-label="Project">
          <a href="#/">Overview</a>
          {#if current?.role === "admin"}<a
              href="#/p/{current.id}/approvals"
              aria-current={route[2] === "approvals" ? "page" : undefined}
            >
              Approvals {#if count}<span class="tag">{count}</span>{/if}
            </a>{/if}
          <a
            href="#/p/{current?.id}/workflows"
            aria-current={route[2] === "workflows" ? "page" : undefined}
          >
            Workflows
          </a>
          {#if current}
            {#each Object.entries(links(current.role)) as [path, label]}
              <a
                href="#/p/{current.id}/{path}"
                aria-current={route[2] === path ? "page" : undefined}
              >
                {label}
              </a>
            {/each}{/if}
        </nav>
      {/if}
      <button onclick={createProject}>New project</button>
      <div class="mt-auto grid gap-3">
        {@render appearance()}
        <p>{me.email}</p>
        <button onclick={logout}>Sign out</button>
      </div>
    </aside>
    <main>
      {#if error}<p role="alert">{error}</p>{/if}
      <header>
        <span>{tenant} / {current?.name}</span><span>{current?.role}</span>
      </header>
      {#if current?.role === "admin" && route[2] === "approvals" && route[1] === current.id}
        {#key page.url.hash}<Approvals
            pid={current.id}
            parts={route.slice(3)}
          />{/key}
      {:else if current && route[1] === current.id && route[2] === "workflows"}
        {#key page.url.hash}<Workflows
            project={current}
            parts={route.slice(3)}
          />{/key}
      {:else if current && route[1] === current.id && route[2] === "executions"}
        {#key page.url.hash}<Execution project={current} id={route[3]} />{/key}
      {:else if current && route[1] === current.id && Object.hasOwn(links(current.role), route[2])}
        {#key page.url.hash}
          {#if route[2] === "tokens" || route[2] === "policies"}<Access
              pid={current.id}
              policies={route[2] === "policies"}
            />
          {:else if route[2] === "credentials"}<Credentials pid={current.id} />
          {:else if route[2] === "audit"}<Audit
              pid={current.id}
              tenantAdmin={me.tenantRole !== "member"}
            />
          {:else}<Settings project={current} {me} section={route[2]} />{/if}
        {/key}
      {:else if project}
        <h1>{project.name}</h1>
        <p>Your role · {project.role}</p>
        <div class="card">
          <h2>Review activity</h2>
          <p>
            Inspect {project.role === "admin"
              ? "agent requests, runs and audit events"
              : "workflow runs"} in this project.
          </p>
          <a
            class="primary"
            href="#/p/{selected}/{project.role === 'admin'
              ? 'approvals'
              : 'workflows'}"
          >
            Open {sections(project.role)[0]} →
          </a>
        </div>
      {:else}<h1>No projects</h1>
        <p>Ask a project administrator for access.</p>{/if}
    </main>
  </div>
{/if}
