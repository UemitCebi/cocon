import { test, expect } from "@playwright/test";
import { seed } from "./seed";
for (const mode of ["light", "dark"]) {
  test("review " + mode, async ({ page, request }, info) => {
    const { call, base, id, wid } = await seed(request, page, mode);
    await call("PUT", base + "/approval-policies/publish", { workflows: [] });
    const { token } = await call("POST", base + "/agent-tokens", {
      name: "Fulfillment agent",
      capabilities: ["author"],
    });
    const submit = () =>
      call(
        "POST",
        "/workflows/" + wid + "/publish",
        {
          message: "<b>Review</b>",
          fixtures: [{ name: "Refund order 1001", fixture: { expect: {} } }],
        },
        token,
      );
    await submit();
    await page.goto("/ui/next/#/p/" + id + "/approvals");
    const link = page.getByRole("link", { name: /refund-order/ });
    await expect(link).toBeVisible();
    await page.screenshot({ path: info.outputPath("queue.png") });
    await link.click();
    await expect(page.getByText("Refund order 1001")).toBeVisible();
    await expect(page.locator("main b")).toHaveCount(0);
    await expect(
      page.getByRole("button", { name: "Approve publish" }),
    ).toBeEnabled();
    await page.screenshot({
      path: info.outputPath("evidence.png"),
      fullPage: true,
    });
    await page.getByText(/Exact JSON diff/).click();
    await page.getByLabel("Comment").fill("Checked");
    await page.getByRole("button", { name: "Approve publish" }).click();
    await expect(page.getByText("Decision · approved")).toBeVisible();
    await submit();
    await page.getByText("← Approvals").click();
    await link.click();
    await page.getByRole("button", { name: "Reject" }).click();
    await expect(page.getByText("Decision · rejected")).toBeVisible();
  });
}
test("a replaced draft cannot be approved", async ({ page, request }) => {
  const { call, base, id, wid, definition } = await seed(
    request,
    page,
    "light",
  );
  await call("PUT", base + "/approval-policies/publish", { workflows: [] });
  const { token } = await call("POST", base + "/agent-tokens", {
    name: "Author",
    capabilities: ["author"],
  });
  const { approval } = await call(
    "POST",
    "/workflows/" + wid + "/publish",
    {},
    token,
  );
  definition.nodes[1].name = "Different";
  await call("POST", base + "/deploy", {
    workflows: [{ key: "refund-order", definition }],
  });
  await page.goto("/ui/next/#/p/" + id + "/approvals/review/" + approval.id);
  await expect(page.getByText(/This request is stale/)).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Approve publish" }),
  ).toBeDisabled();
});
