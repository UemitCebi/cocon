<script lang="ts">
  import { onMount } from "svelte";
  import { api, result, type Model } from "./api";
  let {
    project,
    me,
    section,
  }: { project: Model["Project"]; me: Model["User"]; section: string } =
    $props();
  let params = $derived({ path: { id: project.id } });
  let members = $state<Model["Member"][]>([]),
    users = $state<Model["User"][]>([]),
    flows = $state<Model["Workflow"][]>([]);
  let target = $state(""),
    role = $state<Model["ProjectRole"]>("viewer"),
    notify = $state("");
  let currentPassword = $state(""),
    newPassword = $state(""),
    error = $state(""),
    notice = $state(""),
    busy = $state(false);
  async function load() {
    if (section === "members") {
      members =
        (await result(api.GET("/v1/projects/{id}/members", { params })))
          .items ?? [];
      if (me.tenantRole !== "member")
        users = (await result(api.GET("/v1/users"))).items ?? [];
    }
    if (section === "settings") {
      notify = project.notifyWorkflowId ?? "";
      flows =
        (await result(api.GET("/v1/projects/{id}/workflows", { params })))
          .items ?? [];
    }
  }
  onMount(() => {
    void load().catch((e) => (error = String(e)));
  });
  async function change(remove = "") {
    if (busy) return;
    busy = true;
    error = "";
    notice = "";
    try {
      if (section === "members") {
        const path = { id: project.id, userId: remove || target };
        if (remove) {
          if (!confirm("Remove this member from " + project.name + "?")) return;
          await result(
            api.DELETE("/v1/projects/{id}/members/{userId}", {
              params: { path },
            }),
          );
        } else
          await result(
            api.PUT("/v1/projects/{id}/members/{userId}", {
              params: { path },
              body: { role },
            }),
          );
        if (path.userId === me.id) {
          location.reload();
          return;
        }
        await load();
        target = "";
      } else if (section === "settings") {
        await result(
          api.PATCH("/v1/projects/{id}", {
            params,
            body: { notifyWorkflowId: notify || null },
          }),
        );
        location.reload();
      } else {
        await result(
          api.PUT("/v1/me/password", {
            body: { currentPassword, newPassword },
          }),
        );
      }
      notice = "Changes saved";
    } catch (e) {
      error = String(e);
    } finally {
      busy = false;
      currentPassword = "";
      newPassword = "";
    }
  }
</script>

<h1>
  {section === "members"
    ? "Members"
    : section === "settings"
      ? "Project settings"
      : "Change password"}
</h1>
{#if error}<p role="alert">{error}</p>{/if}
{#if notice}<p role="status">{notice}</p>{/if}
<form
  class="card"
  onsubmit={(e) => {
    e.preventDefault();
    void change();
  }}
>
  {#if section === "members"}
    <h2>Add a member or change a role</h2>
    {#if users.length}<label>
        User<select required bind:value={target}>
          <option value="">
            Choose a user
          </option>{#each users.filter((u) => !u.disabled) as user}<option
              value={user.id}
            >
              {user.email}
            </option>{/each}
        </select>
      </label>
    {:else}<label>
        Tenant user ID<input required bind:value={target} />
      </label>{/if}
    <label>
      Project role<select bind:value={role}>
        {#each ["viewer", "runner", "editor", "admin"] as r}<option>
            {r}
          </option>{/each}
      </select>
    </label>
  {:else if section === "settings"}
    <label>
      Regression notification workflow<select bind:value={notify}>
        <option value="">
          None
        </option>{#each flows.filter((w) => w.publishedVersionId) as w}<option
            value={w.id}
          >
            {w.name}
          </option>{/each}
      </select>
    </label>
  {:else}
    <label>
      Current password<input
        type="password"
        autocomplete="current-password"
        required
        bind:value={currentPassword}
      />
    </label>
    <label>
      New password<input
        type="password"
        autocomplete="new-password"
        minlength="12"
        maxlength="128"
        required
        bind:value={newPassword}
      />
    </label>
  {/if}
  <button class="primary" disabled={busy}>Save changes</button>
</form>
{#if section === "members"}
  <div class="card">
    {#each members as m}<div class="item">
        <strong>{m.email}</strong>{m.role}<button
          onclick={() => {
            target = m.userId;
            role = m.role;
          }}
        >
          Edit
        </button><button onclick={() => change(m.userId)}>Remove</button>
      </div>{/each}
  </div>
{/if}
