<script lang="ts">
  import { onMount } from "svelte";
  import { api, result, type Model } from "./api";
  let { pid }: { pid: string } = $props();
  let params = $derived({ path: { id: pid } });
  let rows = $state<Model["Credential"][]>([]),
    types = $state<Model["CredentialType"][]>([]);
  let name = $state(""),
    kind = $state(""),
    editing = $state(""),
    error = $state(""),
    busy = $state(false),
    open = $state(false);
  let type = $derived(types.find((t) => t.type === kind));
  const graph = "https://graph.microsoft.com";
  const presets = [
    ["User.Read", "Check my profile"],
    ["ChannelMessage.Send", "Teams · Post channel messages"],
    ["Mail.Send", "Outlook · Send mail"],
    ["Mail.ReadBasic", "Outlook · Read message headers"],
    ["Mail.Read", "Outlook · Read messages including bodies"],
    ["Files.Read", "Drive · Read files"],
    ["Files.ReadWrite", "Drive · Write files or use Excel tables"],
  ];
  let permission = $state(""),
    tenant = $state("");
  let endpoint = $derived(
    "https://login.microsoftonline.com/" + tenant + "/oauth2/v2.0/",
  );
  let defaults = $derived<Record<string, string>>({
    authorizationUrl: endpoint + "authorize",
    tokenUrl: endpoint + "token",
    resourceOrigin: graph,
    scope: "offline_access " + graph + "/" + permission,
  });
  function generated(field: string) {
    return !!permission && Object.hasOwn(defaults, field);
  }
  function resetPreset() {
    permission = tenant = "";
  }
  let connections = $state<
    Record<string, { connected: boolean; redirectUrl: string }>
  >({});
  async function connect(id: string) {
    busy = true;
    error = "";
    try {
      const data = await result(
        api.POST("/v1/oauth2/{id}/start", { params: { path: { id } } }),
      );
      const provider = new URL(data.authorizationUrl);
      if (
        !["http:", "https:"].includes(provider.protocol) ||
        !confirm(
          "Authorize this project at " +
            provider.origin +
            "? Only continue if you trust this provider and credential configuration.",
        )
      )
        return;
      sessionStorage.setItem("cocon.connect", JSON.stringify({ id, pid }));
      location.assign(provider.href);
    } catch (e) {
      error = String(e);
    } finally {
      busy = false;
    }
  }
  async function load() {
    const [list, metadata] = await Promise.all([
      result(api.GET("/v1/projects/{id}/credentials", { params })),
      result(api.GET("/v1/credential-types")),
    ]);
    rows = list.items ?? [];
    types = metadata.items ?? [];
    connections = {};
    await Promise.all(
      rows
        .filter((r) => r.type === "oauth2AuthorizationCode")
        .map(async (r) => {
          connections[r.id] = await result(
            api.GET("/v1/oauth2/{id}", { params: { path: { id: r.id } } }),
          );
        }),
    );
  }
  onMount(() => {
    void load().catch((e) => (error = String(e)));
  });
  function edit(row?: Model["Credential"]) {
    resetPreset();
    editing = row?.id ?? "";
    name = row?.name ?? "";
    kind = row?.type ?? types[0]?.type ?? "";
    open = true;
    error = "";
  }
  async function submit(form: HTMLFormElement) {
    if (!type || busy) return;
    const data: Record<string, string> = {};
    const values = new FormData(form);
    for (const field of type.fields) {
      const value = values.get("field-" + field.name);
      if (typeof value === "string" && value) data[field.name] = value;
    }
    busy = true;
    error = "";
    try {
      if (editing)
        await result(
          api.PATCH("/v1/credentials/{id}", {
            params: { path: { id: editing } },
            body: { name, data },
          }),
        );
      else
        await result(
          api.POST("/v1/projects/{id}/credentials", {
            params,
            body: { name, type: kind, data },
          }),
        );
      open = false;
      await load();
    } catch (e) {
      error = String(e);
    } finally {
      busy = false;
    }
  }
  async function remove(row: Model["Credential"]) {
    if (!confirm("Delete " + row.name + "? Workflows that use it may fail."))
      return;
    try {
      await result(
        api.DELETE("/v1/credentials/{id}", {
          params: { path: { id: row.id } },
        }),
      );
      await load();
    } catch (e) {
      error = String(e);
    }
  }
</script>

<h1>Credentials</h1>
<p>
  Workflows reference a credential by name. Stored values are never returned.
</p>
{#if error}<p role="alert">{error}</p>{/if}
{#if open}
  <form
    class="card"
    autocomplete="off"
    onsubmit={(e) => {
      e.preventDefault();
      void submit(e.currentTarget);
    }}
  >
    <h2>{editing ? "Replace all values" : "New credential"}</h2>
    <label>Name<input bind:value={name} required maxlength="100" /></label>
    <label>
      Credential type<select
        onchange={resetPreset}
        bind:value={kind}
        disabled={!!editing}
      >
        {#each types as t}<option value={t.type}>{t.displayName}</option>{/each}
      </select>
    </label>
    {#if kind === "oauth2AuthorizationCode"}
      <label>
        Setup
        <select bind:value={permission}>
          <option value="">Manual OAuth2</option>
          <optgroup label="Microsoft Entra ID">
            {#each presets as [scope, label]}
              <option value={scope}>{label} ({scope})</option>
            {/each}
          </optgroup>
        </select>
      </label>
      {#if permission}
        <label>
          Directory (tenant) ID
          <input
            required
            bind:value={tenant}
            placeholder="xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx"
            pattern={"[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}"}
            title="Enter the directory GUID from Microsoft Entra ID"
          />
        </label>
        <p>
          Use a work or school account. Check the delegated permission below
          before connecting. Replacing values requires new consent.
        </p>
      {/if}
    {/if}
    {#key kind + ":" + !!permission}{#each type?.fields ?? [] as field}
        <label>
          {field.displayName || field.name}{field.required
            ? ""
            : " (optional)"}<input
            type={field.secret ? "password" : "text"}
            autocomplete={field.secret ? "new-password" : "off"}
            readonly={generated(field.name)}
            value={generated(field.name) ? defaults[field.name] : undefined}
            required={field.required}
            name={"field-" + field.name}
          />
        </label>
      {/each}{/key}
    <div class="item">
      <button class="primary" disabled={busy}>Save credential</button><button
        type="button"
        onclick={() => (open = false)}
      >
        Cancel
      </button>
    </div>
  </form>
{:else}
  <div class="card">
    <button class="primary" onclick={() => edit()} disabled={!types.length}>
      Add credential
    </button>
    {#each rows as row}<div class="item">
        <strong>{row.name}</strong><code>{row.type}</code>
        {#if connections[row.id]}
          <span class="tag">
            {connections[row.id].connected
              ? "Connected"
              : "Connection required"}
          </span>
          <button disabled={busy} onclick={() => connect(row.id)}>
            {connections[row.id].connected ? "Reconnect" : "Connect"}
          </button>
          <details>
            <summary>Redirect URL</summary><code>
              {connections[row.id].redirectUrl}
            </code>
          </details>
        {/if}
        <button onclick={() => edit(row)}> Replace </button><button
          onclick={() => remove(row)}
        >
          Delete
        </button>
      </div>{:else}<p>No credentials in this project.</p>{/each}
  </div>{/if}
