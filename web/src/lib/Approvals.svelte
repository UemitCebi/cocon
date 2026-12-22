<script lang="ts">
  import { onMount } from "svelte";
  import { api, result, type Model } from "./api";
  import { short, localTime } from "./diff";
  import { poll } from "./poll";
  import Review from "./Review.svelte";
  let { pid, parts }: { pid: string; parts: string[] } = $props();
  type Approval = Model["Approval"];
  const filters = [
    "pending",
    "approved",
    "rejected",
    "failed",
    "expired",
    "all",
  ] as const;
  let filter = $derived(filters.find((f) => f === parts[0]) ?? "pending");
  let id = $derived(parts[0] === "review" ? parts[1] : "");
  let base = $derived("#/p/" + pid + "/approvals");
  let rows = $state<Approval[]>(),
    next = $state(""),
    error = $state("");
  let agents = $state(new Map<string, string>());
  let review = $state<Approval>();
  function agent(a: Approval) {
    return agents.get(a.tokenId) ?? short(a.tokenId);
  }
  onMount(() => {
    const path = { id: pid };
    void result(api.GET("/v1/projects/{id}/agent-tokens", { params: { path } }))
      .then((r) => (agents = new Map(r.items.map((t) => [t.id, t.name]))))
      .catch(() => {});
    return poll(
      async () => {
        if (id) {
          const item = await result(
            api.GET("/v1/approvals/{id}", { params: { path: { id } } }),
          );
          if (item.projectId !== pid)
            throw Error("Select the project that owns this request.");
          if (!review || review.status === "pending") review = item;
          error = "";
          return item.status === "pending";
        }
        const data = await result(
          api.GET("/v1/projects/{id}/approvals", {
            params: {
              path,
              query: {
                status: filter === "all" ? undefined : filter,
                limit: 30,
                cursor: parts[1] || undefined,
              },
            },
          }),
        );
        rows = data.items ?? [];
        next = data.nextCursor ?? "";
        error = "";
        return filter === "pending" || filter === "all";
      },
      10000,
      (e) => (error = e),
    );
  });
</script>

{#if error}<p role="alert">{error}</p>{/if}
{#if id}
  <a href={base}>← Approvals</a>
  {#if review}<Review
      a={review}
      agent={agent(review)}
      update={(item) => (review = item)}
    />{:else if !error}<p>Loading request…</p>{/if}
{:else}
  <h1>Approvals</h1>
  <p>Review the actions agents requested before they run.</p>
  <nav class="tabs" aria-label="Filter by status">
    {#each filters as f}<a
        aria-current={filter === f ? "page" : undefined}
        href={base + "/" + f}
      >
        {f}
      </a>{/each}
  </nav>
  <div class="card queue">
    {#if !rows}<p>Loading requests…</p>
    {:else}
      {#each rows as row}
        <a class="item" href={base + "/review/" + row.id}>
          <span class="tag">{row.action}</span><strong>
            {row.summary.key ||
              row.summary.name ||
              row.summary.task ||
              row.summary.workflows?.map((w) => w.key).join(", ") ||
              row.action}
          </strong>
          <span>{agent(row)}</span><span>{row.status}</span><small>
            {row.status === "pending"
              ? "Expires " + localTime(row.expiresAt)
              : localTime(row.createdAt)}
          </small>
        </a>
      {:else}<h2>
          {filter === "pending"
            ? "No requests waiting"
            : "No matching requests"}
        </h2>
        <p>Requests covered by a project approval policy appear here.</p>{/each}
    {/if}
  </div>
  {#if next}<a href={base + "/" + filter + "/" + next}>Older requests →</a>{/if}
{/if}
