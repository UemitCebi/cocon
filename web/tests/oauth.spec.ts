import { test, expect } from "@playwright/test";
import { createServer } from "node:http";
import { createHash } from "node:crypto";
import { seed } from "./seed";

const origin = "http://127.0.0.1:18092";
let challenge = "",
  rotations = 0,
  reads = 0,
  deny = false;
const provider = createServer(async (req, res) => {
  const url = new URL(req.url!, origin);
  if (url.pathname === "/authorize") {
    challenge = url.searchParams.get("code_challenge") ?? "";
    const back = new URL(url.searchParams.get("redirect_uri")!);
    back.searchParams.set("state", url.searchParams.get("state")!);
    back.searchParams.set(
      deny ? "error" : "code",
      deny ? "access_denied" : "receipt-code",
    );
    res.writeHead(302, { Location: back.href });
    res.end();
    return;
  }
  res.setHeader("content-type", "application/json");
  if (url.pathname === "/token") {
    let body = "";
    for await (const chunk of req) body += chunk;
    const fields = new URLSearchParams(body);
    const valid =
      fields.get("client_secret") === "fake-client-secret" &&
      fields.get("client_id") === "test-client";
    const first = fields.get("grant_type") === "authorization_code";
    if (
      !valid ||
      (first
        ? fields.get("code") !== "receipt-code" ||
          createHash("sha256")
            .update(fields.get("code_verifier") ?? "")
            .digest("base64url") !== challenge
        : fields.get("refresh_token") !== "refresh-secret-" + rotations)
    ) {
      res.writeHead(400);
      res.end(JSON.stringify({ error: "invalid_grant" }));
      return;
    }
    if (!first) rotations++;
    res.end(
      JSON.stringify({
        token_type: "Bearer",
        expires_in: first ? 1 : 3600,
        access_token: "access-secret-" + rotations,
        refresh_token: "refresh-secret-" + rotations,
      }),
    );
    return;
  }
  if (req.headers.authorization !== "Bearer access-secret-" + rotations)
    res.writeHead(401);
  else reads++;
  res.end(JSON.stringify({ ok: true }));
});
test.beforeAll(async () => {
  await new Promise<void>((resolve) =>
    provider.listen(18092, "127.0.0.1", resolve),
  );
});
test.afterAll(() => {
  provider.close();
});
for (const theme of ["light", "dark"]) {
  test(
    "authorization and refresh " + theme,
    async ({ page, request }, info) => {
      rotations = reads = 0;
      deny = false;
      const { call, id, base, definition, wid } = await seed(
        request,
        page,
        theme,
      );
      page.on("dialog", (d) => d.accept());
      await page.goto("/ui/#/p/" + id + "/credentials");
      await page.getByText("Add credential").click();
      await page
        .getByLabel("Credential type")
        .selectOption("oauth2AuthorizationCode");
      await page.getByLabel("Name", { exact: true }).fill("Shop");
      const config = {
        clientId: "test-client",
        clientSecret: "fake-client-secret",
        scope: "offline_access profile",
        resourceOrigin: origin,
        authorizationUrl: origin + "/authorize",
        tokenUrl: origin + "/token",
      };
      for (const [field, value] of Object.entries(config))
        await page.locator('input[name="field-' + field + '"]').fill(value);
      await page.getByText("Save credential").click();
      await page.getByRole("button", { name: "Connect", exact: true }).click();
      await expect(page.getByText("Connected", { exact: true })).toBeVisible();
      await page.getByText("Redirect URL").click();
      if (info.project.name === "chromium")
        await page.screenshot({
          path: info.outputPath("connected.png"),
          fullPage: true,
        });
      const list = await call("GET", base + "/credentials");
      expect(JSON.stringify(list)).not.toContain("secret");
      const credential = list.items[0].id;
      const node = {
        ...definition.nodes[1],
        type: "http.request@1",
        params: { url: origin + "/profile" },
        credentials: { auth: { id: credential } },
      };
      await call("POST", base + "/deploy", {
        workflows: [
          {
            key: "refund-order",
            definition: { ...definition, nodes: [definition.nodes[0], node] },
          },
        ],
        publish: true,
      });
      async function run() {
        const { executionId } = await call(
          "POST",
          "/workflows/" + wid + "/executions",
          {},
        );
        await expect
          .poll(
            async () =>
              (await call("GET", "/executions/" + executionId)).status,
          )
          .toBe("succeeded");
        const output = await call(
          "GET",
          "/executions/" + executionId + "/node-runs/n",
        );
        expect(JSON.stringify(output)).not.toContain("secret");
      }
      await run();
      // The fake provider issues a one-second initial token.
      await new Promise((resolve) => setTimeout(resolve, 1100));
      await Promise.all([run(), run()]);
      expect(reads).toBe(3);
      expect(rotations).toBe(1);
      deny = true;
      await page.getByText("Reconnect", { exact: true }).click();
      await expect(page.getByRole("alert")).toContainText("declined");
      expect(JSON.stringify(await call("GET", base + "/audit"))).not.toContain(
        "secret",
      );
    },
  );
}
