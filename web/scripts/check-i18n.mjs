// Checks the simulator's use of translation keys against the server's seed files:
//
//   1. every key passed to t("...") exists in the English seed (prototype export + app.json);
//   2. app.json is well-formed: every key has text in all five languages, matches the
//      server's key pattern, does not use the server-only "srv." prefix, and does not
//      collide with a key of the prototype export.
//
// Run by `npm run check`. Dynamic keys (t(`app_signal_${level}`)) are listed in DYNAMIC.

import { readdirSync, readFileSync, statSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const seedDir = join(here, "..", "..", "server", "seed", "i18n");
const srcDir = join(here, "..", "src");

const LOCALES = ["en", "de", "fr", "es", "zh"];
const KEY = /^[a-z0-9_.]{1,80}$/;
const DYNAMIC = ["app_signal_strong", "app_signal_medium", "app_signal_weak", "app_signal_unknown"];

const read = (name) => JSON.parse(readFileSync(join(seedDir, name), "utf8"));
const prototype = Object.fromEntries(LOCALES.map((l) => [l, read(`${l}.json`)]));
const app = read("app.json");

const problems = [];

for (const [key, texts] of Object.entries(app)) {
  if (!KEY.test(key)) problems.push(`app.json: key "${key}" does not match ${KEY}`);
  if (key.startsWith("srv.")) problems.push(`app.json: key "${key}" uses the server-only prefix`);
  if (key in prototype.en) problems.push(`app.json: key "${key}" collides with the prototype export`);
  for (const locale of LOCALES) {
    if (typeof texts[locale] !== "string" || texts[locale] === "") problems.push(`app.json: key "${key}" has no ${locale} text`);
  }
  for (const locale of Object.keys(texts)) {
    if (!LOCALES.includes(locale)) problems.push(`app.json: key "${key}" has text for unknown locale "${locale}"`);
  }
  // Placeholders must be the same in every language.
  const names = (text) => [...String(text ?? "").matchAll(/\{([a-z0-9_]+)\}/g)].map((m) => m[1]).sort().join(",");
  for (const locale of LOCALES) {
    if (names(texts[locale]) !== names(texts.en)) problems.push(`app.json: key "${key}": placeholders differ between en and ${locale}`);
  }
}

const known = new Set([...Object.keys(prototype.en), ...Object.keys(app)]);

function* sourceFiles(dir) {
  for (const name of readdirSync(dir)) {
    const path = join(dir, name);
    if (statSync(path).isDirectory()) yield* sourceFiles(path);
    else if (/\.(ts|tsx)$/.test(name) && !name.endsWith(".d.ts")) yield path;
  }
}

const used = new Set(DYNAMIC);
for (const file of sourceFiles(srcDir)) {
  const text = readFileSync(file, "utf8");
  for (const match of text.matchAll(/\bt\(\s*"([a-z0-9_.]+)"/g)) {
    used.add(match[1]);
    if (!known.has(match[1])) problems.push(`${file.slice(srcDir.length + 1)}: t("${match[1]}") is not a seed key`);
  }
}

const unusedApp = Object.keys(app).filter((key) => !used.has(key));

if (problems.length > 0) {
  console.error(problems.join("\n"));
  console.error(`\ni18n check failed: ${problems.length} problem(s)`);
  process.exit(1);
}
console.log(`i18n check passed: ${used.size} keys used, ${Object.keys(app).length} hand-written keys in app.json` + (unusedApp.length ? ` (not used by the simulator: ${unusedApp.join(", ")})` : ""));
