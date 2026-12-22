<script lang="ts">
  import { onMount } from "svelte";
  import { api, result, type Model } from "./api";
  import { pretty, localTime, short } from "./diff";
  let { pid, tenantAdmin }: { pid: string; tenantAdmin: boolean } = $props();
  let via = $state<Model["AuditEvent"]["via"] | "">(""),
    tokenId = $state(""),
    tenant = $state(false);
  let rows = $state<Model["AuditEvent"][]>([]),
    tokens = $state<Model["AgentToken"][]>([]),
    next = $state(""),
    busy = $state(false),
    error = $state("");
  async function load(cursor?: string) {
    if (busy) return;
    busy = true;
    error = "";
    try {
      const query = {
        via: via || undefined,
        tokenId: tokenId || undefined,
        cursor,
        limit: 40,
      };
      const data = tenant
        ? await result(api.GET("/v1/audit", { params: { query } }))
        : await result(
            api.GET("/v1/projects/{id}/audit", {
              params: { path: { id: pid }, query },
            }),
          );
      rows = cursor ? [...rows, ...data.items] : (data.items ?? []);
      next = data.nextCursor ?? "";
    } catch (e) {
      error = String(e);
    } finally {
      busy = false;
    }
  }
  onMount(() => {
    const [, , , , source, cursor] = location.hash.split("/");
    via =
      (["api", "mcp", "engine", "approval"] as const).find(
        (v) => v === source,
      ) ?? "";
    void load(cursor);
    void result(
      api.GET("/v1/projects/{id}/agent-tokens", {
        params: { path: { id: pid } },
      }),
    )
      .then((r) => (tokens = r.items ?? []))
      .catch(() => {});
  });
</script>

<h1>Audit log</h1>
<form
  class="item"
  onsubmit={(e) => {
    e.preventDefault();
    void load();
  }}
>
  <label>
    Source<select bind:value={via}>
      <option value="">
        All
      </option>{#each ["api", "mcp", "approval", "engine"] as v}<option>
          {v}
        </option>{/each}
    </select>
  </label>
  <label>
    Agent<select bind:value={tokenId}>
      <option value="">All actors</option>{#each tokens as t}<option
          value={t.id}
        >
          {t.name}
        </option>{/each}
    </select>
  </label>
  {#if tenantAdmin}<label>
      <input type="checkbox" bind:checked={tenant} />Entire tenant
    </label>{/if}
  <button disabled={busy}>Apply filters</button>
</form>
{#if error}<p role="alert">{error}</p>{/if}
<div class="card">
  {#each rows as row}<details>
      <summary>
        {localTime(row.createdAt)} · {row.via} · {row.action} · {row.status ??
          "Pending"}
      </summary>
      <p>
        {tokens.find((t) => t.id === row.tokenId)?.name ??
          (row.userId ? short(row.userId) : row.tokenKind)} · {row.error ?? ""}
      </p>
      <pre>{pretty(row)}</pre>
    </details>
  {:else}<p>{busy ? "Loading events…" : "No matching events."}</p>{/each}
  {#if next}<button disabled={busy} onclick={() => load(next)}>
      Older events
    </button>{/if}
</div>
