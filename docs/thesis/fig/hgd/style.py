"""Kích thước, font, bảng màu, nhãn và định dạng số dùng chung cho mọi hình của paper HG-LinUCB-D."""

from __future__ import annotations

import unicodedata
from pathlib import Path

import matplotlib
from matplotlib import font_manager

matplotlib.use("Agg")

HERE = Path(__file__).resolve().parent
FONT_DIR = HERE / "fonts"

# elsarticle 5p hai cột, đo từ log MiKTeX: \columnwidth = 252 pt, \textwidth = 522 pt.
PT_PER_IN = 72.27
COL_W = 252 / PT_PER_IN    # 3,487 in
FULL_W = 522 / PT_PER_IN   # 7,223 in

BASE_PT = 7.0

# Màu bộ lập lịch (Okabe-Ito, đã chạy validate_palette.js: đạt CVD và normal-vision).
SCHED_COLORS = {
    "D80": "#0072B2",
    "D98": "#56B4E9",
    "LL": "#E69F00",
    "SED": "#CC79A7",
}
SCHED_MARKERS = {"D80": "o", "D98": "s", "LL": "^", "SED": "D"}
SCHED_ORDER = ["D80", "D98", "LL", "SED"]

# Bảng màu thứ hai, cho worker: thang xám theo năng lực (w1 nhạt nhất).
WORKER_COLORS = ["#ececec", "#d2d2d2", "#b4b4b4", "#949494", "#747474"]
WORKER_CPU = [0.5, 0.6, 0.8, 1.0, 1.1]
WORKER_SLOTS = [1, 2, 2, 2, 3]
DEGRADED = {"S1": {4, 5}, "S2": {3, 5}}

INK = "#1f1f1f"
INK_2 = "#555555"
GRID = "#e3e3e3"
SHADE = "#f1f1f1"

LABELS = {
    "vi": {
        "D80": "D-0,80", "D98": "D-0,98", "LL": "LL", "SED": "SED",
        "S1": "S1", "S2": "S2 (giữ lại một phần)",
    },
    "en": {
        "D80": "D-0.80", "D98": "D-0.98", "LL": "LL", "SED": "SED",
        "S1": "S1", "S2": "S2 (partially held out)",
    },
}


def setup(lang: str) -> None:
    for f in sorted(FONT_DIR.glob("*.ttf")):
        font_manager.fontManager.addfont(str(f))
    matplotlib.rcParams.update({
        "font.family": "Noto Sans",
        "font.size": BASE_PT,
        "axes.titlesize": BASE_PT + 0.5,
        "axes.labelsize": BASE_PT,
        "xtick.labelsize": BASE_PT - 0.5,
        "ytick.labelsize": BASE_PT - 0.5,
        "legend.fontsize": BASE_PT - 0.5,
        "axes.edgecolor": INK_2,
        "axes.labelcolor": INK,
        "xtick.color": INK_2,
        "ytick.color": INK_2,
        "text.color": INK,
        "axes.linewidth": 0.6,
        "xtick.major.width": 0.6,
        "ytick.major.width": 0.6,
        "xtick.major.size": 2.5,
        "ytick.major.size": 2.5,
        "axes.spines.top": False,
        "axes.spines.right": False,
        "legend.frameon": False,
        "mathtext.fontset": "custom",
        "mathtext.rm": "Noto Sans",
        "mathtext.it": "Noto Sans:italic",
        "mathtext.bf": "Noto Sans:bold",
        "svg.fonttype": "path",
        "svg.hashsalt": "hybridgrid-hgd",
        "pdf.fonttype": 42,
        "axes.unicode_minus": True,
        "figure.facecolor": "white",
        "savefig.facecolor": "white",
        "hatch.linewidth": 0.6,
        "axes.formatter.use_locale": False,
    })


def t(s: str) -> str:
    """Chuẩn hoá NFC cho mọi chuỗi đưa vào hình."""
    return unicodedata.normalize("NFC", s)


def num(x: float, nd: int, lang: str, sign: bool = False) -> str:
    """Định dạng số: dấu phẩy thập phân cho vi, dấu trừ U+2212."""
    s = f"{abs(x):.{nd}f}"
    if lang == "vi":
        s = s.replace(".", ",")
    if x < 0 and float(f"{abs(x):.{nd}f}") != 0:
        s = "−" + s
    elif sign and x > 0:
        s = "+" + s
    return s


def axis_formatter(nd: int, lang: str):
    from matplotlib.ticker import FuncFormatter
    return FuncFormatter(lambda v, _pos: num(v, nd, lang))
