// Stamps a release version into the landing and pricing pages: the version
// label in the header and footer, JSON-LD's softwareVersion, the versions in
// the install commands, and a content hash on the links to site.css and
// site.js so browsers fetch them again when they change. The release workflow of the Hangar repository runs it for each release.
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
const assetHash = createHash('sha256')
  .update(readFileSync(join(root, 'assets', 'site.css')))
  .update(readFileSync(join(root, 'assets', 'site.js')))
  .digest('hex').slice(0, 10);
// Every rule has to match in its page, so a rewrite of the page cannot drop a version silently.
const common = [
  [/(<span class="ver">)v[\d.]+(<\/span>)/g, `$1v${minor}$2`],
  [/(Hangar Registry · Apache-2\.0 · )v\d+\.\d+\.\d+/g, `$1v${version}`],
  [/(assets\/site\.(?:css|js))(?:\?v=[0-9a-f]+)?"/g, `$1?v=${assetHash}"`],
];
const landing = [
  [/"softwareVersion": "[^"]*"/g, `"softwareVersion": "${version}"`],
  [/(ghcr\.io\/ismoilovdevml\/hangar:)\d+\.\d+\.\d+/g, `$1${version}`],
  [/(--version )\d+\.\d+\.\d+/g, `$1${version}`],
  [/(\nversion=|<pre tabindex="0">version=)\d+\.\d+\.\d+/g, `$1${version}`],
  [/(releases\/download\/v)\d+\.\d+\.\d+(\/hangar-)\d+\.\d+\.\d+/g, `$1${version}$2${version}`],
];
for (const [page, rules] of [['index.html', [...common, ...landing]], ['pricing/index.html', common]]) {
  const file = join(root, page);
  const before = readFileSync(file, 'utf8');
  let after = before;
  for (const [re, to] of rules) {
    if (after.search(re) === -1) {
      console.error(`release: ${re} matches nothing in ${page}`);
      process.exit(1);
    }
    after = after.replace(re, to);
  }
  writeFileSync(file, after);
  console.log(`${page}: version ${version}${after === before ? ' (unchanged)' : ''}`);
}
