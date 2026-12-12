#!/usr/bin/env python3
# Draws web/public/lake-dusk.jpg, the Dusk wallpaper (a lake at night under the
# moon), as lake-dusk.svg in the current directory. Render it at 2400x1500 to
# a JPEG (quality 82), for example with a Chromium screenshot of the SVG.
# Deterministic: the same seeds draw the same image.
import math, random
random.seed(7)
W, H = 2400, 1500
HORIZON = 905
MOON = (1700, 290, 58)

def ridge(base, amps, seed, x0=-40, x1=W+40, step=8):
    r = random.Random(seed)
    waves = [(a, r.uniform(0.6, 1.4) * f, r.uniform(0, 6.28)) for a, f in amps]
    pts = []
    for x in range(x0, x1 + 1, step):
        y = base + sum(a * math.sin(x * f / 1000 + p) for a, f, p in waves)
        pts.append((x, y))
    return pts

def path(pts, bottom):
    d = f"M{pts[0][0]},{bottom} " + " ".join(f"L{x:.1f},{y:.1f}" for x, y in pts) + f" L{pts[-1][0]},{bottom} Z"
    return d

def mirrored(pts, axis):
    return [(x, 2 * axis - y) for x, y in pts]

layers = [
    # base, waves (amplitude, frequency), colour, opacity, blur
    (640, [(70, 2.1), (38, 4.7), (14, 11)], "#2B3C55", 0.55, 6),
    (705, [(80, 1.6), (30, 5.3), (12, 13)], "#24344B", 0.75, 3),
    (770, [(60, 2.6), (34, 6.1), (10, 15)], "#1B293C", 0.92, 1.5),
    (838, [(46, 3.3), (22, 7.7), (8, 19)], "#132030", 1.0, 0.6),
]

out = []
out.append(f'<svg xmlns="http://www.w3.org/2000/svg" width="{W}" height="{H}" viewBox="0 0 {W} {H}">')
out.append('''<defs>
<linearGradient id="sky" x1="0" y1="0" x2="0" y2="1">
  <stop offset="0" stop-color="#070D18"/><stop offset=".35" stop-color="#0E1A2C"/>
  <stop offset=".55" stop-color="#1B2940"/><stop offset=".62" stop-color="#2A3150"/>
</linearGradient>
<radialGradient id="glow" cx="0.5" cy="0.5" r="0.5">
  <stop offset="0" stop-color="#E9EEFF" stop-opacity=".20"/><stop offset=".35" stop-color="#B9C8EE" stop-opacity=".07"/>
  <stop offset="1" stop-color="#B9C8EE" stop-opacity="0"/>
</radialGradient>
<radialGradient id="moon" cx=".42" cy=".4" r=".7">
  <stop offset="0" stop-color="#E4E1D6"/><stop offset=".8" stop-color="#CFCBBD"/><stop offset="1" stop-color="#BDB9AC"/>
</radialGradient>
<linearGradient id="lake" x1="0" y1="0" x2="0" y2="1">
  <stop offset="0" stop-color="#1A2A3F"/><stop offset=".4" stop-color="#121F30"/><stop offset="1" stop-color="#0A121D"/>
</linearGradient>
<linearGradient id="haze" x1="0" y1="0" x2="0" y2="1">
  <stop offset="0" stop-color="#8FA6CC" stop-opacity="0"/><stop offset=".7" stop-color="#8FA6CC" stop-opacity=".16"/>
  <stop offset="1" stop-color="#8FA6CC" stop-opacity="0"/>
</linearGradient>
<radialGradient id="vign" cx=".5" cy=".45" r=".75">
  <stop offset=".6" stop-color="#000" stop-opacity="0"/><stop offset="1" stop-color="#000" stop-opacity=".35"/>
</radialGradient>''')
for i, (_, _, _, _, blur) in enumerate(layers):
    out.append(f'<filter id="b{i}" x="-5%" y="-20%" width="110%" height="140%"><feGaussianBlur stdDeviation="{blur}"/></filter>')
out.append('<filter id="soft" x="-50%" y="-50%" width="200%" height="200%"><feGaussianBlur stdDeviation="2.2"/></filter>')
out.append('</defs>')

out.append(f'<rect width="{W}" height="{H}" fill="url(#sky)"/>')
# stars, thinning towards the horizon
for _ in range(170):
    x = random.uniform(0, W); y = random.uniform(0, 560) ** 1.0
    if math.hypot(x - MOON[0], y - MOON[1]) < 260:
        continue
    o = random.uniform(0.15, 0.7) * (1 - y / 720)
    r = random.choice([0.7, 0.8, 1.0, 1.2, 1.6])
    out.append(f'<circle cx="{x:.0f}" cy="{y:.0f}" r="{r}" fill="#E8EEFF" opacity="{o:.2f}"/>')
# moon and its glow
mx, my, mr = MOON
out.append(f'<circle cx="{mx}" cy="{my}" r="560" fill="url(#glow)"/>')
out.append(f'<circle cx="{mx}" cy="{my}" r="{mr}" fill="url(#moon)"/>')
for dx, dy, rr, o in [(-18, -10, 11, .07), (14, 16, 8, .06), (22, -20, 6, .05), (-8, 24, 5, .05)]:
    out.append(f'<circle cx="{mx+dx}" cy="{my+dy}" r="{rr}" fill="#9C9886" opacity="{o}"/>')

# mountains, far to near, with haze between
ridges = []
for i, (base, amps, col, op, _) in enumerate(layers):
    pts = ridge(base, amps, seed=11 + i * 7)
    pts = [(x, min(y, HORIZON - 4)) for x, y in pts]
    ridges.append((pts, col, op))
    out.append(f'<path d="{path(pts, HORIZON + 2)}" fill="{col}" opacity="{op}" filter="url(#b{i})"/>')
    if i < len(layers) - 1:
        out.append(f'<rect x="0" y="{base - 40}" width="{W}" height="{HORIZON - base + 40}" fill="url(#haze)"/>')

# the lake
out.append(f'<rect x="0" y="{HORIZON}" width="{W}" height="{H - HORIZON}" fill="url(#lake)"/>')
# reflections of the ridges, faint and stretched
for i, (pts, col, op) in enumerate(ridges):
    ref = [(x, HORIZON + (HORIZON - y) * 0.9) for x, y in pts]
    out.append(f'<path d="{path(ref, HORIZON)}" fill="{col}" opacity="{op * 0.38:.2f}" filter="url(#b{min(i + 1, 3)})"/>')
# moon path on the water
r2 = random.Random(3)
y = HORIZON + 6
while y < H:
    t = (y - HORIZON) / (H - HORIZON)
    for _ in range(3):
        w = r2.uniform(20, 140) * (0.6 + 1.6 * t)
        x = mx + r2.gauss(0, 30 + 120 * t) - w / 2
        o = r2.uniform(0.10, 0.45) * (1 - 0.65 * t)
        out.append(f'<rect x="{x:.0f}" y="{y:.0f}" width="{w:.0f}" height="{1.4 + 2.2 * t:.1f}" rx="1" fill="#DDE5F7" opacity="{o:.2f}" filter="url(#soft)"/>')
    y += r2.uniform(5, 11) * (1 + 1.2 * t)
# fine ripples across the water
y = HORIZON + 3
while y < H:
    t = (y - HORIZON) / (H - HORIZON)
    out.append(f'<rect x="0" y="{y:.0f}" width="{W}" height="1" fill="#9FB3D6" opacity="{0.035 + 0.02 * t:.3f}"/>')
    y += 4 + 9 * t
# a thin mist on the shore line
out.append(f'<rect x="0" y="{HORIZON - 26}" width="{W}" height="52" fill="url(#haze)" opacity=".9"/>')
out.append(f'<rect width="{W}" height="{H}" fill="url(#vign)"/>')
out.append('</svg>')
open('lake-dusk.svg', 'w').write('\n'.join(out))
print(len('\n'.join(out)))
