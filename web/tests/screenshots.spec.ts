import { test, expect } from "@playwright/test";
import { createServer } from "node:http";
import { seed } from "./seed";
const shop = createServer((req, res) => {
  res.setHeader("Content-Type", "application/json");
  res.end(JSON.stringify({ receipt: req.url?.split("/").pop(), paid: true }));
});
test.beforeAll(async () => {
  await new Promise<void>((resolve) =>
    shop.listen(18091, "127.0.0.1", resolve),
  );
});
test.afterAll(() => {
  shop.close();
});
test("legacy links and README screenshots", async ({ page, request }, info) => {
  const { id, call, base } = await seed(request, page, "light");
  const { token } = await call("POST", base + "/agent-tokens", {
    name: "Operations assistant",
    capabilities: ["act", "author"],
    actTypes: ["http.request@1"],
  });
  await call("PUT", base + "/approval-policies/publish", { workflows: [] });
  const task = "collect-receipt";
  for (const order of [1001, 1003, 1006]) {
    const { traceId, executionId } = await call(
      "POST",
      base + "/actions",
      {
        task,
        type: "http.request@1",
        params: { url: "http://127.0.0.1:18091/receipts/" + order },
      },
      token,
    );
    await expect
      .poll(
        async () => (await call("GET", "/executions/" + executionId)).status,
      )
      .toBe("succeeded");
    await call(
      "POST",
      base + "/traces/" + traceId + "/end",
      { outcome: "succeeded" },
      token,
    );
  }
  const { key, definition, fixtures, report } = await call(
    "POST",
    base + "/proposals",
    { task },
    token,
  );
  const { workflows } = await call("POST", base + "/deploy", {
    workflows: [{ key, definition }],
  });
  const wid = workflows[0].workflowId;
  const { approval } = await call(
    "POST",
    "/workflows/" + wid + "/publish",
    {
      fixtures,
      message: "Collect the order number from each incoming receipt.",
    },
    token,
  );
  await page.goto("/ui/#/a/" + approval.id);
  await expect(
    page.getByRole("button", { name: "Approve publish" }),
  ).toBeEnabled();
  await expect(page.getByText("Recorded", { exact: true })).toHaveCount(3);
  const capture = async (name: string) => {
    if (process.env.README_SHOTS === "1" && info.project.name === "chromium")
      await page.screenshot({
        path: "../docs/assets/" + name + ".png",
        fullPage: true,
      });
  };
  await capture("approval");
  await page.getByRole("button", { name: "Approve publish" }).click();
  await expect(page.getByText("Decision · approved")).toBeVisible();
  await page.getByLabel("Appearance").selectOption("dark");
  // Open bookmarks as new documents, without a competing home redirect.
  await page.goto("about:blank");
  await page.goto("/ui/#/w/" + wid);
  await expect(
    page.getByRole("heading", { name: "Draft graph" }),
  ).toBeVisible();
  const started = await call("POST", "/workflows/" + wid + "/executions", {
    input: { [report.inputs[0]]: 1007 },
  });
  await page.goto("about:blank");
  await page.goto("/ui/#/e/" + started.executionId);
  await expect(
    page.getByRole("button", { name: /Retry from/ }).first(),
  ).toBeVisible();
  await expect(page.locator(".graph .svelte-flow__node").first()).toBeVisible();
  await capture("execution");
});
