<!-- description: The design system of the Hangar web UI: colours, type, panels, states and the light and dark themes. -->
# Hangar · Dawn — design system

Calm, easy on the eyes: a misty lake-at-dawn wallpaper behind frosted-glass panels
with soft shadows.
Wallpaper file: `web/public/lake-dawn.jpg` (2400×1500). Dusk, the dark theme,
has its own: `web/public/lake-dusk.jpg` (2400×1500), the same lake at night
under the moon, drawn by `web/scripts/lake-dusk.py`.

## Tokens (put in `web/src/styles/tokens.css` as CSS variables)

```css
:root {
  /* ground */
  --wall-color: #DCE3EC;              /* shown while wallpaper loads */
  --wall-image: url(/lake-dawn.jpg);

  /* glass surfaces */
  --glass-bg: rgba(255,255,255,0.66);
  --glass-bg-strong: rgba(255,255,255,0.85);  /* inputs, secondary buttons */
  --glass-border: rgba(255,255,255,0.80);
  --glass-blur: blur(22px) saturate(140%);
  --shadow-panel: 0 1px 2px rgba(40,60,90,.06), 0 16px 40px -14px rgba(40,60,90,.18);
  --shadow-raised: 0 1px 2px rgba(40,60,90,.08), 0 4px 12px -4px rgba(40,60,90,.12);
  --shadow-primary: 0 10px 20px -10px rgba(47,106,138,.7);
  --hairline: rgba(30,43,58,0.07);
  --track: rgba(30,43,58,0.08);

  /* washes: a lighter layer on glass (hover tints, chips, inputs, menus); never a raw rgba in a page */
  --wash-faint: rgba(255,255,255,0.35); --wash-hover: rgba(255,255,255,0.5);
  --wash: rgba(255,255,255,0.6); --wash-strong: rgba(255,255,255,0.8);
  --field-bg: rgba(255,255,255,0.9); --popover-bg: rgba(255,255,255,0.94);

  /* text */
  --ink-strong: #172433;  /* page titles */
  --ink: #1E2B3A;         /* body */
  --ink-2: #3E4C5C;       /* secondary */
  --ink-3: #556373;       /* labels, meta — min 4.5:1 on glass and on the bare wall */

  /* brand */
  --lake: #2F6A8A;        /* primary buttons, active marks */
  --lake-ink: #1F5673;    /* links, active nav text */
  --lake-soft: #DCEAF3;   /* info pills */
  --chart-1: #8DB4CC;     /* downloads */
  --chart-2: #D98E63;     /* uploads, warning bars (>75%) */
  --chart-3: #5C93B4;     /* meters */

  /* status: always paired with a text label */
  --ok: #3C9A72;   --ok-bg: #DDF0E6;   --ok-ink: #1E6B4A;
  --warn: #D2A23A; --warn-bg: #F7E9CF; --warn-ink: #7A5410;
  --bad: #B23B3B;  --bad-bg: #F6DCDC;  --bad-ink: #8E2A2A;
  --peach-bg: #F7E1D3; --peach-ink: #8A4220;   /* proxy, npm */
  --violet-bg: #E8E2F2; --violet-ink: #4E3A7A; /* group, maven */
  --sage-bg: #E3EEDC; --sage-ink: #3B5E2B;     /* pypi */

  /* type */
  --font-sans: 'Manrope', system-ui, sans-serif;
  --font-mono: 'JetBrains Mono', ui-monospace, monospace;

  /* radius & space */
  --r-panel: 18px; --r-card: 20px; --r-control: 12px; --r-small: 10px; --r-pill: 999px;
  --gap: 16px; --page-pad: 16px;
}
```

## Type scale
Page title 32/700 (−0.02em) · overview hero 24/700 · section title 16/700 · body 14–15/500 ·
labels 12–13/600 · KPI numbers 28–32/700 · code 12–13 mono. Self-host Manrope and
JetBrains Mono (`@fontsource`), no external font requests in production.

## Layout
- Page = wallpaper + `--page-pad` padding; a floating glass **sidebar** (240 px) and a
  content column; both wrap to one column under ~860 px.
- Content: glass top bar (breadcrumb, ⌘K search, bell, avatar) → page header with
  title, one-sentence explanation, primary action → glass panels in grids with 16 px gaps.
  The Overview drops the bar: its header is the breadcrumb, a system state pill, bell and
  avatar, and its hero carries the search box.
- The sidebar has one entry per area (Registry, Storage, Security, Operations, Settings),
  and only the entries the user may open; a section left empty is dropped. Its links
  scroll on short screens; the system status card (state, nodes up, version) stays
  pinned at its bottom and links to System. Pages inside an area (a repository's
  settings, a task, a System tab) light up the area's entry.
- **System** (`/system`) is one area with tabs: Status, Nodes and Logs for operators
  (`system:cluster:read`, Logs `system:cluster:admin`), About (version, addresses,
  dependency health, where the configuration lives) for everyone. `/system` opens the
  first tab the user may see; with only About there is no tab bar. The breadcrumb reads
  "System / <tab>".
- **Settings** has no page of its own: Authentication and Proxies are sidebar entries
  (breadcrumb "Settings / <page>"), personal pages (My account, access tokens, API
  reference) are in the avatar menu, and `/settings` opens the first settings page the
  user may see, or My account.
- **Audit log** (`/audit`) is the one audit view; the Access page shows only the latest
  access events and links to it.
- Old addresses keep working as redirects: `/cluster` → System → Nodes (or About),
  `/settings/system` → System → About (anchors kept), `/access?tab=audit` → Audit log
  filtered to the tab's category.
- Tables live inside a panel; wide tables scroll horizontally inside it.

## Components
- **Panel**: `background: var(--glass-bg); backdrop-filter: var(--glass-blur); border: 1px solid var(--glass-border); box-shadow: var(--shadow-panel); border-radius: var(--r-panel)`.
- **Primary button**: lake bg, white text, `--shadow-primary`, 44–48 px tall.
- **Secondary button**: `--glass-bg-strong`, 1px hairline border, ink text.
- **Ghost button**: transparent, ink-2 text, `--surface-muted` on hover; for row and toolbar actions that should not compete with the content (Waive, Browse).
- **Dark button** (sign-in): `--button-dark-bg` / `--button-dark-ink`, darkest ink at dawn, lightest at dusk.
- **Segmented control**: glass track; active segment white + `--shadow-raised` + lake-ink text.
- **Nav item**: icon (18 px, 1.7 stroke, `currentColor`) + label; active = white bg, raised shadow, lake-ink, 700.
- **Pill**: 12/600, `--r-pill`, tinted bg + matching ink (status, type, severity).
- **Format badge**: 32–44 px rounded square, tinted, 10–11 px uppercase code (OCI, NPM, MVN, PY, HELM).
- **Meter**: 6–10 px track, rounded fill; turns `--chart-2` above 75%.
- **Account menu**: opaque `--surface-solid` card (300 px, radius 16, `--shadow-menu`), header with
  avatar, name, email and role pill; items 44 px with a 30 px icon tile (`--menu-tile`, lake-soft
  when hovered or focused, `--menu-hover` row); Sign out in the danger tone. Menu-button keyboard
  pattern: arrows, Home/End, Escape returns focus to the avatar.
- **Code block**: `#1F2B38` bg, `#DCE6EF` text, comments `#8FA3B5`, copy button.

## Rules
- Never put colour alone on meaning — every status dot has a word next to it.
- Touch targets ≥ 44 px; every control is a real `<button>`, `<a>`, `<input>`.
- Icon-only buttons have `aria-label`.
- Respect `prefers-reduced-motion`; transitions ≤ 150 ms, opacity/transform only.
- Fallback when `backdrop-filter` is unsupported: `--glass-bg` at 0.9 opacity.
- Dark mode: "dusk" (`<html data-theme="dusk">`, no toggle yet) redefines the same tokens. Stylesheets take surface colours from tokens, never `rgba(255,255,255,…)` or hex; `web/src/styles/tokens.test.ts` checks WCAG AA for every text/surface pair in both themes and that no stylesheet adds a literal colour.
