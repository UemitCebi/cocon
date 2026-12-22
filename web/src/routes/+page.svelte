<script lang="ts">
  import { page } from "$app/state";
  import { poll } from "$lib/poll";
  import Workflows from "$lib/Workflows.svelte";
  import Execution from "$lib/Execution.svelte";
  import Approvals from "$lib/Approvals.svelte";
  import { onMount } from "svelte";
  import { api, key, clearSession, result, type Model } from "$lib/api";
  import { sections } from "$lib/navigation";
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
    } catch (e) {
      error = String(e);
    } finally {
      password = "";
      busy = false;
    }
  }
  function choose(id: string) {
    selected = id;
    sessionStorage.setItem("cocon.project", id);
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
              location.hash = "/";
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
          {#if current?.role === "admin"}<a href="/ui/#/p/{current.id}/audit">
              Audit log ↗
            </a>{/if}
        </nav>
      {/if}
      <div class="mt-auto grid gap-3">
        {@render appearance()}
        <p>{me.email}</p>
        <button onclick={logout}>Sign out</button>
      </div>
    </aside>
    <main>
      <header>
        <span>{tenant} / {current?.name}</span><a href="/ui/">Classic view ↗</a>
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
      {:else if project}
        <h1>{project.name}</h1>
        <p>Your role · {project.role}</p>
        <div class="card">
          <h2>Review activity</h2>
          <p>
            Open the classic view to inspect {project.role === "admin"
              ? "agent requests, runs and audit events"
              : "workflow runs"} in this project.
          </p>
          <a
            class="primary"
            href="{project.role === 'admin'
              ? ''
              : '/ui/'}#/p/{selected}/{project.role === 'admin'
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
