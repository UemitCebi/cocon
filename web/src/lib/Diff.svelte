<script lang="ts">
  import { pretty, lineDiff, changes, type NodeInfo } from "./diff";
  import type { Model } from "./api";
  let {
    before,
    after,
    names = new Map<string, string>(),
  }: {
    before?: Model["Definition"];
    after: Model["Definition"];
    names?: Map<string, string>;
  } = $props();
  let nodes = $derived(
    changes((before?.nodes ?? []) as NodeInfo[], after.nodes as NodeInfo[]),
  );
  let lines = $derived(lineDiff(pretty(before ?? {}), pretty(after)));
</script>

{#each nodes as change}
  <div class="item">
    <span class="tag">{change.kind}</span><strong>
      {change.node.name || change.node.id}
    </strong><code>{change.node.type}</code>
    {#each Object.values(change.node.credentials ?? {}) as ref}<span>
        Credential · {ref.name ?? names.get(ref.id ?? "") ?? ref.id}
      </span>{/each}
    {#if change.node.type.startsWith("http.request")}<code>
        {String(change.node.params?.method ?? "GET")}
        {String(change.node.params?.url ?? "")}
      </code>{/if}
  </div>
{:else}<p>
    No node changes. Check settings and connections in the diff.
  </p>{/each}
<details>
  <summary>
    Exact JSON diff · +{lines.filter((l) => l.op === "+").length} −{lines.filter(
      (l) => l.op === "-",
    ).length}
  </summary>
  <pre>{#each lines as l}<span
        class={{ add: l.op === "+", remove: l.op === "-" }}
        >{l.op} {l.text}{"\n"}</span
      >{/each}</pre>
</details>
