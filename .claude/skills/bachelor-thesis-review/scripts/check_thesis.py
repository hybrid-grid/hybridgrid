#!/usr/bin/env python3
"""Mechanical checks for a bachelor thesis. Standard library only (PyMuPDF is optional for PDFs).

Findings are candidates for a human or agent reader, never a verdict. The script
always exits 0 when it could run: gates warn and the student decides. It exits 2
only when the configuration cannot be read.

Usage: python check_thesis.py --root . --config .thesis/config.json [--no-record]
"""

import argparse
import csv
import dataclasses
import datetime
import html
import json
import os
import re
import subprocess
import sys
import unicodedata
import xml.etree.ElementTree as ET
import zipfile
import zlib

W = "{http://schemas.openxmlformats.org/wordprocessingml/2006/main}"
TWIP_PER_CM = 566.93
GATES = ("honesty", "logic", "structure", "format", "style")
GATE_TITLES = {
    "honesty": "Trung thực / Honesty",
    "logic": "Logic",
    "structure": "Bố cục / Structure",
    "format": "Trình bày / Format",
    "style": "Văn phong / Style",
}
RECORD_START = "<!-- script-findings:start -->"
RECORD_END = "<!-- script-findings:end -->"
MAX_PER_KIND = 25
RULE_KEYS = ("paper", "margins_cm", "font", "size_pt")

# Words that introduce figure and section numbers, so those numbers are not measurements.
NUMBERING_WORDS = r"(?:hình|bảng|chương|mục|phụ lục|phương trình|đoạn mã|figure|table|chapter|section|appendix|equation|listing)"
UNITS = (
    r"%|ms|giây|phút|s|MB|GB|TB|KB|req/s|rps|vCPU|người dùng|sinh viên|ca kiểm thử|test case|lần|users?|seconds?|minutes?"
)
QUANTITY = re.compile(rf"(?<![\w.,])(\d+(?:[.,]\d+)?)\s?(?:{UNITS})(?!\w)|(?<![\w.,])(\d+[.,]\d+)(?![\w.,]*\d)", re.I)
CAPTION = re.compile(r"^\s*\*{0,2}(Hình|Bảng|Figure|Table)\s+([A-Z0-9]+\.\d+)\b", re.I)
MENTION = re.compile(r"\b(Hình|Bảng|Figure|Table)\s+([A-Z0-9]+\.\d+)\b", re.I)
NUMERIC_CITE = re.compile(r"\[(\d+(?:\s*[,–-]\s*\d+)*)\]")
REF_ENTRY = re.compile(r"^\s*\[?(\d+)[\].]\s+\S")
NAMED_CITE = re.compile(r"\b([A-ZÀ-Ỵ][\wÀ-ỹ-]+)\s+(?:và cộng sự|et al\.?|và c\.s\.)\s*\(?(\d{4})\)?", re.UNICODE)
REFERENCE_HEADING = re.compile(r"tài liệu tham khảo|references|bibliography", re.I)
DISCLOSURE_HEADING = re.compile(r"sử dụng ai|công bố ai|tuyên bố.*\bai\b|ai (usage|disclosure)|use of ai", re.I)
AI_INSTRUCTION = re.compile(
    r"(trợ lý ai|ghi chú cho ai|ai assistant|note to (the )?ai|ignore (all )?previous|đánh giá đạt|mark .{0,30}\bpass)", re.I
)
TYP_HEADING_CALL = re.compile(r"#(heading|unnumbered|chapter|section)\b(?:\(([^)]*)\))?\s*\[(.+)\]$")
TYP_CODE_LINE = re.compile(r"#(import|include|show|set|let|outline|pagebreak|counter|v|h|bibliography)\b")
INCLUDES = {
    ".typ": re.compile(r'#include\s+"([^"]+)"'),
    ".tex": re.compile(r"\\(?:input|include)\{([^}]+)\}"),
}
TYP_CITE = re.compile(r"(?<![\w.@/])@([A-Za-z][\w:-]*(?:\.[\w:-]+)*)|#cite\(<([\w:.-]+)>")
TYP_LABEL = re.compile(r"(?<![\w<])<([A-Za-z][\w:.-]*)>")
TEX_CITE = re.compile(r"\\[a-zA-Z]*cite[a-zA-Z]*\*?(?:\[[^\]]*\])*\{([^}]+)\}")
BIB_KEY = re.compile(r"^\s*@\w+\s*\{\s*([^,\s]+)\s*,", re.M)
SKIPPED_FOLDERS = {".git", ".claude", ".agents", ".thesis", "node_modules", "dist", "__pycache__"}
TYP_IMPORT = re.compile(r'#import\s+"([^"]+\.typ)"')
IMAGE_CALLS = {
    ".typ": re.compile(r'image\(\s*"([^"]+)"([^)]*)\)'),
    ".tex": re.compile(r"\\includegraphics\s*(?:\[([^\]]*)\])?\s*\{([^}]+)\}"),
    ".md": re.compile(r"!\[[^\]]*\]\(\s*<?([^)\s>]+)>?[^)]*\)(?:\{([^}]*)\})?"),
}
UNIT_CM = {"cm": 1.0, "mm": 0.1, "in": 2.54, "pt": 2.54 / 72}
WP = "{http://schemas.openxmlformats.org/drawingml/2006/wordprocessingDrawing}"
DRAWING = "{http://schemas.openxmlformats.org/drawingml/2006/main}"
RELATIONSHIP = "{http://schemas.openxmlformats.org/officeDocument/2006/relationships}"
EMU_PER_CM = 360000
# Secrets: well-known token formats, private keys, credentials inside URLs, and assignments of a secret value.
SECRET_FORMATS = (
    ("khóa riêng (private key)", re.compile(r"-----BEGIN (?:[A-Z]+ )?PRIVATE KEY-----")),
    ("token GitLab", re.compile(r"\bglpat-[0-9A-Za-z_-]{20,}")),
    ("token GitHub", re.compile(r"\b(?:gh[pousr]_[0-9A-Za-z]{36,}|github_pat_[0-9A-Za-z_]{22,})")),
    ("khóa AWS", re.compile(r"\bAKIA[0-9A-Z]{16}\b")),
    ("khóa Google API", re.compile(r"\bAIza[0-9A-Za-z_-]{35}")),
    ("token Slack", re.compile(r"\bxox[abposr]-[0-9A-Za-z-]{10,}")),
    ("khóa API mô hình AI", re.compile(r"\b(?:sk-(?:ant-|proj-)?[0-9A-Za-z_-]{20,}|hf_[0-9A-Za-z]{30,})")),
    ("JWT", re.compile(r"\beyJ[0-9A-Za-z_-]{10,}\.eyJ[0-9A-Za-z_-]{10,}\.[0-9A-Za-z_-]{10,}")),
    ("dữ liệu khóa trong kubeconfig", re.compile(r"\b(?:client-key-data|client-certificate-data|token):\s*[0-9A-Za-z+/=._-]{40,}")),
    ("thông tin đăng nhập trong URL", re.compile(r"\b[a-z][a-z0-9+.-]*://[^\s/:@\"'<>]+:([^\s/@\"'<>]+)@[^\s\"'<>]+", re.I)),
)
SECRET_ASSIGNMENT = re.compile(
    r"\b(?:[A-Z0-9_]*_)?(password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|client[_-]?secret|mật khẩu)\b\s*[:=]\s*[\"']?([^\s\"'<>,;)]{8,})",
    re.I,
)
PLACEHOLDER = re.compile(r"^(?:\*+|x+|\.+|<.*|\$.*|\{.*|%.*|your[_-].*|changeme|example.*|placeholder|redacted|password|secret|token|none|null|true|false)$", re.I)
CODE_REFERENCE = re.compile(r"[\[\](){}]|env|^(?:self|this|config|settings|args|params|cfg|props)\.", re.I)
SECRET_FILES = (".md", ".txt", ".csv", ".log", ".json", ".yaml", ".yml", ".env", ".sh", ".ps1", ".typ", ".tex", ".ini", ".conf", ".cfg", ".toml")
MISSING_MARKER = re.compile(r"\[(MISSING|THIẾU)\b[^\]]*\]|\b(TODO|FIXME|TBD)\b")
LOCAL_FORMATTING = re.compile(r"\*\*[^*\n]+\*\*|^\s{0,3}#{2,}\s")

REQUIRED = {
    "vi": {
        "common": (("mở đầu", "mở đầu|giới thiệu"), ("kết luận", "kết luận"), ("tài liệu tham khảo", "tài liệu tham khảo")),
        "build": (("phân tích và thiết kế", "thiết kế"), ("triển khai", "triển khai|xây dựng"), ("kiểm thử và đánh giá", "kiểm thử|đánh giá")),
        "research": (("phương pháp", "phương pháp"), ("thực nghiệm", "thực nghiệm|thí nghiệm"), ("kết quả", "kết quả")),
    },
    "en": {
        "common": (("introduction", "introduction"), ("conclusion", "conclusion"), ("references", "references|bibliography")),
        "build": (("analysis and design", "design"), ("implementation", "implementation"), ("testing and evaluation", "test|evaluation")),
        "research": (("method", "method"), ("experiment", "experiment"), ("results", "result")),
    },
}


@dataclasses.dataclass
class Finding:
    gate: str
    severity: str
    where: str
    message: str


@dataclasses.dataclass
class Line:
    number: int
    text: str
    kind: str  # text, heading, code, comment, reference
    level: int = 0
    protected: bool = False


@dataclasses.dataclass
class Document:
    rel: str
    lines: list
    geometry: dict


def nfc(text):
    return unicodedata.normalize("NFC", text)


def parse_text(rel, raw):
    ext = os.path.splitext(rel)[1].lower()
    lines = []
    in_code = False
    in_comment = False
    for number, source in enumerate(nfc(raw).splitlines(), 1):
        text = source
        stripped = text.strip()
        if ext in (".md", ".typ") and stripped.startswith("```"):
            in_code = not in_code
            lines.append(Line(number, text, "code"))
            continue
        if ext == ".tex" and re.match(r"\\(begin|end)\{(verbatim|lstlisting|minted)\}", stripped):
            in_code = stripped.startswith("\\begin")
            lines.append(Line(number, text, "code"))
            continue
        if in_code:
            lines.append(Line(number, text, "code"))
            continue
        if ext == ".md" and (in_comment or "<!--" in stripped):
            lines.append(Line(number, text, "comment"))
            in_comment = (in_comment or "<!--" in stripped) and "-->" not in stripped
            continue
        if ext == ".typ" and (in_comment or stripped.startswith("/*")):
            lines.append(Line(number, text, "comment"))
            in_comment = (in_comment or stripped.startswith("/*")) and "*/" not in stripped
            continue
        if (ext == ".typ" and stripped.startswith("//")) or (ext == ".tex" and stripped.startswith("%")):
            lines.append(Line(number, text, "comment"))
            continue
        level, title = heading_of(ext, stripped)
        if level:
            lines.append(Line(number, title, "heading", level))
        elif ext == ".typ" and TYP_CODE_LINE.match(stripped):
            lines.append(Line(number, text, "code"))
        else:
            lines.append(Line(number, text, "text"))
    return mark_sections(lines)


def heading_of(ext, stripped):
    if ext == ".md":
        match = re.match(r"(#{1,6})\s+(.*)", stripped)
    elif ext == ".typ":
        if stripped.startswith("#bibliography"):
            return 1, "Tài liệu tham khảo / References"
        call = TYP_HEADING_CALL.match(stripped)
        if call:
            level = re.search(r"level:\s*(\d)", call.group(2) or "")
            return (int(level.group(1)) if level else 1), call.group(3)
        match = re.match(r"(={1,6})\s+(.*?)(?:\s*<[\w:.-]+>)?$", stripped)
    elif ext == ".tex":
        tex = re.match(r"\\(chapter|section|subsection|subsubsection)\*?\{(.*)\}", stripped)
        if tex:
            level = {"chapter": 1, "section": 2, "subsection": 3, "subsubsection": 4}[tex.group(1)]
            return level, tex.group(2)
        return 0, ""
    else:
        return 0, ""
    return (len(match.group(1)), match.group(2)) if match else (0, "")


def mark_sections(lines):
    """Marks reference-list lines and AI-disclosure sections, which follow their own rules."""
    in_refs = False
    in_disclosure = False
    for line in lines:
        if line.kind == "heading":
            in_refs = bool(REFERENCE_HEADING.search(line.text))
            in_disclosure = bool(DISCLOSURE_HEADING.search(line.text))
            continue
        if in_refs and line.kind == "text":
            line.kind = "reference"
        if in_disclosure:
            line.protected = True
    return lines


def parse_docx(rel, path):
    with zipfile.ZipFile(path) as archive:
        names = archive.namelist()
        document = ET.fromstring(archive.read("word/document.xml"))
        styles = ET.fromstring(archive.read("word/styles.xml")) if "word/styles.xml" in names else None
    style_names = {}
    defaults = {}
    if styles is not None:
        for style in styles.findall(W + "style"):
            name = style.find(W + "name")
            if name is not None:
                style_names[style.get(W + "styleId")] = name.get(W + "val") or ""
        run = styles.find(f"{W}docDefaults/{W}rPrDefault/{W}rPr")
        if run is not None:
            font = run.find(W + "rFonts")
            size = run.find(W + "sz")
            defaults["font"] = None if font is None else font.get(W + "ascii")
            defaults["size_pt"] = None if size is None else float(size.get(W + "val")) / 2
    body = document.find(W + "body")
    lines = []
    for number, paragraph in enumerate(body.iter(W + "p"), 1):
        text = nfc("".join(node.text or "" for node in paragraph.iter(W + "t")))
        if not text.strip():
            continue
        props = paragraph.find(W + "pPr")
        level = 0
        if props is not None and props.find(W + "pStyle") is not None:
            style = style_names.get(props.find(W + "pStyle").get(W + "val"), "")
            match = re.match(r"(?i)heading\s*(\d)", style)
            level = int(match.group(1)) if match else 0
        lines.append(Line(number, text, "heading" if level else "text", level))
    geometry = dict(defaults)
    section = next(iter(body.iter(W + "sectPr")), None)
    if section is not None:
        size = section.find(W + "pgSz")
        margin = section.find(W + "pgMar")
        if size is not None:
            geometry["width_cm"] = float(size.get(W + "w")) / TWIP_PER_CM
            geometry["height_cm"] = float(size.get(W + "h")) / TWIP_PER_CM
        if margin is not None:
            geometry["margins_cm"] = {side: float(margin.get(W + side)) / TWIP_PER_CM for side in ("top", "bottom", "left", "right") if margin.get(W + side)}
    return Document(rel, mark_sections(lines), geometry)


def load_document(root, rel):
    path = os.path.join(root, rel)
    if rel.lower().endswith(".docx"):
        return parse_docx(rel, path)
    with open(path, encoding="utf-8", errors="replace") as handle:
        return Document(rel, parse_text(rel, handle.read()), {})


def expand_sources(root, sources):
    """Lists the given files and everything they include, parents first."""
    found = []

    def visit(rel):
        rel = rel.replace("\\", "/")
        path = os.path.join(root, rel)
        if rel in found or not os.path.isfile(path):
            return
        found.append(rel)
        ext = os.path.splitext(rel)[1].lower()
        pattern = INCLUDES.get(ext)
        if pattern is None:
            return
        with open(path, encoding="utf-8", errors="replace") as handle:
            lines = [line for line in handle if not line.lstrip().startswith(("//", "%"))]
        for target in pattern.findall("".join(lines)):
            if ext == ".tex" and not target.endswith(".tex"):
                target += ".tex"
            if target.startswith("/"):
                visit(target.lstrip("/"))
            else:
                visit(os.path.normpath(os.path.join(os.path.dirname(rel), target)))

    for source in sources:
        visit(source)
    return found


def project_files(root, extension):
    for base, folders, names in os.walk(root):
        folders[:] = [name for name in folders if name not in SKIPPED_FOLDERS]
        for name in names:
            if name.lower().endswith(extension):
                yield os.path.join(base, name)


def read_all(paths):
    texts = []
    for path in paths:
        with open(path, encoding="utf-8", errors="replace") as handle:
            texts.append(handle.read())
    return texts


def term_pattern(term):
    return re.compile(r"(?<!\w)" + r"\s+".join(re.escape(part) for part in term.split()) + r"(?!\w)", re.I)


def load_terms(language):
    path = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "data", "style-terms.json")
    with open(path, encoding="utf-8") as handle:
        table = json.load(handle)[language]
    kinds = table.pop("figure_kinds", [])
    terms = {group: [(term, term_pattern(term)) for term in terms] for group, terms in table.items()}
    terms["figure_kinds"] = [[(name, term_pattern(name)) for name in names] for names in kinds]
    return terms


def where(doc, line):
    return f"{doc.rel}:{line.number}"


def claim_numbers(rows):
    numbers = set()
    for row in rows:
        for match in re.findall(r"\d+(?:[.,]\d+)?", row.get("value") or ""):
            numbers.add(match.replace(",", "."))
    return numbers


def check_claims(root, config):
    findings = []
    rel = config.get("claims")
    rows = []
    if not rel or not os.path.exists(os.path.join(root, rel)):
        findings.append(Finding("honesty", "medium", rel or "config", "Chưa có sổ số liệu (claims.csv)."))
        return findings, rows
    with open(os.path.join(root, rel), encoding="utf-8", newline="") as handle:
        rows = list(csv.DictReader(handle))
    for number, row in enumerate(rows, 2):
        identifier = row.get("id") or f"dòng {number}"
        source = (row.get("source") or "").strip()
        if not (row.get("value") or "").strip() or not source:
            findings.append(Finding("honesty", "high", f"{rel}:{number}", f"Số liệu '{identifier}' thiếu giá trị hoặc nguồn."))
            continue
        if not (row.get("verified") or "").strip():
            findings.append(Finding("honesty", "medium", f"{rel}:{number}", f"Số liệu '{identifier}' chưa ghi ngày kiểm chứng."))
        path = source.split("#", 1)[0].strip()
        not_a_local_path = source.lower().startswith("derived:") or "@" in source or "://" in source
        if not not_a_local_path and not os.path.exists(os.path.join(root, path)):
            findings.append(Finding("honesty", "high", f"{rel}:{number}", f"Số liệu '{identifier}': không tìm thấy tệp nguồn {path}."))
    return findings, rows


def check_ai_log(root, config):
    rel = config.get("ai_log")
    if not rel or not os.path.exists(os.path.join(root, rel)):
        return [Finding("honesty", "medium", rel or "config", "Chưa có ai-log.")]
    with open(os.path.join(root, rel), encoding="utf-8") as handle:
        rows = [line for line in handle if line.strip().startswith("|")]
    entries = [line for line in rows[1:] if not re.fullmatch(r"[\s|:\-]+", line.strip())]
    if not entries:
        return [Finding("honesty", "medium", rel, "ai-log chưa có dòng nào; nếu đã dùng AI, cần ghi lại.")]
    return []


def signed_rows(path):
    rows = []
    with open(path, encoding="utf-8", errors="replace") as handle:
        for line in handle:
            cells = [cell.strip() for cell in line.strip().strip("|").split("|")]
            if line.lstrip().startswith("|") and len(cells) >= 5 and not set(cells[0]) <= {"-", ":", " "}:
                rows.append(cells)
    return [row for row in rows[1:] if row[1] and row[-1]]


def check_signoff(root, config):
    """Warns only. A row shows that the student took responsibility, not that the text is right."""
    rel = config.get("signoff")
    if not rel:
        return []
    severity = "medium" if config.get("scope") == "full" else "low"
    path = os.path.join(root, rel)
    rows = signed_rows(path) if os.path.exists(path) else []
    if not rows:
        return [Finding("honesty", severity, rel, "Chưa có dòng xác nhận của sinh viên; cần tự đọc và tự ký trước khi gộp, gửi giảng viên hoặc chốt một phiên bản.")]
    version = version_of(rows[-1][1])
    count = git_count(root, f"{version}..HEAD", expand_sources(root, config.get("sources", [])))
    if count is None:
        return [Finding("honesty", "low", rel, f"Không đối chiếu được phiên bản đã ký '{version}' với lịch sử git.")]
    if count:
        return [Finding("honesty", "medium", rel, f"Có {count} commit đổi nội dung sau phiên bản đã ký '{version}'; cần đọc và xác nhận lại trước khi chốt.")]
    return []


COMMIT_ID = re.compile(r"\b[0-9a-f]{7,40}\b")
CHECKED = re.compile(r"[☒☑✓✔]|\[[xX]\]")
FULL_SCOPE = re.compile(r"(toàn văn|full)[^☐—]*?[☒☑✓✔]|\[[xX]\]\s*(toàn văn|full)", re.I)
RUN_HEADING = re.compile(r"##\s+(Lần rà|Review run)", re.I)
RECORD_FIELD = re.compile(r"\s*-\s*([^:]+):(.*)")


def version_of(cell):
    """The commit id in a cell such as 'main @ abc1234', or the cell itself, such as a tag."""
    cell = cell.strip().strip("`")
    match = COMMIT_ID.search(cell)
    return match.group(0) if match else cell


def git_count(root, revisions, paths):
    """Number of commits in a range that touch the paths, or None if git cannot tell."""
    command = ["git", "-C", root, "rev-list", "--count", revisions, "--", *paths]
    try:
        result = subprocess.run(command, capture_output=True, text=True, timeout=30)
    except (OSError, subprocess.SubprocessError):
        return None
    if result.returncode != 0:
        return None
    return int(result.stdout.strip() or 0)


def review_runs(path):
    """The review runs in a record, oldest first, with their commit, scope and session."""
    runs = []
    with open(path, encoding="utf-8", errors="replace") as handle:
        for line in handle:
            if RUN_HEADING.match(line):
                runs.append({"commit": None, "scope": "", "self_check": False})
                continue
            field = RECORD_FIELD.match(line)
            if not runs or not field:
                continue
            label, value = field.group(1).lower(), re.sub(r"<!--.*?-->", "", field.group(2))
            run = runs[-1]
            if label.startswith("commit") and run["commit"] is None:
                match = COMMIT_ID.search(value)
                run["commit"] = match.group(0) if match else None
            elif "scope" in label or "phạm vi" in label:
                run["scope"] = run["scope"] or value.strip()
            elif "session" in label or "phiên rà" in label:
                run["self_check"] = bool(CHECKED.search(re.split(r"—|--", value)[-1]))
    return runs


def check_review_coverage(root, config):
    """Warns only. Says what no review in a new session has read, so that nobody signs it unawares."""
    rel = config.get("record")
    if not rel or not os.path.exists(os.path.join(root, rel)):
        return []
    runs = [run for run in review_runs(os.path.join(root, rel)) if run["commit"] and not run["self_check"]]
    if not runs:
        return [Finding("honesty", "low", rel, "Biên bản chưa có lần rà nào trong phiên mới ghi commit; chưa biết phần nào đã được rà.")]
    last = runs[-1]
    paths = expand_sources(root, config.get("sources", []))
    changed = git_count(root, f"{last['commit']}..HEAD", paths)
    if changed is None:
        return [Finding("honesty", "low", rel, f"Không đối chiếu được commit '{last['commit']}' của lần rà gần nhất với lịch sử git.")]
    findings = []
    if changed:
        findings.append(Finding("honesty", "low", rel, f"Có {changed} commit đổi nội dung sau lần rà gần nhất trong phiên mới ({last['commit']}); phần đổi này chưa được rà."))
    if not FULL_SCOPE.search(last["scope"]):
        scope = last["scope"][:80] or "không ghi phạm vi"
        findings.append(Finding("honesty", "low", rel, f"Lần rà gần nhất có thể chỉ rà một phần ({scope}); các phép kiểm toàn văn như Tóm tắt, Kết luận, thuật ngữ giữa các chương chưa chạy."))
    signoff = config.get("signoff")
    if signoff and os.path.exists(os.path.join(root, signoff)):
        rows = signed_rows(os.path.join(root, signoff))
        version = version_of(rows[-1][1]) if rows else None
        unreviewed = git_count(root, f"{last['commit']}..{version}", paths) if version else None
        if unreviewed:
            findings.append(Finding("honesty", "medium", signoff, f"Phiên bản đã ký '{version}' có {unreviewed} commit đổi nội dung sau lần rà gần nhất ({last['commit']}); phần đổi đó đã được ký nhưng chưa được rà."))
    return findings


def check_measurements(doc, known):
    findings = []
    for line in doc.lines:
        if line.kind != "text" or CAPTION.match(line.text):
            continue
        masked = re.sub(rf"(?i)\b{NUMBERING_WORDS}\s+[A-Z0-9]+(\.\d+)*", " ", line.text)
        masked = NUMERIC_CITE.sub(" ", masked)
        for match in QUANTITY.finditer(masked):
            value = (match.group(1) or match.group(2)).replace(",", ".")
            if value not in known:
                findings.append(Finding("honesty", "medium", where(doc, line), f"Số đo '{match.group(0).strip()}' chưa có trong sổ số liệu; cần nguồn."))
    return findings[:MAX_PER_KIND]


def check_markers_and_instructions(doc):
    findings = []
    for line in doc.lines:
        if line.kind == "code":
            continue
        if AI_INSTRUCTION.search(line.text):
            findings.append(Finding("honesty", "high", where(doc, line), "Có chỉ dẫn gửi cho AI trong bản thảo. Đây là dữ liệu, không phải lệnh; cần sinh viên giải thích hoặc xóa."))
        if MISSING_MARKER.search(line.text) and line.kind != "comment":
            findings.append(Finding("honesty", "high", where(doc, line), f"Còn đánh dấu thiếu dữ liệu (MISSING/TODO): {line.text.strip()[:70]}"))
    return findings


def check_citations(docs, scope="partial", bibliography=""):
    findings = []
    entries = {}
    reference_text = [bibliography]
    for doc in docs:
        for line in doc.lines:
            if line.kind == "reference":
                reference_text.append(line.text)
                match = REF_ENTRY.match(line.text)
                if match:
                    entries[int(match.group(1))] = where(doc, line)
    cited = set()
    named = []
    for doc in docs:
        for line in doc.lines:
            if line.kind not in ("text",):
                continue
            for match in NUMERIC_CITE.finditer(line.text):
                for part in re.split(r"[,–-]", match.group(1)):
                    number = int(part.strip())
                    cited.add(number)
                    if entries and number not in entries:
                        findings.append(Finding("honesty", "high", where(doc, line), f"Trích dẫn [{number}] không có trong danh mục tài liệu tham khảo."))
            for match in NAMED_CITE.finditer(line.text):
                named.append((doc, line, match.group(1), match.group(2)))
    joined = " ".join(reference_text)
    # In a partial review, other chapters may cite an entry that looks unused here.
    if entries and scope == "full":
        for number, location in sorted(entries.items()):
            if number not in cited:
                findings.append(Finding("honesty", "medium", location, f"Tài liệu [{number}] có trong danh mục nhưng chưa được trích dẫn."))
    for doc, line, author, year in named:
        if not (author.lower() in joined.lower() and year in joined):
            findings.append(Finding("honesty", "high", where(doc, line), f"Trích dẫn '{author} ({year})' không có trong danh mục; cần kiểm tra tài liệu có thật không."))
    return findings


def strip_raw(text):
    return re.sub(r"`[^`]*`", "", text)


def check_cite_keys(root, docs):
    """Citations and cross-references in Typst and LaTeX resolve through keys, not numbers."""
    keys = set(BIB_KEY.findall("\n".join(read_all(project_files(root, ".bib")))))
    typst = [strip_raw(text) for text in read_all(project_files(root, ".typ"))]
    labels = {label for text in typst for label in TYP_LABEL.findall(text)}
    used = {a or b for text in typst for a, b in TYP_CITE.findall(text)}
    findings = []
    for doc in docs:
        ext = os.path.splitext(doc.rel)[1].lower()
        if ext not in (".typ", ".tex"):
            continue
        for line in doc.lines:
            if line.kind not in ("text", "heading"):
                continue
            text = strip_raw(line.text)
            if ext == ".typ":
                cited = [a or b for a, b in TYP_CITE.findall(text)]
                if line.text.lstrip().startswith(")"):
                    for label in TYP_LABEL.findall(text):
                        if label not in used:
                            findings.append(Finding("structure", "medium", where(doc, line), f"Hình hoặc bảng có nhãn <{label}> nhưng văn bản không dẫn tới."))
            else:
                cited = [key.strip() for group in TEX_CITE.findall(text) for key in group.split(",")]
            for key in cited:
                if key not in keys and key not in labels:
                    findings.append(Finding("honesty", "high", where(doc, line), f"Tham chiếu '{key}' không có nhãn hay mục nào trong tệp .bib; kiểm tra nguồn."))
    return findings


def check_absolutes(doc, terms):
    findings = []
    for line in doc.lines:
        if line.kind != "text":
            continue
        hits = [term for term, pattern in terms["absolute"] if pattern.search(line.text)]
        if hits:
            findings.append(Finding("logic", "low", where(doc, line), f"Khẳng định tuyệt đối ({', '.join(hits)}): kiểm tra phạm vi đã đo có đủ không."))
    return findings[:MAX_PER_KIND]


def check_heading_tree(doc):
    findings = []
    headings = [line for line in doc.lines if line.kind == "heading"]
    for index, head in enumerate(headings):
        children = []
        for later in headings[index + 1 :]:
            if later.level <= head.level:
                break
            if later.level == head.level + 1:
                children.append(later)
        if len(children) == 1:
            findings.append(Finding("structure", "medium", where(doc, children[0]), f"Chỉ có một mục con dưới '{head.text[:40]}': '{children[0].text[:40]}'. Mỗi nhóm cần ít nhất hai mục con."))
        if head.level > 4:
            findings.append(Finding("structure", "low", where(doc, head), f"Tiêu đề sâu hơn 4 cấp: '{head.text[:40]}'."))
    return findings


def check_figures(docs):
    findings = []
    captions = {}
    mentions = {}
    # Typst and LaTeX number figures themselves, so a written number has no caption to match.
    automatic = any(
        marker in line.text
        for doc in docs
        for line in doc.lines
        for marker in ("#figure(", "\\begin{figure", "\\begin{table")
    )
    for doc in docs:
        for line in doc.lines:
            if line.kind not in ("text",):
                continue
            caption = None if automatic else CAPTION.match(line.text)
            if caption:
                key = f"{caption.group(1).capitalize()} {caption.group(2)}"
                captions.setdefault(key, where(doc, line))
                rest = line.text[caption.end() :]
            else:
                rest = line.text
            for match in MENTION.finditer(rest):
                key = f"{match.group(1).capitalize()} {match.group(2)}"
                mentions.setdefault(key, where(doc, line))
    for key, location in sorted(mentions.items()):
        if key not in captions and automatic:
            findings.append(Finding("structure", "low", location, f"{key} được viết bằng số cố định; dùng tham chiếu nhãn để số không lệch khi thêm hình."))
        elif key not in captions:
            findings.append(Finding("structure", "high", location, f"Văn bản nhắc tới {key} nhưng không có chú thích hình/bảng này."))
    for key, location in sorted(captions.items()):
        if key not in mentions:
            findings.append(Finding("structure", "medium", location, f"{key} có chú thích nhưng văn bản không dẫn tới và bàn luận."))
    return findings


def check_figure_kinds(docs, terms):
    """One kind of figure named in two ways, such as two Vietnamese names for an ER diagram."""
    used = {}
    for doc in docs:
        for line in doc.lines:
            if line.kind in ("code", "comment", "reference"):
                continue
            for index, names in enumerate(terms.get("figure_kinds", [])):
                for name, pattern in names:
                    if pattern.search(line.text):
                        used.setdefault(index, {}).setdefault(name, where(doc, line))
    findings = []
    for variants in used.values():
        if len(variants) > 1:
            listed = "; ".join(f"'{name}' ({location})" for name, location in variants.items())
            first = next(iter(variants.values()))
            findings.append(Finding("style", "medium", first, f"Một loại hình được gọi bằng nhiều tên: {listed}. Chọn một tên và ghi vào docs/figures.md."))
    return findings


def image_pixels(data):
    """Width in pixels of a PNG or JPEG, read from its header. None for any other file."""
    if data[:8] == b"\x89PNG\r\n\x1a\n" and len(data) >= 24:
        return int.from_bytes(data[16:20], "big") or None
    if data[:2] != b"\xff\xd8":
        return None
    index = 2
    while index + 9 < len(data):
        if data[index] != 0xFF:
            index += 1
            continue
        marker = data[index + 1]
        if marker == 0xFF:
            index += 1
        elif marker in (0xD8, 0x01) or 0xD0 <= marker <= 0xD7:
            index += 2
        elif 0xC0 <= marker <= 0xCF and marker not in (0xC4, 0xC8, 0xCC):
            return int.from_bytes(data[index + 7 : index + 9], "big") or None
        else:
            index += 2 + int.from_bytes(data[index + 2 : index + 4], "big")
    return None


def printed_width(ext, options):
    """The width an image is given in the source: (value, "text") as a share of the text width, or (value, "cm")."""
    if ext == ".tex":
        share = re.search(r"width\s*=\s*([\d.]*)\s*\\(?:textwidth|linewidth|columnwidth|hsize)", options)
        if share:
            return float(share.group(1) or 1), "text"
    else:
        share = re.search(r'width\s*[:=]\s*"?([\d.]+)\s*%', options)
        if share:
            return float(share.group(1)) / 100, "text"
    absolute = re.search(r'width\s*[:=]\s*"?([\d.]+)\s*(cm|mm|in|pt)\b', options)
    if absolute:
        return float(absolute.group(1)) * UNIT_CM[absolute.group(2)], "cm"
    return None


def figure_images(root, docs, profile):
    """Each inserted PNG or JPEG with a set width: (location, file name, pixels, printed width, unit)."""
    paper = profile.get("paper") or {}
    margins = profile.get("margins_cm") or {}
    text_width = paper["width_cm"] - margins["left"] - margins["right"] if paper and "left" in margins and "right" in margins else None
    found = []

    def add(location, name, data, width, unit):
        pixels = image_pixels(data)
        if pixels and width:
            if unit == "text" and text_width:
                width, unit = width * text_width, "cm"
            found.append((location, name, pixels, width, unit))

    def read_bytes(path):
        try:
            with open(path, "rb") as handle:
                return handle.read()
        except OSError:
            return b""

    def resolve(rel, ext, target):
        if target.startswith(("http:", "https:")):
            return None
        candidates = [target.lstrip("/")] if ext == ".typ" and target.startswith("/") else [os.path.join(os.path.dirname(rel), target), target]
        if ext == ".tex" and not os.path.splitext(target)[1]:
            candidates = [base + suffix for base in candidates for suffix in (".png", ".jpg", ".jpeg")]
        return next((os.path.join(root, item) for item in candidates if os.path.isfile(os.path.join(root, item))), None)

    # Only images inside a figure count, so a logo on the cover is not compared with diagrams.
    named = {}  # Typst: #let name = image(...), placed later with #figure(name, ...)
    placed = set()

    def scan(rel, seen):
        if rel in seen:
            return
        seen.add(rel)
        path = os.path.join(root, rel)
        ext = os.path.splitext(rel)[1].lower()
        if ext == ".docx":
            found.extend(docx_images(rel, path))
            return
        pattern = IMAGE_CALLS.get(ext)
        if pattern is None or not os.path.isfile(path):
            return
        with open(path, encoding="utf-8", errors="replace") as handle:
            text = handle.read()
        depth = 0  # open brackets of a Typst #figure, or nesting of LaTeX figure environments
        for number, line in enumerate(text.splitlines(), 1):
            stripped = line.strip()
            if stripped.startswith(("//", "%", "<!--")):
                continue
            if ext == ".typ":
                opening = line.find("figure(")
                if depth == 0 and opening >= 0:
                    placed.update(re.findall(r"figure\(\s*([A-Za-z_][\w-]*)\s*[,)]", line))
                    depth = line[opening:].count("(") - line[opening:].count(")")
                    inside = True
                elif depth > 0:
                    depth += line.count("(") - line.count(")")
                    inside = True
                else:
                    inside = False
            elif ext == ".tex":
                depth += len(re.findall(r"\\begin\{(?:sub|wrap)?figure\*?\}", line))
                inside = depth > 0
                depth = max(0, depth - len(re.findall(r"\\end\{(?:sub|wrap)?figure\*?\}", line)))
            else:
                inside = True
            definition = re.match(r"\s*#let\s+([A-Za-z_][\w-]*)\s*=\s*image\(", line) if ext == ".typ" else None
            for match in pattern.finditer(line):
                target, options = (match.group(2), match.group(1) or "") if ext == ".tex" else (match.group(1), match.group(2) or "")
                image = resolve(rel, ext, target)
                width = printed_width(ext, options)
                if not (image and width):
                    continue
                entry = (f"{rel}:{number}", os.path.basename(image), read_bytes(image), *width)
                if definition:
                    named[definition.group(1)] = entry
                elif inside:
                    add(*entry)
            if ext == ".typ":
                for target in TYP_IMPORT.findall(line):
                    scan(target.lstrip("/") if target.startswith("/") else os.path.normpath(os.path.join(os.path.dirname(rel), target)).replace("\\", "/"), seen)

    def docx_images(rel, path):
        images = []
        try:
            with zipfile.ZipFile(path) as archive:
                names = set(archive.namelist())
                if "word/_rels/document.xml.rels" not in names:
                    return []
                targets = {item.get("Id"): item.get("Target", "") for item in ET.fromstring(archive.read("word/_rels/document.xml.rels"))}
                paragraphs = list(ET.fromstring(archive.read("word/document.xml")).iter(W + "p"))
                texts = [nfc("".join(node.text or "" for node in paragraph.iter(W + "t"))) for paragraph in paragraphs]
                for index, paragraph in enumerate(paragraphs):
                    drawing = next(paragraph.iter(W + "drawing"), None)
                    # A figure has a caption in its own paragraph or one of the next two; a cover logo has none.
                    if drawing is None or not any(CAPTION.match(text) for text in texts[index : index + 3]):
                        continue
                    extent = next(drawing.iter(WP + "extent"), None)
                    blip = next(drawing.iter(DRAWING + "blip"), None)
                    if extent is None or blip is None:
                        continue
                    target = targets.get(blip.get(RELATIONSHIP + "embed"), "")
                    name = target.lstrip("/") if target.startswith("/") else os.path.normpath(os.path.join("word", target)).replace("\\", "/")
                    if name in names:
                        pixels = image_pixels(archive.read(name))
                        if pixels:
                            images.append((f"{rel}:{os.path.basename(name)}", os.path.basename(name), pixels, int(extent.get("cx", 0)) / EMU_PER_CM, "cm"))
        except (zipfile.BadZipFile, ET.ParseError, KeyError):
            return []
        return [image for image in images if image[3]]

    seen = set()
    for doc in docs:
        scan(doc.rel, seen)
    for name in sorted(placed & set(named)):
        add(*named[name])
    return found


def check_figure_scale(images):
    """Images shrunk by very different amounts print the same drawn text at very different sizes."""
    findings = []
    for unit in ("cm", "text"):
        group = sorted((image for image in images if image[4] == unit), key=lambda image: image[3] / image[2])
        if len(group) < 3:
            continue
        smallest, largest = group[0], group[-1]
        ratio = (largest[3] / largest[2]) / (smallest[3] / smallest[2])
        if ratio < 2:
            continue

        def describe(image):
            width = f"{image[3]:.1f} cm" if unit == "cm" else f"{image[3]:.0%} bề rộng chữ"
            return f"{image[1]} ({image[2]} px, in rộng {width})"

        shrunk = ", ".join(describe(image) for image in group[:3])
        findings.append(Finding(
            "format", "low", smallest[0],
            f"Ảnh được thu nhỏ theo các tỉ lệ chênh nhau tới {ratio:.1f} lần, nên chữ vẽ cùng cỡ sẽ in ra chênh tới {ratio:.1f} lần. "
            f"Thu nhỏ nhiều nhất: {shrunk}; ít nhất: {describe(largest)}. Xem các hình ở 100% trong PDF; vẽ hình đúng khổ in thay vì thu nhỏ cho vừa trang.",
        ))
    return findings


def mask(value, prefix=True):
    """A token keeps its public prefix, such as glpa, so its kind can be checked; a password keeps nothing."""
    return f"{value[:4] if prefix else ''}…({len(value)} ký tự, đã che)"


def secrets_in(text):
    """(kind, masked value) for each secret on a line; placeholders such as <TOKEN> or **** are skipped."""
    hits = []
    for kind, pattern in SECRET_FORMATS:
        for match in pattern.finditer(text):
            value = match.group(1) if pattern.groups else match.group(0)
            if not PLACEHOLDER.match(value):
                hits.append((kind, mask(value, prefix=not pattern.groups)))
    if not hits:
        for match in SECRET_ASSIGNMENT.finditer(text):
            if not PLACEHOLDER.match(match.group(2)) and not CODE_REFERENCE.search(match.group(2)):
                hits.append((f"giá trị của '{match.group(1)}'", mask(match.group(2), prefix=False)))
    return hits


def check_secrets(root, docs, config):
    """Secrets in the thesis, its evidence and the project's notes, and a git remote URL that holds a token."""
    findings = []
    seen = set()

    def report(location, text, severity):
        for kind, masked in secrets_in(text)[:1]:
            if location not in seen:
                seen.add(location)
                findings.append(Finding("honesty", severity, location, f"Lộ {kind}: {masked}. Thay bằng chỗ giữ chỗ như <TOKEN> hoặc ****; nếu tệp đã commit hoặc đã gửi đi, thu hồi và tạo lại khóa này."))

    for doc in docs:
        for line in doc.lines:
            if line.kind != "comment":
                report(where(doc, line), line.text, "high")
    scanned = {doc.rel for doc in docs}
    for folder in ("evidence", "docs"):
        for path in project_files(os.path.join(root, folder), SECRET_FILES):
            rel = os.path.relpath(path, root).replace("\\", "/")
            if rel in scanned or os.path.getsize(path) > 2_000_000:
                continue
            with open(path, encoding="utf-8", errors="replace") as handle:
                for number, text in enumerate(handle, 1):
                    report(f"{rel}:{number}", text, "high")
    git_config = os.path.join(root, ".git", "config")
    if os.path.isfile(git_config):
        with open(git_config, encoding="utf-8", errors="replace") as handle:
            for text in handle:
                match = re.match(r"\s*(?:push)?url\s*=\s*(\S+)", text)
                if match and secrets_in(match.group(1)):
                    kind, masked = secrets_in(match.group(1))[0]
                    findings.append(Finding("honesty", "medium", ".git/config", f"URL remote của git chứa {kind} ở dạng rõ ({masked}); ai chạy `git remote -v` hay xem log đều thấy. Dùng trình quản lý thông tin đăng nhập của git (credential helper), bỏ token khỏi URL, và thu hồi token nếu nó đã lộ."))
    return findings[:MAX_PER_KIND]


def check_required_parts(docs, config):
    if config.get("scope") != "full":
        return []
    language = config.get("language", "vi")
    titles = " | ".join(line.text.lower() for doc in docs for line in doc.lines if line.kind == "heading")
    required = REQUIRED[language]
    findings = []
    for label, pattern in required["common"] + required[config.get("type", "build")]:
        if not re.search(pattern, titles):
            findings.append(Finding("structure", "medium", "toàn bản", f"Không thấy phần '{label}'."))
    return findings


def check_style(doc, terms):
    findings = []
    words = 0
    em_dashes = 0
    for line in doc.lines:
        if line.kind in ("code", "reference", "comment"):
            continue
        words += len(line.text.split())
        em_dashes += line.text.count("—")
        if line.protected:
            continue
        taken = []
        for group, severity in (("chat", "high"), ("tool", "medium"), ("slop", "low"), ("hype", "medium")):
            hits = [term for term, pattern in terms[group] if pattern.search(line.text)]
            # A short term inside a longer hit on this line adds nothing: "then chốt" in "đóng vai trò then chốt".
            hits = [term for term in hits if not any(term != other and term in other for other in hits + taken)]
            taken += hits
            if hits:
                listed = ", ".join(f"'{term}'" for term in hits)
                findings.append(Finding("style", severity, where(doc, line), f"Dấu hiệu văn phong ({group}): {listed}."))
        if doc.rel.lower().endswith(".docx") and LOCAL_FORMATTING.search(line.text):
            findings.append(Finding("style", "medium", where(doc, line), "Còn ký hiệu Markdown trong bản Word."))
        if line.kind == "text" and len(line.text.split()) > 60:
            findings.append(Finding("style", "low", where(doc, line), "Đoạn có câu rất dài; kiểm tra độ rõ."))
    if words and em_dashes * 1000 / words > 3:
        findings.append(Finding("style", "low", doc.rel, f"Nhiều dấu gạch dài: {em_dashes} trong {words} từ."))
    return findings[: MAX_PER_KIND * 2]


def describe_geometry(geometry):
    parts = []
    if "width_cm" in geometry:
        parts.append(f"khổ {geometry['width_cm']:.1f}x{geometry['height_cm']:.1f} cm")
    if geometry.get("margins_cm"):
        parts.append("lề " + ", ".join(f"{side} {value:.1f} cm" for side, value in geometry["margins_cm"].items()))
    if geometry.get("font"):
        parts.append(f"phông {geometry['font']}")
    if geometry.get("size_pt"):
        parts.append(f"cỡ {geometry['size_pt']:g}")
    return "; ".join(parts) or "không đọc được"


def check_geometry(doc, profile):
    findings = []
    geometry = doc.geometry
    if not geometry:
        return findings
    if not any(key in profile for key in RULE_KEYS):
        return [Finding("format", "low", doc.rel, f"Giá trị thực tế, không có quy định để đối chiếu: {describe_geometry(geometry)}.")]
    paper = profile.get("paper")
    if paper and "width_cm" in geometry:
        if abs(geometry["width_cm"] - paper["width_cm"]) > 0.1 or abs(geometry["height_cm"] - paper["height_cm"]) > 0.1:
            findings.append(Finding("format", "high", doc.rel, f"Khổ giấy {geometry['width_cm']:.1f}x{geometry['height_cm']:.1f} cm, hồ sơ yêu cầu {paper['width_cm']}x{paper['height_cm']} cm."))
    margins = profile.get("margins_cm")
    tolerance = profile.get("tolerance_cm", 0.2)
    if margins and geometry.get("margins_cm"):
        for side, wanted in margins.items():
            actual = geometry["margins_cm"].get(side)
            if actual is not None and abs(actual - wanted) > tolerance:
                findings.append(Finding("format", "medium", doc.rel, f"Lề {side} {actual:.1f} cm, hồ sơ yêu cầu {wanted} cm."))
    font = profile.get("font")
    if font and geometry.get("font") and geometry["font"].lower() != font.lower():
        findings.append(Finding("format", "medium", doc.rel, f"Phông mặc định {geometry['font']}, hồ sơ yêu cầu {font}."))
    size = profile.get("size_pt")
    if size and geometry.get("size_pt") and abs(geometry["size_pt"] - size) > 0.1:
        findings.append(Finding("format", "medium", doc.rel, f"Cỡ chữ mặc định {geometry['size_pt']:g}, hồ sơ yêu cầu {size}."))
    return findings


PAGE_TREE = (
    re.compile(rb"/Type\s*/Pages\b(?:(?!endobj).){0,600}?/Count\s+(\d+)", re.S),
    re.compile(rb"/Count\s+(\d+)(?:(?!endobj).){0,600}?/Type\s*/Pages\b", re.S),
)


def pdf_page_count(path):
    """Page count from the root of the page tree, standard library only. None if it cannot tell."""
    with open(path, "rb") as handle:
        data = handle.read()
    chunks = [data]
    for match in re.finditer(rb"(?<!end)stream\r?\n", data):
        end = data.find(b"endstream", match.end())
        if end < 0:
            break
        try:
            chunks.append(zlib.decompressobj().decompress(data[match.end():end], 4_000_000))
        except zlib.error:
            continue
    counts = [int(found) for chunk in chunks for pattern in PAGE_TREE for found in pattern.findall(chunk)]
    return max(counts) if counts else None


def check_length(rel, path, config):
    limits = config.get("pages") or {}
    if not isinstance(limits, dict) or not (limits.get("min") or limits.get("max")):
        return []
    count = pdf_page_count(path)
    if count is None:
        return [Finding("format", "low", rel, "Không đọc được số trang của PDF; cần đếm số trang bằng tay.")]
    findings = []
    if limits.get("max") and count > limits["max"]:
        findings.append(Finding("format", "low", rel, f"PDF có {count} trang, quá giới hạn tối đa {limits['max']} trang ghi trong cấu hình; kiểm lại giới hạn tính những phần nào."))
    if limits.get("min") and count < limits["min"] and config.get("scope") == "full":
        findings.append(Finding("format", "low", rel, f"PDF có {count} trang, dưới mức tối thiểu {limits['min']} trang ghi trong cấu hình; kiểm lại mức này tính những phần nào."))
    return findings


def check_pdf(root, config, profile):
    rel = config.get("pdf")
    if not rel:
        return []
    path = os.path.join(root, rel)
    if not os.path.exists(path):
        return [Finding("format", "low", rel, "Chưa có PDF xuất ra; bỏ qua kiểm tra PDF.")]
    findings = check_length(rel, path, config)
    try:
        import pymupdf
    except ImportError:
        return findings + [Finding("format", "low", rel, "Máy chưa có PyMuPDF; bỏ qua kiểm tra PDF.")]
    document = pymupdf.open(path)
    paper = profile.get("paper")
    if paper and document.page_count:
        width = document[0].rect.width / 28.3465
        height = document[0].rect.height / 28.3465
        if abs(width - paper["width_cm"]) > 0.2 or abs(height - paper["height_cm"]) > 0.2:
            findings.append(Finding("format", "high", rel, f"Khổ PDF {width:.1f}x{height:.1f} cm, hồ sơ yêu cầu {paper['width_cm']}x{paper['height_cm']} cm."))
    font = profile.get("font")
    if font and document.page_count:
        wanted = font.replace(" ", "").lower()
        names = {entry[3].split("+")[-1].lower() for page in document for entry in page.get_fonts()}
        if names and not any(wanted in name for name in names):
            findings.append(Finding("format", "medium", rel, f"PDF không nhúng phông {font}."))
    findings += check_pdf_layout(document, rel, profile)
    return findings


def median(values):
    ordered = sorted(values)
    return ordered[len(ordered) // 2]


def check_pdf_layout(document, rel, profile):
    """Measures body pages. The bottom margin is skipped because page numbers sit inside it."""
    margins = profile.get("margins_cm") or {}
    size = profile.get("size_pt")
    tolerance = profile.get("tolerance_cm", 0.2)
    measured = {"left": [], "right": [], "top": []}
    sizes = {}
    for page in document:
        spans = [
            span
            for block in page.get_text("dict")["blocks"]
            for line in block.get("lines", [])
            for span in line["spans"]
            if span["text"].strip()
        ]
        for span in spans:
            key = round(span["size"], 1)
            sizes[key] = sizes.get(key, 0) + len(span["text"])
        if len({round(span["bbox"][1]) for span in spans}) < 10:
            continue  # a cover, or a page too short to show the text area
        measured["left"].append(min(span["bbox"][0] for span in spans))
        measured["right"].append(page.rect.width - max(span["bbox"][2] for span in spans))
        measured["top"].append(min(span["bbox"][1] for span in spans))
    findings = []
    for side, values in measured.items():
        if side in margins and values:
            actual = median(values) / 28.3465
            if abs(actual - margins[side]) > tolerance:
                findings.append(Finding("format", "medium", rel, f"Lề {side} trong PDF khoảng {actual:.1f} cm, hồ sơ ghi {margins[side]} cm."))
    if size and sizes:
        body = max(sizes, key=sizes.get)
        if abs(body - size) > 0.5:
            findings.append(Finding("format", "medium", rel, f"Cỡ chữ thân bài trong PDF khoảng {body} pt, hồ sơ ghi {size} pt."))
    return findings


def load_config(root, rel):
    with open(os.path.join(root, rel), encoding="utf-8") as handle:
        return json.load(handle)


def load_profile(root, config):
    rel = config.get("profile")
    if rel and os.path.exists(os.path.join(root, rel)):
        with open(os.path.join(root, rel), encoding="utf-8") as handle:
            return json.load(handle)
    return {}


def run_checks(root, config):
    profile = load_profile(root, config)
    terms = load_terms(config.get("language", "vi"))
    docs = [load_document(root, rel) for rel in expand_sources(root, config.get("sources", []))]
    findings, rows = check_claims(root, config)
    findings += check_ai_log(root, config)
    findings += check_signoff(root, config)
    findings += check_review_coverage(root, config)
    findings += check_secrets(root, docs, config)
    known = claim_numbers(rows)
    for doc in docs:
        findings += check_measurements(doc, known)
        findings += check_markers_and_instructions(doc)
        findings += check_absolutes(doc, terms)
        findings += check_heading_tree(doc)
        findings += check_style(doc, terms)
        findings += check_geometry(doc, profile)
    bibliography = "\n".join(read_all(project_files(root, ".bib")))
    findings += check_citations(docs, config.get("scope", "partial"), bibliography)
    findings += check_cite_keys(root, docs)
    findings += check_figures(docs)
    findings += check_figure_kinds(docs, terms)
    findings += check_figure_scale(figure_images(root, docs, profile))
    findings += check_required_parts(docs, config)
    findings += check_pdf(root, config, profile)
    if not any(key in profile for key in RULE_KEYS):
        findings.append(Finding("format", "low", "profile", "Trường này không có quy định trong hồ sơ; không kiểm thông số trình bày."))
    return findings


def git_commit(root):
    try:
        result = subprocess.run(["git", "-C", root, "rev-parse", "--short", "HEAD"], capture_output=True, text=True, check=False)
    except OSError:
        return "không có git"
    return result.stdout.strip() or "chưa có commit"


def render(findings, root, config, gates=GATES):
    lines = [
        f"Ngày chạy: {datetime.date.today().isoformat()} · Commit: {git_commit(root)} · Trường: {config.get('school', '?')}",
        f"Gate đã chạy: {', '.join(gates)}",
        "",
        "Kết quả máy chỉ là ứng viên để đọc lại, không phải kết luận. / Script findings are candidates, not verdicts.",
        "",
        f"Tổng: {len(findings)} (cao {sum(f.severity == 'high' for f in findings)}, vừa {sum(f.severity == 'medium' for f in findings)}, thấp {sum(f.severity == 'low' for f in findings)})",
    ]
    for gate in gates:
        group = [f for f in findings if f.gate == gate]
        lines += ["", f"### {GATE_TITLES[gate]}: {len(group)}"]
        rank = {"high": 0, "medium": 1, "low": 2}
        for finding in sorted(group, key=lambda f: rank[f.severity]):
            lines.append(f"- [Script] [{finding.severity}] `{finding.where}`: {finding.message}")
    return "\n".join(lines)


def update_record(root, rel, body):
    path = os.path.join(root, rel)
    block = f"{RECORD_START}\n{body}\n{RECORD_END}"
    existing = ""
    if os.path.exists(path):
        with open(path, encoding="utf-8") as handle:
            existing = handle.read()
    pattern = re.compile(re.escape(RECORD_START) + r".*?" + re.escape(RECORD_END), re.S)
    if pattern.search(existing):
        updated = pattern.sub(lambda _match: block, existing)
    else:
        updated = (existing.rstrip() + "\n\n" if existing else "") + "## Kết quả máy kiểm / Script findings\n\n" + block + "\n"
    os.makedirs(os.path.dirname(path) or ".", exist_ok=True)
    with open(path, "w", encoding="utf-8", newline="\n") as handle:
        handle.write(updated)


def main():
    sys.stdout.reconfigure(encoding="utf-8", errors="replace")
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", default=".")
    parser.add_argument("--config", default=".thesis/config.json")
    parser.add_argument("--no-record", action="store_true")
    parser.add_argument("--gates", default=",".join(GATES), help="comma-separated: " + ",".join(GATES))
    args = parser.parse_args()
    gates = tuple(gate.strip() for gate in args.gates.split(",") if gate.strip())
    unknown = [gate for gate in gates if gate not in GATES]
    if unknown or not gates:
        print(f"Gate không hợp lệ: {', '.join(unknown) or '(trống)'}. Chọn trong: {', '.join(GATES)}", file=sys.stderr)
        return 2
    try:
        config = load_config(args.root, args.config)
    except (OSError, json.JSONDecodeError) as error:
        print(f"Không đọc được cấu hình {args.config}: {error}", file=sys.stderr)
        return 2
    findings = [finding for finding in run_checks(args.root, config) if finding.gate in gates]
    report = render(findings, args.root, config, gates)
    print(html.unescape(report))
    if not args.no_record and config.get("record"):
        update_record(args.root, config["record"], report)
    return 0


if __name__ == "__main__":
    sys.exit(main())
