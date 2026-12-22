<script lang="ts">
  import { onMount } from "svelte";
  import { api, result, type Model } from "./api";
  import { pretty, short, localTime } from "./diff";
  import { poll } from "./poll";
  import Graph from "./Graph.svelte";
  let { project, id }: { project: Model["Project"]; id: string } = $props();
  let params = $derived({ path: { id } }),
    base = $derived("#/p/" + project.id);
  let ex = $state<Model["Execution"]>(),
    definition = $state<Model["Definition"]>(),
    detail = $state<Model["NodeRun"]>();
  let error = $state(""),
    busy = $state(false),
    input = $state("{}");
  let live = $derived(ex?.status === "running" || ex?.status === "waiting");
  let selected = 0;
  async function refresh() {
    const item = await result(api.GET("/v1/executions/{id}", { params }));
    if (!ex) {
      const wf = await result(
        api.GET("/v1/workflows/{id}", {
          params: { path: { id: item.workflowId } },
        }),
      );
      if (wf.projectId !== project.id) throw Error("Project mismatch");
      ex = item;
      definition = (
        await result(
          api.GET("/v1/workflows/{id}/versions/{versionId}", {
            params: {
              path: { id: item.workflowId, versionId: item.versionId },
            },
          }),
        ).catch(() => undefined)
      )?.definition;
    } else ex = item;
    return item.status === "running" || item.status === "waiting";
  }
  onMount(() => poll(refresh, 2000, (e) => (error = e)));
  async function inspect(run?: Model["NodeRunSummary"]) {
    if (!run) return;
    const seq = ++selected;
    error = "";
    detail = undefined;
    try {
      const value = await result(
        api.GET("/v1/executions/{id}/node-runs/{nodeId}", {
          params: {
            path: { id, nodeId: run.nodeId },
            query: { scope: run.scope },
          },
        }),
      );
      if (seq === selected) detail = value;
    } catch (e) {
      if (seq === selected) error = String(e);
    }
  }
  async function control(verb: "cancel" | "retry" | "resume", nodeId = "") {
    if (busy) return;
    if (
      verb === "retry" &&
      !confirm(
        "Retry from " +
          nodeId +
          " on the same version? Successful independent outputs are reused. Downstream and failed steps run again and may repeat side effects.",
      )
    )
      return;
    if (
      verb === "cancel" &&
      !confirm("Cancel this execution? Completed effects remain.")
    )
      return;
    busy = true;
    error = "";
    try {
      if (verb === "retry") {
        const started = await result(
          api.POST("/v1/executions/{id}/retry", {
            params,
            body: { fromNodeId: nodeId },
          }),
        );
        location.hash = base + "/executions/" + started.executionId;
      } else {
        if (verb === "cancel")
          await result(api.POST("/v1/executions/{id}/cancel", { params }));
        else
          await result(
            api.POST("/v1/executions/{id}/resume", {
              params,
              body: { nodeId, data: JSON.parse(input) },
            }),
          );
        await refresh();
      }
    } catch (e) {
      error = String(e);
    } finally {
      busy = false;
    }
  }
</script>

{#if error}<p role="alert">{error}</p>{/if}
{#if ex}
  <a href={base + "/workflows/" + ex.workflowId}>← Workflow</a>
  <h1>Execution {short(id)}</h1>
  <div class="item">
    <span class={["tag", { remove: ex.status === "failed" }]}>
      {ex.status}
    </span>{ex.mode} · {localTime(ex.createdAt)}
    {#if ex.finishedAt}
      → {localTime(ex.finishedAt)}{/if}
    {#if ex.retryOf}<a href={base + "/executions/" + ex.retryOf}>
        Retry of {short(ex.retryOf)}
      </a>{/if}
    {#if live && project.role !== "viewer"}<button
        disabled={busy}
        onclick={() => control("cancel")}
      >
        Cancel execution
      </button>{/if}
  </div>
  {#if ex.error}<pre>{pretty(ex.error)}</pre>{/if}
  {#if ex.errorWorkflow}<p>
      Error workflow · {ex.errorWorkflow.status}
      {ex.errorWorkflow.failure ?? ""}
      {#if ex.errorWorkflow.executionId}<a
          href={base + "/executions/" + ex.errorWorkflow.executionId}
        >
          Open run
        </a>{/if}
    </p>{/if}
  {#if ex.stateAfter}<details>
      <summary>Saved workflow state</summary>
      <pre>{pretty(ex.stateAfter)}</pre>
    </details>{/if}
  {#if definition}<Graph
      {definition}
      runs={ex.nodeRuns}
      select={(key) => inspect(ex?.nodeRuns?.find((r) => r.nodeId === key))}
    />{/if}
  <div class="card">
    <h2>Node runs</h2>
    {#each ex.nodeRuns ?? [] as r}
      <div class="item">
        <button onclick={() => inspect(r)}>{r.nodeId} {r.scope ?? ""}</button>
        <span class="tag">{r.status}</span>Attempt {r.attempt} · {Object.values(
          r.itemCounts ?? {},
        ).reduce((a, b) => a + b, 0)} items
        {r.reused ? " · Reused" : ""}{r.crashRecoveries
          ? " · Recovered " + r.crashRecoveries
          : ""}
        {#if r.error}<pre>{pretty(r.error)}</pre>{/if}
        {#if project.role !== "viewer"}
          {#if !live && !r.scope && !definition?.nodes
              .find((n) => n.id === r.nodeId)
              ?.type.toLowerCase()
              .includes("trigger")}
            <button disabled={busy} onclick={() => control("retry", r.nodeId)}>
              Retry from {r.nodeId}
            </button>
          {:else if r.status === "waiting"}<label>
              Resume data (JSON)<textarea bind:value={input}></textarea>
            </label><button
              disabled={busy}
              onclick={() => control("resume", r.nodeId)}
            >
              Resume
            </button>{/if}
        {/if}
      </div>{/each}
  </div>
  {#if detail}
    <div class="card">
      <h2>Outputs · {detail.nodeId}</h2>
      {#if detail.pruned}<p>
          Outputs were removed by the retention policy.
        </p>{:else}<pre>{pretty(detail.outputs)}</pre>{/if}
      <details>
        <summary>Inputs, attempts and metrics</summary>
        <pre>{pretty({
            inputs: detail.inputs,
            attempts: detail.attempts,
            metrics: detail.metrics,
            binary: detail.binary,
          })}</pre>
      </details>
    </div>
  {/if}
{:else if !error}<p>Loading execution…</p>{/if}
