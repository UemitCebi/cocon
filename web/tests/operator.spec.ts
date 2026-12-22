import { test, expect } from "@playwright/test";
import { createServer } from "node:http";

// The operator stays in the UI. Only the scripted agent submits API calls.
test("operator trial from first login through failure investigation", async ({
  page,
  request,
}) => {
  test.setTimeout(60_000);
  const start = Date.now();
  const shop = createServer((req, res) => {
    res.writeHead(
      req.headers.authorization === "Bearer shop-test-key" ? 422 : 401,
      { "Content-Type": "application/json" },
    );
    res.end(JSON.stringify({ error: "A refund reason is required" }));
  });
  await new Promise<void>((resolve) =>
    shop.listen(18093, "127.0.0.1", resolve),
  );
  try {
    const click = (name: string) =>
      page.getByRole("button", { name, exact: true }).click();
    const go = (name: string) =>
      page.getByRole("link", { name, exact: true }).click();
    await page.goto("/ui/");
    await page.getByLabel("Tenant").fill("ci");
    await page.getByLabel("Email").fill("ci@example.com");
    await page.getByLabel("Password").fill("ci-password-not-secret");
    await click("Sign in");
    const project = "Trial " + Date.now();
    page.once("dialog", (d) => d.accept(project));
    await click("New project");
    await expect(page.locator("header")).toContainText(project);
    await go("Credentials");
    await click("Add credential");
    await page.getByLabel("Credential type").selectOption("httpBearer");
    await page.getByLabel("Name", { exact: true }).fill("orders");
    await page.locator('input[name="field-token"]').fill("shop-test-key");
    await click("Save credential");
    await expect(page.getByText("orders", { exact: true })).toBeVisible();
    await go("Approval policies");
    await click("Configure publish");
    await click("Save policy");
    await expect(page.getByText(/Review required/)).toBeVisible();
    await go("Agent tokens");
    await click("Create token");
    await page.getByLabel("Token name").fill("Trial author");
    await page.getByLabel(/author ·/).check();
    await click("Issue token");
    const token = await page.locator("main pre").first().innerText();
    await click("Done");
    const pid = await page
      .getByRole("combobox", { name: "Project" })
      .inputValue();
    const headers = { Authorization: "Bearer " + token };
    const definition = {
      schemaVersion: 2,
      name: "Refund request",
      nodes: [
        {
          id: "start",
          type: "core.manualTrigger@1",
          name: "Start",
          settings: {},
        },
        {
          id: "refund",
          type: "http.request@1",
          name: "Refund order",
          params: { method: "POST", url: "http://127.0.0.1:18093/refund" },
          credentials: { auth: { name: "orders" } },
          settings: {},
        },
      ],
      connections: [
        { from: "start", fromPort: "main", to: "refund", toPort: "main" },
      ],
    };
    const draft = await request.post("/v1/projects/" + pid + "/deploy", {
      headers,
      data: { workflows: [{ key: "shop-refund", definition }] },
    });
    expect(draft.status()).toBe(200);
    const wid = (await draft.json()).workflows[0].workflowId;
    const publish = await request.post("/v1/workflows/" + wid + "/publish", {
      headers,
      data: { message: "Send reviewed refunds to the shop" },
    });
    expect(publish.status()).toBe(202);
    await page.getByRole("link", { name: /^Approvals/ }).click();
    await page.getByRole("link", { name: /shop-refund/ }).click();
    await expect(page.getByText(/Credential · orders/)).toBeVisible();
    await click("Approve publish");
    await expect(page.getByText("Decision · approved")).toBeVisible();
    await go("Workflows");
    await page.getByRole("link", { name: /Refund request/ }).click();
    await page.getByText("Run published version").click();
    await click("Run now");
    await expect(
      page.getByText(/A refund reason is required/).first(),
    ).toBeVisible({ timeout: 15000 });
    await expect(
      page
        .locator("pre")
        .filter({ hasText: /A refund reason is required/ })
        .first(),
    ).toContainText("HTTP 422");
    await expect(
      page.getByRole("button", { name: "Retry from refund" }),
    ).toBeVisible();
    await go("Audit log");
    await expect(page.locator("details").first()).toBeVisible();
    await expect(page.locator("body")).not.toContainText("shop-test-key");
    console.log(
      "First login to audit (automated): " + (Date.now() - start) + " ms",
    );
  } finally {
    shop.close();
  }
});
