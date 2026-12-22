import { expect, test } from "vitest";
import { sections } from "./navigation";
test("start with a page the user can read", () => {
  expect(sections("admin")[0]).toBe("Approvals");
  for (const role of ["editor", "runner", "viewer"])
    expect(sections(role)).toEqual(["Workflows"]);
});
import { readdirSync, readFileSync } from "node:fs";
test("untrusted values must stay in text contexts", () => {
  for (const file of readdirSync("src", { recursive: true })) {
    if (typeof file !== "string" || !file.endsWith(".svelte")) continue;
    expect(readFileSync("src/" + file, "utf8"), file).not.toMatch(
      /\{@html|innerHTML|outerHTML|insertAdjacentHTML|document\.write|eval\(|new Function/,
    );
  }
});
