// Stamps a release version into the landing page: the version label in the
// header and footer, JSON-LD's softwareVersion, the image and chart
// versions of the install commands, and a content hash on the links to
// site.css and site.js so browsers fetch them again when they change. The
// release workflow of the Hangar repository runs it for each release.
//
//   node release.mjs 0.6.0
import { createHash } from 'node:crypto';
import { readFileSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const version = (process.argv[2] ?? '').replace(/^v/, '');
if (!/^\d+\.\d+\.\d+$/.test(version)) {
  console.error('release: give the version, e.g. node release.mjs 0.6.0');
  process.exit(1);
}
const minor = version.split('.').slice(0, 2).join('.');
const root = join(dirname(fileURLToPath(import.meta.url)), '..');
const file = join(root, 'index.html');
const assetHash = createHash('sha256')
  .update(readFileSync(join(root, 'assets', 'site.css')))
  .update(readFileSync(join(root, 'assets', 'site.js')))
  .digest('hex').slice(0, 10);
const before = readFileSync(file, 'utf8');
const rules = [
  [/"softwareVersion": "[^"]*"/g, `"softwareVersion": "${version}"`],
  [/(<span class="ver">)v[\d.]+(<\/span>)/g, `$1v${minor}$2`],
  [/(ghcr\.io\/ismoilovdevml\/hangar:)\d+\.\d+\.\d+/g, `$1${version}`],
  [/(--version )\d+\.\d+\.\d+/g, `$1${version}`],
  [/(Hangar Registry · Apache-2\.0 · )v\d+\.\d+\.\d+/g, `$1v${version}`],
  [/(assets\/site\.(?:css|js))(?:\?v=[0-9a-f]+)?"/g, `$1?v=${assetHash}"`],
];
let after = before;
for (const [re, to] of rules) {
  if (!re.test(after)) {
    console.error(`release: ${re} matches nothing in index.html`);
    process.exit(1);
  }
  after = after.replace(re, to);
}
writeFileSync(file, after);
console.log(`index.html: version ${version}${after === before ? ' (unchanged)' : ''}`);
