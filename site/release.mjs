// Stamps a release version into the landing page: the version label in the
// header and footer, JSON-LD's softwareVersion, and the image and chart
// versions of the install commands. The release workflow of the Hangar
// repository runs it for each release.
//
//   node release.mjs 0.6.0
import { readFileSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const version = (process.argv[2] ?? '').replace(/^v/, '');
if (!/^\d+\.\d+\.\d+$/.test(version)) {
  console.error('release: give the version, e.g. node release.mjs 0.6.0');
  process.exit(1);
}
const minor = version.split('.').slice(0, 2).join('.');
const file = join(dirname(fileURLToPath(import.meta.url)), '..', 'index.html');
const before = readFileSync(file, 'utf8');
const rules = [
  [/"softwareVersion": "[^"]*"/g, `"softwareVersion": "${version}"`],
  [/(<span class="ver">)v[\d.]+(<\/span>)/g, `$1v${minor}$2`],
  [/(ghcr\.io\/ismoilovdevml\/hangar:)\d+\.\d+\.\d+/g, `$1${version}`],
  [/(--version )\d+\.\d+\.\d+/g, `$1${version}`],
  [/(Hangar · Apache-2\.0 · )v\d+\.\d+\.\d+/g, `$1v${version}`],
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
