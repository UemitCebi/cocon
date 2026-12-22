<script lang="ts">
  import { onMount } from "svelte";
  import { api, result, type Model } from "./api";
  import { pretty, localTime, short } from "./diff";
  import Graph from "./Graph.svelte";
  import Diff from "./Diff.svelte";
  let { project, parts }: { project: Model["Project"]; parts: string[] } =
    $props();
  let base = $derived("#/p/" + project.id + "/workflows"),
    id = $derived(parts[0]),
    params = $derived({ path: { id } });
  let edit = $derived(["editor", "admin"].includes(project.role));
  let workflows = $state<Model["Workflow"][]>(),
    wf = $state<Model["Workflow"]>(),
    versions = $state<Model["Version"][]>([]),
    savedState = $state<Model["WorkflowState"]>();
  let publications = $state<Model["Publication"][]>([]);
  let executions = $state<Model["Execution"][]>([]),
    next = $state(""),
    error = $state(""),
    busy = $state(false),
    notice = $state("");
  let left = $state(""),
    right = $state(""),
    input = $state("{}"),
    message = $state("");
  let definitions = $state<Record<string, Model["Definition"]>>({});
  async function version(v: string) {
    if (v && !definitions[v]) {
      const value = await result(
        api.GET("/v1/workflows/{id}/versions/{versionId}", {
          params: { path: { id, versionId: v } },
        }),
      );
      if (value.definition) definitions[v] = value.definition;
    }
  }
  async function load() {
    if (!id) {
      workflows =
        (
          await result(
            api.GET("/v1/projects/{id}/workflows", {
              params: { path: { id: project.id } },
            }),
          )
        ).items ?? [];
      return;
    }
    const current = await result(api.GET("/v1/workflows/{id}", { params }));
    if (current.projectId !== project.id) throw Error("Project mismatch");
    wf = current;
    const [history, runs, saved, log] = await Promise.all([
      result(api.GET("/v1/workflows/{id}/versions", { params })),
      result(
        api.GET("/v1/workflows/{id}/executions", {
          params: {
            ...params,
            query: { cursor: parts[1] || undefined, limit: 30 },
          },
        }),
      ),
      result(api.GET("/v1/workflows/{id}/state", { params })),
      result(api.GET("/v1/workflows/{id}/publications", { params })),
    ]);
    publications = log.items ?? [];
    versions = history.items ?? [];
    executions = runs.items ?? [];
    next = runs.nextCursor ?? "";
    savedState = saved;
    left = wf.publishedVersionId ?? "";
    right = "";
    await version(left);
  }
  async function action(fn: () => Promise<unknown>) {
    if (busy) return;
    busy = true;
    error = "";
    notice = "";
    try {
      await fn();
    } catch (e) {
      error = String(e);
    } finally {
      busy = false;
    }
  }
  onMount(() => {
    void action(load);
  });
  async function change(verb: string) {
    if (!wf || !confirm(verb + " " + wf.name + "?")) return;
    await action(async () => {
      switch (verb) {
        case "Publish":
          await result(
            api.POST("/v1/workflows/{id}/publish", {
              params,
              body: { message },
            }),
          );
          break;
        case "Roll back to " + short(right):
          await result(
            api.POST("/v1/workflows/{id}/rollback", {
              params,
              body: { versionId: right },
            }),
          );
          break;
        case "Clear regression for":
          await result(api.DELETE("/v1/workflows/{id}/regression", { params }));
          break;
        case "Activate":
          await result(api.POST("/v1/workflows/{id}/activate", { params }));
          break;
        case "Deactivate":
          await result(api.POST("/v1/workflows/{id}/deactivate", { params }));
          break;
        default:
          throw Error("Unknown action");
      }
      await load();
      notice = "Workflow updated";
    });
  }
  async function run() {
    await action(async () => {
      const started = await result(
        api.POST("/v1/workflows/{id}/executions", {
          params,
          body: { input: JSON.parse(input) },
        }),
      );
      if ("executionId" in started)
        location.hash =
          "#/p/" + project.id + "/executions/" + started.executionId;
      else notice = "Approval pending " + started.approval.id;
    });
  }
</script>

{#if error}<p role="alert">{error}</p>{/if}
{#if notice}<p role="status">{notice}</p>{/if}
{#if !id}
  <h1>Workflows</h1>
  <div class="card">
    {#each workflows ?? [] as w}<a class="item" href={base + "/" + w.id}>
        <strong>{w.name}</strong>{w.key ?? ""}
        {#if w.regression}<span class="tag remove">Regressed</span>{/if}<span
          class="tag"
        >
          {w.active ? "Active" : w.publishedVersionId ? "Published" : "Draft"}
        </span>
      </a>
    {:else}<p>
        {workflows
          ? "No workflows yet. Deploy a draft with cocon deploy."
          : "Loading workflows…"}
      </p>{/each}
  </div>
{:else if wf}
  <a href={base}>← Workflows</a>
  <h1>{wf.name}</h1>
  <div class="item">
    {wf.key ?? ""} · Revision {wf.draftRevision} · {wf.publishedVersionId
      ? "Published " + short(wf.publishedVersionId)
      : "Unpublished"} · {wf.active ? "Active" : "Inactive"}
    {#if edit}<button
        disabled={busy || !wf.publishedVersionId}
        onclick={() => change(wf?.active ? "Deactivate" : "Activate")}
      >
        {wf.active ? "Deactivate" : "Activate"}
      </button>{/if}
  </div>
  {#if wf.task}<p>Agent task · {wf.task}</p>{/if}
  {#if wf.regression}<div class="card">
      <h2>Regression flagged</h2>
      <p>
        Agents now work step by step. This workflow stays published. <a
          href="#/p/{project.id}/executions/{wf.regression.executionId}"
        >
          Inspect the failed run
        </a>
      </p>
      {#if edit}<button onclick={() => change("Clear regression for")}>
          Clear flag
        </button>{/if}
    </div>{/if}
  <div class="card">
    <h2>Executions</h2>
    {#if project.role !== "viewer" && wf.publishedVersionId}<details>
        <summary>Run published version</summary><label>
          JSON input<textarea bind:value={input}></textarea>
        </label><button class="primary" onclick={run} disabled={busy}>
          Run now
        </button>
      </details>{/if}
    {#each executions as ex}<a
        class="item"
        href="#/p/{project.id}/executions/{ex.id}"
      >
        <span class={["tag", { remove: ex.status === "failed" }]}>
          {ex.status}
        </span>{ex.mode} · {localTime(ex.createdAt)}<code>{short(ex.id)}</code>
      </a>{:else}<p>No executions yet.</p>{/each}
    {#if next}<a href={base + "/" + id + "/" + next}>Older executions →</a>{/if}
    <details>
      <summary>Saved state</summary>
      <pre>{savedState?.version
          ? pretty(savedState)
          : "No state saved yet."}</pre>
    </details>
  </div>
  {#if wf.draft}
    <div class="card">
      <h2>Versions</h2>
      <details>
        <summary>Publication history</summary>{#each publications as entry}<div
            class="item"
          >
            {localTime(entry.createdAt)} · {entry.action} · {short(
              entry.versionId,
            )}
          </div>{:else}<p>No publications</p>{/each}
      </details>
      <div class="item">
        <label>
          Compare from<select
            bind:value={left}
            onchange={(e) => {
              const v = e.currentTarget.value;
              void action(() => version(v));
            }}
          >
            <option value="">Empty</option>{#each versions as v}<option
                value={v.id}
              >
                {short(v.id)} · {localTime(v.createdAt)}
              </option>{/each}
          </select>
        </label>
        <label>
          Compare to<select
            bind:value={right}
            onchange={(e) => {
              const v = e.currentTarget.value;
              void action(() => version(v));
            }}
          >
            <option value="">Draft</option>{#each versions as v}<option
                value={v.id}
              >
                {short(v.id)} · {v.message || localTime(v.createdAt)}
              </option>{/each}
          </select>
        </label>
      </div>
      {#if (!left || definitions[left]) && (!right || definitions[right])}
        <Diff
          before={definitions[left]}
          after={right ? definitions[right] : wf.draft}
        />
        {#if edit}
          {#if !right}<label>
              Publication message<input bind:value={message} />
            </label><button
              disabled={busy}
              class="primary"
              onclick={() => change("Publish")}
            >
              Publish
            </button>
          {:else if right !== wf.publishedVersionId && versions.find((v) => v.id === right)?.kind === "published"}
            <button onclick={() => change("Roll back to " + short(right))}>
              Roll back to {short(right)}
            </button>{/if}
        {/if}
      {/if}
    </div>
    <div class="card">
      <h2>Draft graph</h2>
      <Graph definition={wf.draft} />
      <details>
        <summary>Nodes and connections</summary>
        <pre>{pretty(wf.draft)}</pre>
      </details>
    </div>
  {/if}
{/if}
