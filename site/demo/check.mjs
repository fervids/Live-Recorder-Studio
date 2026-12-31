// Fails when web/app.js calls an /api/ route that demo.js does not answer.
import { readFileSync } from "node:fs";
import vm from "node:vm";

const read = (p) => readFileSync(new URL(p, import.meta.url), "utf8");
class HTMLMediaElement { get src() { return ""; } set src(_) {} }
const window = { fetch() {}, open() {} };
vm.runInNewContext(read("demo.js"), {
  window, HTMLMediaElement, document: { addEventListener() {} }, setInterval() {}, setTimeout() {}, URL, location: { href: "http://x/" },
});

const app = read("../../web/app.js");
const missing = new Set();
let calls = 0;
for (const m of app.matchAll(/\b(api|fetch)\(\s*(["'`])\/api\/(.*?)\2([\s\S]{0,120})/g)) {
  const path = m[3].replace(/\$\{[^}]*\}/g, "x").split("?")[0];
  // The options object follows directly, so a later call's method is not picked up.
  const method = /^\s*,\s*\{[^;]*?method:\s*"(\w+)"/.exec(m[4])?.[1] || "GET";
  calls++;
  if (!window.DEMO_HANDLES(method, path)) missing.add(`${method} /api/${path}`);
}
if (calls < 50) throw new Error(`Only found ${calls} API calls in app.js; the pattern above needs updating.`);
if (missing.size) {
  console.error(`site/demo/demo.js does not answer:\n  ${[...missing].join("\n  ")}`);
  process.exit(1);
}
console.log(`[i] Demo answers all ${calls} API calls in app.js.`);
