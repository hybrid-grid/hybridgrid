"""Sinh các hình mức A cho paper HG-LinUCB-D.

Chạy:  python make_figures.py [--lang vi|en|all]
Đầu ra: out/figNN-<tên>-<lang>.{pdf,svg,png}. Thoát với mã 1 nếu kiểm tra số liệu hoặc chèn đè thất bại.
"""

from __future__ import annotations

import argparse
import csv
import sys
from pathlib import Path

import matplotlib.pyplot as plt
import numpy as np
from matplotlib.lines import Line2D
from matplotlib.patches import FancyArrowPatch, FancyBboxPatch, Patch, Rectangle

import checks
import style as S
from style import t

HERE = Path(__file__).resolve().parent
DATA = HERE / "data"
OUT = HERE / "out"
PAPER = {lang: HERE.parents[1] / f"paper-hg-d-{lang}.md" for lang in ("vi", "en")}


def load(name):
    with open(DATA / name, encoding="utf-8") as fh:
        return list(csv.DictReader(line for line in fh if not line.startswith("#")))


T5, T6, T7, MECH = load("table5.csv"), load("table6.csv"), load("table7.csv"), load("mechanism.csv")
WINDOWS = ["k1_20", "k21_40", "k41_60", "k61_80", "k81_100", "k101_120", "k121_140", "k141_160"]

TXT = {
    "vi": {
        "f3a": "(a) Năm worker là năm container trên một host",
        "host": "host: 2 × Xeon E5-2686 v4",
        "builder": "builder\n2 CPU\nninja -j3",
        "coord": "coordinator\n0,25 CPU\nbộ lập lịch",
        "cpu": "CPU",
        "deg": "suy giảm",
        "note": ("Ô gạch chéo = worker suy giảm: stress-ng\n"
                 "--cpu 3 chạy trong container tới hết phiên.\n"
                 "Năng lực khai báo và số slot không đổi.\n"
                 "S1: w4 + w5 = 2,1/4,0 lõi, 5/10 slot\n"
                 "S2: w3 + w5 = 1,9/4,0 lõi, 5/10 slot"),
        "f3b": "(b) Dòng thời gian một ô thí nghiệm (một phiên hai build, coordinator khởi động lại mỗi ô)",
        "warm": "warm-start 1–100 (chỉ HG-LinUCB-D)",
        "b1": "build 1 (học)",
        "b2": "build 2: được đo (152 tác vụ)",
        "trig": "kích hoạt {a} · xác nhận {b}",
        "gap": "{r} dispatch với γ = 0,80",
        "xdisp": "số thứ tự dispatch trong phiên",
        "f4x": "Δ thời gian build 2 (s), D-0,80 trừ baseline\n(âm = D-0,80 nhanh hơn)",
        "f4r": "% · số khối\nnhanh hơn",
        "f5x": "% tác vụ build 2 mà mỗi worker nhận (trung bình)",
        "f5r": "trung vị gộp\ntới worker\nsuy giảm",
        "f5deg": "worker suy giảm",
        "f6x": "dispatch sau thời điểm xác nhận (cửa sổ 20 dispatch)",
        "f6y": "% tới worker suy giảm",
        "f6band": "cửa sổ chứa lúc build 2 bắt đầu",
        "f7a": "(a) Trung vị khoảng cách $G_t$\ngiữa worker khỏe và suy giảm",
        "f7ay": "thang phần thưởng",
        "f7b": "(b) Số hạng khám phá\nđổi người thắng",
        "f7by": "% quyết định build 2",
        "f7c": "(c) Kết thúc ở worker suy giảm",
        "f7cx": "% khối",
        "f8x": "số lần cập nhật của chính worker đó ($k$)",
        "f8y": "trọng số của $k$ kết quả gần nhất (%)",
        "f8half": "bán rã {h}",
        "f8pt": "$k$ = 3: {v}%",
    },
    "en": {
        "f3a": "(a) Five workers are five containers on one host",
        "host": "host: 2 × Xeon E5-2686 v4",
        "builder": "builder\n2 CPU\nninja -j3",
        "coord": "coordinator\n0.25 CPU\nscheduler",
        "cpu": "CPU",
        "deg": "degraded",
        "note": ("Hatched cell = degraded worker: stress-ng\n"
                 "--cpu 3 runs in the container until the end.\n"
                 "Declared capacity and slots are unchanged.\n"
                 "S1: w4 + w5 = 2.1/4.0 cores, 5/10 slots\n"
                 "S2: w3 + w5 = 1.9/4.0 cores, 5/10 slots"),
        "f3b": "(b) Timeline of one cell (one two-build session; the coordinator restarts for every cell)",
        "warm": "warm-start 1–100 (HG-LinUCB-D only)",
        "b1": "build 1 (learning)",
        "b2": "build 2: measured (152 tasks)",
        "trig": "trigger {a} · confirmed {b}",
        "gap": "{r} dispatches with γ = 0.80",
        "xdisp": "dispatch index within the session",
        "f4x": "Δ build-2 time (s), D-0.80 minus baseline\n(negative = D-0.80 faster)",
        "f4r": "% · blocks\nfaster",
        "f5x": "% of build-2 tasks each worker received (mean)",
        "f5r": "pooled median\nto degraded\nworkers",
        "f5deg": "degraded worker",
        "f6x": "dispatches after the confirmed onset (20-dispatch windows)",
        "f6y": "% to degraded workers",
        "f6band": "window in which build 2 starts",
        "f7a": "(a) Median gap $G_t$ between\nhealthy and degraded workers",
        "f7ay": "reward scale",
        "f7b": "(b) Exploration bonus\nflips the winner",
        "f7by": "% of build-2 decisions",
        "f7c": "(c) Build ends on a degraded worker",
        "f7cx": "% of blocks",
        "f8x": "updates of that worker ($k$)",
        "f8y": "weight of last $k$ outcomes (%)",
        "f8half": "half-life {h}",
        "f8pt": "$k$ = 3: {v}%",
    },
}


def L(lang, key):
    return t(S.LABELS[lang].get(key, key))


def X(lang, key):
    return t(TXT[lang][key])


def _txt(ax, x, y, s, container=None, allow=(), **kw):
    h = ax.text(x, y, t(s), **kw)
    if container is not None:
        h._hg_container = container
    h._hg_allow = set(allow)
    return h


def _bg(artist):
    artist._hg_bg = True
    return artist


# ---------------------------------------------------------------- Hình 3

def fig03(lang):
    fig = plt.figure(figsize=(S.FULL_W, 3.75), layout="constrained")
    gs = fig.add_gridspec(2, 1, height_ratios=[1.75, 1.25])
    ax = fig.add_subplot(gs[0])
    ax.set_xlim(0, 100)
    ax.set_ylim(0, 50)
    ax.axis("off")
    ax.set_title(X(lang, "f3a"), loc="left", pad=2)

    host = _bg(FancyBboxPatch((0.6, 1.0), 98.8, 47.5, boxstyle="round,pad=0,rounding_size=1.2",
                              fc="white", ec=S.INK_2, lw=0.8, ls=(0, (4, 2))))
    ax.add_patch(host)
    _txt(ax, 98.6, 46.6, X(lang, "host"), allow={"patch"}, ha="right", va="top",
         color=S.INK_2, fontsize=S.BASE_PT - 0.5)

    def box(x0, x1, y0, y1, label, fc="white", bold_first=True):
        p = _bg(FancyBboxPatch((x0, y0), x1 - x0, y1 - y0, boxstyle="round,pad=0,rounding_size=0.8",
                               fc=fc, ec=S.INK, lw=0.7))
        ax.add_patch(p)
        lines = label.split("\n")
        _txt(ax, (x0 + x1) / 2, (y0 + y1) / 2, "\n".join(lines), container=p, allow={"patch"},
             ha="center", va="center", linespacing=1.25)
        return p

    box(3, 16, 22, 38, X(lang, "builder"))
    box(21, 35, 22, 38, X(lang, "coord"))
    ax.add_patch(_bg(FancyArrowPatch((16.2, 30), (20.8, 30), arrowstyle="-|>", mutation_scale=7,
                                     color=S.INK, lw=0.8)))

    # Worker: chiều rộng tỉ lệ hạn mức CPU.
    x = 41.0
    gap = 1.4
    unit = (97.0 - x - gap * 4) / 4.0
    wx = []
    for i, (cpu, slots) in enumerate(zip(S.WORKER_CPU, S.WORKER_SLOTS), start=1):
        w = cpu * unit
        wx.append((x, x + w))
        p = _bg(FancyBboxPatch((x, 21), w, 19, boxstyle="round,pad=0,rounding_size=0.8",
                               fc=S.WORKER_COLORS[i - 1], ec=S.INK, lw=0.7))
        ax.add_patch(p)
        _txt(ax, x + w / 2, 37.6, f"w{i}", container=p, allow={"patch"}, ha="center", va="top",
             fontweight="bold")
        _txt(ax, x + w / 2, 32.0, f"{S.num(cpu, 1, lang)} {X(lang, 'cpu')}", container=p, allow={"patch"},
             ha="center", va="center")
        sw, sg = 1.9, 0.6
        tot = slots * sw + (slots - 1) * sg
        sx = x + (w - tot) / 2
        for k in range(slots):
            ax.add_patch(_bg(Rectangle((sx + k * (sw + sg), 23.0), sw, 3.2, fc="white", ec=S.INK, lw=0.6)))
        x += w + gap
    ax.add_patch(_bg(FancyArrowPatch((35.2, 30), (40.6, 30), arrowstyle="-|>", mutation_scale=7,
                                     color=S.INK, lw=0.8)))

    # Ma trận kịch bản: worker nào suy giảm.
    for row, (scen, y0) in enumerate((("S1", 12.6), ("S2", 4.4))):
        _txt(ax, 40.2, y0 + 3.0, scen, ha="right", va="center", fontweight="bold")
        for i, (x0, x1) in enumerate(wx, start=1):
            deg = i in S.DEGRADED[scen]
            cell = _bg(Rectangle((x0, y0), x1 - x0, 6.0, fc="white", ec=S.INK if deg else S.GRID,
                                 lw=0.7 if deg else 0.6, hatch="////" if deg else None))
            ax.add_patch(cell)
            if deg:
                lab = _bg(Rectangle((x0 + (x1 - x0) / 2 - 4.8, y0 + 1.0), 9.6, 4.0, fc="white", ec="none"))
                ax.add_patch(lab)
                _txt(ax, x0 + (x1 - x0) / 2, y0 + 3.0, X(lang, "deg"), container=lab, allow={"patch"},
                     ha="center", va="center", fontsize=S.BASE_PT - 0.8)

    note = _bg(FancyBboxPatch((2.4, 2.6), 33.8, 17.4, boxstyle="round,pad=0,rounding_size=0.8",
                              fc=S.SHADE, ec="none"))
    ax.add_patch(note)
    _txt(ax, 3.6, 11.3, X(lang, "note"), container=note, allow={"patch"}, ha="left", va="center",
         fontsize=S.BASE_PT - 1.0, linespacing=1.3)

    # (b) Dòng thời gian.
    bx = fig.add_subplot(gs[1])
    bx.set_title(X(lang, "f3b"), loc="left", pad=2)
    bx.set_xlim(-2, 310)
    bx.set_ylim(-1.2, 3.3)
    rows = {"S1": 1.6, "S2": 0.0}
    meta = {"S1": (101, (105, 108), "44–46"), "S2": (131, (134, 139), "13–16")}
    hb = 0.5
    for scen, y in rows.items():
        b1 = _bg(Rectangle((1, y - hb / 2), 151, hb, fc=S.SHADE, ec=S.INK_2, lw=0.5))
        b2 = _bg(Rectangle((153, y - hb / 2), 151, hb, fc="#d9e6f2", ec=S.INK_2, lw=0.5))
        bx.add_patch(b1)
        bx.add_patch(b2)
        _txt(bx, 40, y, X(lang, "b1"), container=b1, allow={"patch"}, ha="center", va="center")
        _txt(bx, 228.5, y, X(lang, "b2"), container=b2, allow={"patch"}, ha="center", va="center")
        trig, (c0, c1), rng = meta[scen]
        conf = _bg(Rectangle((c0, y - hb / 2), c1 - c0 + 1, hb, fc=S.INK, ec="none"))
        bx.add_patch(conf)
        ln = bx.plot([trig, trig], [y - hb / 2, y + hb / 2 + 0.28], color=S.INK, lw=0.9)[0]
        ln._hg_bg = True
        _txt(bx, trig - 1, y + hb / 2 + 0.34, X(lang, "trig").format(a=trig, b=f"{c0}–{c1}"),
             ha="right", va="bottom", fontsize=S.BASE_PT - 0.5)
        ar = _bg(FancyArrowPatch((c1 + 1, y - hb / 2 - 0.28), (153, y - hb / 2 - 0.28),
                                 arrowstyle="|-|", mutation_scale=2.5, color=S.INK, lw=0.7))
        bx.add_patch(ar)
        _txt(bx, 153 + 2, y - hb / 2 - 0.28, X(lang, "gap").format(r=rng), ha="left", va="center",
             fontsize=S.BASE_PT - 0.5)
    warm = _bg(Rectangle((1, 2.75), 100, 0.32, fc="#dcebf6", ec=S.SCHED_COLORS["D80"], lw=0.8))
    bx.add_patch(warm)
    _txt(bx, 103, 2.91, X(lang, "warm"), ha="left", va="center", fontsize=S.BASE_PT - 0.5,
         color=S.INK)
    sep = bx.plot([152.5, 152.5], [-1.0, rows["S1"] + hb / 2 + 0.25], color=S.INK_2, lw=0.6,
                  ls=(0, (2, 2)))[0]
    sep._hg_bg = True
    bx.set_yticks([rows["S1"], rows["S2"]], [L(lang, "S1"), L(lang, "S2")])
    bx.tick_params(axis="y", length=0)
    bx.spines["left"].set_visible(False)
    bx.set_xticks([1, 50, 100, 152, 200, 250, 304])
    bx.set_xlabel(X(lang, "xdisp"))
    return fig


# ---------------------------------------------------------------- Hình 4

def fig04(lang):
    fig = plt.figure(figsize=(S.COL_W, 2.55), layout="constrained")
    gs = fig.add_gridspec(2, 2, width_ratios=[3.0, 1.05], hspace=0.08, wspace=0.02)
    order = ["LL", "SED", "D98"]
    lo = min(float(r["ci_lo"]) for r in T5)
    for i, scen in enumerate(("S1", "S2")):
        ax = fig.add_subplot(gs[i, 0])
        rx = fig.add_subplot(gs[i, 1], sharey=ax)
        rows = {r["baseline"]: r for r in T5 if r["scenario"] == scen}
        ys = np.arange(len(order))[::-1]
        for y, b in zip(ys, order):
            r = rows[b]
            d, a, c = float(r["delta_s"]), float(r["ci_lo"]), float(r["ci_hi"])
            ax.plot([a, c], [y, y], color=S.SCHED_COLORS[b], lw=1.6, solid_capstyle="butt")
            ax.plot([d], [y], marker=S.SCHED_MARKERS[b], ms=5, color=S.SCHED_COLORS[b],
                    mec="white", mew=0.6, ls="none")
            rx.text(0.0, y, t(f"{S.num(float(r['pct']), 1, lang)}% · {r['faster']}/{r['blocks']}"),
                    ha="left", va="center")
        ax.axvline(0, color=S.INK_2, lw=0.7, ls=(0, (3, 2)))
        ax.set_xlim(np.floor(lo / 10) * 10 - 2, 4)
        ax.set_xticks(np.arange(np.floor(lo / 10) * 10, 1, 10))
        ax.xaxis.set_major_formatter(S.axis_formatter(0, lang))
        ax.set_yticks(ys, [L(lang, b) for b in order])
        ax.set_ylim(-0.6, len(order) - 0.4)
        ax.set_title(L(lang, scen), loc="left", pad=2)
        ax.grid(axis="x", color=S.GRID, lw=0.5)
        ax.set_axisbelow(True)
        rx.axis("off")
        rx.set_xlim(0, 1)
        if i == 0:
            rx.set_title(X(lang, "f4r"), loc="left", pad=2, fontsize=S.BASE_PT - 0.5,
                         color=S.INK_2)
            ax.tick_params(labelbottom=False)
        else:
            ax.set_xlabel(X(lang, "f4x"))
    return fig


# ---------------------------------------------------------------- Hình 5

def fig05(lang):
    # Chỉ vẽ tỉ lệ trung bình theo worker (Bảng 6). Tỉ lệ trung vị gộp tới worker suy giảm không vẽ,
    # vì đặt trung vị cạnh các đoạn trung bình dễ gây nhầm (tổng hai đoạn khác con số trung vị).
    fig = plt.figure(figsize=(S.COL_W, 3.0), layout="constrained")
    gs = fig.add_gridspec(2, 1, hspace=0.06)
    for i, scen in enumerate(("S1", "S2")):
        ax = fig.add_subplot(gs[i, 0])
        rows = {r["scheduler"]: r for r in T6 if r["scenario"] == scen}
        ys = np.arange(4)[::-1]
        for y, sc in zip(ys, S.SCHED_ORDER):
            r = rows[sc]
            left = 0.0
            for w in range(1, 6):
                v = float(r[f"w{w}"])
                if v <= 0:
                    continue
                ax.barh(y, v, left=left, height=0.62, color=S.WORKER_COLORS[w - 1],
                        edgecolor="white", lw=0.6)
                if w in S.DEGRADED[scen]:
                    ax.barh(y, v, left=left, height=0.62, facecolor="none", edgecolor=S.INK,
                            hatch="////", lw=0.0)
                left += v
        ax.set_xlim(0, 100.5)
        ax.set_yticks(ys, [L(lang, s) for s in S.SCHED_ORDER])
        ax.set_ylim(-0.55, 3.55)
        ax.tick_params(axis="y", length=0)
        ax.set_title(L(lang, scen), loc="left", pad=2)
        ax.xaxis.set_major_formatter(S.axis_formatter(0, lang))
        if i == 0:
            ax.tick_params(labelbottom=False)
        else:
            ax.set_xlabel(X(lang, "f5x"))
    handles = [Patch(fc=S.WORKER_COLORS[i], ec=S.INK_2, lw=0.4,
                     label=f"w{i + 1} ({S.num(S.WORKER_CPU[i], 1, lang)} CPU)") for i in range(5)]
    handles.append(Patch(fc="white", ec=S.INK, hatch="////", lw=0.4, label=X(lang, "f5deg")))
    fig.legend(handles=handles, loc="outside upper center", ncol=3, handlelength=1.2,
               columnspacing=1.0, handletextpad=0.4)
    return fig


# ---------------------------------------------------------------- Hình 6

def fig06(lang):
    fig = plt.figure(figsize=(S.COL_W, 3.1), layout="constrained")
    axes = fig.subplots(2, 1, sharex=True)
    centers = np.arange(10, 160, 20)
    offs = {"D80": -3.9, "D98": -1.3, "LL": 1.3, "SED": 3.9}
    band = {"S1": (40, 60), "S2": (0, 20)}
    for ax, scen in zip(axes, ("S1", "S2")):
        a, b = band[scen]
        _bg(ax.axvspan(a, b, color=S.SHADE, lw=0))
        rows = {r["scheduler"]: r for r in T7 if r["scenario"] == scen}
        for sc in S.SCHED_ORDER:
            ys = [float(rows[sc][w]) for w in WINDOWS]
            ax.plot(centers + offs[sc], ys, color=S.SCHED_COLORS[sc], lw=1.1 if sc != "D80" else 1.6,
                    marker=S.SCHED_MARKERS[sc], ms=3.6, mec="white", mew=0.5,
                    zorder=3 if sc == "D80" else 2)
        ax.set_ylim(-2, 50)
        ax.set_yticks([0, 10, 20, 30, 40, 50])
        ax.set_xlim(0, 160)
        ax.set_xticks(np.arange(0, 161, 20))
        ax.grid(axis="y", color=S.GRID, lw=0.5)
        ax.set_axisbelow(True)
        ax.set_title(L(lang, scen), loc="left", pad=2)
        ax.set_ylabel(X(lang, "f6y"))
    axes[1].set_xlabel(X(lang, "f6x"))
    handles = [Line2D([], [], color=S.SCHED_COLORS[s], marker=S.SCHED_MARKERS[s], ms=3.6, mec="white",
                      mew=0.5, lw=1.2, label=L(lang, s)) for s in S.SCHED_ORDER]
    handles.append(Patch(fc=S.SHADE, ec="none", label=X(lang, "f6band")))
    fig.legend(handles=handles, loc="outside upper center", ncol=3, handlelength=1.6,
               columnspacing=1.0, handletextpad=0.4)
    return fig


# ---------------------------------------------------------------- Hình 7

def fig07(lang):
    fig = plt.figure(figsize=(S.FULL_W, 2.05), layout="constrained")
    gs = fig.add_gridspec(1, 4, width_ratios=[1.0, 1.0, 1.05, 1.05])
    m = {(r["scenario"], r["scheduler"]): r for r in MECH}
    x = np.arange(2)
    bw = 0.34
    for k, (key, ylab, nd, ymax, suffix) in enumerate((("gap", "f7ay", 4, 0.085, ""),
                                                       ("flip_pct", "f7by", 1, 26, "%"))):
        ax = fig.add_subplot(gs[k])
        for j, sc in enumerate(("D80", "D98")):
            vals = [float(m[(s, sc)][key]) for s in ("S1", "S2")]
            xs = x + (j - 0.5) * bw
            ax.bar(xs, vals, width=bw * 0.92, color=S.SCHED_COLORS[sc], label=L(lang, sc))
            for xx, v in zip(xs, vals):
                ax.text(xx, v + ymax * 0.02, t(S.num(v, nd, lang) + suffix), ha="center", va="bottom",
                        fontsize=S.BASE_PT - 0.8)
        ax.set_xticks(x, ["S1", "S2"])
        ax.set_ylim(0, ymax)
        ax.yaxis.set_major_formatter(S.axis_formatter(2 if key == "gap" else 0, lang))
        ax.set_ylabel(X(lang, ylab))
        ax.set_title(X(lang, "f7a" if k == 0 else "f7b"), loc="left", pad=2)
        ax.grid(axis="y", color=S.GRID, lw=0.5)
        ax.set_axisbelow(True)
    for k, scen in enumerate(("S1", "S2")):
        ax = fig.add_subplot(gs[2 + k])
        ys = np.arange(4)[::-1]
        for y, sc in zip(ys, S.SCHED_ORDER):
            r = m[(scen, sc)]
            kk, nn = int(r["last_k"]), int(r["last_n"])
            v = 100 * kk / nn
            ax.barh(y, v, height=0.6, color=S.SCHED_COLORS[sc])
            ax.text(v + 3, y, f"{kk}/{nn}", ha="left", va="center", fontsize=S.BASE_PT - 0.8)
        ax.set_yticks(ys, [L(lang, s) for s in S.SCHED_ORDER])
        ax.tick_params(axis="y", length=0)
        ax.set_xlim(0, 128)
        ax.set_xticks([0, 50, 100])
        ax.set_xlabel(X(lang, "f7cx"))
        first = X(lang, "f7c") if k == 0 else " "
        ax.set_title(t(first + "\n" + L(lang, scen)), loc="left", pad=2)
    handles = [Patch(fc=S.SCHED_COLORS[s], label=L(lang, s)) for s in S.SCHED_ORDER]
    fig.legend(handles=handles, loc="outside upper center", ncol=4, handlelength=1.2,
               columnspacing=1.4, handletextpad=0.4)
    return fig


# ---------------------------------------------------------------- Hình P2-a

def fig08(lang):
    fig = plt.figure(figsize=(S.COL_W, 2.1), layout="constrained")
    ax = fig.add_subplot()
    k = np.arange(0, 61)
    for g, sc in ((0.80, "D80"), (0.98, "D98")):
        ax.plot(k, 100 * (1 - g ** k), color=S.SCHED_COLORS[sc], lw=1.5,
                label=f"γ = {S.num(g, 2, lang)}")
    ax.axhline(50, color=S.INK_2, lw=0.6, ls=(0, (3, 2)))
    for h, sc, xt in ((3.1, "D80", 7.0), (34.3, "D98", 36.0)):
        ax.plot([h, h], [0, 50], color=S.SCHED_COLORS[sc], lw=0.7, ls=(0, (1.5, 1.5)))
        ax.text(xt, 40, t(X(lang, "f8half").format(h=S.num(h, 1, lang))), ha="left", va="center",
                fontsize=S.BASE_PT - 0.8, color=S.INK)
    v3 = 100 * (1 - 0.8 ** 3)
    ax.plot([3], [v3], marker="o", ms=4, color=S.SCHED_COLORS["D80"], mec="white", mew=0.5, ls="none")
    ax.text(7.0, 60, t(X(lang, "f8pt").format(v=S.num(v3, 1, lang))), ha="left", va="center",
            fontsize=S.BASE_PT - 0.8)
    ax.set_xlim(0, 60)
    ax.set_ylim(0, 102)
    ax.set_yticks([0, 25, 50, 75, 100])
    ax.set_xlabel(X(lang, "f8x"))
    ax.set_ylabel(X(lang, "f8y"))
    ax.grid(color=S.GRID, lw=0.5)
    ax.set_axisbelow(True)
    ax.legend(loc="lower right")
    return fig


FIGS = [
    ("thiet-lap", fig03),
    ("delta", fig04),
    ("phan-bo", fig05),
    ("theo-cua-so", fig06),
    ("chi-so-mo-ta", fig07),
    ("tri-nho", fig08),
]


def number_checks(lang):
    text = PAPER[lang].read_text(encoding="utf-8")
    probs = []
    probs += checks.check_numbers(T5, text, ["baseline_median_s", "delta_s", "ci_lo", "ci_hi", "pct"], "Bảng 5")
    probs += checks.check_numbers(T6, text, ["w1", "w2", "w3", "w4", "w5", "to_degraded"], "Bảng 6")
    probs += checks.check_numbers(T7, text, WINDOWS, "Bảng 7")
    probs += checks.check_numbers(MECH, text, ["gap", "flip_pct"], "Mục 8.4")
    # Ràng buộc số học: build 2 bắt đầu ở dispatch 153.
    for a, b in ((105, 48), (108, 45), (134, 19), (139, 14)):
        if a + b != 153:
            probs.append(f"mốc dispatch: {a} + {b} != 153")
    if sum(S.WORKER_SLOTS) != 10:
        probs.append("tổng slot khác 10")
    for scen, ws in S.DEGRADED.items():
        if sum(S.WORKER_SLOTS[w - 1] for w in ws) != 5:
            probs.append(f"{scen}: số slot suy giảm khác 5")
    for r in T6:
        tot = sum(float(r[f"w{w}"]) for w in range(1, 6))
        if abs(tot - 100) > 0.15:
            probs.append(f"Bảng 6 {r['scenario']} {r['scheduler']}: tổng {tot:.1f}")
    return probs


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--lang", default="vi", choices=["vi", "en", "all"])
    args = ap.parse_args()
    langs = ["vi", "en"] if args.lang == "all" else [args.lang]
    OUT.mkdir(exist_ok=True)
    problems = []
    for lang in langs:
        S.setup(lang)
        if lang == "vi":
            problems += number_checks(lang)
        for name, fn in FIGS:
            fig = fn(lang)
            problems += checks.check_figure(fig, f"{name}-{lang}")
            stem = OUT / f"{name}-{lang}"
            fig.savefig(stem.with_suffix(".pdf"), metadata={"CreationDate": None, "ModDate": None})
            fig.savefig(stem.with_suffix(".svg"), metadata={"Date": None})
            fig.savefig(stem.with_suffix(".png"), dpi=200)
            plt.close(fig)
            print(f"ok  {stem.name}")
    if problems:
        print("\nVẤN ĐỀ:")
        for p in problems:
            print("  -", p)
        sys.exit(1)
    print("\nMọi kiểm tra đều đạt.")


if __name__ == "__main__":
    main()
