// Studio cho quyển đồ án: bên trái chat với Claude (nối tiếp một session chỉ định),
// bên phải xem PDF, tự build lại bằng Tectonic khi file nguồn thay đổi.
//
//   node server.mjs [--port 4600] [--session <uuid>] [--agent claude|omp]
//
// Biến môi trường:
//   STUDIO_AGENT            agent mặc định cho cuộc trò chuyện mới: claude hoặc omp
//   STUDIO_PERMISSION_MODE  chế độ quyền cho claude -p (mặc định acceptEdits)
//   STUDIO_ALLOWED_TOOLS    danh sách công cụ cho phép, cách nhau dấu phẩy
//   STUDIO_OMP_ARGS         cờ thêm cho omp (mặc định --approval-mode write)
import http from 'node:http';
import fs from 'node:fs';
import fsp from 'node:fs/promises';
import path from 'node:path';
import os from 'node:os';
import crypto from 'node:crypto';
import { spawn } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const REPORT_DIR = path.resolve(HERE, '../bao-cao');
const REPO_ROOT = path.resolve(HERE, '../..');
const BUILD_DIR = path.join(REPORT_DIR, 'build');
const PDF_PATH = path.join(BUILD_DIR, 'main.pdf');
const SNIP_DIR = path.join(HERE, '.snips');
const UPLOAD_DIR = path.join(HERE, '.uploads');
const PUBLIC_DIR = path.join(HERE, 'public');
const PDFJS_DIR = path.join(HERE, 'node_modules/pdfjs-dist');

const args = process.argv.slice(2);
const argVal = (name, def) => {
  const i = args.indexOf(name);
  return i >= 0 && args[i + 1] ? args[i + 1] : def;
};
const PORT = Number(argVal('--port', process.env.PORT || 4600));
const DEFAULT_SESSION = argVal('--session', process.env.STUDIO_SESSION || '');
const AGENTS = ['claude', 'omp'];
const DEFAULT_AGENT = (() => {
  const a = argVal('--agent', process.env.STUDIO_AGENT || 'claude');
  return AGENTS.includes(a) ? a : 'claude';
})();
const PERMISSION_MODE = process.env.STUDIO_PERMISSION_MODE || 'acceptEdits';
const OMP_ARGS = (process.env.STUDIO_OMP_ARGS || '--approval-mode write').split(' ').filter(Boolean);
const ALLOWED_TOOLS = (process.env.STUDIO_ALLOWED_TOOLS ||
  'Read,Edit,Write,Glob,Grep,Bash(tectonic:*),Bash(ls:*),Bash(grep:*),Bash(cat:*),Bash(sed -n:*),Bash(git status:*),Bash(git diff:*),Bash(git log:*),Bash(git show:*),Bash(git add:*)')
  .split(',').map((s) => s.trim()).filter(Boolean);

const SYSTEM_NOTE = [
  'Bạn đang được gọi từ "studio" xem trước quyển đồ án tốt nghiệp.',
  `Nguồn LaTeX nằm ở ${REPORT_DIR} (main.tex, chuong/, trang-dau/, cauhinh/, tai-lieu/).`,
  'Studio tự build lại bằng Tectonic mỗi khi một file nguồn được lưu, nên không cần tự biên dịch trừ khi muốn đọc log lỗi.',
  'Người dùng có thể đính kèm đoạn văn bôi đen hoặc vùng khung chọn trên PDF (kèm số trang và ảnh PNG). Hãy tìm đoạn tương ứng trong nguồn .tex rồi sửa ở đó.',
  'Code hiện tại trong repo là nguồn tin cậy: đọc code trước khi mô tả thiết kế, số liệu hay hành vi của hệ thống; chỗ nào quyển báo cáo lệch với code thì theo code và báo cho người dùng.',
  'Trả lời bằng tiếng Việt, ngắn gọn.',
].join('\n');

// ---------------------------------------------------------------- SSE
const clients = new Set();
function broadcast(event, data) {
  const msg = `event: ${event}\ndata: ${JSON.stringify(data)}\n\n`;
  for (const res of clients) res.write(msg);
}

// ---------------------------------------------------------------- Build
let buildState = { status: 'idle', version: 0, errors: [], startedAt: 0, finishedAt: 0, durationMs: 0 };
let building = false;
let pending = false;

function pdfVersion() {
  try { return Math.floor(fs.statSync(PDF_PATH).mtimeMs); } catch { return 0; }
}
buildState.version = pdfVersion();

// Tectonic in lỗi dạng "error: chuong/x.tex:12: Undefined control sequence"; gom thành mục bấm được.
function parseBuildOutput(out) {
  const items = [];
  const seen = new Set();
  for (const raw of out.split('\n')) {
    const line = raw.trim();
    if (!line) continue;
    const m = /^(?:error:\s*)?(.+?\.(?:tex|sty|cls|bib|def|cfg|fd|clo)):(\d+):\s*(.+)$/.exec(line);
    if (m) {
      const key = `${m[1]}:${m[2]}`;
      if (!seen.has(key)) { seen.add(key); items.push({ file: m[1], line: Number(m[2]), message: m[3].trim() }); }
      continue;
    }
    if (/^(?:error|!)\s*:?\s+\S/.test(line)) {
      const message = line.replace(/^(?:error|!)\s*:?\s*/, '').trim();
      if (message && !/^(the XeTeX engine|something bad happened)/.test(message)) items.push({ file: '', line: 0, message });
    }
    if (items.length >= 30) break;
  }
  // "! Undefined control sequence." trùng với lỗi đã có file:dòng; bỏ bản không có vị trí.
  return items.filter((x) => x.file || !items.some((y) => y.file && y.message.toLowerCase().startsWith(x.message.toLowerCase().replace(/[.!]$/, ''))));
}

function runBuild(reason) {
  if (building) { pending = true; return; }
  building = true;
  pending = false;
  const startedAt = Date.now();
  buildState = { ...buildState, status: 'building', startedAt, reason };
  broadcast('build', buildState);
  fs.mkdirSync(BUILD_DIR, { recursive: true }); // tectonic không tự tạo thư mục --outdir (máy mới clone)
  const child = spawn('tectonic', ['-X', 'compile', 'main.tex', '--outdir', 'build', '--keep-logs'], { cwd: REPORT_DIR });
  let out = '';
  child.stdout.on('data', (d) => { out += d; });
  child.stderr.on('data', (d) => { out += d; });
  child.on('error', (err) => { out += `\n${err.message}`; });
  child.on('close', (code) => {
    const errors = out.split('\n').filter((l) => /^error|^!|Overfull/.test(l)).slice(0, 20);
    const items = code === 0 ? [] : parseBuildOutput(out);
    buildState = {
      status: code === 0 ? 'ok' : 'error',
      version: pdfVersion(),
      errors,
      items,
      log: code === 0 ? '' : out.slice(-4000),
      startedAt,
      finishedAt: Date.now(),
      durationMs: Date.now() - startedAt,
      reason,
    };
    building = false;
    broadcast('build', buildState);
    if (pending) runBuild('thay đổi trong lúc build');
  });
}

const WATCH_EXT = new Set(['.tex', '.bib', '.sty', '.cls', '.png', '.jpg', '.jpeg', '.pdf', '.svg', '.puml']);

// ---------------------------------------------------------------- Sơ đồ PlantUML
// Mỗi hinh/**/x.puml được dịch thành x.tex (TikZ) cạnh nó; LaTeX \SoDoUML{x} chèn file đó.
// File .puml không có @startuml (ví dụ vp-style.puml) là file dùng chung: sửa nó thì dịch lại cả thư mục.
const PLANTUML_VERSION = '1.2026.10';
const PLANTUML_JAR = process.env.PLANTUML_JAR || path.join(HERE, 'vendor', 'plantuml.jar');
let plantumlReady = null;
function ensurePlantuml() {
  if (fs.existsSync(PLANTUML_JAR)) return Promise.resolve(true);
  if (!plantumlReady) {
    plantumlReady = (async () => {
      const url = `https://github.com/plantuml/plantuml/releases/download/v${PLANTUML_VERSION}/plantuml-${PLANTUML_VERSION}.jar`;
      console.log(`Tải PlantUML ${PLANTUML_VERSION} (~26 MB) từ GitHub về ${path.relative(HERE, PLANTUML_JAR)}…`);
      const r = await fetch(url);
      if (!r.ok) throw new Error(`không tải được PlantUML: HTTP ${r.status}`);
      await fsp.mkdir(path.dirname(PLANTUML_JAR), { recursive: true });
      const tmp = PLANTUML_JAR + '.part';
      await fsp.writeFile(tmp, Buffer.from(await r.arrayBuffer()));
      await fsp.rename(tmp, PLANTUML_JAR);
      return true;
    })().catch((e) => { plantumlReady = null; throw e; });
  }
  return plantumlReady;
}
function renderPuml(abs) {
  return new Promise((resolve) => {
    // -failfast2: kiểm tra cú pháp trước, lỗi thì không sinh .tex hỏng và báo "Error line N"
    const c = spawn('java', ['-Djava.awt.headless=true', '-jar', PLANTUML_JAR, '-charset', 'UTF-8', '-failfast2', '-stdrpt:1', '-tlatex:nopreamble', path.basename(abs)], { cwd: path.dirname(abs) });
    let out = '';
    c.stdout.on('data', (d) => { out += d; });
    c.stderr.on('data', (d) => { out += d; });
    c.on('error', (e) => resolve({ ok: false, error: e.code === 'ENOENT' ? 'Không tìm thấy java. Cài Java 17+ (ví dụ brew install openjdk) để vẽ sơ đồ PlantUML.' : e.message }));
    c.on('close', async (code) => {
      if (code === 0) return resolve({ ok: true });
      const m = /Error line (\d+)/.exec(out);
      if (m) {
        const src = (await fsp.readFile(abs, 'utf8').catch(() => '')).split('\n')[Number(m[1]) - 1];
        return resolve({ ok: false, error: `sai cú pháp ở dòng ${m[1]}${src !== undefined ? `: ${src.trim()}` : ''}` });
      }
      resolve({ ok: false, error: out.trim().split('\n').slice(0, 3).join(' ') || `PlantUML thoát với mã ${code}` });
    });
  });
}
// Chỉ dòng @startuml thật mới tính là sơ đồ; comment trong file include cũng nhắc tới nó.
const hasDiagram = (text) => /^\s*@startuml\b/m.test(text);
async function pumlTargets(rel) {
  const abs = path.join(REPORT_DIR, rel);
  let text = '';
  try { text = await fsp.readFile(abs, 'utf8'); } catch { return []; } // file vừa bị xoá
  if (hasDiagram(text)) return [abs];
  const dir = path.dirname(abs);
  const all = [];
  for (const f of await fsp.readdir(dir)) {
    if (!f.endsWith('.puml')) continue;
    const t = await fsp.readFile(path.join(dir, f), 'utf8').catch(() => '');
    if (hasDiagram(t)) all.push(path.join(dir, f));
  }
  return all;
}
// Dịch các .puml vừa đổi; trả danh sách lỗi (rỗng nếu ổn). File .tex sinh ra sẽ tự kích hoạt build.
async function renderPumls(rels) {
  const targets = new Set();
  for (const r of rels) for (const t of await pumlTargets(r)) targets.add(t);
  if (!targets.size) return [];
  try { await ensurePlantuml(); } catch (e) { return [e.message]; }
  const errors = [];
  for (const t of targets) {
    const r = await renderPuml(t);
    if (!r.ok) errors.push(`${path.relative(REPORT_DIR, t)}: ${r.error}`);
  }
  return errors;
}
// Khi mở Studio: dịch các sơ đồ chưa có .tex hoặc .tex cũ hơn nguồn (máy mới clone, sửa ngoài Studio)
async function renderStalePumls() {
  const stale = [];
  const walk = async (dir) => {
    for (const e of await fsp.readdir(dir, { withFileTypes: true }).catch(() => [])) {
      if (e.name.startsWith('.') || e.name === 'build') continue;
      const abs = path.join(dir, e.name);
      if (e.isDirectory()) { await walk(abs); continue; }
      if (!e.name.endsWith('.puml')) continue;
      const out = abs.replace(/\.puml$/, '.tex');
      const [a, b] = await Promise.all([fsp.stat(abs), fsp.stat(out).catch(() => null)]);
      if (b && b.mtimeMs >= a.mtimeMs) continue;
      // file include (vp-style.puml) không sinh .tex: chỉ dịch khi chính nó là sơ đồ
      if (!hasDiagram(await fsp.readFile(abs, 'utf8').catch(() => ''))) continue;
      stale.push(path.relative(REPORT_DIR, abs));
    }
  };
  await walk(REPORT_DIR);
  if (!stale.length) return;
  const errors = await renderPumls(stale);
  if (errors.length) reportPumlErrors(errors);
}
function reportPumlErrors(errors) {
  buildState = { ...buildState, status: 'error', errors: errors.map((e) => `Sơ đồ PlantUML lỗi — ${e}`), log: '' };
  broadcast('build', buildState);
}
let debounce = null;
let changed = new Set();
fs.watch(REPORT_DIR, { recursive: true }, (_ev, file) => {
  if (!file) return;
  const rel = file.toString();
  if (rel.startsWith('build') || rel.split(path.sep).some((p) => p.startsWith('.'))) return;
  if (!WATCH_EXT.has(path.extname(rel).toLowerCase())) return;
  changed.add(rel);
  clearTimeout(debounce);
  debounce = setTimeout(async () => {
    const files = [...changed];
    changed = new Set();
    broadcast('changed', { files });
    const pumls = files.filter((f) => f.endsWith('.puml'));
    if (pumls.length) {
      const errors = await renderPumls(pumls);
      if (errors.length) reportPumlErrors(errors);
    }
    const rest = files.filter((f) => !f.endsWith('.puml'));
    if (rest.length) runBuild(rest.join(', '));
  }, 350);
});

// ---------------------------------------------------------------- Claude
let chat = null; // { child, session, pending, decide }

// ---------------------------------------------------------------- Session Claude
// Claude Code lưu mỗi session ở ~/.claude/projects/<đường dẫn repo, ký tự lạ thay bằng ->/<id>.jsonl
const PROJECT_SLUG = REPO_ROOT.replace(/[^a-zA-Z0-9]/g, '-');
const PROJECT_DIR = path.join(os.homedir(), '.claude', 'projects', PROJECT_SLUG);

function findTranscript(sessionId) {
  if (!/^[0-9a-f-]{36}$/i.test(sessionId)) return null;
  const own = path.join(PROJECT_DIR, `${sessionId}.jsonl`);
  if (fs.existsSync(own)) return own;
  const base = path.join(os.homedir(), '.claude', 'projects');
  let dirs = [];
  try { dirs = fs.readdirSync(base); } catch { return null; }
  for (const d of dirs) {
    const p = path.join(base, d, `${sessionId}.jsonl`);
    if (fs.existsSync(p)) return p;
  }
  return null;
}

// ---------------------------------------------------------------- Session omp
// omp lưu ở ~/.omp/agent/sessions/<cwd bỏ tiền tố home, ký tự lạ thành ->/<thời điểm>_<uuid>.jsonl
const OMP_BASE = path.join(os.homedir(), '.omp', 'agent', 'sessions');
const OMP_SLUG = (() => {
  const home = os.homedir();
  const rel = REPO_ROOT.startsWith(home + path.sep) ? REPO_ROOT.slice(home.length) : REPO_ROOT;
  return rel.replace(/[^a-zA-Z0-9]/g, '-');
})();
const OMP_PROJECT_DIR = path.join(OMP_BASE, OMP_SLUG);
const isOmpFile = (f) => /^\d{4}-\d\d-\d\dT[\d-]+Z_[0-9a-f-]{36}\.jsonl$/i.test(f);
const ompIdOf = (f) => (/^[\dTZ-]+_([0-9a-f-]{36})\.jsonl$/i.exec(f) || [])[1] || '';

function findOmpTranscript(sessionId) {
  if (!/^[0-9a-f-]{36}$/i.test(sessionId)) return null;
  const inDir = (dir) => {
    try {
      const f = fs.readdirSync(dir).find((x) => isOmpFile(x) && ompIdOf(x) === sessionId);
      return f ? path.join(dir, f) : null;
    } catch { return null; }
  };
  const own = inDir(OMP_PROJECT_DIR);
  if (own) return own;
  let dirs = [];
  try { dirs = fs.readdirSync(OMP_BASE); } catch { return null; }
  for (const d of dirs) {
    if (d === OMP_SLUG) continue;
    const p = inDir(path.join(OMP_BASE, d));
    if (p) return p;
  }
  return null;
}
// Agent của một session: session ID là UUID không phân biệt được, nên dò transcript ở cả hai nơi.
const agentOf = (sessionId) => (findOmpTranscript(sessionId) ? 'omp' : 'claude');

// Bỏ các khối hệ thống chèn vào tin người dùng (<system-reminder>…), giữ lời người dùng.
function cleanUserText(t) {
  return String(t || '')
    .replace(/<(system-reminder|command-[a-z-]+|local-command-[a-z-]+|user-prompt-submit-hook|ide_[a-z_]+|task-notification|studio-context)[^>]*>[\s\S]*?<\/\1>/g, '')
    .replace(/^\[Request interrupted by user[^\]]*\]$/gm, '')
    .trim();
}
// Tin nhắn đầu của mỗi hội thoại mới mở từ Studio mang khối <studio-context> nói rõ hội thoại để làm gì,
// để sau này mở lại (ở Studio hay Claude Code chỗ khác) vẫn biết bối cảnh.
const CTX_RE = /<studio-context>([\s\S]*?)<\/studio-context>/;
function parseContext(raw) {
  const m = CTX_RE.exec(String(raw || ''));
  if (!m) return null;
  const body = m[1].trim();
  const purpose = (/^- Mục đích: (.+)$/m.exec(body) || [])[1] || '';
  return { text: body, purpose: purpose.trim() };
}
async function contextBlock(purpose) {
  let title = '';
  try { title = (/\\newcommand\{\\TenDeTai\}\{(.+)\}/.exec(await fsp.readFile(path.join(REPORT_DIR, 'cauhinh', 'thong-tin.tex'), 'utf8')) || [])[1] || ''; } catch { /* chưa có */ }
  const branch = (await git(['branch', '--show-current'])).out || '(detached)';
  const who = (await git(['config', 'user.name'])).out;
  const rel = (p) => path.relative(REPO_ROOT, p) || '.';
  const lines = [
    'Bối cảnh hội thoại (Studio đồ án tự thêm vào tin nhắn đầu tiên)',
    `- Mục đích: ${purpose}`,
    `- Công việc: viết quyển đồ án tốt nghiệp PTIT${title ? ` cho đề tài "${title}"` : ''}; mã nguồn hệ thống nằm trong chính repo này.`,
    '- Nguồn tin cậy: luôn đọc code hiện tại trong repo (cmd/, internal/, proto/, docs/, test/) trước khi viết hay sửa nội dung mô tả hệ thống. Code ở nhánh đang làm là sự thật; không dựa vào trí nhớ, lịch sử hội thoại hay chữ đã có trong quyển nếu chúng lệch với code, và nói rõ khi phát hiện chỗ lệch.',
    `- Nguồn LaTeX: ${rel(REPORT_DIR)}/ (main.tex, chuong/, trang-dau/, cauhinh/, tai-lieu/). Studio tự build lại bằng Tectonic mỗi khi lưu file và hiện PDF bên cạnh.`,
    `- Nhánh git: ${branch} (dựng từ ${BASE_BRANCH})${who ? `, người làm: ${who}` : ''}.`,
    '- Skill trong repo nên dùng: do-an (quy cách PTIT), academic-prose (văn phong học thuật), bachelor-thesis-writing/-review (viết và rà).',
    `- Mở lúc: ${new Date().toLocaleString('vi-VN', { hour12: false })}.`,
  ];
  return `<studio-context>\n${lines.join('\n')}\n</studio-context>`;
}
const purposeFrom = (prompt) => {
  const first = String(prompt || '').split('\n').map((l) => l.trim()).find((l) => l && !/^\[|^[->]/.test(l)) || 'trao đổi về quyển đồ án';
  return first.length > 160 ? first.slice(0, 157) + '…' : first;
};

const clip = (v, n) => (typeof v === 'string' && v.length > n ? v.slice(0, n) + `\n… (cắt bớt ${v.length - n} ký tự)` : v);
function clipInput(input) {
  if (!input || typeof input !== 'object') return input;
  const out = {};
  for (const [k, v] of Object.entries(input)) out[k] = typeof v === 'string' ? clip(v, 8000) : v;
  return out;
}

// Ảnh trong transcript (base64) được giữ trong bộ nhớ và phục vụ qua /api/img/<hash>
const images = new Map();
function keepImage(src) {
  if (!src || src.type !== 'base64' || !src.data) return null;
  const hash = crypto.createHash('sha1').update(src.data).digest('hex').slice(0, 20);
  if (!images.has(hash)) {
    images.set(hash, { type: src.media_type || 'image/png', data: src.data });
    if (images.size > 400) images.delete(images.keys().next().value);
  }
  return `/api/img/${hash}`;
}
function resultParts(c) {
  if (typeof c.content === 'string') return { text: c.content, images: [] };
  const text = [], imgs = [];
  for (const x of c.content || []) {
    if (x.type === 'text') text.push(x.text);
    else if (x.type === 'image') { const u = keepImage(x.source); if (u) imgs.push(u); }
  }
  return { text: text.join('\n'), images: imgs };
}

// Tách các khối đính kèm Studio đã ghép vào prompt để vẽ lại thành thẻ.
const ATT_RE = /\[(Vùng khoanh|Đoạn bôi đen) trên PDF #\d+\]\n((?:- .*(?:\n|$)|  > .*(?:\n|$))+)/g;
function parseAttachments(text) {
  const atts = [];
  const rest = text.replace(ATT_RE, (_m, kind, body) => {
    const a = { kind, text: '', where: '' };
    const q = [];
    const where = [];
    for (const line of body.split('\n')) {
      let m;
      if ((m = /^- Trang: số in ở chân trang "([^"]*)"/.exec(line))) where.push(`Trang ${m[1]}`);
      else if ((m = /^- Nằm trong: (.*)/.exec(line))) where.push(m[1]);
      else if ((m = /^- Nguồn có khả năng: final-report\/bao-cao\/(\S+), dòng (\S+)/.exec(line))) where.push(`${m[1]}:${m[2]}`);
      else if ((m = /^  > ?(.*)/.exec(line))) q.push(m[1]);
      else if ((m = /^- Ảnh chụp vùng: (\S+)/.exec(line))) {
        const f = path.resolve(m[1]);
        if (f.startsWith(SNIP_DIR + path.sep)) a.url = `/snips/${path.basename(f)}`;
      }
    }
    a.where = (kind === 'Vùng khoanh' ? 'Vùng khoanh · ' : 'Đoạn bôi đen · ') + where.join(' · ');
    a.text = q.join('\n');
    atts.push(a);
    return '';
  }).replace(/^\[Tệp đính kèm: (.+?) — (.+?)\]$/gm, (_m, name, p) => {
    const f = path.resolve(p);
    atts.push({ kind: 'file', name, url: f.startsWith(UPLOAD_DIR + path.sep) ? `/uploads/${path.basename(f)}` : null });
    return '';
  }).replace(/^\(dùng Read để đọc các tệp trên\)$/m, '').trim();
  return { text: rest, attachments: atts };
}

// Lịch sử dạng chuỗi sự kiện để giao diện vẽ giống luồng trực tiếp:
// user | assistant | thinking | tool | tool_result | divider
async function readHistory(sessionId, limit = 700) {
  const ompFile = findOmpTranscript(sessionId);
  if (ompFile) return readOmpHistory(ompFile, limit);
  const p = findTranscript(sessionId);
  if (!p) return { found: false, events: [] };
  const raw = await fsp.readFile(p, 'utf8');
  const events = [];
  for (const line of raw.split('\n')) {
    if (!line.trim()) continue;
    let o;
    try { o = JSON.parse(line); } catch { continue; }
    if (o.isSidechain) continue;
    if (o.type === 'system' && o.subtype === 'compact_boundary') { events.push({ kind: 'divider', text: 'Hội thoại đã được tóm tắt để tiếp tục' }); continue; }
    if (o.type === 'user' && o.message) {
      if (o.isCompactSummary || o.isMeta) continue;
      const content = typeof o.message.content === 'string' ? [{ type: 'text', text: o.message.content }] : (o.message.content || []);
      const imgs = [];
      let text = '';
      for (const c of content) {
        if (c.type === 'text') { const ctx = parseContext(c.text); if (ctx) events.push({ kind: 'context', ...ctx }); }
        if (c.type === 'text') text += (text ? '\n' : '') + cleanUserText(c.text);
        else if (c.type === 'image') { const u = keepImage(c.source); if (u) imgs.push(u); }
        else if (c.type === 'tool_result') {
          const r = resultParts(c);
          events.push({ kind: 'tool_result', id: c.tool_use_id, isError: !!c.is_error, text: clip(r.text, 6000), images: r.images });
        }
      }
      text = text.trim();
      if (text || imgs.length) {
        const { text: rest, attachments } = parseAttachments(text);
        events.push({ kind: 'user', text: rest, attachments, images: imgs, time: o.timestamp });
      }
    } else if (o.type === 'assistant' && o.message) {
      for (const c of o.message.content || []) {
        if (c.type === 'text' && c.text.trim()) events.push({ kind: 'assistant', text: c.text });
        else if (c.type === 'thinking' || c.type === 'redacted_thinking') events.push({ kind: 'thinking', text: clip(c.thinking || '', 8000) });
        else if (c.type === 'tool_use') events.push({ kind: 'tool', id: c.id, name: c.name, input: clipInput(c.input) });
      }
    }
  }
  let start = Math.max(0, events.length - limit);
  while (start > 0 && events[start].kind !== 'user') start--;
  return { found: true, total: events.length, events: events.slice(start) };
}

// Lịch sử omp: mỗi dòng .jsonl là một bản ghi { type, message }; toolCall/toolResult là các vai riêng.
async function readOmpHistory(file, limit = 700) {
  const raw = await fsp.readFile(file, 'utf8');
  const events = [];
  for (const line of raw.split('\n')) {
    if (!line.trim()) continue;
    let o;
    try { o = JSON.parse(line); } catch { continue; }
    if (o.type !== 'message' || !o.message) continue;
    const m = o.message;
    const content = typeof m.content === 'string' ? [{ type: 'text', text: m.content }] : (m.content || []);
    if (m.role === 'user') {
      if (m.attribution === 'agent') continue; // nhắc hệ thống Studio chèn vào, không phải lời người dùng
      const imgs = [];
      let text = '';
      for (const c of content) {
        if (c.type === 'text') { const ctx = parseContext(c.text); if (ctx) events.push({ kind: 'context', ...ctx }); text += (text ? '\n' : '') + cleanUserText(c.text); }
        else if (c.type === 'image') { const u = keepImage(c.source); if (u) imgs.push(u); }
      }
      text = text.trim();
      if (text || imgs.length) {
        const { text: rest, attachments } = parseAttachments(text);
        events.push({ kind: 'user', text: rest, attachments, images: imgs, time: m.timestamp ? new Date(m.timestamp).toISOString() : undefined });
      }
    } else if (m.role === 'assistant') {
      for (const c of content) {
        if (c.type === 'text' && c.text.trim()) events.push({ kind: 'assistant', text: c.text });
        else if (c.type === 'thinking' && c.thinking && c.thinking.trim()) events.push({ kind: 'thinking', text: clip(c.thinking, 8000) });
        else if (c.type === 'toolCall') events.push({ kind: 'tool', id: c.id, name: c.name, input: clipInput(c.arguments) });
      }
    } else if (m.role === 'toolResult') {
      const text = content.filter((x) => x.type === 'text').map((x) => x.text).join('\n');
      events.push({ kind: 'tool_result', id: m.toolCallId, isError: !!m.isError, text: clip(text, 6000), images: [] });
    }
  }
  let start = Math.max(0, events.length - limit);
  while (start > 0 && events[start].kind !== 'user') start--;
  return { found: true, total: events.length, events: events.slice(start) };
}

// Danh sách session của repo: tiêu đề, tin đầu, tin cuối, nhánh, thời gian.
const sessionCache = new Map(); // file -> { mtimeMs, info }
async function readSlice(file, start, len) {
  const fh = await fsp.open(file, 'r');
  try {
    const buf = Buffer.alloc(len);
    const { bytesRead } = await fh.read(buf, 0, len, start);
    return buf.subarray(0, bytesRead).toString('utf8');
  } finally { await fh.close(); }
}
function scanLines(text, info, fromEnd) {
  const lines = text.split('\n');
  if (fromEnd) lines.reverse();
  for (const line of lines) {
    let o;
    try { o = JSON.parse(line); } catch { continue; }
    const isOmp = info.agent === 'omp';
    if (isOmp && o.type === 'session' && o.title && !info.title) info.title = o.title;
    if (isOmp && o.type === 'title' && o.title) { if (!info.title || fromEnd) info.title = o.title; }
    if (o.type === 'custom-title' && o.customTitle && (fromEnd || !info.title)) info.title = o.customTitle;
    if (o.type === 'summary' && o.summary && !info.title) info.title = o.summary;
    if (o.gitBranch) { if (fromEnd) { if (!info.branchEnd) info.branchEnd = o.gitBranch; } else if (!info.branch) info.branch = o.gitBranch; }
    if (isOmp) {
      if (o.type !== 'message' || !o.message) continue;
      const m = o.message;
      if (m.role !== 'user' || m.attribution === 'agent') continue;
      const c = m.content;
      const raw = typeof c === 'string' ? c : (Array.isArray(c) ? c.filter((x) => x.type === 'text').map((x) => x.text).join('\n') : '');
      const ctx = !fromEnd && parseContext(raw);
      if (ctx && ctx.purpose && !info.purpose) info.purpose = ctx.purpose;
      const t = parseAttachments(cleanUserText(raw)).text;
      if (!t) continue;
      if (fromEnd && !info.last) info.last = t.slice(0, 220);
      if (!fromEnd && !info.first) info.first = t.slice(0, 220);
      continue;
    }
    if (o.type === 'user' && o.message && !o.isMeta && !o.isCompactSummary && !o.isSidechain) {
      const c = o.message.content;
      const raw = typeof c === 'string' ? c : (Array.isArray(c) ? c.filter((x) => x.type === 'text').map((x) => x.text).join('\n') : '');
      const ctx = !fromEnd && parseContext(raw);
      if (ctx && ctx.purpose && !info.purpose) info.purpose = ctx.purpose;
      const t = parseAttachments(cleanUserText(raw)).text;
      if (!t) continue;
      if (fromEnd && !info.last) info.last = t.slice(0, 220);
      if (!fromEnd && !info.first) info.first = t.slice(0, 220);
    }
  }
}
async function sessionInfo(file, agent = 'claude') {
  const st = await fsp.stat(file);
  const cached = sessionCache.get(file);
  if (cached && cached.mtimeMs === st.mtimeMs) return cached.info;
  const info = { id: agent === 'omp' ? ompIdOf(path.basename(file)) : path.basename(file, '.jsonl'), agent, updated: st.mtimeMs, size: st.size, title: '', first: '', last: '', branch: '' };
  const W = 256 * 1024;
  scanLines(await readSlice(file, 0, Math.min(W, st.size)), info, false);
  if (st.size > W) scanLines(await readSlice(file, st.size - W, W), info, true);
  else scanLines(await readSlice(file, 0, st.size), info, true);
  info.branch = info.branchEnd || info.branch;
  delete info.branchEnd;
  if (!info.title && info.purpose) info.title = info.purpose;
  sessionCache.set(file, { mtimeMs: st.mtimeMs, info });
  return info;
}
async function listSessions() {
  let files = [];
  try { files = (await fsp.readdir(PROJECT_DIR)).filter((f) => f.endsWith('.jsonl')); } catch { /* chưa có */ }
  const infos = await Promise.all(files.map((f) => sessionInfo(path.join(PROJECT_DIR, f), 'claude').catch(() => null)));
  let ompFiles = [];
  try { ompFiles = (await fsp.readdir(OMP_PROJECT_DIR)).filter(isOmpFile); } catch { /* chưa có */ }
  const ompInfos = await Promise.all(ompFiles.map((f) => sessionInfo(path.join(OMP_PROJECT_DIR, f), 'omp').catch(() => null)));
  return [...infos, ...ompInfos].filter((i) => i && i.id && (i.first || i.title)).sort((a, b) => b.updated - a.updated).slice(0, 80);
}

// ---------------------------------------------------------------- Model
// omp có hàng trăm model; chỉ liệt kê khi mở bộ chọn, cache 6 giờ.
let ompModelsCache = { at: 0, list: [] };
const claudeModels = () => [{ value: 'sonnet', label: 'Sonnet' }, { value: 'opus', label: 'Opus' }, { value: 'haiku', label: 'Haiku' }];
async function ompModels() {
  if (ompModelsCache.at && Date.now() - ompModelsCache.at < 6 * 3600e3) return ompModelsCache.list;
  const raw = await new Promise((resolve) => {
    const c = spawn('omp', ['models', '--json'], { env: process.env });
    let o = '';
    c.stdout.on('data', (d) => { o += d; });
    c.stderr.on('data', () => {});
    c.on('close', () => resolve(o));
    c.on('error', () => resolve(o));
    setTimeout(() => { c.kill(); }, 15000).unref();
  });
  const list = [];
  try {
    for (const m of JSON.parse(raw).models || []) {
      if (m.kind !== 'chat' || !m.selector) continue;
      list.push({ value: m.selector, label: `${m.name} · ${m.provider}` });
    }
  } catch { /* liệt kê lỗi: bộ chọn chỉ còn mục mặc định */ }
  ompModelsCache = { at: Date.now(), list };
  return list;
}

// ---------------------------------------------------------------- Sửa session
const sessionFileOf = (id) => findOmpTranscript(id) || findTranscript(id);
async function renameSession(id, title) {
  const name = String(title || '').trim().slice(0, 160);
  if (!name) return { ok: false, error: 'Tên trống.' };
  const file = sessionFileOf(id);
  if (!file) return { ok: false, error: 'Không tìm thấy session trên máy.' };
  const st = await fsp.stat(file);
  // Claude Code đọc custom-title, omp đọc title — ghi đúng loại cho từng kho.
  const rec = findOmpTranscript(id) === file
    ? { type: 'title', v: 1, title: name, source: 'user', updatedAt: new Date().toISOString() }
    : { type: 'custom-title', customTitle: name, sessionId: id };
  await fsp.appendFile(file, (st.size ? '\n' : '') + JSON.stringify(rec) + '\n');
  sessionCache.delete(file);
  return { ok: true, title: name };
}
async function deleteSession(id) {
  const file = sessionFileOf(id);
  if (!file) return { ok: false, error: 'Không tìm thấy session trên máy.' };
  if (chat && chat.session === id) return { ok: false, error: 'Session đang chạy, dừng lại rồi hãy xoá.' };
  // đổi tên đuôi để không còn được quét; đổi lại là khôi phục được
  await fsp.rename(file, `${file}.deleted-${Date.now()}`);
  sessionCache.delete(file);
  return { ok: true };
}

// ---------------------------------------------------------------- Git
// Chỉ cho chuyển giữa các nhánh dựng từ nhánh gốc của báo cáo (mặc định final-report):
// nhánh đó cùng các nhánh chứa commit đầu tiên tạo thư mục final-report/.
const BASE_BRANCH = process.env.STUDIO_BASE_BRANCH || 'final-report';
const MARKER_PATH = path.relative(REPO_ROOT, path.resolve(HERE, '..')) || '.';
function git(args) {
  return new Promise((resolve) => {
    // GIT_TERMINAL_PROMPT=0: push/fetch không bao giờ treo chờ nhập mật khẩu trên terminal của server
    const c = spawn('git', args, { cwd: REPO_ROOT, env: { ...process.env, GIT_TERMINAL_PROMPT: '0' } });
    let out = '', err = '';
    c.stdout.on('data', (d) => { out += d; });
    c.stderr.on('data', (d) => { err += d; });
    c.on('close', (code) => resolve({ code, out: out.trim(), raw: out, err: err.trim() }));
    c.on('error', (e) => resolve({ code: -1, out: '', err: e.message }));
  });
}
async function branchState() {
  const cur = (await git(['branch', '--show-current'])).out || '(detached)';
  const root = (await git(['log', '--reverse', '--format=%H', BASE_BRANCH, '--', MARKER_PATH])).out.split('\n')[0];
  const names = new Map(); // tên local -> { name, local, remote, ahead/behind }
  if (root) {
    const r = await git(['branch', '-a', '--contains', root, '--format=%(refname:short)\t%(committerdate:unix)\t%(subject)']);
    for (const line of r.out.split('\n').filter(Boolean)) {
      const [ref, date, subject] = line.split('\t');
      if (ref.endsWith('/HEAD') || ref === 'origin') continue;
      const remote = ref.startsWith('origin/');
      const name = remote ? ref.slice('origin/'.length) : ref;
      const e = names.get(name) || { name, local: false, remote: false, date: 0, subject: '' };
      if (remote) e.remote = true; else e.local = true;
      if (Number(date) > e.date) { e.date = Number(date); e.subject = subject; }
      names.set(name, e);
    }
  }
  const status = (await git(['status', '--porcelain'])).out.split('\n').filter(Boolean);
  const toCommitFiles = await commitStatus();
  const gitDir = (await git(['rev-parse', '--absolute-git-dir'])).out;
  const merging = !!gitDir && fs.existsSync(path.join(gitDir, 'MERGE_HEAD'));
  const conflicts = merging ? (await git(['diff', '--name-only', '--diff-filter=U'])).out.split('\n').filter(Boolean) : [];
  let mergingFrom = '';
  if (merging) { try { mergingFrom = (await fsp.readFile(path.join(gitDir, 'MERGE_MSG'), 'utf8')).split('\n')[0]; } catch { /* không có */ } }
  // So với nhánh trên origin: số commit chưa push (ahead) và chưa kéo về (behind)
  let upstream = '', ahead = 0, behind = 0;
  const hasOrigin = (await git(['remote'])).out.split('\n').includes('origin');
  if (cur !== '(detached)' && hasOrigin) {
    const u = await git(['rev-parse', '--abbrev-ref', '--symbolic-full-name', '@{u}']);
    if (u.code === 0) {
      upstream = u.out;
      const c = await git(['rev-list', '--left-right', '--count', '@{u}...HEAD']);
      [behind, ahead] = c.out.split(/\s+/).map(Number);
    } else {
      // chưa có nhánh trên origin: đếm các commit chưa nằm trên bất kỳ nhánh origin nào
      const c = await git(['rev-list', '--count', 'HEAD', '--not', '--remotes=origin']);
      ahead = Number(c.out) || 0;
    }
  }
  const branches = [...names.values()].sort((a, b) => (a.name === BASE_BRANCH ? -1 : b.name === BASE_BRANCH ? 1 : b.date - a.date));
  return { current: cur, base: BASE_BRANCH, branches, dirty: status.length, dirtyFiles: status.slice(0, 20), merging, mergingFrom, conflicts, hasOrigin, upstream, ahead, behind, toCommit: toCommitFiles.length, toCommitFiles: toCommitFiles.slice(0, 100) };
}
// Nút Push tự commit trước: chỉ các thay đổi của quyển báo cáo và Studio (final-report/) cùng
// skill/lệnh dùng chung trong .claude/. File khác trong repo (code hệ thống, settings.local.json) không đụng tới.
const COMMIT_PATHS = [MARKER_PATH, '.claude/skills', '.claude/commands', '.claude/settings.json'];
async function commitStatus() {
  const r = await git(['status', '--porcelain', '-z', '-uall', '--', ...COMMIT_PATHS]);
  const out = [];
  const parts = r.raw.split('\0').filter(Boolean);
  for (let i = 0; i < parts.length; i++) {
    const code = parts[i].slice(0, 2), file = parts[i].slice(3);
    if (code[0] === 'R' || code[0] === 'C') i++; // đổi tên: phần tử sau là tên cũ
    // bỏ symlink trỏ ra ngoài repo (skill cài riêng trên máy một người)
    try {
      const abs = path.join(REPO_ROOT, file);
      if (fs.lstatSync(abs).isSymbolicLink() && !fs.realpathSync(abs).startsWith(REPO_ROOT + path.sep)) continue;
    } catch { /* file đã xoá: vẫn commit việc xoá */ }
    out.push({ file, code: code.trim() || 'M' });
  }
  return out;
}
async function commitCandidates() {
  return (await commitStatus()).map((x) => x.file);
}
function commitMessage(files) {
  const rel = files.map((f) => f.replace(/^final-report\/bao-cao\//, '').replace(/^final-report\//, ''));
  const tex = rel.filter((f) => /\.(tex|bib)$/.test(f));
  const scope = tex.length ? 'bao-cao' : rel.every((f) => f.startsWith('studio/')) ? 'studio' : 'final-report';
  const list = (tex.length ? tex : rel).slice(0, 3);
  const shown = list.join(', ');
  const more = files.length > list.length ? ` và ${files.length - list.length} file khác` : '';
  return `docs(${scope}): cập nhật ${shown}${more}`;
}
async function autoCommit(only) {
  const candidates = await commitCandidates();
  const files = only ? candidates.filter((f) => only.includes(f)) : candidates;
  if (!files.length) return { committed: 0 };
  const add = await git(['add', '-A', '--', ...files]);
  if (add.code !== 0) return { error: `git add lỗi: ${add.err || add.out}` };
  const msg = commitMessage(files);
  const c = await git(['commit', '-m', msg, '--', ...files]);
  if (c.code !== 0) return { error: `git commit lỗi: ${c.err || c.out}` };
  return { committed: files.length, message: msg };
}

// Bấm Push: tự commit rồi đẩy nhánh hiện tại lên origin (không bao giờ force). Lần đầu thì đặt upstream.
async function pushBranch(files) {
  if (chat) return { ok: false, error: 'Agent đang chạy, chờ xong rồi hãy push.' };
  const st = await branchState();
  if (st.current === '(detached)') return { ok: false, error: 'Đang không ở nhánh nào, không push được.' };
  if (!st.hasOrigin) return { ok: false, error: 'Repo chưa có remote origin.' };
  if (st.merging) return { ok: false, error: 'Đang merge dở, giải xong conflict và commit trước khi push.' };
  const cm = await autoCommit(files);
  if (cm.error) { broadcast('git', await branchState()); return { ok: false, error: cm.error }; }
  const before = await branchState();
  const r = await git(['push', '--porcelain', '-u', 'origin', `HEAD:refs/heads/${st.current}`]);
  const after = await branchState();
  broadcast('git', after);
  if (r.code === 0) return { ok: true, branch: st.current, pushed: before.ahead, committed: cm.committed, message: cm.message, dirty: after.dirty };
  const msg = r.err || r.out;
  if (/rejected|non-fast-forward|fetch first/i.test(msg)) {
    return { ok: false, rejected: true, committed: cm.committed, error: `${cm.committed ? `Đã commit ${cm.committed} file ("${cm.message}") nhưng ` : ''}origin/${st.current} có commit mới mà máy này chưa có. Merge origin/${st.current} về trước rồi push lại.` };
  }
  if (/terminal prompts disabled|Authentication failed|could not read Username|Permission denied/i.test(msg)) {
    return { ok: false, error: 'Git cần đăng nhập để push. Chạy git push một lần trong terminal (hoặc cài credential helper / SSH key) rồi thử lại.' };
  }
  return { ok: false, error: msg };
}
// Merge một nhánh (cùng họ final-report) vào nhánh hiện tại. Conflict thì để nguyên trạng thái merge
// và trả danh sách file để giao diện nhờ Claude giải.
async function mergeBranch(name) {
  if (chat) return { ok: false, error: 'Claude đang chạy, chờ xong rồi hãy merge.' };
  const st = await branchState();
  if (st.merging) return { ok: false, error: 'Đang có một lần merge dở. Giải xong conflict hoặc hủy merge trước.' };
  const b = st.branches.find((x) => x.name === name);
  if (!b) return { ok: false, error: `Chỉ merge được nhánh dựng từ ${BASE_BRANCH}.` };
  if (name === st.current && !b.remote) return { ok: false, error: 'Không merge một nhánh vào chính nó.' };
  if (b.remote) await git(['fetch', '--quiet', 'origin', name]);
  // ưu tiên bản mới hơn giữa local và origin; nhánh đang đứng thì merge bản trên origin về
  let ref = b.local && name !== st.current ? name : `origin/${name}`;
  if (b.local && b.remote && name !== st.current) {
    const behind = await git(['merge-base', '--is-ancestor', name, `origin/${name}`]);
    if (behind.code === 0) ref = `origin/${name}`;
  }
  const r = await git(['merge', '--no-ff', '--no-edit', ref]);
  const after = await branchState();
  broadcast('git', after);
  runBuild(`merge ${ref}`);
  if (r.code === 0) return { ok: true, ref, message: r.out.split('\n').slice(-3).join('\n') };
  if (after.merging && after.conflicts.length) return { ok: false, conflict: true, ref, current: after.current, files: after.conflicts };
  return { ok: false, error: r.err || r.out };
}
async function abortMerge() {
  if (chat) return { ok: false, error: 'Claude đang chạy, chờ xong hoặc bấm Dừng trước.' };
  const r = await git(['merge', '--abort']);
  broadcast('git', await branchState());
  runBuild('hủy merge');
  return r.code === 0 ? { ok: true } : { ok: false, error: r.err || r.out };
}

async function switchBranch(name, create) {
  if (chat) return { ok: false, error: 'Claude đang chạy, chờ xong rồi hãy đổi nhánh.' };
  if (!/^[\w./-]+$/.test(name) || name.includes('..')) return { ok: false, error: 'Tên nhánh không hợp lệ.' };
  const st = await branchState();
  let r;
  if (create) {
    if (st.branches.some((b) => b.name === name)) return { ok: false, error: 'Nhánh đã tồn tại.' };
    r = await git(['switch', '-c', name, BASE_BRANCH]);
  } else {
    const b = st.branches.find((x) => x.name === name);
    if (!b) return { ok: false, error: `Chỉ chuyển được sang nhánh dựng từ ${BASE_BRANCH}.` };
    r = b.local ? await git(['switch', name]) : await git(['switch', '--track', `origin/${name}`]);
  }
  if (r.code !== 0) return { ok: false, error: r.err || r.out };
  runBuild(`chuyển sang nhánh ${name}`);
  broadcast('git', await branchState());
  return { ok: true };
}

// Tin người dùng: chữ + ảnh (gửi thẳng cho mô hình như Claude chat) + tham chiếu file khác.
const IMAGE_TYPES = new Set(['image/png', 'image/jpeg', 'image/gif', 'image/webp']);
function buildUserContent(prompt, files) {
  const blocks = [];
  const refs = [];
  for (const f of files) {
    const full = path.resolve(UPLOAD_DIR, path.basename(String(f.path || '')));
    if (!full.startsWith(UPLOAD_DIR + path.sep) || !fs.existsSync(full)) continue;
    const st = fs.statSync(full);
    if (IMAGE_TYPES.has(f.type) && st.size <= 5 * 1024 * 1024) {
      blocks.push({ type: 'image', source: { type: 'base64', media_type: f.type, data: fs.readFileSync(full).toString('base64') } });
    } else {
      refs.push(`[Tệp đính kèm: ${f.name} — ${full}]`);
    }
  }
  const text = [refs.length ? refs.join('\n') + '\n(dùng Read để đọc các tệp trên)' : '', prompt].filter(Boolean).join('\n\n');
  if (!blocks.length) return text;
  return [...blocks, { type: 'text', text: text || '(xem ảnh đính kèm)' }];
}

// Quyền "luôn cho phép" trong lúc server chạy: tên công cụ, hoặc Bash:<lệnh chính xác>
const alwaysAllow = new Set();
const permKey = (tool, input) => (tool === 'Bash' ? `Bash:${input?.command || ''}` : tool);
const label = (agent) => (agent === 'omp' ? 'omp' : 'Claude');

function startChat(res, { prompt, session, agent = DEFAULT_AGENT, files = [], purpose = '', model = '' }) {
  if (chat) {
    res.writeHead(409, { 'content-type': 'application/json' });
    res.end(JSON.stringify({ error: `${label(chat.agent)} đang trả lời tin trước, hãy chờ hoặc bấm Dừng.` }));
    return;
  }
  // session cũ giữ đúng agent của nó (transcript nằm ở kho Claude hay omp)
  const use = session ? agentOf(session) : (AGENTS.includes(agent) ? agent : DEFAULT_AGENT);
  res.writeHead(200, { 'content-type': 'application/x-ndjson; charset=utf-8', 'cache-control': 'no-cache' });
  // giữ chỗ ngay để hai tin gửi liền nhau không cùng spawn một lượt
  chat = { agent: use, pending: new Map(), child: null };
  broadcast('chat', { running: true, agent: use });
  if (use === 'omp') {
    startOmpChat(res, { prompt, session, files, purpose, model }).catch((e) => {
      if (!res.writableEnded) res.write(JSON.stringify({ type: 'studio_end', code: -1, stderr: String(e?.stack || e) }) + '\n');
      res.end();
      chat = null;
      broadcast('chat', { running: false });
    });
  } else startClaudeChat(res, { prompt, session, files, purpose, model });
}

// Claude Code: claude -p nói stream-json hai chiều; dòng CLI chuyển thẳng cho giao diện.
function startClaudeChat(res, { prompt, session, files, purpose, model }) {
  const cliArgs = [
    '-p', '--input-format', 'stream-json', '--output-format', 'stream-json', '--verbose', '--include-partial-messages',
    '--permission-mode', PERMISSION_MODE,
    // hỏi quyền qua stdin/stdout: Studio hiện thẻ Cho phép / Từ chối thay vì tự chặn
    '--permission-prompt-tool', 'stdio',
    '--append-system-prompt', SYSTEM_NOTE,
    '--add-dir', REPORT_DIR, UPLOAD_DIR,
  ];
  if (ALLOWED_TOOLS.length) cliArgs.push('--allowedTools', ...ALLOWED_TOOLS);
  if (model) cliArgs.push('--model', model);
  if (session) cliArgs.push('--resume', session);

  const child = spawn('claude', cliArgs, { cwd: REPO_ROOT, env: process.env });
  const pending = new Map(); // id -> { request_id, tool, input }
  Object.assign(chat, { child, session, pending, agent: 'claude' });
  broadcast('chat', { running: true, agent: 'claude' });

  const toCli = (o) => { if (!child.stdin.destroyed) child.stdin.write(JSON.stringify(o) + '\n'); };
  const out = (o) => { if (!res.writableEnded) res.write(JSON.stringify(o) + '\n'); };
  chat.decide = (id, behavior, always) => {
    const p = pending.get(id);
    if (!p) return false;
    pending.delete(id);
    if (behavior === 'allow' && always) alwaysAllow.add(permKey(p.tool, p.input));
    const response = behavior === 'allow'
      ? { behavior: 'allow', updatedInput: p.input }
      : { behavior: 'deny', message: 'Người dùng đã từ chối trong Studio. Đừng thử lại cách khác để vượt qua; hãy hỏi người dùng.' };
    toCli({ type: 'control_response', response: { subtype: 'success', request_id: p.request_id, response } });
    out({ type: 'studio_permission_resolved', id, behavior, always: !!always });
    return true;
  };

  const firstText = session ? Promise.resolve(prompt)
    : contextBlock(purpose || purposeFrom(prompt)).then((ctx) => `${ctx}\n\n${prompt}`);
  firstText.then((text) => toCli({ type: 'user', message: { role: 'user', content: buildUserContent(text, files) } }));

  const onLine = (line) => {
    let o;
    try { o = JSON.parse(line); } catch { res.write(line + '\n'); return; }
    if (o.type === 'control_request') {
      const r = o.request || {};
      if (r.subtype === 'can_use_tool') {
        if (alwaysAllow.has(permKey(r.tool_name, r.input))) {
          toCli({ type: 'control_response', response: { subtype: 'success', request_id: o.request_id, response: { behavior: 'allow', updatedInput: r.input } } });
          out({ type: 'studio_permission_auto', tool_name: r.tool_name, input: r.input });
          return;
        }
        const id = o.request_id;
        pending.set(id, { request_id: o.request_id, tool: r.tool_name, input: r.input });
        out({ type: 'studio_permission', id, tool_name: r.tool_name, input: r.input, description: r.description || '', tool_use_id: r.tool_use_id });
        return;
      }
      toCli({ type: 'control_response', response: { subtype: 'error', request_id: o.request_id, error: `Studio không hỗ trợ ${r.subtype}` } });
      return;
    }
    res.write(line + '\n');
    if (o.type === 'result') child.stdin.end(); // hết lượt: đóng stdin để claude thoát
  };

  let buf = '';
  child.stdout.on('data', (d) => {
    buf += d;
    let i;
    while ((i = buf.indexOf('\n')) >= 0) {
      const line = buf.slice(0, i).trim();
      buf = buf.slice(i + 1);
      if (!line) continue;
      let o;
      try { o = JSON.parse(line); } catch { continue; }
      onLine(o);
    }
  });
  let err = '';
  child.stderr.on('data', (d) => { err += d; });
  child.on('error', (e) => { err += e.message; });
  child.on('close', (code, signal) => {
    if (buf.trim()) { try { onLine(JSON.parse(buf.trim())); } catch { /* dòng dở */ } }
    out({ type: 'studio_end', code, signal, stderr: err.slice(-2000) });
    res.end();
    chat = null;
    broadcast('chat', { running: false });
  });
  res.on('close', () => { /* trình duyệt đóng: vẫn để claude chạy hết để không mất sửa đổi dở */ });
}

// omp: `omp --mode rpc` nói JSONL hai chiều. Dịch sự kiện sang đúng dạng dòng giao diện đang hiểu
// (system/stream_event/assistant/user/result); hộp thoại xin quyền thành thẻ studio_permission.
function ompResultText(r) {
  if (typeof r === 'string') return r;
  if (Array.isArray(r)) return ompResultText({ content: r });
  if (Array.isArray(r?.content)) return r.content.filter((x) => x.type === 'text').map((x) => x.text).join('\n');
  return r ? JSON.stringify(r) : '';
}
const OMP_TOOL_NAMES = { bash: 'Bash', edit: 'Edit', write: 'Write', read: 'Read', grep: 'Grep', glob: 'Glob', find: 'Glob', eval: 'Bash' };
async function startOmpChat(res, { prompt, session, files, purpose, model }) {
  const sessionId = session || crypto.randomUUID();
  const refs = [];
  for (const f of files) {
    const full = path.resolve(UPLOAD_DIR, path.basename(String(f.path || '')));
    if (!fs.existsSync(full)) continue;
    refs.push(`[${IMAGE_TYPES.has(f.type) ? 'Ảnh' : 'Tệp'} đính kèm: ${f.name} — ${full}]`);
  }
  // Bối cảnh chỉ gắn vào tin đầu của hội thoại mới, giống claude -p.
  const text = session ? prompt : `${await contextBlock(purpose || purposeFrom(prompt))}\n\n${prompt}`;
  const full = [refs.join('\n'), text].filter(Boolean).join('\n\n');

  const cliArgs = ['--mode', 'rpc'];
  if (session) cliArgs.push('--resume', session);
  else cliArgs.push('--session-id', sessionId);
  if (model) cliArgs.push('--model', model);
  cliArgs.push(...OMP_ARGS, '--append-system-prompt', SYSTEM_NOTE);

  const child = spawn('omp', cliArgs, { cwd: REPO_ROOT, env: process.env, stdio: ['pipe', 'pipe', 'pipe'] });
  const pending = new Map();
  Object.assign(chat, { child, session: session || sessionId, pending, agent: 'omp' });
  broadcast('chat', { running: true, agent: 'omp' });

  const out = (o) => { if (!res.writableEnded) res.write(JSON.stringify(o) + '\n'); };
  const toCli = (o) => { if (child.stdin.writable) child.stdin.write(JSON.stringify(o) + '\n'); };
  out({ type: 'system', subtype: 'init', session_id: sessionId });

  let textOpen = false, thinkOpen = false, resultSent = false;
  const endText = () => { if (textOpen) { out({ type: 'stream_event', event: { type: 'content_block_stop' } }); textOpen = false; } };
  const endThink = () => { if (thinkOpen) { out({ type: 'stream_event', event: { type: 'content_block_stop' } }); thinkOpen = false; } };
  const ensureText = () => { endThink(); if (!textOpen) { out({ type: 'stream_event', event: { type: 'content_block_start', content_block: { type: 'text' } } }); textOpen = true; } };
  const ensureThink = () => { endText(); if (!thinkOpen) { out({ type: 'stream_event', event: { type: 'content_block_start', content_block: { type: 'thinking' } } }); thinkOpen = true; } };
  let startedAt = Date.now();
  const finish = (err) => {
    if (resultSent) return;
    resultSent = true;
    endText(); endThink();
    out({ type: 'result', subtype: err ? 'error' : 'success', is_error: !!err, result: err || '', session_id: chat?.session, duration_ms: Date.now() - startedAt, total_cost_usd: chat?.cost });
    setTimeout(() => { if (!child.stdin.destroyed) child.stdin.end(); }, 200);
  };

  // Tiêu đề thẻ quyền: "Allow tool: bash\nCommand: …" (hoặc File: …).
  const parseApproval = (o) => {
    const title = String(o.title || '');
    const m = /^Allow tool:\s*([^\n]+)/.exec(title);
    if (!m) return null;
    const rawTool = m[1].trim();
    const detail = title.split('\n').slice(1).join('\n').trim();
    const options = (Array.isArray(o.options) ? o.options : []).map(String);
    const approve = options.find((x) => /^(Approve|Allow|Cho phép)$/i.test(x.trim()))
      || options.find((x) => /^(Approve|Allow|Cho phép)/i.test(x.trim()) && !/(session|Always|luôn)/i.test(x))
      || options.find((x) => /^(Approve|Allow|Cho phép)/i.test(x.trim())) || '';
    const always = options.find((x) => /(session|Always|luôn)/i.test(x) && /(Approve|Allow|cho phép)/i.test(x)) || '';
    const deny = options.find((x) => /^(Deny|Từ chối|Cancel|Huỷ)/i.test(x.trim())) || options[options.length - 1] || '';
    const command = (/^Command:\s*([\s\S]+)$/m.exec(detail) || [])[1];
    return { tool: OMP_TOOL_NAMES[rawTool.toLowerCase()] || rawTool, detail, approve, always, deny, input: command ? { command: command.trim() } : {} };
  };
  const reply = (p, behavior, always) => {
    const value = behavior === 'allow' ? (always ? p.always || p.approve : p.approve) : p.deny;
    toCli(value ? { type: 'extension_ui_response', id: p.uiId, value } : { type: 'extension_ui_response', id: p.uiId, cancelled: true });
  };
  chat.decide = (id, behavior, always) => {
    const p = pending.get(id);
    if (!p) return false;
    pending.delete(id);
    if (behavior === 'allow' && always) alwaysAllow.add(permKey(p.tool, p.input));
    reply(p, behavior, always);
    out({ type: 'studio_permission_resolved', id, behavior, always: !!always });
    return true;
  };

  const onLine = (o) => {
    if (o.type === 'ready') { toCli({ id: 'studio-prompt', type: 'prompt', message: full }); return; }
    if (o.type === 'extension_ui_request') {
      if (o.method === 'select') {
        const p = parseApproval(o);
        if (!p) { toCli({ type: 'extension_ui_response', id: o.id, cancelled: true }); return; }
        p.uiId = o.id;
        if (alwaysAllow.has(permKey(p.tool, p.input))) {
          toCli({ type: 'extension_ui_response', id: o.id, value: p.approve });
          out({ type: 'studio_permission_auto', tool_name: p.tool, input: p.input });
          return;
        }
        pending.set(o.id, p);
        out({ type: 'studio_permission', id: o.id, tool_name: p.tool, input: p.input, description: p.detail, agent: 'omp' });
        return;
      }
      // hộp thoại khác của extension không có UI trong Studio: huỷ để lượt không bị treo
      if (['confirm', 'input', 'editor', 'form', 'ask'].includes(o.method)) toCli({ type: 'extension_ui_response', id: o.id, cancelled: true });
      return;
    }
    const usageCost = o.message?.usage?.cost?.total;
    if (usageCost != null && chat) chat.cost = usageCost;
    if (o.type === 'message_update') {
      const e = o.assistantMessageEvent || {};
      if (e.type === 'thinking_delta') { ensureThink(); out({ type: 'stream_event', event: { type: 'content_block_delta', delta: { type: 'thinking_delta', thinking: e.delta || '' } } }); }
      else if (e.type === 'text_delta') { ensureText(); out({ type: 'stream_event', event: { type: 'content_block_delta', delta: { type: 'text_delta', text: e.delta || '' } } }); }
      else if (e.type === 'toolcall_end' && e.toolCall) {
        endText(); endThink();
        out({ type: 'assistant', message: { content: [{ type: 'tool_use', id: e.toolCall.id, name: e.toolCall.name, input: e.toolCall.arguments || {} }] } });
      } else if (e.type === 'thinking_end' || e.type === 'text_end') { endText(); endThink(); }
    } else if (o.type === 'tool_execution_end') {
      out({ type: 'user', message: { content: [{ type: 'tool_result', tool_use_id: o.toolCallId, is_error: !!o.isError, content: [{ type: 'text', text: clip(ompResultText(o.result), 8000) }] }] } });
    } else if (o.type === 'turn_start') {
      startedAt = Date.now();
    } else if (o.type === 'notice' && o.level === 'error') {
      out({ type: 'result', subtype: 'error', is_error: true, result: o.message || 'omp báo lỗi', session_id: chat?.session, duration_ms: Date.now() - startedAt, total_cost_usd: chat?.cost });
    } else if (o.type === 'agent_end' && o.isTerminal !== false) {
      const last = Array.isArray(o.messages) ? [...o.messages].reverse().find((m) => m.role === 'assistant') : null;
      finish(o.error || (last?.stopReason === 'error' ? (last.errorMessage || 'Lỗi từ nhà cung cấp mô hình') : ''));
    }
  };

  let buf = '';
  child.stdout.on('data', (d) => {
    buf += d;
    let i;
    while ((i = buf.indexOf('\n')) >= 0) {
      const line = buf.slice(0, i).trim();
      buf = buf.slice(i + 1);
      if (!line) continue;
      let o;
      try { o = JSON.parse(line); } catch { continue; }
      onLine(o);
    }
  });
  let err = '';
  child.stderr.on('data', (d) => { err += d; });
  child.on('error', (e) => { err += e.message; });
  child.on('close', (code, signal) => {
    if (buf.trim()) { try { onLine(JSON.parse(buf.trim())); } catch { /* dòng dở */ } }
    endText(); endThink();
    // cảnh báo MCP hỏng không phải lỗi của lượt chạy, đừng đẩy lên khung chat
    const stderr = err.split('\n').filter((l) => l && !/^Warning: MCP server /.test(l)).join('\n');
    out({ type: 'studio_end', code, signal, stderr: stderr.slice(-2000) });
    res.end();
    chat = null;
    broadcast('chat', { running: false });
  });
  res.on('close', () => { /* coi như claude: để omp viết nốt */ });
}

// ---------------------------------------------------------------- Định vị nguồn
// Tìm đoạn văn bản lấy từ PDF trong các file .tex: bỏ lệnh LaTeX, chuẩn hóa khoảng trắng,
// rồi dò từng cụm 5 từ liên tiếp. Trả về file và khoảng dòng khớp nhiều nhất.
function plainTex(line) {
  return line
    .replace(/(^|[^\\])%.*$/, '$1')
    .replace(/\\(cite|ref|label|eqref|autoref|url|input|include|includegraphics)\*?(\[[^\]]*\])?\{[^}]*\}/g, ' ')
    .replace(/\\[a-zA-Z@]+\*?/g, ' ')
    .replace(/[{}~$\\]/g, ' ');
}
const normWord = (w) => w.normalize('NFC').toLowerCase().replace(/^[^\p{L}\p{N}]+|[^\p{L}\p{N}]+$/gu, '');

async function listTex(dir) {
  const out = [];
  for (const e of await fsp.readdir(dir, { withFileTypes: true })) {
    if (e.name.startsWith('.') || e.name === 'build') continue;
    const p = path.join(dir, e.name);
    if (e.isDirectory()) out.push(...await listTex(p));
    else if (e.name.endsWith('.tex')) out.push(p);
  }
  return out;
}

async function locate(text) {
  const q = text.split(/\s+/).map(normWord).filter(Boolean);
  if (q.length < 3) return null;
  const n = Math.min(5, q.length);
  const windows = [];
  for (let i = 0; i + n <= q.length; i += Math.max(1, Math.floor(n / 2))) windows.push(q.slice(i, i + n).join(' '));
  let best = null;
  for (const file of await listTex(REPORT_DIR)) {
    const lines = (await fsp.readFile(file, 'utf8')).split('\n');
    const words = []; // { w, line }
    lines.forEach((l, i) => plainTex(l).split(/\s+/).map(normWord).filter(Boolean).forEach((w) => words.push({ w, line: i + 1 })));
    if (!words.length) continue;
    const joined = words.map((x) => x.w).join(' ');
    // vị trí ký tự → chỉ số từ
    const starts = [];
    let pos = 0;
    for (const x of words) { starts.push(pos); pos += x.w.length + 1; }
    const wordAt = (c) => { let lo = 0, hi = starts.length - 1; while (lo < hi) { const m = (lo + hi + 1) >> 1; if (starts[m] <= c) lo = m; else hi = m - 1; } return lo; };
    let hits = 0, minL = Infinity, maxL = 0;
    for (const w of windows) {
      const c = joined.indexOf(w);
      if (c < 0) continue;
      hits++;
      const a = wordAt(c), b = wordAt(c + w.length - 1);
      minL = Math.min(minL, words[a].line);
      maxL = Math.max(maxL, words[b].line);
    }
    if (hits && (!best || hits > best.hits)) best = { hits, file: path.relative(REPORT_DIR, file), startLine: minL, endLine: maxL };
  }
  if (!best) return null;
  return { ...best, coverage: Math.round((best.hits / windows.length) * 100) };
}

// ---------------------------------------------------------------- HTTP
const MIME = {
  '.html': 'text/html; charset=utf-8', '.js': 'text/javascript', '.mjs': 'text/javascript',
  '.css': 'text/css', '.json': 'application/json', '.pdf': 'application/pdf',
  '.png': 'image/png', '.svg': 'image/svg+xml', '.map': 'application/json',
};

async function serveFile(res, file, root) {
  const resolved = path.resolve(file);
  if (!resolved.startsWith(root + path.sep) && resolved !== root) { res.writeHead(403); res.end(); return; }
  try {
    const data = await fsp.readFile(resolved);
    res.writeHead(200, { 'content-type': MIME[path.extname(resolved)] || 'application/octet-stream', 'cache-control': 'no-store' });
    res.end(data);
  } catch {
    res.writeHead(404); res.end('not found');
  }
}

async function readBody(req, max = 20 * 1024 * 1024) {
  const chunks = [];
  let size = 0;
  for await (const c of req) {
    size += c.length;
    if (size > max) throw new Error('body too large');
    chunks.push(c);
  }
  return Buffer.concat(chunks).toString('utf8');
}

const json = (res, code, obj) => { res.writeHead(code, { 'content-type': 'application/json' }); res.end(JSON.stringify(obj)); };
const readJsonBody = async (req) => { const t = await readBody(req); return t.trim() ? JSON.parse(t) : {}; };

const server = http.createServer(async (req, res) => {
  const url = new URL(req.url, 'http://localhost');
  const p = url.pathname;
  try {
    if (p === '/events') {
      res.writeHead(200, { 'content-type': 'text/event-stream', 'cache-control': 'no-cache', connection: 'keep-alive' });
      res.write(`event: build\ndata: ${JSON.stringify(buildState)}\n\n`);
      res.write(`event: chat\ndata: ${JSON.stringify({ running: !!chat, agent: chat?.agent })}\n\n`);
      clients.add(res);
      const ping = setInterval(() => res.write(': ping\n\n'), 25000);
      req.on('close', () => { clients.delete(res); clearInterval(ping); });
      return;
    }
    if (p === '/pdf') return serveFile(res, PDF_PATH, BUILD_DIR);
    if (p === '/api/config') return json(res, 200, { defaultSession: DEFAULT_SESSION, defaultAgent: DEFAULT_AGENT, agents: AGENTS, reportDir: REPORT_DIR, permissionMode: PERMISSION_MODE });
    if (p === '/api/build' && req.method === 'POST') { runBuild('bấm Build'); return json(res, 202, { ok: true }); }
    if (p === '/api/locate' && req.method === 'POST') {
      const { text } = JSON.parse(await readBody(req));
      return json(res, 200, { source: await locate(String(text || '')) });
    }
    if (p === '/api/sessions') return json(res, 200, { sessions: await listSessions() });
    if (p === '/api/models') {
      const agent = url.searchParams.get('agent') === 'omp' ? 'omp' : 'claude';
      return json(res, 200, { agent, models: agent === 'omp' ? await ompModels() : claudeModels() });
    }
    if (p === '/api/session/rename' && req.method === 'POST') {
      const b = await readJsonBody(req);
      const id = String(b.session || '');
      if (!/^[0-9a-f-]{36}$/i.test(id)) return json(res, 400, { ok: false, error: 'session id không hợp lệ' });
      const r = await renameSession(id, b.title);
      return json(res, r.ok ? 200 : 400, r);
    }
    if (p === '/api/session/delete' && req.method === 'POST') {
      const b = await readJsonBody(req);
      const id = String(b.session || '');
      if (!/^[0-9a-f-]{36}$/i.test(id)) return json(res, 400, { ok: false, error: 'session id không hợp lệ' });
      const r = await deleteSession(id);
      return json(res, r.ok ? 200 : 400, r);
    }
    if (p.startsWith('/api/img/')) {
      const img = images.get(p.slice('/api/img/'.length));
      if (!img) { res.writeHead(404); res.end(); return; }
      res.writeHead(200, { 'content-type': img.type, 'cache-control': 'max-age=3600' });
      res.end(Buffer.from(img.data, 'base64'));
      return;
    }
    if (p === '/api/git') return json(res, 200, await branchState());
    if (p === '/api/git/diff') {
      const file = String(url.searchParams.get('file') || '');
      const st = (await commitStatus()).find((x) => x.file === file);
      if (!st) return json(res, 404, { error: 'File không nằm trong danh sách commit của Studio.' });
      let patch = '', binary = false, isNew = false;
      if (st.code === '??') {
        isNew = true;
        try {
          const buf = await fsp.readFile(path.join(REPO_ROOT, file));
          binary = buf.includes(0);
          if (!binary) patch = buf.toString('utf8').slice(0, 120000);
        } catch { /* vừa bị xoá */ }
      } else {
        let d = await git(['diff', '--no-color', '-U3', '--', file]);
        if (!d.out) d = await git(['diff', '--cached', '--no-color', '-U3', '--', file]);
        patch = d.out.slice(0, 200000);
        binary = /^Binary files .* differ$/m.test(patch);
      }
      return json(res, 200, { file, status: st.code, isNew, binary, patch });
    }
    if (p === '/api/git/switch' && req.method === 'POST') {
      const { name, create } = JSON.parse(await readBody(req));
      const r = await switchBranch(String(name || ''), !!create);
      return json(res, r.ok ? 200 : 400, r);
    }
    if (p === '/api/git/merge' && req.method === 'POST') {
      const { name } = JSON.parse(await readBody(req));
      const r = await mergeBranch(String(name || ''));
      return json(res, r.ok || r.conflict ? 200 : 400, r);
    }
    if (p === '/api/git/push' && req.method === 'POST') {
      const b = await readJsonBody(req);
      const files = Array.isArray(b.files) ? b.files.map(String) : null;
      const r = await pushBranch(files);
      return json(res, r.ok ? 200 : 400, r);
    }
    if (p === '/api/git/merge-abort' && req.method === 'POST') {
      const r = await abortMerge();
      return json(res, r.ok ? 200 : 400, r);
    }
    if (p === '/api/history')return json(res, 200, await readHistory(url.searchParams.get('session') || ''));
    if (p === '/api/snip' && req.method === 'POST') {
      const { dataUrl } = JSON.parse(await readBody(req));
      const m = /^data:image\/png;base64,(.+)$/.exec(dataUrl || '');
      if (!m) return json(res, 400, { error: 'cần ảnh PNG' });
      await fsp.mkdir(SNIP_DIR, { recursive: true });
      const file = path.join(SNIP_DIR, `vung-${Date.now()}-${crypto.randomBytes(3).toString('hex')}.png`);
      await fsp.writeFile(file, Buffer.from(m[1], 'base64'));
      return json(res, 200, { path: file, url: `/snips/${path.basename(file)}` });
    }
    if (p === '/api/upload' && req.method === 'POST') {
      const name = decodeURIComponent(String(req.headers['x-filename'] || 'tep')).replace(/[^\p{L}\p{N}._-]+/gu, '_').slice(0, 120) || 'tep';
      const chunks = [];
      let size = 0;
      for await (const c of req) { size += c.length; if (size > 50 * 1024 * 1024) return json(res, 413, { error: 'Tệp lớn hơn 50 MB' }); chunks.push(c); }
      await fsp.mkdir(UPLOAD_DIR, { recursive: true });
      const file = path.join(UPLOAD_DIR, `${Date.now()}-${crypto.randomBytes(2).toString('hex')}-${name}`);
      await fsp.writeFile(file, Buffer.concat(chunks));
      return json(res, 200, { path: file, url: `/uploads/${path.basename(file)}`, name, size, type: String(req.headers['content-type'] || '') });
    }
    if (p.startsWith('/uploads/')) return serveFile(res, path.join(UPLOAD_DIR, decodeURIComponent(path.basename(p))), UPLOAD_DIR);
    if (p.startsWith('/snips/')) return serveFile(res, path.join(SNIP_DIR, path.basename(p)), SNIP_DIR);
    if (p === '/api/chat' && req.method === 'POST') {
      const body = JSON.parse(await readBody(req));
      if (!String(body.prompt || '').trim() && !(body.files || []).length) return json(res, 400, { error: 'tin nhắn trống' });
      const session = String(body.session || '').trim();
      if (session && !/^[0-9a-f-]{36}$/i.test(session)) return json(res, 400, { error: 'session id không hợp lệ' });
      const model = String(body.model || '').trim();
      if (model && !/^[\w.:@\/+-]{1,120}$/.test(model)) return json(res, 400, { error: 'model không hợp lệ' });
      return startChat(res, { prompt: String(body.prompt || ''), session, agent: String(body.agent || '').trim(), model, files: Array.isArray(body.files) ? body.files : [], purpose: String(body.purpose || '').trim().slice(0, 300) });
    }
    if (p === '/api/permission' && req.method === 'POST') {
      const { id, behavior, always } = JSON.parse(await readBody(req));
      const ok = !!chat && typeof chat.decide === 'function' && chat.decide(String(id), behavior === 'allow' ? 'allow' : 'deny', !!always);
      return json(res, ok ? 200 : 404, { ok });
    }
    if (p === '/api/chat/stop' && req.method === 'POST') {
      if (chat) {
        for (const id of [...chat.pending.keys()]) chat.decide?.(id, 'deny', false);
        chat.child?.kill('SIGINT');
      }
      return json(res, 200, { ok: true });
    }
    if (p === '/vendor/marked.js') return serveFile(res, path.join(HERE, 'node_modules/marked/lib/marked.esm.js'), path.join(HERE, 'node_modules/marked'));
    if (p.startsWith('/pdfjs/')) return serveFile(res, path.join(PDFJS_DIR, p.slice('/pdfjs/'.length)), PDFJS_DIR);
    const rel = p === '/' ? 'index.html' : p.slice(1);
    return serveFile(res, path.join(PUBLIC_DIR, rel), PUBLIC_DIR);
  } catch (e) {
    if (!res.headersSent) json(res, 500, { error: e.message });
    else res.end();
  }
});

server.listen(PORT, '127.0.0.1', () => {
  console.log(`Studio: http://localhost:${PORT}`);
  console.log(`Nguồn: ${REPORT_DIR}`);
  if (!fs.existsSync(PDF_PATH)) runBuild('lần đầu');
  renderStalePumls().catch((e) => console.error('PlantUML:', e.message));
});
