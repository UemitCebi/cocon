// Tests for the review view's pure modules: node --test internal/ui/jstest/*.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { lineDiff, hunks, changed } from "../static/diff.js";
import { stable, pretty, shortId, ago } from "../static/format.js";

const text = (ops) => ops.map((o) => (o.op === "…" ? `…${o.count}` : o.op + o.text)).join("|");

test("lineDiff finds changed lines", () => {
  assert.equal(text(lineDiff("a\nb\nc", "a\nB\nc")), " a|-b|+B| c");
  assert.equal(text(lineDiff("", "x")), "+x");
  assert.equal(text(lineDiff("x", "")), "-x");
  assert.equal(text(lineDiff("a\nb", "a\nb")), " a| b");
  assert.equal(text(lineDiff("a\nb\nc\nd", "a\nc\nd\ne")), " a|-b| c| d|+e");
  assert.ok(!changed(lineDiff("a", "a")) && changed(lineDiff("a", "b")));
});

test("lineDiff falls back for huge inputs", () => {
  const a = Array.from({ length: 3000 }, (_, i) => `a${i}`).join("\n");
  const b = Array.from({ length: 3000 }, (_, i) => `b${i}`).join("\n");
  const ops = lineDiff(a, b);
  assert.equal(ops.length, 6000);
  assert.equal(ops[0].op, "-");
  assert.equal(ops[5999].op, "+");
});

test("hunks keep context and count skipped lines", () => {
  const a = Array.from({ length: 20 }, (_, i) => `l${i}`).join("\n");
  const b = a.replace("l10", "X");
  assert.equal(text(hunks(lineDiff(a, b), 1)), "…9| l9|-l10|+X| l11|…8");
});

test("stable sorts keys at every level", () => {
  assert.equal(JSON.stringify(stable({ b: 1, a: { d: [{ z: 1, y: 2 }], c: null } })), '{"a":{"c":null,"d":[{"y":2,"z":1}]},"b":1}');
  assert.equal(pretty({ b: 1, a: 2 }), '{\n  "a": 2,\n  "b": 1\n}');
  assert.equal(pretty(undefined), "");
});

test("small helpers", () => {
  assert.equal(shortId("0123456789abcdef"), "01234567");
  assert.equal(ago(new Date(0).toISOString(), 90_000), "1 min ago");
  assert.equal(ago(new Date(7_200_000).toISOString(), 0), "in 2 h");
});
