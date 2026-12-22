import { test, expect } from "@playwright/test";
import { seed } from "./seed";
for (const mode of ["light", "dark"]) {
  test("manage access " + mode, async ({ page, request }, info) => {
    const { id } = await seed(request, page, mode);
    page.on("dialog", (d) => d.accept());
    const button = (name: string) =>
      page.getByRole("button", { name, exact: true }).click();
    async function check(section: string) {
      await expect(
        page.getByRole("heading", { name: section, exact: true }),
      ).toBeVisible();
      if (info.project.name === "chromium")
        await page.screenshot({
          path: info.outputPath(section + ".png"),
          fullPage: true,
        });
    }
    await page.goto("/ui/next/#/p/" + id + "/tokens");
    await button("Create token");
    await page.getByLabel("Token name").fill("Order agent");
    await page.getByLabel(/diagnose/).check();
    await button("Issue token");
    await expect(page.getByText("Save this token now")).toBeVisible();
    await button("Done");
    await check("Agent tokens");
    await button("Revoke");
    await expect(page.getByText("No agent tokens.")).toBeVisible();
    const go = async (name: string) =>
      page.getByRole("link", { name, exact: true }).click();
    await go("Approval policies");
    await button("Configure publish");
    await button("Save policy");
    await expect(page.getByText(/Review required/)).toBeVisible();
    await check("Approval policies");
    await go("Credentials");
    await button("Add credential");
    await page.getByLabel("Credential type").selectOption("httpBearer");
    await page.getByLabel("Name", { exact: true }).fill("orders");
    await page.locator('input[name="field-token"]').fill("fixture-secret");
    await button("Save credential");
    await expect(page.getByText("orders", { exact: true })).toBeVisible();
    await check("Credentials");
    await button("Replace");
    await expect(page.locator('input[name="field-token"]')).toHaveValue("");
    await button("Cancel");
    await button("Delete");
    await expect(
      page.getByText("No credentials in this project."),
    ).toBeVisible();
    for (const section of [
      "Members",
      "Project settings",
      "Change password",
      "Audit log",
    ]) {
      await go(section);
      if (section === "Members")
        await expect(page.getByText("Edit", { exact: true })).toBeVisible();
      if (section === "Audit log")
        await expect(page.locator("details").first()).toBeVisible();
      await check(section);
    }
    await expect(page.locator("body")).not.toContainText("fixture-secret");
  });
}
