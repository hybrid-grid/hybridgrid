"""Kiểm tra tự động: chữ không đè chữ, không đè dữ liệu, không tràn hình, nằm trọn trong hộp chứa."""

from __future__ import annotations

import itertools

from matplotlib.lines import Line2D
from matplotlib.patches import Patch
from matplotlib.text import Text
from matplotlib.transforms import Bbox

PAD_PT = 1.0

# Gắn vào một Text: t._hg_allow = {"patch", "line"} để cho phép chèn có chủ đích;
# t._hg_container = <Patch> để yêu cầu chữ nằm trọn trong hộp đó.


def _drawn_texts(fig):
    """Chỉ lấy những Text thực sự được vẽ (bỏ nhãn trục của axes đã tắt, nhãn ẩn, chuỗi rỗng)."""
    drawn = []
    orig = Text.draw

    def spy(self, renderer):
        if self.get_visible() and self.get_text().strip():
            drawn.append(self)
        return orig(self, renderer)

    Text.draw = spy
    try:
        fig.canvas.draw()
    finally:
        Text.draw = orig
    seen, out = set(), []
    for txt in drawn:
        if id(txt) not in seen:
            seen.add(id(txt))
            out.append(txt)
    return out


def _strict_overlap(a, b, eps=0.5):
    """Giao thật sự (chạm mép trong phạm vi eps pixel không tính)."""
    return (min(a.x1, b.x1) - max(a.x0, b.x0) > eps) and (min(a.y1, b.y1) - max(a.y0, b.y0) > eps)


def _bbox(txt, renderer, pad_px):
    bb = txt.get_window_extent(renderer)
    return Bbox.from_extents(bb.x0 - pad_px, bb.y0 - pad_px, bb.x1 + pad_px, bb.y1 + pad_px)


def _line_hits(line, bb, renderer):
    path = line.get_path()
    if len(path.vertices) == 0:
        return False
    disp = line.get_transform().transform_path(path)
    if line.get_linestyle() not in ("None", "none", "", " ") and line.get_linewidth() > 0:
        if disp.intersects_bbox(bb, filled=False):
            return True
    if line.get_marker() not in (None, "None", "none", "", " "):
        r = line.get_markersize() * line.figure.dpi / 72 / 2
        for x, y in disp.vertices:
            if bb.x0 - r <= x <= bb.x1 + r and bb.y0 - r <= y <= bb.y1 + r:
                return True
    return False


def check_figure(fig, name: str) -> list[str]:
    texts = _drawn_texts(fig)
    renderer = fig.canvas.get_renderer()
    pad_px = PAD_PT * fig.dpi / 72
    W, H = fig.bbox.width, fig.bbox.height
    problems = []
    boxes = [(_bbox(t_, renderer, pad_px), t_) for t_ in texts]
    tight = [(t_.get_window_extent(renderer), t_) for t_ in texts]

    # 1. Chữ tràn khỏi hình.
    for bb, txt in tight:
        if bb.x0 < 0 or bb.y0 < 0 or bb.x1 > W or bb.y1 > H:
            problems.append(f"{name}: chữ tràn khung: {txt.get_text()!r}")

    # 2. Chữ giao chữ (đệm 1 pt mỗi bên).
    for (b1, t1), (b2, t2) in itertools.combinations(boxes, 2):
        if _strict_overlap(b1, b2):
            problems.append(f"{name}: chữ đè chữ: {t1.get_text()!r} / {t2.get_text()!r}")

    # 3. Chữ đè dữ liệu (đường và patch trong các axes), trừ chỗ được cho phép.
    for bb, txt in tight:
        allow = getattr(txt, "_hg_allow", set())
        for ax in fig.axes:
            if "line" not in allow:
                for ln in ax.lines:
                    if ln.get_visible() and not getattr(ln, "_hg_bg", False) and _line_hits(ln, bb, renderer):
                        problems.append(f"{name}: chữ đè đường: {txt.get_text()!r}")
                        break
            if "patch" not in allow:
                for p in ax.patches:
                    if not p.get_visible() or getattr(p, "_hg_bg", False):
                        continue
                    if _strict_overlap(p.get_window_extent(renderer), bb):
                        problems.append(f"{name}: chữ đè patch: {txt.get_text()!r}")
                        break

    # 4. Chữ phải nằm trọn trong hộp chứa (cho sơ đồ).
    for bb, txt in tight:
        box = getattr(txt, "_hg_container", None)
        if box is not None:
            cb = box.get_window_extent(renderer)
            if not (bb.x0 >= cb.x0 + pad_px and bb.x1 <= cb.x1 - pad_px
                    and bb.y0 >= cb.y0 + pad_px and bb.y1 <= cb.y1 - pad_px):
                problems.append(f"{name}: chữ không nằm trọn trong hộp: {txt.get_text()!r}")

    return sorted(set(problems))


def check_numbers(rows_csv: list[dict], paper_text: str, fields: list[str], name: str) -> list[str]:
    """So khớp số trong CSV với văn bản paper (chấp nhận 12,3 và 12.3, dấu trừ - hoặc −)."""
    problems = []
    norm = paper_text.replace("−", "-").replace("{,}", ",")
    for row in rows_csv:
        for f in fields:
            v = row.get(f, "")
            if v == "":
                continue
            variants = {v, v.replace(".", ",")}
            if not any(var in norm for var in variants):
                problems.append(f"{name}: không tìm thấy {f}={v} ({row}) trong paper")
    return problems
