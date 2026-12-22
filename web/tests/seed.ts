import type { APIRequestContext, Page } from "@playwright/test";
export async function seed(
  request: APIRequestContext,
  page: Page,
  theme: string,
) {
  const login = await request.post("/v1/auth/login", {
    data: {
      tenant: "ci",
      email: "ci@example.com",
      password: "ci-password-not-secret",
    },
  });
  const { token } = await login.json();
  async function call(
    method: string,
    path: string,
    data?: unknown,
    auth = token,
  ) {
    const res = await request.fetch("/v1" + path, {
      method,
      headers: { Authorization: "Bearer " + auth },
      data,
    });
    if (!res.ok()) throw Error(path + " " + (await res.text()));
    return res.status() === 204 ? null : res.json();
  }
  const { id } = await call("POST", "/projects", {
    name:
      process.env.README_SHOTS === "1"
        ? "Operations"
        : "Operations " + Date.now(),
  });
  const base = "/projects/" + id;
  await page.addInitScript(
    ({ token, id, theme }) => {
      if (!sessionStorage.getItem("seeded")) {
        sessionStorage.setItem("seeded", "1");
        sessionStorage.setItem("cocon.token", token);
        sessionStorage.setItem("cocon.project", id);
        localStorage.setItem("cocon.theme", theme);
      }
    },
    { token, id, theme },
  );
  const definition = {
    schemaVersion: 2,
    name: "Refund order",
    nodes: [
      { id: "t", name: "Start", type: "core.manualTrigger@1", settings: {} },
      { id: "n", name: "Check order", type: "core.noop@1", settings: {} },
    ],
    connections: [{ from: "t", fromPort: "main", to: "n", toPort: "main" }],
  };
  const { workflows } = await call("POST", base + "/deploy", {
    workflows: [{ key: "refund-order", definition }],
  });
  return { call, base, id, wid: workflows[0].workflowId, definition };
}
