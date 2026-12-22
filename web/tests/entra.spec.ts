import { test, expect } from "@playwright/test";
import { seed } from "./seed";

test("Entra presets save ordinary delegated credentials", async ({
  request,
  page,
}) => {
  const { id, base, call } = await seed(request, page, "light");
  await page.goto("/ui/#/p/" + id + "/credentials");
  await page.getByText("Add credential").click();
  await page
    .getByLabel("Credential type")
    .selectOption("oauth2AuthorizationCode");
  await page.getByLabel("Name", { exact: true }).fill("notifications");
  const setup = page.getByLabel("Setup");
  await setup.selectOption("Mail.Send");
  const tenant = page.getByLabel("Directory (tenant) ID");
  await tenant.fill("common");
  await page.getByLabel("Client ID").fill("test-client");
  await page.getByLabel("Client secret").fill("fake-secret");
  const save = page.getByText("Save credential");
  await save.click();
  await expect(page.locator("input:invalid")).toHaveCount(1);
  const directory = "11111111-2222-3333-4444-555555555555";
  await tenant.fill(directory);
  await expect(page.locator("input:invalid")).toHaveCount(0);
  const graph = "https://graph.microsoft.com";
  const endpoint =
    "https://login.microsoftonline.com/" + directory + "/oauth2/v2.0/";
  for (const scope of [
    "User.Read",
    "Mail.ReadBasic",
    "Mail.Read",
    "Files.Read",
    "Files.ReadWrite",
    "ChannelMessage.Send",
  ]) {
    await setup.selectOption(scope);
    await expect(page.getByLabel("Scopes (space-separated)")).toHaveValue(
      "offline_access " + graph + "/" + scope,
    );
  }
  const sent = page.waitForRequest(
    (r) => r.method() === "POST" && r.url().endsWith(base + "/credentials"),
  );
  await save.click();
  expect((await sent).postDataJSON()).toEqual({
    name: "notifications",
    type: "oauth2AuthorizationCode",
    data: {
      clientId: "test-client",
      clientSecret: "fake-secret",
      authorizationUrl: endpoint + "authorize",
      tokenUrl: endpoint + "token",
      resourceOrigin: graph,
      scope: "offline_access " + graph + "/ChannelMessage.Send",
    },
  });
  await expect(page.getByText("Connection required")).toBeVisible();
  expect((await call("GET", base + "/credentials")).items[0].type).toBe(
    "oauth2AuthorizationCode",
  );
  await page.getByText("Replace", { exact: true }).click();
  await expect(setup).toHaveValue("");
  await expect(page.getByLabel("Client secret")).toHaveValue("");
  await expect(page.getByLabel("Token URL")).toBeEditable();
});
