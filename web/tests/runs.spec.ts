import { test, expect } from "@playwright/test";
import { seed } from "./seed";
for (const mode of ["light", "dark"]) {
  test("workflow lifecycle " + mode, async ({ request, page }, info) => {
    const { id } = await seed(request, page, mode);
    const errors: string[] = [];
    page.on("console", (m) => {
      if (/Content.Security.Policy/i.test(m.text())) errors.push(m.text());
    });
    page.on("pageerror", (e) => errors.push(e.message));
    page.on("dialog", (d) => d.accept());
    await page.goto("/ui/next/#/p/" + id + "/workflows");
    const link = page.getByRole("link", { name: /Refund order/ });
    await expect(link).toBeVisible();
    if (info.project.name === "chromium")
      await page.screenshot({ path: info.outputPath("list.png") });
    await link.click();
    await expect(
      page.locator(".graph .svelte-flow__node").first(),
    ).toBeVisible();
    await page.getByRole("button", { name: "Publish", exact: true }).click();
    await expect(page.getByText("Workflow updated")).toBeVisible();
    if (info.project.name === "chromium")
      await page.screenshot({
        path: info.outputPath("workflow.png"),
        fullPage: true,
      });
    await page.getByText("Run published version").click();
    await page.getByRole("button", { name: "Run now" }).click();
    await expect(
      page.getByRole("button", { name: "Retry from n" }),
    ).toBeVisible();
    await page.getByRole("button", { name: "n", exact: true }).click();
    await expect(page.getByText("Outputs · n")).toBeVisible();
    if (info.project.name === "chromium")
      await page.screenshot({
        path: info.outputPath("run.png"),
        fullPage: true,
      });
    await page.getByRole("button", { name: "Retry from n" }).click();
    await expect(page.getByRole("link", { name: /Retry of/ })).toBeVisible();
    expect(errors).toEqual([]);
  });
}
