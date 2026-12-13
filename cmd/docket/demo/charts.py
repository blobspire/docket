#!/usr/bin/env python3
"""Draws the charts `docket demo` attaches to its items. Every number is made up, and each chart says so.

Run it from anywhere: it writes the .svg files next to itself. They follow the page's light or dark theme.
"""
import math
import random
from pathlib import Path

W, H = 1200, 750
L, R, T, B = 96, 60, 150, 110  # plot margins
STYLE = """
:root { --bg:#fff; --ink:#1d1b18; --sub:#6b655d; --grid:#ece8e1; --base:#c9c2b7; --ctx:#a39c91; --a:#257de0; --b:#f47230; --c:#00b894 }
@media (prefers-color-scheme: dark) {
  :root { --bg:#1c1a18; --ink:#ece8e1; --sub:#9d968b; --grid:#2d2a26; --base:#4a453f; --ctx:#857e74; --a:#338ced; --b:#e76624; --c:#00a888 }
}
text { font-family: Inter, system-ui, -apple-system, "Segoe UI", sans-serif; fill: var(--sub); font-size: 23px }
.h { fill: var(--ink); font-size: 35px; font-weight: 650; letter-spacing: -.4px }
.v { fill: var(--ink); font-size: 27px; font-weight: 650 }
.n { fill: var(--ink) }
.s { font-size: 19px }
.g { stroke: var(--grid) } .base { stroke: var(--base) }
.ref { stroke: var(--sub); stroke-width: 2.5; stroke-dasharray: 10 7 }
.ring { stroke: var(--bg); stroke-width: 3 }
"""


def x(v, lo, hi):
    return L + (v - lo) / (hi - lo) * (W - L - R)


def y(v, lo, hi):
    return H - B - (v - lo) / (hi - lo) * (H - T - B)


def text(px, py, s, cls="", anchor="start"):
    return f'<text x="{px:.1f}" y="{py:.1f}" class="{cls}" text-anchor="{anchor}">{s}</text>'


def line(x1, y1, x2, y2, cls):
    return f'<line x1="{x1:.1f}" y1="{y1:.1f}" x2="{x2:.1f}" y2="{y2:.1f}" class="{cls}"/>'


def path(pts):
    return "M" + " L".join(f"{a:.1f} {b:.1f}" for a, b in pts)


def curve(pts, color, dash=""):
    d = f' stroke-dasharray="{dash}"' if dash else ""
    return (f'<path d="{path(pts)}" fill="none" stroke="var(--{color})" stroke-width="4" stroke-linejoin="round" '
            f'stroke-linecap="round"{d}/>')


def wash(pts, color, opacity=.12):
    floor = H - B
    return f'<path d="{path(pts + [(pts[-1][0], floor), (pts[0][0], floor)])} Z" fill="var(--{color})" opacity="{opacity}"/>'


def dot(px, py, color, r=9):
    return f'<circle cx="{px:.1f}" cy="{py:.1f}" r="{r}" fill="var(--{color})" class="ring"/>'


def y_axis(ticks, lo, hi, unit=""):
    out = []
    for t in ticks:
        py = y(t, lo, hi)
        out += [line(L, py, W - R, py, "base" if t == lo else "g"), text(L - 14, py + 8, f"{t}{unit}", anchor="end")]
    return out


def legend(entries, px=L):
    out = []
    for color, name in entries:
        out += [f'<circle cx="{px + 9}" cy="{T - 35}" r="9" fill="var(--{color})"/>', text(px + 27, T - 27, name, "n")]
        px += 27 + 12.5 * len(name) + 38
    return out


def save(name, title, sub, body):
    svg = [f'<svg xmlns="http://www.w3.org/2000/svg" width="{W}" height="{H}" viewBox="0 0 {W} {H}" role="img" aria-label="{title}">',
           f"<style>{STYLE}</style>", f'<rect width="{W}" height="{H}" fill="var(--bg)"/>',
           text(40, 58, title, "h"), text(40, 94, sub) if sub else "", *body,
           text(W - 24, H - 20, "Made-up demo data", "s", "end"), "</svg>"]
    (Path(__file__).parent / f"{name}.svg").write_text("\n".join(s for s in svg if s) + "\n", encoding="utf-8")


def training():
    rnd = random.Random(4)
    lo, hi = 20, 80
    pts = []
    for k in range(0, 41):
        v = 71.4 - 46 * math.exp(-k / 7.5) + rnd.uniform(-1, 1) * 1.5 * math.exp(-k / 22)
        pts.append((x(k, 0, 40), y(71.4 if k == 40 else v, lo, hi)))
    ref = y(58.2, lo, hi)
    body = y_axis([20, 40, 60, 80], lo, hi, "%") + [wash(pts, "a"), line(L, ref, W - R, ref, "ref"),
            text(W - R, ref + 34, "Search today: 58%", "n", "end"), curve(pts, "a"), dot(*pts[-1], "a"),
            text(pts[-1][0], pts[-1][1] - 24, "v2: 71%", "v", "end")]
    for k in (0, 10, 20, 30, 40):
        body.append(text(x(k, 0, 40), H - B + 36, f"{k}K" if k else "0", anchor="middle"))
    body.append(text((L + W - R) / 2, H - B + 72, "Training steps", anchor="middle"))
    save("accuracy", "Pathfinder v2 beats today's search early, and keeps going", "Searches where the first result is the right one", body)


def queries():
    rows = [("Misspelled", 31, 68), ("Described in words", 44, 73), ("Brand and type", 63, 78), ("Exact name", 82, 86),
            ("One word", 61, 58)]
    left, lo, hi = 310, 20, 100
    px = lambda v: left + (v - lo) / (hi - lo) * (W - R - left)
    body = legend([("ctx", "Search today"), ("a", "Pathfinder v2")])
    for t in (20, 40, 60, 80, 100):
        body += [line(px(t), T, px(t), H - B, "g"), text(px(t), H - B + 36, f"{t}%", anchor="middle")]
    step = (H - B - T) / len(rows)
    for i, (name, old, new) in enumerate(rows):
        py = T + step * (i + .5)
        side = 1 if new > old else -1
        body += [text(left - 34, py + 8, name, "n", "end"),
                 f'<line x1="{px(old):.1f}" y1="{py:.1f}" x2="{px(new):.1f}" y2="{py:.1f}" stroke="var(--ctx)" stroke-width="5" opacity=".45"/>',
                 dot(px(old), py, "ctx", 11), dot(px(new), py, "a", 13),
                 text(px(new) + 24 * side, py + 9, f"{new}%", "v", "start" if side > 0 else "end")]
    body.append(text((left + W - R) / 2, H - B + 72, "Right product first", anchor="middle"))
    save("kinds", "Typos and vague searches improve most; one-word searches slip", "", body)


def latency():
    def density(v, mode, spread):
        return math.exp(-((math.log(v) - math.log(mode)) ** 2) / (2 * spread ** 2)) / v
    old = [(v, density(v, 24, .30) * 24) for v in range(6, 101)]
    new = [(v, density(v, 34, .25) * 24) for v in range(6, 101)]
    top = max(p for _, p in old + new) * 1.12
    to = lambda series: [(x(v, 0, 100), y(p, 0, top)) for v, p in series]
    body = legend([("ctx", "Search today"), ("a", "Pathfinder v2")])
    body += [wash(to(old), "ctx", .18), wash(to(new), "a", .18), curve(to(old), "ctx"), curve(to(new), "a"),
             line(L, H - B, W - R, H - B, "base")]
    limit = x(80, 0, 100)
    body += [line(limit, T, limit, H - B, "ref"), text(limit + 16, T + 24, "Budget: 80 ms", "n")]
    for v in (0, 20, 40, 60, 80, 100):
        body.append(text(x(v, 0, 100), H - B + 36, str(v), anchor="middle"))
    body.append(text((L + W - R) / 2, H - B + 72, "Time per search (ms)", anchor="middle"))
    save("speed", "It's slower, but stays inside the 80 ms budget", "", body)


def products():
    rnd = random.Random(11)
    groups = [("a", "Outdoors", [(330, 330, 95, 62, 85), (470, 470, 70, 48, 50)]),
              ("b", "Kitchen", [(760, 520, 92, 52, 90), (640, 400, 50, 36, 30)]),
              ("c", "Music", [(945, 285, 76, 56, 80), (850, 360, 40, 30, 18)])]
    body = [f'<g transform="translate(0 14)">{"".join(legend([(c, n) for c, n, _ in groups], 40))}</g>']
    marks = []
    for color, _, blobs in groups:
        for cx, cy, sx, sy, n in blobs:
            for _ in range(n):
                px, py = rnd.gauss(cx, sx), rnd.gauss(cy, sy)
                if 50 < px < W - 50 and T < py < H - 62:
                    marks.append(f'<circle cx="{px:.0f}" cy="{py:.0f}" r="{rnd.choice((6, 7, 8))}" fill="var(--{color})" '
                                 'opacity=".82" stroke="var(--bg)" stroke-width="1.5"/>')
    rnd.shuffle(marks)
    sx, sy = 566, 436
    body += marks + [f'<circle cx="{sx}" cy="{sy}" r="34" fill="none" stroke="var(--ink)" stroke-width="3"/>',
                     f'<circle cx="{sx}" cy="{sy}" r="11" fill="var(--ink)" class="ring"/>',
                     f'<path d="M{sx} {sy + 36} V612" stroke="var(--ink)" stroke-width="2.5" fill="none"/>',
                     f'<rect x="{sx - 235}" y="612" width="470" height="56" rx="14" fill="var(--ink)"/>',
                     f'<text x="{sx}" y="648" text-anchor="middle" style="fill:var(--bg);font-weight:600">“keep soup hot on a hike”</text>']
    save("clusters", "It learned what goes together", "Each dot is a product. A vague search lands between the right two groups.", body)


def water():
    lo, hi = 0, 100
    past = [(d / 24, 92 - 13.2 * (d / 24) - 1.9 * math.sin(d / 24 * 2 * math.pi)) for d in range(0, 97)]
    last = past[-1][1]
    ahead = [(4, last), (6.05, 15), (7, max(0, last - 13.2 * 1.18 * 3))]
    to = lambda s: [(x(a, 0, 7), y(b, lo, hi)) for a, b in s]
    ref = y(15, lo, hi)
    now = to(past)[-1]
    body = y_axis([0, 25, 50, 75, 100], lo, hi, "%") + [
        wash(to(past), "a", .16), line(L, ref, W - R, ref, "ref"), text(L + 10, ref - 14, "Pump stops: 15%", "n"),
        curve(to(past), "a"), curve(to(ahead), "a", "2 13"), dot(*now, "a"),
        text(now[0] + 18, now[1] - 18, f"Now: {last:.0f}%", "v")]
    for d, name in [(0, "4 days ago"), (2, "2 days ago"), (4, "Now"), (6, "In 2 days")]:
        body.append(text(x(d, 0, 7), H - B + 36, name, anchor="start" if d == 0 else "middle"))
    save("water", "At this rate, the pump stops in two days", "Greenhouse water tank, with the forecast dotted", body)


def launch():
    days = [("Mon", 900), ("Tue", 1400), ("Wed", 1700), ("Thu", 3600), ("Fri", 2300), ("Sat", 1400), ("Sun", 1100)]
    lo, hi = 0, 4000
    body = []
    for t in (0, 1000, 2000, 3000, 4000):
        py = y(t, lo, hi)
        body += [line(L, py, W - R, py, "base" if t == 0 else "g"), text(L - 14, py + 8, f"{t:,}", anchor="end")]
    step = (W - L - R) / len(days)
    for i, (d, v) in enumerate(days):
        cx, py, peak = L + step * (i + .5), y(v, lo, hi), v == 3600
        body += [f'<path d="M{cx - 28:.1f} {H - B} V{py + 8:.1f} q0 -8 8 -8 h40 q8 0 8 8 V{H - B} Z" fill="var(--{"a" if peak else "ctx"})"'
                 f'{"" if peak else " opacity=" + chr(34) + ".6" + chr(34)}/>',
                 text(cx, H - B + 36, d, "n" if peak else "", "middle")]
        if peak:
            body.append(text(cx, py - 18, "3,600, after the newsletter", "v", "middle"))
    save("launch", "12,400 people signed up in launch week", "New sign-ups per day", body)


for chart in (training, queries, latency, products, water, launch):
    chart()
