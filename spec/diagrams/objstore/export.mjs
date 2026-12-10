// *.html → *.png (svg 영역만, 2배). frontend 의 playwright 를 쓴다.
//   node spec/diagrams/objstore/export.mjs [파일.html ...]
import { createRequire } from "node:module";
import * as fs from "node:fs";
import * as path from "node:path";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const require = createRequire(path.resolve(here, "../../../frontend/package.json"));
const { chromium } = require("playwright");

const files = process.argv.slice(2).length
  ? process.argv.slice(2)
  : fs.readdirSync(here).filter((f) => f.endsWith(".html")).map((f) => path.join(here, f));

const browser = await chromium.launch();
const page = await browser.newPage({ deviceScaleFactor: 2, viewport: { width: 1400, height: 900 } });
for (const f of files) {
  await page.goto("file://" + path.resolve(f));
  await page.waitForLoadState("networkidle");
  await page.evaluate(() => document.fonts.ready);
  const out = path.resolve(f).replace(/\.html$/, ".png");
  await page.locator("svg").first().screenshot({ path: out });
  console.log(out);
}
await browser.close();
