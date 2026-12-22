import { test, expect } from "vitest";
import { pretty, changes, lineDiff, short } from "./diff";
test("stable review preserves hostile keys and highlights replacements", () => {
  expect(pretty(JSON.parse('{"z":0,"__proto__":1}'))).toContain('"__proto__"');
  expect(lineDiff("a\nb", "a\nc").map((l) => l.op)).toEqual([" ", "-", "+"]);
  const n = { id: "a", name: "A", type: "x" };
  expect(changes([n], [{ ...n, name: "B" }])[0].kind).toBe("Changed");
  expect(short("01a29db2-1234-1234-abcdef01")).toContain("abcdef01");
});
