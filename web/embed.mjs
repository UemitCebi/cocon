import { readFileSync, writeFileSync, cpSync, rmSync } from "node:fs";
// Move Kit's static bootstrap to a same-origin file for ADR 0033's CSP.
// Fail closed if Kit changes its fallback template.
const dest = "../internal/ui/dist";
const html = readFileSync("build/index.html", "utf8");
const scripts = [...html.matchAll(/<script>([\s\S]*?)<\/script>/g)];
if (scripts.length !== 1 || /<style\b|\sstyle=/.test(html))
  throw Error("Unexpected fallback HTML");
rmSync(dest, { recursive: true, force: true });
cpSync("build", dest, { recursive: true });
writeFileSync(dest + "/bootstrap.js", scripts[0][1]);
writeFileSync(
  dest + "/index.html",
  html.replace(scripts[0][0], '<script src="./bootstrap.js"></script>'),
);
