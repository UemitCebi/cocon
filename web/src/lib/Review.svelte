<script lang="ts">
  import { onMount } from "svelte";
  import { api, result, type Model } from "./api";
  import { pretty, localTime, short } from "./diff";
  import Diff from "./Diff.svelte";
  type Approval = Model["Approval"];
  let {
    a,
    agent,
    update,
  }: { a: Approval; agent: string; update: (value: Approval) => void } =
    $props();
  let s = $derived(a.summary),
    ev = $derived(s.evidence);
  let req = $derived(
    a.request as
      | {
          input?: unknown;
          workflows?: { key: string; definition: Model["Definition"] }[];
        }
      | undefined,
  );
  let comment = $state(""),
    busy = $state(false),
    error = $state(""),
    ready = $state(false),
    stale = $state(false);
  let before = $state<Model["Definition"]>(),
    after = $state<Model["Definition"]>();
  let drafts = $state(new Map<string, Model["Definition"]>()),
    credentials = $state(new Map<string, string>());
  let pending = $derived(a.status === "pending");
  let labels = $derived(
    after?.nodes.filter(
      (n) => !n.type.includes("Trigger") && n.id.startsWith("step"),
    ) ?? [],
  );
  let now = $state(Date.now());
  let effect = $derived(
    {
      publish: "Publish this draft as the live version",
      deploy: "Apply the deployment plan",
      run: "Start a workflow execution",
      act: "Run one node with project access",
    }[a.action],
  );
  onMount(() => {
    void prepare().catch((e) => (error = String(e)));
    const timer = setInterval(() => (now = Date.now()), 1000);
    return () => clearInterval(timer);
  });
  async function prepare() {
    const path = { id: a.projectId };
    if (a.action === "publish" && a.workflowId) {
      const id = a.workflowId;
      const wf = await result(
        api.GET("/v1/workflows/{id}", { params: { path: { id } } }),
      );
      if (s.publishedVersionId)
        before = (
          await result(
            api.GET("/v1/workflows/{id}/versions/{versionId}", {
              params: { path: { id, versionId: s.publishedVersionId } },
            }),
          )
        ).definition;
      stale =
        wf.draftRevision !== s.draftRevision ||
        (pending &&
          (wf.publishedVersionId ?? "") !== (s.publishedVersionId ?? ""));
      if (!stale) after = wf.draft;
      if (!after && !stale) throw Error("Draft unavailable");
      const list = await result(
        api.GET("/v1/projects/{id}/credentials", { params: { path } }),
      );
      credentials = new Map(list.items.map((c) => [c.id, c.name]));
    }
    if (a.action === "deploy" && req?.workflows) {
      const current = await result(
        api.GET("/v1/projects/{id}/export", { params: { path } }),
      );
      drafts = new Map(
        current.items.filter((w) => w.key).map((w) => [w.key!, w.definition]),
      );
    }
    ready = true;
  }
  async function decide(approve: boolean) {
    if (busy) return;
    busy = true;
    error = "";
    const options = { params: { path: { id: a.id } }, body: { comment } };
    try {
      update(
        await result(
          approve
            ? api.POST("/v1/approvals/{id}/approve", options)
            : api.POST("/v1/approvals/{id}/reject", options),
        ),
      );
    } catch (e) {
      error = String(e);
    } finally {
      busy = false;
    }
  }
</script>

<h1>
  {a.action === "act"
    ? "Run node"
    : a.action[0].toUpperCase() + a.action.slice(1)} · {s.key ||
    s.name ||
    s.task ||
    "Deployment"}
</h1>
<div class="item">
  <span class={["tag", { remove: a.status === "failed" }]}>
    {a.status}
  </span><strong>{agent}</strong><code title={a.tokenId}>
    {short(a.tokenId)}
  </code><span>Requested {localTime(a.createdAt)}</span>
</div>
<div class="review">
  <section>
    <div class="card">
      <h2>{effect}</h2>
      {#if s.message}<p>Agent message · {s.message}</p>{/if}
      {#if a.action === "publish"}<p>
          Revision {s.draftRevision} · {s.publishedVersionId
            ? "Replaces " + short(s.publishedVersionId)
            : "First publication"}
        </p>
      {:else if a.action === "deploy"}
        {#each s.workflows ?? [] as w}<div class="item">
            <strong>{w.key}</strong>{[w.draft, w.publish, w.activation]
              .filter(Boolean)
              .join(" · ")}{#each w.issues ?? [] as i}<p>{i.message}</p>{/each}
          </div>{/each}
      {:else}
        {#if a.action === "act"}<p>{s.type} · {s.task}</p>
          {#each Object.entries(s.credentials ?? {}) as [slot, name]}<p>
              Credential · {slot} → {name}
            </p>{/each}
          <h3>Parameters</h3>
          <pre>{pretty(s.params)}</pre>
        {:else}<p>Version {s.versionId}</p>{/if}
        <h3>Input</h3>
        <pre>{req ? pretty(req.input ?? {}) : "Removed after decision"}</pre>
      {/if}
      <details>
        <summary>Request details</summary><code>{a.method} {a.path}</code>
        <pre>{pretty(req ?? s)}</pre>
      </details>
    </div>
    {#if ev}
      <div class="card">
        <h2>Evidence {ev.task ? "· " + ev.task : ""}</h2>
        <div class="stats">
          {#if ev.traces.length}<div>
              <strong>
                {ev.traces.filter((t) => t.status === "succeeded").length} / {ev
                  .traces.length}
              </strong> Traces succeeded
            </div>{/if}
          <div>
            <strong>
              {ev.fixtures.filter((f) => f.passed).length} / {ev.fixtures
                .length}
            </strong> Fixtures passed
          </div>
          <div>
            <strong>{ev.fixtures.filter((f) => f.recorded).length}</strong> Match
            recordings
          </div>
        </div>
        {#if ev.fixtures.some((f) => !f.passed) || ev.traces.some((t) => t.status !== "succeeded")}<p
            role="alert"
          >
            Some evidence failed or could not be verified. Review the details
            before deciding.
          </p>{/if}
        {#each ev.fixtures as f}
          <div class="item">
            <span class={["tag", { remove: !f.passed }]}>
              {f.passed ? "Passed" : "Failed"}
            </span>
            {#if f.executionId}<a
                href="#/p/{a.projectId}/executions/{f.executionId}"
              >
                {f.name} ↗
              </a>{:else}{f.name}{/if}
            <span>
              {f.recorded ? "Recorded" : "Unverified data"}
            </span>{f.error ?? ""}
            {f.failed?.join(", ") ?? ""}
          </div>
        {:else}<p>No fixture results supplied.</p>{/each}
        {#each ev.traces as t}<div class="item">
            <code title={t.id}>{short(t.id)}</code>{t.status}
            {t.note ?? ""}
            {#each t.executions ?? [] as run, i}<a
                href="#/p/{a.projectId}/executions/{run}"
              >
                {labels[i]?.name || "Step " + (i + 1)} · {short(run)} ↗
              </a>{/each}
          </div>{/each}
      </div>
    {:else if a.action === "publish"}<p class="card">
        No trace or fixture evidence was supplied.
      </p>{/if}
    {#if stale}<p role="alert">
        {pending
          ? "This request is stale. Reject it and ask the agent to resubmit."
          : "The draft changed after this request. The current draft is omitted."}
      </p>
    {:else if after}<div class="card">
        <h2>Workflow changes</h2>
        <Diff {before} {after} names={credentials} />
      </div>{/if}
    {#if ready}{#each req?.workflows ?? [] as w}<div class="card">
          <h2>{w.key} · Draft changes</h2>
          <Diff before={drafts.get(w.key)} after={w.definition} />
        </div>{/each}{/if}
  </section>
  <div class="card decision">
    {#if pending}
      <h2>Decision</h2>
      <p>Expires {localTime(a.expiresAt)}</p>
      <p>
        Approving runs this request immediately with the agent’s current
        permissions.
      </p>
      <label>
        Comment (optional)<textarea rows="3" bind:value={comment}></textarea>
      </label>
      <button
        class="primary"
        onclick={() => decide(true)}
        disabled={!ready || busy || stale || now >= Date.parse(a.expiresAt)}
      >
        Approve {a.action}
      </button>
      <button
        onclick={() => decide(false)}
        disabled={busy || now >= Date.parse(a.expiresAt)}
      >
        Reject
      </button>
    {:else}
      <h2>Decision · {a.status}</h2>
      {#if a.decidedAt}<p>{localTime(a.decidedAt)}</p>{/if}
      <p>{a.comment ?? ""}</p>
      {#if a.resultStatus}<strong>Replay · HTTP {a.resultStatus}</strong>
        <pre>{pretty(a.result)}</pre>{/if}
    {/if}
    {#if error}<p role="alert">{error}</p>{/if}
  </div>
</div>
