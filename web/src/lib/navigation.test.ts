import { expect, test } from "vitest";
import { sections } from "./navigation";
test("start with a page the user can read", () => {
  expect(sections("admin")[0]).toBe("Approvals");
  for (const role of ["editor", "runner", "viewer"])
    expect(sections(role)).toEqual(["Workflows"]);
});
