#!/usr/bin/env python3
"""Công cụ đọc và trích tài nguyên từ PDF đồ án mẫu / quy định.

Chạy: uv run --with pymupdf python scripts/pdf_tool.py <lệnh> <pdf> [tùy chọn]

Lệnh:
  info      <pdf>                      số trang, khổ giấy, font, cỡ chữ, lề ước lượng (cm)
  skeleton  <pdf>                      dòng đầu/cuối mỗi trang để dựng lại cấu trúc
  images    <pdf> --page N --out DIR   trích mọi ảnh của trang N (giữ alpha), in vị trí đặt (pt)
  render    <pdf> --pages 1,4-6 --out DIR [--dpi 110]   xuất trang thành PNG (dùng cho PDF scan)
"""
import argparse
import collections
import hashlib
import os
import statistics
import sys

import pymupdf


def cm(pt):
    return round(pt / 72 * 2.54, 2)


def parse_pages(spec, n):
    out = []
    for part in spec.split(','):
        if '-' in part:
            a, b = part.split('-')
            out.extend(range(int(a), int(b) + 1))
        else:
            out.append(int(part))
    return [p for p in out if 1 <= p <= n]


def cmd_info(doc, _args):
    fonts, sizes = collections.Counter(), collections.Counter()
    x0s, x1s, y0s, y1s = [], [], [], []
    for page in doc:
        for block in page.get_text('dict')['blocks']:
            for line in block.get('lines', []):
                for span in line['spans']:
                    text = span['text'].strip()
                    if text:
                        fonts[span['font']] += len(text)
                        sizes[round(span['size'], 1)] += len(text)
        blocks = [b for b in page.get_text('blocks') if b[4].strip()]
        if blocks:
            x0s.append(min(b[0] for b in blocks))
            x1s.append(max(b[2] for b in blocks))
            y0s.append(min(b[1] for b in blocks))
            y1s.append(max(b[3] for b in blocks))
    w, h = doc[0].rect.width, doc[0].rect.height
    print(f'trang: {doc.page_count}  khổ: {cm(w)} x {cm(h)} cm')
    if not fonts:
        print('không có lớp chữ (PDF scan) -> dùng lệnh render rồi đọc ảnh')
        return
    print('font (theo số ký tự):', fonts.most_common(8))
    print('cỡ chữ (theo số ký tự):', sizes.most_common(8))
    print('lề ước lượng từ khung chữ (trung vị, gồm header/footer):',
          f'trái {cm(statistics.median(x0s))}  phải {cm(w - statistics.median(x1s))}',
          f'trên {cm(statistics.median(y0s))}  dưới {cm(h - statistics.median(y1s))}')


def cmd_skeleton(doc, _args):
    for i, page in enumerate(doc, 1):
        lines = [x.strip() for x in page.get_text().splitlines() if x.strip()]
        print(f'p{i:03d}: {" | ".join(lines[:3])[:160]}   ...   {" | ".join(lines[-2:])[:100]}')


def cmd_images(doc, args):
    os.makedirs(args.out, exist_ok=True)
    page = doc[args.page - 1]
    for idx, img in enumerate(page.get_images(full=True)):
        xref, smask = img[0], img[1]
        pix = pymupdf.Pixmap(doc, xref)
        if smask:
            pix = pymupdf.Pixmap(pix, pymupdf.Pixmap(doc, smask))
        if pix.n - pix.alpha > 3:
            pix = pymupdf.Pixmap(pymupdf.csRGB, pix)
        digest = hashlib.md5(pix.samples).hexdigest()[:8]
        path = os.path.join(args.out, f'p{args.page:03d}-img{idx}-{digest}.png')
        pix.save(path)
        rects = [tuple(round(v, 1) for v in r) for r in page.get_image_rects(xref)]
        print(f'{path}  {pix.width}x{pix.height}  alpha={pix.alpha}  đặt tại (pt) {rects}')


def cmd_render(doc, args):
    os.makedirs(args.out, exist_ok=True)
    for p in parse_pages(args.pages, doc.page_count):
        path = os.path.join(args.out, f'p{p:03d}.png')
        doc[p - 1].get_pixmap(dpi=args.dpi).save(path)
        print(path)


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument('cmd', choices=['info', 'skeleton', 'images', 'render'])
    ap.add_argument('pdf')
    ap.add_argument('--page', type=int, default=1)
    ap.add_argument('--pages', default='1')
    ap.add_argument('--out', default='out')
    ap.add_argument('--dpi', type=int, default=110)
    args = ap.parse_args()
    doc = pymupdf.open(args.pdf)
    {'info': cmd_info, 'skeleton': cmd_skeleton, 'images': cmd_images, 'render': cmd_render}[args.cmd](doc, args)
    return 0


if __name__ == '__main__':
    sys.exit(main())
