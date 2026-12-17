/**
 * The README's banner of package formats, made from what the web UI draws:
 * the marks and neutral icons of lib/formatMarks.ts, the names and hints of
 * lib/formatRegistry.ts, and the marks' colours for light and dark backgrounds
 * from the Dawn and Dusk rules in styles/tokens.css.
 *
 *   npm run readme:formats
 *
 * writes docs/images/formats-light.svg and formats-dark.svg (README.md shows
 * the one matching the reader's GitHub theme). Run it after adding a format;
 * it fails while ORDER and the registry disagree.
 */
import { readFileSync, writeFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { GENERIC_ICONS, MARKS } from '../src/lib/formatMarks.ts';
import { FORMATS } from '../src/lib/formatRegistry.ts';

const WEB = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const OUT = join(WEB, '..', 'docs', 'images');

/** The banner's order: the README's, most used first. */
const ORDER = ['docker', 'npm', 'maven', 'pypi', 'nuget', 'go', 'helm', 'cargo', 'composer',
  'rubygems', 'conda', 'cran', 'ansible', 'terraform', 'huggingface', 'mlflow', 'mcp', 'apk', 'apt', 'rpm', 'raw'] as const;

const missing = Object.keys(FORMATS).filter((f) => !(ORDER as readonly string[]).includes(f));
const unknown = ORDER.filter((f) => !(f in FORMATS));
if (missing.length || unknown.length) {
  throw new Error(`ORDER and the format registry disagree: missing ${missing.join(', ') || '-'}, unknown ${unknown.join(', ') || '-'}`);
}

interface Theme {
  name: 'light' | 'dark';
  tile: string;
  border: string;
  text: string;
  muted: string;
  /** Mark colours the theme overrides (tokens.css). */
  marks: Record<string, string>;
}

/** Fills tokens.css gives marks in one theme: `<selector> .format-icon--brand-<format> path { fill: #rrggbb; }`. */
function overrides(css: string, selector: string): Record<string, string> {
  const esc = selector.replace(/[[\]().:'*]/g, '\\$&');
  const re = new RegExp(`${esc} \\.format-icon--brand-([a-z]+) path \\{ fill: (#[0-9A-Fa-f]{6}); \\}`, 'g');
  return Object.fromEntries([...css.matchAll(re)].map((m) => [m[1], m[2]]));
}

const css = readFileSync(join(WEB, 'src', 'styles', 'tokens.css'), 'utf8');
// GitHub's light and dark canvas colours for the tiles and text.
const THEMES: Theme[] = [
  { name: 'light', tile: '#f6f8fa', border: '#d1d9e0', text: '#1f2328', muted: '#59636e', marks: overrides(css, ":root:not([data-theme='dusk'])") },
  { name: 'dark', tile: '#151b23', border: '#3d444d', text: '#f0f6fc', muted: '#9198a1', marks: overrides(css, ":root[data-theme='dusk']") },
];
for (const t of THEMES) {
  if (Object.keys(t.marks).length === 0) throw new Error(`no ${t.name} mark colours found in tokens.css`);
}

const COLS = 9;
const TILE = { w: 124, h: 112, gap: 10, radius: 14 };
const PAD = 8;
const ICON = 36;
const FONT = "-apple-system, BlinkMacSystemFont, 'Segoe UI', 'Noto Sans', Helvetica, Arial, sans-serif";

const esc = (s: string) => s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');

function icon(format: string, t: Theme, x: number, y: number): string {
  const scale = ICON / 24;
  const at = `transform="translate(${x} ${y}) scale(${scale})"`;
  const mark = MARKS[format];
  if (mark) return `<path ${at} d="${mark.path}" fill="${t.marks[format] ?? mark.color}"/>`;
  const paths = GENERIC_ICONS[format === 'raw' ? 'raw' : 'package'];
  return `<g ${at} fill="none" stroke="${t.text}" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round">${paths.map((d) => `<path d="${d}"/>`).join('')}</g>`;
}

function banner(t: Theme): string {
  const rows = Math.ceil(ORDER.length / COLS);
  const width = PAD * 2 + COLS * TILE.w + (COLS - 1) * TILE.gap;
  const height = PAD * 2 + rows * TILE.h + (rows - 1) * TILE.gap;
  const names = ORDER.map((f) => FORMATS[f].label);
  const tiles = ORDER.map((f, i) => {
    const x = PAD + (i % COLS) * (TILE.w + TILE.gap);
    const y = PAD + Math.floor(i / COLS) * (TILE.h + TILE.gap);
    const cx = x + TILE.w / 2;
    return [
      `<rect x="${x + 0.5}" y="${y + 0.5}" width="${TILE.w - 1}" height="${TILE.h - 1}" rx="${TILE.radius}" fill="${t.tile}" stroke="${t.border}"/>`,
      icon(f, t, cx - ICON / 2, y + 16),
      `<text x="${cx}" y="${y + 74}" text-anchor="middle" font-size="15" font-weight="600" fill="${t.text}">${esc(FORMATS[f].label)}</text>`,
      `<text x="${cx}" y="${y + 93}" text-anchor="middle" font-size="11.5" fill="${t.muted}">${esc(FORMATS[f].hint)}</text>`,
    ].join('\n  ');
  });
  return `<svg xmlns="http://www.w3.org/2000/svg" width="${width}" height="${height}" viewBox="0 0 ${width} ${height}" role="img" aria-labelledby="title" font-family="${esc(FONT)}">
  <title id="title">Package formats: ${esc(names.join(', '))}</title>
  ${tiles.join('\n  ')}
</svg>
`;
}

for (const t of THEMES) {
  const file = join(OUT, `formats-${t.name}.svg`);
  writeFileSync(file, banner(t));
  console.log(`wrote ${file}`);
}
