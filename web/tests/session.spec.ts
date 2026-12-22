import { test, expect } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
for (const mode of ["light", "dark"] as const) {
  test("session and navigation " + mode, async ({ page }, info) => {
    const errors: string[] = [];
    page.on("pageerror", (e) => errors.push(e.message));
    page.on("console", (m) => {
      if (/Content.Security.Policy/i.test(m.text())) errors.push(m.text());
    });
    await page.goto("/ui/next/");
    await page.getByLabel("Appearance").selectOption(mode);
    async function check(name: string) {
      if (info.project.name !== "chromium") return;
      await page.screenshot({
        path: info.outputPath(name + ".png"),
        fullPage: true,
      });
      const report = await new AxeBuilder({ page })
        .withTags(["wcag2a", "wcag2aa", "wcag21aa"])
        .analyze();
      expect(
        report.violations.map((v) => [v.id, v.nodes.map((n) => n.target)]),
      ).toEqual([]);
    }
    await check("login");
    await page.getByLabel("Tenant").fill("ci");
    await page.getByLabel("Email").fill("ci@example.com");
    await page.getByLabel("Password").fill("ci-password-not-secret");
    await page.getByRole("button", { name: "Sign in" }).click();
    await page
      .getByRole("combobox", { name: "Project" })
      .selectOption({ label: "data" });
    await expect(
      page.getByRole("heading", { name: "data", exact: true }),
    ).toBeVisible();
    await check("home");
    await page.reload();
    await expect(page.getByLabel("Appearance")).toHaveValue(mode);
    await page.getByRole("link", { name: "Classic view ↗" }).click();
    await expect(page.getByText("Preview new UI")).toBeVisible();
    await page.getByText("Preview new UI").click();
    await page.getByText("Sign out").click();
    await expect(page.getByLabel("Password")).toBeVisible();
    expect(errors).toEqual([]);
  });
}
test("switch project, render text safely and expire the session", async ({
  page,
  request,
}) => {
  const response = await request.post("/v1/auth/login", {
    data: {
      tenant: "ci",
      email: "ci@example.com",
      password: "ci-password-not-secret",
    },
  });
  const { token } = await response.json();
  const headers = { Authorization: "Bearer " + token };
  const name = "<b>review</b> " + Date.now();
  const created = await request.post("/v1/projects", {
    headers,
    data: { name },
  });
  expect(created.ok()).toBe(true);
  await page.addInitScript((t) => {
    if (!sessionStorage.getItem("seeded")) {
      sessionStorage.setItem("seeded", "1");
      sessionStorage.setItem("cocon.token", t);
    }
  }, token);
  await page.goto("/ui/next/");
  await page
    .getByRole("combobox", { name: "Project" })
    .selectOption({ label: name });
  await expect(page.getByRole("heading", { name, exact: true })).toBeVisible();
  await expect(page.locator("h1 b")).toHaveCount(0);
  await request.post("/v1/auth/logout", { headers });
  await page.reload();
  await expect(page.getByLabel("Password")).toBeVisible();
});
