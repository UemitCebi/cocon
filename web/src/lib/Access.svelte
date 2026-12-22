<script lang="ts">
  import { onMount } from "svelte";
  import { api, result, type Model } from "./api";
  import { pretty, localTime } from "./diff";
  let { pid, policies }: { pid: string; policies: boolean } = $props();
  type Action = Model["ApprovalPolicy"]["action"];
  type Capability = Model["AgentToken"]["capabilities"][number];
  let params = $derived({ path: { id: pid } });
  let tokens = $state<Model["AgentToken"][]>([]),
    rules = $state<Model["ApprovalPolicy"][]>([]),
    flows = $state<Model["Workflow"][]>([]),
    creds = $state<Model["Credential"][]>([]);
  let name = $state(""),
    caps = $state<Capability[]>([]),
    workflows = $state<string[]>([]),
    types = $state(""),
    allowed = $state<string[]>([]),
    expires = $state(""),
    action = $state<Action>("publish"),
    notify = $state(""),
    duration = $state("24h");
  let error = $state(""),
    busy = $state(false),
    open = $state(false),
    secret = $state("");
  const capabilities = ["invoke", "diagnose", "author", "act"] as const;
  const descriptions = {
    invoke: "Run published workflows",
    diagnose: "Read workflows and outputs",
    author: "Deploy drafts and run tests",
    act: "Run single nodes using named credentials",
  };
  const actions = ["publish", "run", "deploy", "act"] as const;
  async function load() {
    flows =
      (await result(api.GET("/v1/projects/{id}/workflows", { params })))
        .items ?? [];
    if (policies)
      rules =
        (
          await result(
            api.GET("/v1/projects/{id}/approval-policies", { params }),
          )
        ).items ?? [];
    else {
      tokens =
        (await result(api.GET("/v1/projects/{id}/agent-tokens", { params })))
          .items ?? [];
      creds =
        (await result(api.GET("/v1/projects/{id}/credentials", { params })))
          .items ?? [];
    }
  }
  onMount(() => {
    void load().catch((e) => (error = String(e)));
  });
  function start(rule?: Model["ApprovalPolicy"]) {
    error = "";
    open = true;
    action = rule?.action ?? "publish";
    workflows = rule?.workflows ?? [];
    types = rule?.nodeTypes?.join(", ") ?? "";
    notify = rule?.notifyWorkflowId ?? "";
    duration = rule?.expiresAfter ?? "24h";
    caps = [];
    name = "";
    expires = "";
    allowed = [];
  }
  async function save() {
    if (busy) return;
    busy = true;
    error = "";
    const nodeTypes = types
      .split(",")
      .map((t) => t.trim())
      .filter(Boolean);
    try {
      if (policies) {
        await result(
          api.PUT("/v1/projects/{id}/approval-policies/{action}", {
            params: { path: { id: pid, action } },
            body: {
              workflows: action === "act" ? undefined : workflows,
              nodeTypes: action === "act" ? nodeTypes : undefined,
              expiresAfter: duration,
              notifyWorkflowId: notify || undefined,
            },
          }),
        );
      } else {
        const data = await result(
          api.POST("/v1/projects/{id}/agent-tokens", {
            params,
            body: {
              name,
              capabilities: caps,
              workflows: caps.includes("invoke") ? workflows : undefined,
              actTypes: caps.includes("act") ? nodeTypes : undefined,
              actCredentials: caps.includes("act") ? allowed : undefined,
              expiresAt: expires ? new Date(expires).toISOString() : undefined,
            },
          }),
        );
        secret = data.token;
      }
      open = false;
      await load();
    } catch (e) {
      error = String(e);
    } finally {
      busy = false;
    }
  }
  async function remove(token?: Model["AgentToken"], rule?: Action) {
    if (
      !confirm(
        token
          ? "Revoke " + token.name + " immediately?"
          : "Remove the " +
              rule +
              " policy? This changes what agents can do without review.",
      )
    )
      return;
    try {
      if (token)
        await result(
          api.DELETE("/v1/projects/{id}/agent-tokens/{tokenId}", {
            params: { path: { id: pid, tokenId: token.id } },
          }),
        );
      if (rule)
        await result(
          api.DELETE("/v1/projects/{id}/approval-policies/{action}", {
            params: { path: { id: pid, action: rule } },
          }),
        );
      await load();
    } catch (e) {
      error = String(e);
    }
  }
</script>

<h1>{policies ? "Approval policies" : "Agent tokens"}</h1>
<p>
  {policies
    ? "Policies gate agent actions. Human requests follow project permissions."
    : "Grant only the capabilities and resources this agent needs."}
</p>
{#if error}<p role="alert">{error}</p>{/if}
{#if secret}
  <div class="card">
    <h2>Save this token now</h2>
    <p>
      Set COCON_AGENT_TOKEN in your agent’s environment. This token is shown
      only once.
    </p>
    <pre>{secret}</pre>
    <h3>Claude Code · MCP configuration</h3>
    <pre>{pretty({
        mcpServers: {
          cocon: {
            type: "http",
            url: location.origin + "/mcp",
            headers: { Authorization: "Bearer ${COCON_AGENT_TOKEN}" },
          },
        },
      })}</pre>
    <button onclick={() => (secret = "")}>Done</button>
  </div>
{:else if open}
  <form
    class="card"
    onsubmit={(e) => {
      e.preventDefault();
      void save();
    }}
  >
    {#if policies}
      <label>
        Action<select
          bind:value={action}
          onchange={(e) => {
            const value = e.currentTarget.value as Action;
            start(rules.find((r) => r.action === value));
            action = value;
          }}
        >
          {#each actions as choice}<option>{choice}</option>{/each}
        </select>
      </label>
      <label>Expires after<input bind:value={duration} required /></label>
      <label>
        Notification workflow<select bind:value={notify}>
          <option value="">
            None
          </option>{#each flows.filter((f) => f.publishedVersionId) as w}<option
              value={w.id}
            >
              {w.name}
            </option>{/each}
        </select>
      </label>
    {:else}
      <label>Token name<input bind:value={name} required /></label>
      <fieldset>
        <legend>Capabilities</legend>{#each capabilities as cap}<label>
            <input type="checkbox" value={cap} bind:group={caps} />{cap} · {descriptions[
              cap
            ]}
          </label>{/each}
      </fieldset>
      <label>
        Expiration (optional)<input
          type="datetime-local"
          bind:value={expires}
        />
      </label>
    {/if}
    {#if policies ? action === "act" : caps.includes("act")}
      <label>
        Node types (comma-separated)<input
          placeholder="http.request@1"
          required={!policies}
          bind:value={types}
        />
      </label>
      {#if policies}<p>
          Leave empty to review every node type.
        </p>{:else}<fieldset>
          <legend>Allowed credentials</legend>{#each creds as c}<label>
              <input
                type="checkbox"
                bind:group={allowed}
                value={c.name}
              />{c.name}
            </label>{/each}
        </fieldset>{/if}
    {/if}
    {#if policies ? action !== "act" : caps.includes("invoke")}
      <fieldset>
        <legend>
          Workflows · no selection means all
        </legend>{#each flows as w}<label>
            <input
              type="checkbox"
              value={w.id}
              bind:group={workflows}
            />{w.name}
          </label>{/each}
      </fieldset>
    {/if}
    <div class="item">
      <button class="primary" disabled={busy || (!policies && !caps.length)}>
        {policies ? "Save policy" : "Issue token"}
      </button><button type="button" onclick={() => (open = false)}>
        Cancel
      </button>
    </div>
  </form>
{:else if policies}
  {#each actions.map( (verb) => ({ verb, rule: rules.find((r) => r.action === verb) }) ) as { verb, rule }}
    <div class="card">
      <h2>{verb}</h2>
      {#if rule}
        <p>
          Review required · {rule.expiresAfter} · {(verb === "act"
            ? rule.nodeTypes
            : rule.workflows?.map(
                (id) => flows.find((w) => w.id === id)?.name ?? id,
              )
          )?.join(", ") || "All"}
        </p>
      {:else}<p>
          {verb === "publish"
            ? "Agents cannot request publication."
            : "Permitted agent actions run without review."}
        </p>{/if}
      <div class="item">
        <button
          onclick={() => {
            start(rule);
            action = verb;
          }}
        >
          {rule ? "Edit" : "Configure"}
          {verb}
        </button>{#if rule}<button onclick={() => remove(undefined, verb)}>
            Remove
          </button>{/if}
      </div>
    </div>
  {/each}
{:else}
  <div class="card">
    <button class="primary" onclick={() => start()}>Create token</button>
    {#each tokens as token}<div class="item">
        <strong>{token.name}</strong>{token.capabilities.join(" · ")}<small>
          {token.expiresAt ? localTime(token.expiresAt) : "No expiry"}
        </small>
        <details>
          <summary>Scope</summary>
          <pre>{pretty(token)}</pre>
        </details>
        <button onclick={() => remove(token)}>Revoke</button>
      </div>{:else}<p>No agent tokens.</p>{/each}
  </div>
{/if}
