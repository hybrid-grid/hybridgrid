#!/usr/bin/env python3
"""Analyze the RTT probe experiments written by scripts/exp_rtt.sh.

Usage: analyze_rtt.py OUT_DIR [--svg FIGURE.svg]

Prints Markdown tables for E0-E3 and writes OUT_DIR/summary.json. Standard
library only. Paired comparisons use an exact sign-flip permutation test on
the per-block differences (no normality assumption; with n blocks the
smallest two-sided p is 2/2^n).
"""
import csv
import glob
import itertools
import json
import math
import os
import re
import statistics as st
import sys

RTT_NORM = math.log1p(200)


def rtt_feature(ms):
    return min(1.0, math.log1p(max(ms, 0)) / RTT_NORM)


def meta(out):
    m = {}
    for line in open(os.path.join(out, "meta.txt")):
        k, _, v = line.partition(":")
        m[k.strip()] = v.strip()
    return m


def fmt(x, d=2):
    return f"{x:.{d}f}"


def sd(xs):
    return st.stdev(xs) if len(xs) > 1 else 0.0


def ci95(xs):
    # t quantiles for small n (two-sided 95%)
    t = {1: 12.71, 2: 4.30, 3: 3.18, 4: 2.78, 5: 2.57, 6: 2.45, 7: 2.36, 8: 2.31, 9: 2.26, 10: 2.23, 15: 2.13, 20: 2.09}
    n = len(xs)
    if n < 2:
        return 0.0
    q = t.get(n - 1) or t[min(t, key=lambda k: abs(k - (n - 1)))]
    return q * sd(xs) / math.sqrt(n)


def sign_flip_p(diffs):
    diffs = [d for d in diffs if d != 0]
    n = len(diffs)
    if n == 0:
        return 1.0
    obs = abs(sum(diffs))
    hits = 0
    for signs in itertools.product((1, -1), repeat=n):
        if abs(sum(s * d for s, d in zip(signs, diffs))) >= obs - 1e-12:
            hits += 1
    return hits / 2 ** n


def e0(out, delays):
    rows = list(csv.DictReader(open(os.path.join(out, "e0_calibration.csv"))))
    by = {}
    for r in rows:
        by.setdefault(float(r["one_way_ms"]), []).append(float(r["rtt_ms"]))
    base = st.median(by[min(by)])
    print("\n### E0. Proxy calibration (TCP echo, 95 round trips per route)\n")
    print("| one-way delay (ms) | expected RTT = base + 2d (ms) | measured median (ms) | p95 (ms) | error (ms) |")
    print("|---|---|---|---|---|")
    res = []
    for d in sorted(by):
        xs = sorted(by[d])
        med, p95 = st.median(xs), xs[int(0.95 * (len(xs) - 1))]
        exp = base + 2 * d
        print(f"| {fmt(d,0)} | {fmt(exp)} | {fmt(med)} | {fmt(p95)} | {fmt(med-exp,2)} |")
        res.append({"one_way_ms": d, "expected": exp, "median": med, "p95": p95})
    return res


def e1(out, delays, cal=None):
    rows = list(csv.DictReader(open(os.path.join(out, "e1_rtt.csv"))))
    series = {}
    for r in rows:
        series.setdefault(r["worker"], []).append((int(r["t"]), float(r["rtt_ms"])))
    workers = sorted(series)
    steady = {w: [v for t, v in series[w] if 10 <= t < 60] for w in workers}
    base = st.mean(steady[workers[0]])
    # Expected RTT: the probe's own cost on the undelayed link (base) plus
    # the delay the proxy really adds, as calibrated in E0 (nominal 2d when
    # there is no calibration).
    added = [2 * d for d in delays]
    if cal:
        added = [c["median"] - cal[0]["median"] for c in cal]
    print("\n### E1. Probe accuracy at rest (probe every 1 s, EWMA alpha 0.5, t = 10-59 s)\n")
    print("| worker | one-way delay (ms) | added RTT, calibrated (ms) | expected = base + added (ms) | measured mean ± sd (ms) | min-max (ms) | error (ms) | feature [8] |")
    print("|---|---|---|---|---|---|---|---|")
    res = {"workers": [], "base": base}
    for i, w in enumerate(workers):
        d = delays[i]
        xs = steady[w]
        exp = base + added[i]
        m = st.mean(xs)
        print(f"| {w} | {fmt(d,0)} | {fmt(added[i])} | {fmt(exp)} | {fmt(m)} ± {fmt(sd(xs))} | {fmt(min(xs))}-{fmt(max(xs))} | {fmt(m-exp)} | {fmt(rtt_feature(m),3)} |")
        res["workers"].append({"worker": w, "one_way_ms": d, "added": added[i], "expected": exp, "mean": m, "sd": sd(xs),
                               "min": min(xs), "max": max(xs), "feature": rtt_feature(m)})

    # Step response of the last worker: delay set to 0 at t = 60.
    w = workers[-1]
    after = [(t, v) for t, v in series[w] if t >= 60]
    target = st.mean([v for t, v in after if t >= 90])
    before = st.mean(steady[w])
    band = max(0.1 * abs(before - target), 0.5)
    # Settled: the first sample from which 5 in a row are within the band
    # (a later machine-wide hiccup, visible on every worker at once, does
    # not count against the probe).
    settle = None
    for k in range(len(after) - 4):
        if all(abs(v2 - target) <= band for _, v2 in after[k:k + 5]):
            settle = after[k][0] - 60
            break
    print(f"\nStep response, {w}: one-way delay {fmt(delays[-1],0)} -> 0 ms at t = 60 s. "
          f"RTT {fmt(before)} -> {fmt(target)} ms; within ±{fmt(band)} ms of the new level "
          f"{settle} s after the change (probe every 1 s).")
    res["step"] = {"worker": w, "before": before, "after": target, "settle_s": settle, "band": band}
    res["series"] = series
    return res


def load_runs(out):
    runs = {}
    for path in glob.glob(os.path.join(out, "runs", "r*.jsonl")):
        tag = os.path.basename(path)[:-6]
        recs = [json.loads(l) for l in open(path) if l.strip().startswith("{")]
        runs[tag] = [r for r in recs if r.get("event") == "task_completed"]
    return runs


def worker_of(addr):
    m = re.search(r":(\d+)$", addr)
    return f"w{int(m.group(1)) - 61000}" if m else addr


def e2(runs):
    print("\n### E2. LinUCB feature [8] per candidate (all dispatches, hybrid-linucb)\n")
    print("| version | worker | dispatches | mean x[8] | sd | distinct values |")
    print("|---|---|---|---|---|---|")
    res = {}
    for ver in ("old", "new"):
        vals = {}
        for tag, recs in runs.items():
            if f"-{ver}-hybrid-linucb" not in tag:
                continue
            for r in recs:
                for c in r.get("linucb_candidates") or []:
                    x = c.get("x") or []
                    if len(x) > 8:
                        vals.setdefault(worker_of(c["address"]), []).append(x[8])
        res[ver] = {}
        for w in sorted(vals):
            xs = vals[w]
            print(f"| {ver} | {w} | {len(xs)} | {fmt(st.mean(xs),3)} | {fmt(sd(xs),3)} | {len(set(round(v,6) for v in xs))} |")
            res[ver][w] = {"n": len(xs), "mean": st.mean(xs), "sd": sd(xs)}
    return res


def e3(out, runs):
    builds = {}
    for r in csv.DictReader(open(os.path.join(out, "builds.csv"))):
        builds[r["tag"]] = (float(r["seconds"]), int(r["exit"]))
    failed = [t for t, (_, rc) in builds.items() if rc != 0]
    arms = {}
    for tag, (secs, rc) in builds.items():
        m = re.match(r"r(\d+)-(old|new)-(.+)$", tag)
        rep, ver, sched = int(m.group(1)), m.group(2), m.group(3)
        arms.setdefault((sched, ver), {})[rep] = secs
    print("\n### E3. Build time (120 TUs, make -j8, 4 workers x 2 slots)\n")
    if failed:
        print(f"Failed builds (excluded): {', '.join(failed)}\n")
    print("| scheduler | version | n | mean ± 95% CI (s) | sd (s) |")
    print("|---|---|---|---|---|")
    res = {"arms": {}, "paired": {}}
    for (sched, ver) in sorted(arms):
        xs = [v for r, v in sorted(arms[(sched, ver)].items()) if builds[f"r{r}-{ver}-{sched}"][1] == 0]
        print(f"| {sched} | {ver} | {len(xs)} | {fmt(st.mean(xs))} ± {fmt(ci95(xs))} | {fmt(sd(xs))} |")
        res["arms"][f"{sched}/{ver}"] = {"n": len(xs), "mean": st.mean(xs), "sd": sd(xs)}
    print("\n| scheduler | paired blocks | mean difference new - old (s) | relative | sign-flip p (two-sided) |")
    print("|---|---|---|---|---|")
    for sched in sorted({s for s, _ in arms}):
        old, new = arms.get((sched, "old"), {}), arms.get((sched, "new"), {})
        reps = sorted(r for r in old if r in new
                      and builds[f"r{r}-old-{sched}"][1] == 0 and builds[f"r{r}-new-{sched}"][1] == 0)
        diffs = [new[r] - old[r] for r in reps]
        if not diffs:
            continue
        rel = st.mean(diffs) / st.mean([old[r] for r in reps]) * 100
        p = sign_flip_p(diffs)
        print(f"| {sched} | {len(diffs)} | {fmt(st.mean(diffs))} | {fmt(rel,1)}% | {fmt(p,4)} |")
        res["paired"][sched] = {"n": len(diffs), "mean_diff": st.mean(diffs), "rel_pct": rel, "p": p}

    # Holm correction over the paired comparisons, as in the papers.
    ps = sorted(res["paired"].items(), key=lambda kv: kv[1]["p"])
    running = 0.0
    for k, (name, r) in enumerate(ps):
        running = max(running, min(1.0, (len(ps) - k) * r["p"]))
        r["p_holm"] = running
    if ps:
        print("\nHolm-adjusted p: " + ", ".join(f"{n} {fmt(r['p_holm'],4)}" for n, r in res["paired"].items()))

    # Task placement and per-task network overhead.
    print("\n#### Task placement (share of tasks per worker, mean over blocks)\n")
    workers = sorted({worker_of(r["worker_address"]) for recs in runs.values() for r in recs})
    print("| scheduler | version | " + " | ".join(workers) + " |")
    print("|---|---|" + "---|" * len(workers))
    res["placement"] = {}
    for (sched, ver) in sorted(arms):
        shares = {w: [] for w in workers}
        for tag, recs in runs.items():
            if not re.match(rf"r\d+-{ver}-{re.escape(sched)}$", tag) or not recs:
                continue
            for w in workers:
                shares[w].append(sum(1 for r in recs if worker_of(r["worker_address"]) == w) / len(recs))
        cells = [f"{fmt(100*st.mean(shares[w]),1)}%" if shares[w] else "-" for w in workers]
        print(f"| {sched} | {ver} | " + " | ".join(cells) + " |")
        res["placement"][f"{sched}/{ver}"] = {w: st.mean(v) for w, v in shares.items() if v}

    print("\n#### Per-task time by worker (all arms): what a slow link costs each task\n")
    print("| worker | tasks | compile (ms, median) | total (ms, median) | overhead = total - compile (ms, median) |")
    print("|---|---|---|---|---|")
    per = {}
    for recs in runs.values():
        for r in recs:
            per.setdefault(worker_of(r["worker_address"]), []).append(r)
    res["overhead"] = {}
    for w in sorted(per):
        rs = per[w]
        comp = st.median([r["compile_time_ms"] for r in rs])
        tot = st.median([r["total_duration_ms"] for r in rs])
        ov = st.median([r["total_duration_ms"] - r["compile_time_ms"] for r in rs])
        print(f"| {w} | {len(rs)} | {fmt(comp,0)} | {fmt(tot,0)} | {fmt(ov,0)} |")
        res["overhead"][w] = {"tasks": len(rs), "compile_ms": comp, "total_ms": tot, "overhead_ms": ov}
    return res


def svg_e1(series, delays, path):
    W, H, L, B, T, R = 720, 360, 60, 40, 20, 110
    tmax = max(t for s in series.values() for t, _ in s)
    vmax = max(v for s in series.values() for _, v in s) * 1.1
    X = lambda t: L + (W - L - R) * t / tmax
    Y = lambda v: H - B - (H - B - T) * v / vmax
    colors = ["#2563eb", "#16a34a", "#d97706", "#dc2626", "#7c3aed", "#0891b2"]
    out = [f'<svg xmlns="http://www.w3.org/2000/svg" width="{W}" height="{H}" font-family="sans-serif" font-size="12">',
           f'<rect width="{W}" height="{H}" fill="white"/>',
           f'<line x1="{L}" y1="{H-B}" x2="{W-R}" y2="{H-B}" stroke="#333"/>',
           f'<line x1="{L}" y1="{T}" x2="{L}" y2="{H-B}" stroke="#333"/>',
           f'<text x="{(W-R+L)/2}" y="{H-8}" text-anchor="middle">time (s)</text>',
           f'<text x="16" y="{(H-B+T)/2}" transform="rotate(-90 16 {(H-B+T)/2})" text-anchor="middle">measured RTT (ms)</text>',
           f'<line x1="{X(60)}" y1="{T}" x2="{X(60)}" y2="{H-B}" stroke="#999" stroke-dasharray="4 3"/>',
           f'<text x="{X(60)+4}" y="{T+12}" fill="#666">step: last link 0 ms</text>']
    step = 10 ** math.floor(math.log10(vmax / 4)) if vmax > 0 else 1
    v = 0.0
    while v <= vmax:
        out.append(f'<text x="{L-6}" y="{Y(v)+4}" text-anchor="end">{v:g}</text>'
                   f'<line x1="{L}" y1="{Y(v)}" x2="{W-R}" y2="{Y(v)}" stroke="#eee"/>')
        v += step * (2 if vmax / step > 10 else 1)
    for t in range(0, tmax + 1, 20):
        out.append(f'<text x="{X(t)}" y="{H-B+16}" text-anchor="middle">{t}</text>')
    for i, w in enumerate(sorted(series)):
        pts = " ".join(f"{X(t):.1f},{Y(v):.1f}" for t, v in series[w])
        c = colors[i % len(colors)]
        out.append(f'<polyline fill="none" stroke="{c}" stroke-width="2" points="{pts}"/>')
        out.append(f'<text x="{W-R+8}" y="{T+16+18*i}" fill="{c}">{w} (d={delays[i]:g} ms)</text>')
    out.append("</svg>")
    open(path, "w").write("\n".join(out))


def main():
    out = sys.argv[1]
    m = meta(out)
    delays = [float(x) for x in m["delays_ms_one_way"].split()]
    print(f"Run: {m.get('date')}, {m.get('host')}; one-way delays {m['delays_ms_one_way']} ms; "
          f"{m.get('reps')}; workload {m.get('workload')}")
    summary = {"e0": e0(out, delays)}
    r1 = e1(out, delays, summary["e0"])
    runs = load_runs(out)
    summary["e1"] = {k: v for k, v in r1.items() if k != "series"}
    summary["e2"] = e2(runs)
    summary["e3"] = e3(out, runs)
    json.dump(summary, open(os.path.join(out, "summary.json"), "w"), indent=1)
    if "--svg" in sys.argv:
        svg_e1(r1["series"], delays, sys.argv[sys.argv.index("--svg") + 1])


if __name__ == "__main__":
    main()
