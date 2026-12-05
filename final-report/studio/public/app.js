// Studio đồ án: chat với Claude (trái) + xem PDF tự làm mới (phải).
import * as pdfjsLib from '/pdfjs/build/pdf.mjs';
import { Thread } from '/render.js';
import { extractTokens, insertedIndices, buildRuns, ChangeFx, snapshotVisible } from '/changes.js';

globalThis.pdfjsLib = pdfjsLib;
pdfjsLib.GlobalWorkerOptions.workerSrc = '/pdfjs/build/pdf.worker.mjs';
const { EventBus, PDFLinkService, PDFViewer } = await import('/pdfjs/web/pdf_viewer.mjs');

const $ = (id) => document.getElementById(id);
const els = {
  scroller: $('messages'), thread: $('thread'), input: $('input'), send: $('send'), stop: $('stop'),
  attachments: $('attachments'), chatStatus: $('chat-status'), pill: $('build-pill'), buildInfo: $('build-info'),
  buildErrors: $('build-errors'), container: $('viewerContainer'), viewer: $('viewer'), pageInfo: $('page-info'),
  regionBtn: $('region-mode'), addSel: $('add-selection'), divider: $('divider'), chatPane: $('chat-pane'),
};

// ================================================================ PDF viewer
const eventBus = new EventBus();
const linkService = new PDFLinkService({ eventBus });
const viewer = new PDFViewer({ container: els.container, viewer: els.viewer, eventBus, linkService, textLayerMode: 1 });
linkService.setViewer(viewer);

let pdfDoc = null;
let pageLabels = null;
let outlineIndex = []; // [{ page, title, depth }] theo thứ tự
let loadedVersion = -1;
let savedScale = localStorage.getItem('studio.scale') || 'page-width';
let loading = null;

eventBus.on('pagesinit', () => { viewer.currentScaleValue = savedScale; });
eventBus.on('scalechanging', (e) => {
  $('zoom-level').textContent = `${Math.round(e.scale * 100)}%`;
  savedScale = e.presetValue || String(e.scale);
  localStorage.setItem('studio.scale', savedScale);
});
eventBus.on('pagechanging', updatePageInfo);
function updatePageInfo() {
  if (!pdfDoc) return;
  const n = viewer.currentPageNumber;
  els.pageInfo.textContent = `Trang ${pageLabel(n)} · ${n}/${pdfDoc.numPages}`;
}
const pageLabel = (n) => (pageLabels && pageLabels[n - 1]) || String(n);

async function buildOutlineIndex(doc) {
  const out = [];
  const walk = async (items, depth) => {
    for (const it of items || []) {
      try {
        let dest = it.dest;
        if (typeof dest === 'string') dest = await doc.getDestination(dest);
        if (Array.isArray(dest) && dest[0]) {
          const idx = typeof dest[0] === 'number' ? dest[0] : await doc.getPageIndex(dest[0]);
          out.push({ page: idx + 1, title: it.title.trim(), depth });
        }
      } catch { /* bỏ qua mục không phân giải được */ }
      await walk(it.items, depth + 1);
    }
  };
  await walk(await doc.getOutline(), 0);
  return out; // thứ tự tài liệu
}
// Mục gần nhất bắt đầu ở trang <= page (cả chương và mục con)
function sectionOf(page) {
  let chapter = null, section = null;
  for (const o of outlineIndex) {
    if (o.page > page) break;
    if (o.depth === 0) { chapter = o.title; section = null; } else if (o.depth === 1) section = o.title;
  }
  return [chapter, section].filter(Boolean).join(' › ');
}

// Chữ của bản PDF đang hiện, để so với bản mới và tô phần Claude (hay bạn) vừa viết thêm.
let docTokens = null;
let lastAiActivity = -Infinity;
let buildingNow = false;
const changeFx = new ChangeFx(viewer, eventBus);
const wait = (ms) => new Promise((r) => setTimeout(r, ms));
const onceEvent = (name, pred = () => true) => new Promise((resolve) => {
  const h = (e) => { if (pred(e)) { eventBus.off(name, h); resolve(e); } };
  eventBus.on(name, h);
});

async function loadPdf(version) {
  if (version === loadedVersion) return;
  if (loading) { await loading; if (version === loadedVersion) return; }
  loading = (async () => {
    const scrollTop = els.container.scrollTop;
    const scrollLeft = els.container.scrollLeft;
    const firstLoad = !pdfDoc;
    const oldTokens = docTokens;
    try {
      const doc = await pdfjsLib.getDocument({ url: `/pdf?v=${version}` }).promise;
      const old = pdfDoc;
      // Giữ ảnh bản cũ trên màn hình cho tới khi bản mới vẽ xong, tránh chớp trắng
      const snap = firstLoad ? null : snapshotVisible(els.container, $('viewer-wrap'));
      pdfDoc = doc;
      loadedVersion = version;
      const tokensP = extractTokens(doc, pdfjsLib.Util).catch((e) => { console.warn(e); return null; });
      pageLabels = await doc.getPageLabels().catch(() => null);
      outlineIndex = await buildOutlineIndex(doc).catch(() => []);
      const loaded = onceEvent('pagesloaded');
      viewer.setDocument(doc);
      linkService.setDocument(doc, null);
      if (old) old.destroy();
      await loaded;
      els.container.scrollTop = firstLoad ? Number(localStorage.getItem('studio.scrollTop') || 0) : scrollTop;
      els.container.scrollLeft = firstLoad ? 0 : scrollLeft;
      updatePageInfo();
      if (firstLoad) { docTokens = await tokensP; return; }
      const rendered = onceEvent('pagerendered', (e) => e.pageNumber === viewer.currentPageNumber);
      const [tokens] = await Promise.race([Promise.all([tokensP, rendered]), wait(1800).then(() => [null])]);
      let runs = [];
      if (tokens && oldTokens) {
        const ins = insertedIndices(oldTokens, tokens);
        if (ins && ins.length) runs = buildRuns(tokens, ins);
      }
      const fromAi = aiEditPending || performance.now() - lastAiActivity < 15_000;
      aiEditPending = false;
      if (runs.length && fromAi) {
        changeFx.show(runs);
        maybeScrollTo(runs[0]);
      }
      // giữ viền thêm một nhịp cho chữ hiện xong rồi mới tắt (nếu Claude không sửa tiếp)
      if (fromAi) { clearTimeout(glowTimer); glowTimer = setTimeout(() => { if (!aiEditPending) pdfPane.classList.remove('glow-ai'); }, 2600); }
      snap?.fade();
      docTokens = tokens || await tokensP;
    } catch (e) {
      console.error(e);
      els.buildInfo.textContent = 'Chưa có PDF';
    }
  })();
  await loading;
  loading = null;
}

// Khi Claude vừa sửa mà đoạn mới nằm ngoài màn hình thì cuộn êm tới đó.
function maybeScrollTo(run) {
  const pv = viewer.getPageView(run.p - 1);
  if (!pv) return;
  const c = els.container;
  const y = pv.div.offsetTop + run.y * pv.div.clientHeight;
  if (y > c.scrollTop + 40 && y < c.scrollTop + c.clientHeight - 60) return;
  c.scrollTo({ top: Math.max(0, y - c.clientHeight / 3), behavior: 'smooth' });
}

// Hiệu ứng chỉ bật khi Claude thực sự sửa nguồn báo cáo (Edit/Write vào file .tex, .bib, hình…),
// không bật khi chính bạn sửa file hay khi Claude chỉ đọc/suy nghĩ.
const pdfPane = $('pdf-pane');
let aiEditPending = false; // Claude đã sửa, đang chờ bản PDF mới
let glowTimer = 0;
function noteAiEdit(name, input) {
  if (!/^(Edit|MultiEdit|Write|NotebookEdit)$/.test(name)) return;
  const file = String(input?.file_path || input?.notebook_path || '');
  if (!file.includes('/bao-cao/')) return;
  aiEditPending = true;
  lastAiActivity = performance.now();
  setGlow(true);
}
function setGlow(on) {
  clearTimeout(glowTimer);
  pdfPane.classList.toggle('glow-ai', on);
}
function updateGlow() {
  // Claude xong lượt mà không còn bản build nào chờ thì tắt viền
  if (!running && !buildingNow && !aiEditPending) setGlow(false);
}
els.container.addEventListener('scroll', () => localStorage.setItem('studio.scrollTop', String(els.container.scrollTop)), { passive: true });

// Pinch trên trackpad (trình duyệt gửi wheel kèm ctrlKey) hoặc Ctrl/⌘ + cuộn: zoom quanh con trỏ.
let pinchFactor = 1, pinchOrigin = null, pinchRaf = 0;
function flushPinch() {
  pinchRaf = 0;
  if (Math.abs(pinchFactor - 1) < 0.01) return;
  viewer.updateScale({ scaleFactor: pinchFactor, origin: pinchOrigin, drawingDelay: 250 });
  pinchFactor = 1;
}
els.container.addEventListener('wheel', (e) => {
  if (!e.ctrlKey && !e.metaKey) return;
  e.preventDefault();
  const dy = e.deltaMode === 1 ? e.deltaY * 16 : e.deltaY;
  pinchFactor *= Math.exp(-dy * (e.ctrlKey && !e.metaKey && Math.abs(dy) < 50 ? 0.01 : 0.0025));
  pinchOrigin = [e.clientX, e.clientY];
  if (!pinchRaf) pinchRaf = requestAnimationFrame(flushPinch);
}, { passive: false });
// Safari: cử chỉ pinch riêng
let gestureStart = 1;
els.container.addEventListener('gesturestart', (e) => { e.preventDefault(); gestureStart = viewer.currentScale; });
els.container.addEventListener('gesturechange', (e) => {
  e.preventDefault();
  const target = gestureStart * e.scale;
  viewer.updateScale({ scaleFactor: target / viewer.currentScale, origin: [e.clientX, e.clientY], drawingDelay: 250 });
});
// chặn zoom cả trang khi pinch ngoài vùng PDF
window.addEventListener('wheel', (e) => { if (e.ctrlKey && !els.container.contains(e.target)) e.preventDefault(); }, { passive: false });

$('zoom-in').onclick = () => { viewer.currentScale = Math.min(viewer.currentScale * 1.15, 5); };
$('zoom-out').onclick = () => { viewer.currentScale = Math.max(viewer.currentScale / 1.15, 0.25); };
$('zoom-level').onclick = () => { viewer.currentScaleValue = 'page-width'; };
$('rebuild').onclick = () => fetch('/api/build', { method: 'POST' });

// ================================================================ build events
function showBuild(b) {
  els.pill.className = 'pill ' + (b.status || '');
  $('build-text').textContent = { building: 'Đang build…', ok: 'Đã build', error: 'Lỗi build', idle: 'Sẵn sàng' }[b.status] || b.status;
  if (b.status === 'building') els.buildInfo.textContent = b.reason || '';
  else if (b.finishedAt) els.buildInfo.textContent = `${(b.durationMs / 1000).toFixed(1)} s · ${new Date(b.finishedAt).toLocaleTimeString('vi-VN')}`;
  else els.buildInfo.textContent = '';
  if (b.status === 'error') renderBuildErrors(b);
  else els.buildErrors.hidden = true;
  buildingNow = b.status === 'building';
  if (b.status === 'error') aiEditPending = false;
  updateGlow();
  if (b.status !== 'building' && b.version) loadPdf(b.version);
}
function renderBuildErrors(b) {
  els.buildErrors.hidden = false;
  els.buildErrors.replaceChildren();
  const items = (b.items || []).filter((x) => x && x.message);
  els.buildErrors.append(mk('div', 'be-head', `Lỗi build${items.length ? ` · ${items.length}` : ''}`));
  for (const it of items.length ? items : [{ file: '', line: 0, message: 'Build lỗi, xem log bên dưới' }]) {
    const row = mk('button', 'be-item');
    row.append(mk('span', 'be-loc', it.file ? `${it.file}:${it.line}` : 'build'));
    row.append(mk('span', 'be-msg', it.message));
    row.title = 'Đưa lỗi này vào ô nhắn để nhờ agent sửa';
    row.onclick = () => {
      const text = `Sửa lỗi build: ${it.file ? `${it.file}:${it.line}` : it.message}`;
      if (running) { thread.system(text); return; }
      els.input.value = text;
      autosize();
      els.input.focus();
    };
    els.buildErrors.append(row);
  }
  if (b.log) {
    const det = mk('details');
    det.append(mk('summary', null, 'Xem log đầy đủ'));
    det.append(mk('pre', 'be-log', b.log));
    els.buildErrors.append(det);
  }
}
const serverEvents = new EventSource('/events');
serverEvents.addEventListener('build', (e) => showBuild(JSON.parse(e.data)));

// ================================================================ đính kèm từ PDF
let attachments = [];

function whereText(a) {
  const src = a.source ? ` · ${a.source.file}:${a.source.startLine}${a.source.endLine > a.source.startLine ? `–${a.source.endLine}` : ''}` : '';
  return `Trang ${a.label}${a.section ? ` · ${a.section}` : ''}${src}`;
}

function renderAttachments() {
  els.attachments.innerHTML = '';
  attachments.forEach((a, i) => {
    const chip = document.createElement('div');
    chip.className = 'chip';
    if (a.type === 'file') {
      chip.classList.add('file');
      if (a.uploading) chip.classList.add('uploading');
      if (a.preview) { const img = document.createElement('img'); img.src = a.preview; chip.append(img); }
      else { const ic = document.createElement('span'); ic.className = 'file-ic'; ic.innerHTML = '<svg class="ic"><use href="#i-file"/></svg>'; chip.append(ic); }
      const main = document.createElement('div');
      main.className = 'chip-main';
      const n = document.createElement('div'); n.className = 'chip-name'; n.textContent = a.name;
      const sz = document.createElement('div'); sz.className = 'chip-where';
      sz.textContent = a.error ? `Lỗi: ${a.error}` : a.uploading ? 'Đang tải lên…' : (a.size < 1024 ? `${a.size} B` : a.size < 1048576 ? `${(a.size / 1024).toFixed(0)} KB` : `${(a.size / 1048576).toFixed(1)} MB`);
      main.append(n, sz);
      const x = document.createElement('button');
      x.textContent = '✕'; x.title = 'Bỏ';
      x.onclick = () => { attachments.splice(i, 1); renderAttachments(); };
      chip.append(main, x);
      els.attachments.append(chip);
      return;
    }
    if (a.url) { const img = document.createElement('img'); img.src = a.url; chip.append(img); }
    const main = document.createElement('div');
    main.className = 'chip-main';
    const w = document.createElement('div');
    w.className = 'chip-where';
    w.textContent = (a.type === 'region' ? 'Vùng khoanh · ' : 'Đoạn bôi đen · ') + whereText(a);
    const t = document.createElement('div');
    t.className = 'chip-text';
    t.textContent = a.text || '(không có chữ, chỉ có hình)';
    t.title = a.text || '';
    main.append(w, t);
    const x = document.createElement('button');
    x.textContent = '✕';
    x.title = 'Bỏ';
    x.onclick = () => { attachments.splice(i, 1); renderAttachments(); };
    chip.append(main, x);
    els.attachments.append(chip);
  });
}

async function addAttachment(a) {
  a.label = pageLabel(a.page);
  a.section = sectionOf(a.page);
  attachments.push(a);
  renderAttachments();
  els.input.focus();
  if (a.text && a.text.split(/\s+/).length >= 3) {
    try {
      const r = await fetch('/api/locate', { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ text: a.text }) });
      a.source = (await r.json()).source;
      renderAttachments();
    } catch { /* không định vị được thì thôi */ }
  }
}

function pageOfNode(node) {
  const el = node?.nodeType === 1 ? node : node?.parentElement;
  const page = el?.closest?.('.page');
  return page ? Number(page.dataset.pageNumber) : null;
}

// ---------- bôi đen văn bản
function currentSelection() {
  const sel = window.getSelection();
  if (!sel || sel.isCollapsed) return null;
  const text = sel.toString().replace(/[ \t]+\n/g, '\n').trim();
  if (!text || !els.container.contains(sel.anchorNode)) return null;
  return { text, page: pageOfNode(sel.anchorNode), rect: sel.getRangeAt(0).getBoundingClientRect() };
}
function addCurrentSelection() {
  const s = currentSelection();
  if (!s) return false;
  addAttachment({ type: 'text', page: s.page, text: s.text });
  window.getSelection().removeAllRanges();
  els.addSel.hidden = true;
  return true;
}
els.container.addEventListener('mouseup', () => {
  if (regionMode) return;
  setTimeout(() => {
    const s = currentSelection();
    if (!s) { els.addSel.hidden = true; return; }
    const pane = $('pdf-pane').getBoundingClientRect();
    els.addSel.style.left = `${Math.max(8, Math.min(s.rect.right - pane.left - 60, pane.width - 190))}px`;
    els.addSel.style.top = `${s.rect.bottom - pane.top + 8}px`;
    els.addSel.hidden = false;
  }, 0);
});
els.addSel.addEventListener('mousedown', (e) => e.preventDefault());
els.addSel.onclick = addCurrentSelection;
els.container.addEventListener('scroll', () => { els.addSel.hidden = true; }, { passive: true });

// ---------- khoanh vùng
let regionMode = false;
function setRegionMode(on) {
  regionMode = on;
  els.regionBtn.classList.toggle('active', on);
  els.container.classList.toggle('region-mode', on);
  window.getSelection().removeAllRanges();
  els.addSel.hidden = true;
}
els.regionBtn.onclick = () => setRegionMode(!regionMode);

let drag = null;
els.container.addEventListener('mousedown', (e) => {
  if (!regionMode || e.button !== 0) return;
  const pageEl = e.target.closest('.page');
  if (!pageEl) return;
  e.preventDefault();
  const r = pageEl.getBoundingClientRect();
  const box = document.createElement('div');
  box.className = 'region-box';
  pageEl.append(box);
  drag = { pageEl, box, x0: e.clientX - r.left, y0: e.clientY - r.top };
  Object.assign(box.style, { left: `${drag.x0}px`, top: `${drag.y0}px`, width: '0px', height: '0px' });
});
window.addEventListener('mousemove', (e) => {
  if (!drag) return;
  const r = drag.pageEl.getBoundingClientRect();
  const x = Math.max(0, Math.min(e.clientX - r.left, r.width));
  const y = Math.max(0, Math.min(e.clientY - r.top, r.height));
  Object.assign(drag.box.style, {
    left: `${Math.min(x, drag.x0)}px`, top: `${Math.min(y, drag.y0)}px`,
    width: `${Math.abs(x - drag.x0)}px`, height: `${Math.abs(y - drag.y0)}px`,
  });
});
window.addEventListener('mouseup', async () => {
  if (!drag) return;
  const { pageEl, box } = drag;
  drag = null;
  const sel = { x: box.offsetLeft, y: box.offsetTop, w: box.offsetWidth, h: box.offsetHeight };
  box.remove();
  if (sel.w < 8 || sel.h < 8) return;
  const flash = document.createElement('div');
  flash.className = 'flash';
  Object.assign(flash.style, { left: `${sel.x}px`, top: `${sel.y}px`, width: `${sel.w}px`, height: `${sel.h}px` });
  pageEl.append(flash);
  setTimeout(() => flash.remove(), 1300);
  await captureRegion(pageEl, sel);
});

// Lấy chữ trong vùng thẳng từ nội dung PDF (không phụ thuộc lớp chữ đã vẽ hay chưa).
async function textInRegion(pageNum, rect) {
  const pv = viewer.getPageView(pageNum - 1);
  const vp = pv.viewport;
  const page = await pdfDoc.getPage(pageNum);
  const tc = await page.getTextContent();
  const lines = [];
  for (const it of tc.items) {
    if (!it.str || !it.str.trim()) continue;
    const tx = pdfjsLib.Util.transform(vp.transform, it.transform);
    const h = Math.hypot(tx[2], tx[3]);
    const x = tx[4], yBase = tx[5];
    const w = it.width * vp.scale;
    const cx = x + w / 2, cy = yBase - h / 2;
    // khớp nếu tâm nằm trong vùng, hoặc mục chữ dài cắt ngang vùng
    const inY = cy >= rect.y && cy <= rect.y + rect.h;
    const inX = (cx >= rect.x && cx <= rect.x + rect.w) || (x < rect.x + rect.w && x + w > rect.x && w > rect.w * 0.5);
    if (!inY || !inX) continue;
    const line = lines.find((l) => Math.abs(l.y - cy) < h * 0.6);
    if (line) line.parts.push({ x, t: it.str }); else lines.push({ y: cy, parts: [{ x, t: it.str }] });
  }
  return lines.sort((a, b) => a.y - b.y)
    .map((l) => l.parts.sort((a, b) => a.x - b.x).map((p) => p.t).join(' ').replace(/\s+/g, ' ').trim())
    .filter(Boolean).join('\n');
}

async function captureRegion(pageEl, sel) {
  const page = Number(pageEl.dataset.pageNumber);
  const canvas = pageEl.querySelector('canvas');
  const pageRect = pageEl.getBoundingClientRect();
  const canvasRect = canvas ? canvas.getBoundingClientRect() : pageRect;
  const ox = canvasRect.left - pageRect.left, oy = canvasRect.top - pageRect.top;
  const rect = { x: sel.x - ox, y: sel.y - oy, w: sel.w, h: sel.h }; // theo khung canvas = viewport
  const text = await textInRegion(page, rect).catch(() => '');
  let url = null, path = null;
  if (canvas) {
    const k = canvas.width / canvasRect.width;
    const out = document.createElement('canvas');
    out.width = Math.round(rect.w * k);
    out.height = Math.round(rect.h * k);
    out.getContext('2d').drawImage(canvas, rect.x * k, rect.y * k, rect.w * k, rect.h * k, 0, 0, out.width, out.height);
    try {
      const res = await fetch('/api/snip', {
        method: 'POST', headers: { 'content-type': 'application/json' },
        body: JSON.stringify({ dataUrl: out.toDataURL('image/png') }),
      });
      const j = await res.json();
      url = j.url; path = j.path;
    } catch (e) { console.error(e); }
  }
  addAttachment({ type: 'region', page, text, url, path });
}

// ================================================================ chat
const SESSION_KEY = 'studio.session';
const AGENT_KEY = 'studio.agent';
let currentAgent = 'claude'; // claude | omp, đổi bằng ô chọn trên thanh trên
const agentLabel = () => (currentAgent === 'omp' ? 'omp' : 'Claude');
const thread = new Thread(els.thread, els.scroller);
let running = false;

function composePrompt(text) {
  const parts = attachments.filter((a) => a.type !== 'file').map((a, i) => {
    const head = a.type === 'region' ? 'Vùng khoanh trên PDF' : 'Đoạn bôi đen trên PDF';
    const lines = [`[${head} #${i + 1}]`];
    lines.push(`- Trang: số in ở chân trang "${a.label}" (trang thứ ${a.page} của file build/main.pdf)`);
    if (a.section) lines.push(`- Nằm trong: ${a.section}`);
    if (a.source) lines.push(`- Nguồn có khả năng: final-report/bao-cao/${a.source.file}, dòng ${a.source.startLine}${a.source.endLine > a.source.startLine ? `–${a.source.endLine}` : ''} (khớp ${a.source.coverage}%)`);
    else lines.push('- Nguồn: chưa tự định vị được, hãy tìm theo nội dung bên dưới');
    if (a.text) lines.push('- Nội dung chữ:', ...a.text.split('\n').map((l) => `  > ${l}`));
    else lines.push('- Vùng này không có chữ (hình, bảng vẽ hoặc khoảng trống).');
    if (a.path) lines.push(`- Ảnh chụp vùng: ${a.path} (dùng Read để xem nếu cần bố cục)`);
    return lines.join('\n');
  });
  return [...parts, text].filter(Boolean).join('\n\n');
}

function setRunning(on) {
  running = on;
  els.send.hidden = on;
  els.stop.hidden = !on;
  els.chatStatus.textContent = on ? `${agentLabel()} đang làm…` : '';
  thread.setBusy(on);
  updateGlow();
}

let currentSession = '';
let sessionsCache = [];
function setSession(id, title) {
  const changed = id !== currentSession;
  currentSession = id || '';
  if (currentSession) localStorage.setItem(`${SESSION_KEY}.${currentAgent}`, currentSession);
  else localStorage.removeItem(`${SESSION_KEY}.${currentAgent}`);
  const known = sessionsCache.find((x) => x.id === currentSession);
  const t = title || (known && (known.title || known.first)) || (currentSession ? `Session ${currentSession.slice(0, 8)}` : 'Cuộc trò chuyện mới');
  if (changed || title) $('session-title').textContent = t.split('\n')[0];
}

let blockType = null;
let streamedThinking = false;
function handleEvent(ev) {
  if (ev.type === 'system' && ev.subtype === 'init') {
    if (ev.session_id) setSession(ev.session_id);
  } else if (ev.type === 'stream_event') {
    const e = ev.event;
    if (e.type === 'content_block_start') {
      blockType = e.content_block?.type;
      if (blockType === 'text') thread.textStart();
      else if (blockType === 'thinking' || blockType === 'redacted_thinking') { thread.thinkingStart(); streamedThinking = true; }
    } else if (e.type === 'content_block_delta' && e.delta?.type === 'text_delta') thread.textDelta(e.delta.text);
    else if (e.type === 'content_block_delta' && e.delta?.type === 'thinking_delta') thread.thinkingDelta(e.delta.thinking || '');
    else if (e.type === 'content_block_stop') {
      if (blockType === 'thinking' || blockType === 'redacted_thinking') thread.thinkingEnd(); else thread.endText();
      blockType = null;
    }
  } else if (ev.type === 'assistant') {
    for (const c of ev.message?.content || []) {
      if (c.type === 'tool_use') { thread.tool(c.id, c.name, c.input); noteAiEdit(c.name, c.input); }
      else if ((c.type === 'thinking' || c.type === 'redacted_thinking') && !streamedThinking) thread.thinking(c.thinking || '');
    }
  } else if (ev.type === 'user') {
    for (const c of ev.message?.content || []) {
      if (c.type !== 'tool_result') continue;
      const parts = typeof c.content === 'string' ? [{ type: 'text', text: c.content }] : (c.content || []);
      const t = parts.filter((x) => x.type === 'text').map((x) => x.text).join('\n');
      const imgs = parts.filter((x) => x.type === 'image' && x.source?.data).map((x) => `data:${x.source.media_type || 'image/png'};base64,${x.source.data}`);
      thread.toolResult(c.tool_use_id, t, !!c.is_error, imgs);
    }
  } else if (ev.type === 'result') {
    thread.endText();
    thread.planFinish();
    if (ev.session_id) setSession(ev.session_id);
    if (ev.is_error && ev.result) thread.error(ev.result);
    thread.meta([ev.duration_ms ? `${(ev.duration_ms / 1000).toFixed(0)} s` : '', ev.total_cost_usd ? `$${ev.total_cost_usd.toFixed(3)}` : ''].filter(Boolean).join(' · '));
  } else if (ev.type === 'studio_permission') {
    thread.permission(ev, (behavior, always) => fetch('/api/permission', {
      method: 'POST', headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ id: ev.id, behavior, always }),
    }));
    els.chatStatus.textContent = 'Đang chờ anh/chị cho phép…';
  } else if (ev.type === 'studio_permission_resolved') {
    thread.permissionResolved(ev.id, ev.behavior, ev.always);
    els.chatStatus.textContent = `${agentLabel()} đang làm…`;
  } else if (ev.type === 'studio_end') {
    thread.endText();
    if (ev.code && ev.code !== 0 && ev.stderr) thread.error(ev.stderr);
  }
}

async function send() {
  const text = els.input.value.trim();
  if (running || (!text && !attachments.length)) return;
  if (attachments.some((a) => a.type === 'file' && a.uploading)) { els.chatStatus.textContent = 'Chờ tải tệp xong…'; return; }
  const atts = attachments.filter((a) => !(a.type === 'file' && a.error));
  const files = atts.filter((a) => a.type === 'file');
  const prompt = composePrompt(text);
  const purpose = currentSession ? '' : thread.takeDraftPurpose(text.split('\n')[0].slice(0, 160) || 'trao đổi về quyển đồ án');
  thread.user(text,
    [...atts.filter((a) => a.type !== 'file').map((a) => ({ where: whereText(a), text: a.text, url: a.url })),
      ...files.filter((f) => !f.isImage).map((f) => ({ kind: 'file', name: f.name, url: f.url }))],
    files.filter((f) => f.isImage).map((f) => f.url));
  els.input.value = '';
  autosize();
  attachments = [];
  renderAttachments();
  setRunning(true);
  streamedThinking = false;

  let res;
  try {
    res = await fetch('/api/chat', {
      method: 'POST', headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ prompt, session: currentSession, agent: currentAgent, model: currentModel || undefined, purpose, files: files.map((f) => ({ path: f.path, name: f.name, type: f.mime })) }),
    });
  } catch (e) { thread.error(String(e)); setRunning(false); return; }
  if (!res.ok) { thread.error((await res.json().catch(() => ({}))).error || res.statusText); setRunning(false); return; }

  const reader = res.body.getReader();
  const dec = new TextDecoder();
  let buf = '';
  try {
    for (;;) {
      const { value, done } = await reader.read();
      if (done) break;
      buf += dec.decode(value, { stream: true });
      let i;
      while ((i = buf.indexOf('\n')) >= 0) {
        const line = buf.slice(0, i).trim();
        buf = buf.slice(i + 1);
        if (!line) continue;
        try { handleEvent(JSON.parse(line)); } catch (e) { console.warn('bad line', line, e); }
      }
    }
  } catch (e) { thread.error(String(e)); }
  thread.endText();
  setRunning(false);
  // cập nhật tiêu đề cuộc trò chuyện (phiên mới lấy tin đầu làm tên)
  loadSessions().then(() => { const x = sessionsCache.find((y) => y.id === currentSession); if (x) setSession(currentSession, x.title || x.first); });
}

function autosize() {
  els.input.style.height = 'auto';
  els.input.style.height = `${Math.min(els.input.scrollHeight, 240)}px`;
}
els.input.addEventListener('input', autosize);
els.send.onclick = send;
function stopChat() { fetch('/api/chat/stop', { method: 'POST' }); }
els.stop.onclick = stopChat;
els.input.addEventListener('keydown', (e) => {
  if (e.key === 'Enter' && !e.shiftKey && !e.isComposing && !e.metaKey && !e.ctrlKey) { e.preventDefault(); send(); }
});

async function loadHistory() {
  thread.reset();
  const id = currentSession;
  if (!id) {
    thread.contextDraft(['Viết tiếp một chương', 'Sửa văn phong, chính tả', 'Rà quy cách trình bày PTIT', 'Bổ sung hình, bảng, số liệu từ code']);
    return;
  }
  thread.system('Đang tải lịch sử…');
  const h = await fetch(`/api/history?session=${encodeURIComponent(id)}`).then((r) => r.json());
  thread.reset();
  if (!h.found) { thread.system('Không tìm thấy lịch sử của session này trên máy.'); return; }
  if (h.total > h.events.length) thread.system(`Hiện ${h.events.length}/${h.total} mục gần nhất của session ${id.slice(0, 8)}`);
  thread.replay(h.events);
}
$('new-session').onclick = () => { if (running) return; setSession(''); loadHistory(); els.input.focus(); };

// ================================================================ phím tắt, chia khung
window.addEventListener('keydown', (e) => {
  const typing = ['INPUT', 'TEXTAREA'].includes(document.activeElement?.tagName);
  if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
    e.preventDefault();
    if (!running) { els.input.focus(); send(); }
    return;
  }
  if (e.key === 'Escape') {
    if (running) { stopChat(); return; }
    if (openPop) { closePop(); return; }
    if (regionMode) { setRegionMode(false); return; }
  }
  if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'l') {
    if (addCurrentSelection()) e.preventDefault();
  } else if (!typing && e.key.toLowerCase() === 'r' && !e.metaKey && !e.ctrlKey) {
    setRegionMode(!regionMode);
  }
});

const savedWidth = localStorage.getItem('studio.chatWidth');
if (savedWidth) els.chatPane.style.width = savedWidth;
const refit = () => { if (String(savedScale).includes('page')) viewer.currentScaleValue = savedScale; };
els.divider.addEventListener('mousedown', (e) => {
  e.preventDefault();
  els.divider.classList.add('dragging');
  const move = (ev) => { els.chatPane.style.width = `${Math.max(320, Math.min(ev.clientX, window.innerWidth - 320))}px`; };
  const up = () => {
    els.divider.classList.remove('dragging');
    window.removeEventListener('mousemove', move);
    window.removeEventListener('mouseup', up);
    localStorage.setItem('studio.chatWidth', els.chatPane.style.width);
    refit();
  };
  window.addEventListener('mousemove', move);
  window.addEventListener('mouseup', up);
});
window.addEventListener('resize', refit);

// ================================================================ đính kèm tệp
const IMAGE_MIME = /^image\/(png|jpeg|gif|webp)$/;
async function addFiles(list) {
  for (const file of list) {
    const a = { type: 'file', name: file.name || 'anh-dan.png', size: file.size, mime: file.type || 'application/octet-stream', uploading: true, isImage: IMAGE_MIME.test(file.type) };
    if (a.isImage) a.preview = URL.createObjectURL(file);
    attachments.push(a);
    renderAttachments();
    fetch('/api/upload', { method: 'POST', headers: { 'content-type': a.mime, 'x-filename': encodeURIComponent(a.name) }, body: file })
      .then(async (r) => { const j = await r.json(); if (!r.ok) throw new Error(j.error || r.statusText); Object.assign(a, { path: j.path, url: j.url, uploading: false }); })
      .catch((e) => { a.uploading = false; a.error = e.message; })
      .finally(() => { renderAttachments(); if (els.chatStatus.textContent === 'Chờ tải tệp xong…') els.chatStatus.textContent = ''; });
  }
  els.input.focus();
}
$('attach').onclick = () => $('file-input').click();
$('file-input').onchange = (e) => { addFiles([...e.target.files]); e.target.value = ''; };
els.input.addEventListener('paste', (e) => {
  const files = [...(e.clipboardData?.files || [])];
  if (files.length) { e.preventDefault(); addFiles(files); }
});
let dragDepth = 0;
const hasFiles = (e) => [...(e.dataTransfer?.types || [])].includes('Files');
els.chatPane.addEventListener('dragenter', (e) => { if (!hasFiles(e)) return; e.preventDefault(); dragDepth++; $('drop-overlay').hidden = false; });
els.chatPane.addEventListener('dragover', (e) => { if (hasFiles(e)) e.preventDefault(); });
els.chatPane.addEventListener('dragleave', () => { if (--dragDepth <= 0) { dragDepth = 0; $('drop-overlay').hidden = true; } });
els.chatPane.addEventListener('drop', (e) => {
  if (!hasFiles(e)) return;
  e.preventDefault();
  dragDepth = 0;
  $('drop-overlay').hidden = true;
  addFiles([...e.dataTransfer.files]);
});
// thả nhầm ra ngoài khung chat thì đừng để trình duyệt mở tệp
window.addEventListener('dragover', (e) => { if (hasFiles(e)) e.preventDefault(); });
window.addEventListener('drop', (e) => { if (hasFiles(e)) e.preventDefault(); });

// ================================================================ popover
let openPop = null;
function closePop() {
  if (!openPop) return;
  openPop.menu.hidden = true;
  openPop.btn.classList.remove('open');
  openPop = null;
}
function togglePop(btn, menu, onOpen) {
  if (openPop?.menu === menu) { closePop(); return; }
  closePop();
  const r = btn.getBoundingClientRect();
  menu.hidden = false;
  const spaceBelow = window.innerHeight - r.bottom - 8;
  const spaceAbove = r.top - 8;
  // menu mở từ đáy màn hình (model) phải neo đáy vào nút để nội dung tải xong vẫn không tràn xuống
  const openAbove = spaceBelow < 280 && spaceAbove > spaceBelow;
  menu.style.left = `${Math.max(8, Math.min(r.left, window.innerWidth - menu.offsetWidth - 8))}px`;
  menu.style.maxHeight = `${Math.max(140, openAbove ? spaceAbove : spaceBelow)}px`;
  menu.classList.toggle('above', openAbove);
  if (openAbove) {
    menu.style.top = 'auto';
    menu.style.bottom = `${window.innerHeight - r.top + 6}px`;
  } else {
    menu.style.bottom = 'auto';
    menu.style.top = `${r.bottom + 6}px`;
  }
  btn.classList.add('open');
  openPop = { btn, menu };
  onOpen?.();
}
document.addEventListener('mousedown', (e) => {
  if (openPop && !openPop.menu.contains(e.target) && !openPop.btn.contains(e.target)) closePop();
});
window.addEventListener('keydown', (e) => { if (e.key === 'Escape') closePop(); });

const ago = (ms) => {
  const s = (Date.now() - ms) / 1000;
  if (s < 60) return 'vừa xong';
  if (s < 3600) return `${Math.floor(s / 60)} phút trước`;
  if (s < 86400) return `${Math.floor(s / 3600)} giờ trước`;
  if (s < 86400 * 7) return `${Math.floor(s / 86400)} ngày trước`;
  return new Date(ms).toLocaleDateString('vi-VN');
};
const mk = (tag, cls, text) => { const e = document.createElement(tag); if (cls) e.className = cls; if (text != null) e.textContent = text; return e; };
const icon = (id) => { const ns = 'http://www.w3.org/2000/svg'; const sv = document.createElementNS(ns, 'svg'); sv.setAttribute('class', 'ic'); const u = document.createElementNS(ns, 'use'); u.setAttribute('href', `#${id}`); sv.append(u); return sv; };

// ---------- nhánh git
let gitState = null;
function showGit(g) {
  gitState = g;
  renderMergeBanner(g);
  $('branch-name').textContent = g.current;
  $('branch-dirty').hidden = !g.dirty;
  $('branch-btn').title = `Nhánh ${g.current}${g.dirty ? ` · ${g.dirty} file chưa commit` : ''}`;
  renderPush(g);
}
// ---------- push
function renderPush(g) {
  const btn = $('push-btn');
  btn.hidden = !g.hasOrigin || g.current === '(detached)';
  if (btn.hidden) return;
  const fresh = !g.upstream;
  const files = g.toCommit || 0;
  $('push-count').textContent = files ? `${files} file` : g.ahead ? `${g.ahead}` : fresh ? 'Push' : '';
  btn.classList.toggle('has-commits', fresh || g.ahead > 0 || files > 0);
  btn.classList.toggle('behind', g.behind > 0);
  const lines = [];
  if (files) lines.push(`Commit ${files} file thay đổi (báo cáo, Studio, skill) rồi push lên ${g.upstream || 'origin'}`);
  else if (g.ahead) lines.push(`Push ${g.ahead} commit lên ${g.upstream}`);
  else if (fresh) lines.push(`Nhánh ${g.current} chưa có trên origin — bấm để đẩy lên`);
  else lines.push(`Đã đồng bộ với ${g.upstream}`);
  if (g.behind) lines.push(`${g.upstream} có ${g.behind} commit mới chưa merge về`);
  const other = (g.dirty || 0) - files;
  if (other > 0) lines.push(`${other} file khác trong repo (ngoài báo cáo) không được commit`);
  btn.title = lines.join('\n');
}
// ---------- push: xem diff, chọn file, rồi commit + push
let pushFiles = [];
let pushSel = new Set();
const pushStatus = (code) => (code === '??' ? 'A' : code || 'M');
function renderPushMenu() {
  const g = gitState;
  if (!g) return;
  $('push-branch').textContent = g.current;
  const files = g.toCommitFiles || [];
  if (files.length !== pushFiles.length || files.some((f, i) => f.file !== (pushFiles[i] || {}).file)) {
    pushFiles = files.slice();
    pushSel = new Set(files.map((f) => f.file));
  }
  const sub = [g.upstream ? `${g.ahead} commit chưa push` : 'nhánh chưa có trên origin'];
  if (g.behind) sub.push(`${g.behind} commit trên origin chưa merge`);
  if (g.dirty > files.length) sub.push(`${g.dirty - files.length} file ngoài báo cáo không đụng tới`);
  $('push-sub').textContent = sub.join(' · ');
  const box = $('push-files');
  box.replaceChildren();
  if (!files.length) box.append(mk('div', 'pop-empty', 'Không có file nào trong báo cáo/Studio cần commit.'));
  for (const f of files) {
    const row = mk('div', 'push-file');
    const cb = document.createElement('input');
    cb.type = 'checkbox';
    cb.checked = pushSel.has(f.file);
    cb.onchange = () => { if (cb.checked) pushSel.add(f.file); else pushSel.delete(f.file); renderPushMenu(); };
    const st = mk('span', `st ${pushStatus(f.code)}`, pushStatus(f.code));
    const p = mk('button', 'path', f.file);
    p.type = 'button';
    p.title = f.file;
    p.onclick = () => showPushDiff(f.file);
    row.append(cb, st, p);
    box.append(row);
  }
  $('push-all').checked = files.length > 0 && pushSel.size === files.length;
  updatePushGo();
}
function updatePushGo() {
  const g = gitState;
  const btn = $('push-go');
  const n = pushSel.size;
  const fresh = !!g && !g.upstream;
  if (n) btn.textContent = `Commit & Push (${n})`;
  else if (g?.ahead) btn.textContent = `Push ${g.ahead} commit`;
  else if (fresh) btn.textContent = 'Push nhánh mới';
  else btn.textContent = 'Push';
  const nothing = !n && !(g?.ahead) && !fresh;
  btn.disabled = nothing;
  const notes = [];
  if (n) notes.push(`commit ${n} file đã chọn`);
  if (pushFiles.length > n) notes.push(`bỏ ${pushFiles.length - n} file`);
  if (g?.behind) notes.push(`${g.behind} commit chưa merge về`);
  if (nothing) notes.push(g?.upstream ? `đã đồng bộ với ${g.upstream}` : 'không có gì để push');
  $('push-note').textContent = notes.join(' · ');
}
async function showPushDiff(file) {
  const pre = $('push-diff');
  pre.textContent = 'Đang tải diff…';
  try {
    const r = await fetch(`/api/git/diff?file=${encodeURIComponent(file)}`).then((x) => x.json());
    if (r.error) { pre.textContent = r.error; return; }
    if (r.binary) { pre.textContent = 'File nhị phân — không hiển thị diff.'; return; }
    if (!r.patch.trim()) { pre.textContent = '(không có thay đổi nội dung)'; return; }
    pre.replaceChildren();
    for (const line of r.patch.split('\n')) {
      const cls = line.startsWith('@@') ? 'hunk'
        : line.startsWith('+') && !line.startsWith('+++') ? 'add'
          : line.startsWith('-') && !line.startsWith('---') ? 'del' : '';
      pre.append(mk('span', cls, line));
    }
  } catch (e) { pre.textContent = String(e); }
}
$('push-btn').onclick = async () => {
  if (running) { thread.error('Agent đang chạy, chờ xong rồi hãy push.'); return; }
  await refreshGit();
  const g = gitState;
  if (!g || !g.hasOrigin || g.current === '(detached)') return;
  togglePop($('push-btn'), $('push-menu'), () => {
    pushFiles = [];
    pushSel = new Set();
    renderPushMenu();
    if (pushFiles[0]) showPushDiff(pushFiles[0].file);
  });
};
$('push-all').onchange = () => {
  pushSel = new Set($('push-all').checked ? pushFiles.map((f) => f.file) : []);
  renderPushMenu();
};
$('push-go').onclick = async () => {
  const g = gitState;
  if (!g) return;
  const files = [...pushSel];
  const btn = $('push-go');
  btn.disabled = true;
  try {
    const r = await fetch('/api/git/push', {
      method: 'POST', headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ files }),
    }).then((x) => x.json());
    closePop();
    await refreshGit();
    if (r.ok) {
      thread.divider(`Đã push ${r.branch} lên origin${r.pushed ? ` (${r.pushed} commit)` : ''}`);
      if (r.committed) thread.system(`Đã commit ${r.committed} file: “${r.message}”`);
      if (r.dirty) thread.system(`Còn ${r.dirty} file chưa commit (không chọn hoặc ngoài báo cáo).`);
    } else {
      thread.error(r.error || 'Push không thành công.');
      if (r.rejected && confirm(`origin/${g.current} có commit mới. Merge về nhánh ${g.current} ngay bây giờ?\nNếu có conflict, agent sẽ được nhờ giải.`)) doMerge(g.current, true);
    }
  } finally { btn.disabled = false; }
};
async function refreshGit() { try { showGit(await fetch('/api/git').then((r) => r.json())); } catch { /* bỏ qua */ } }
function renderBranchMenu() {
  const g = gitState;
  if (!g) return;
  $('base-name').textContent = g.base;
  $('dirty-note').textContent = g.dirty ? `${g.dirty} file chưa commit sẽ đi theo khi đổi nhánh (git từ chối nếu bị đè).` : 'Không có thay đổi chưa commit.';
  const list = $('branch-list');
  list.innerHTML = '';
  if (!g.branches.length) list.append(mk('div', 'pop-empty', `Chưa tìm thấy nhánh nào dựng từ ${g.base}.`));
  for (const b of g.branches) {
    const it = mk('div', 'pop-item branch' + (b.name === g.current ? ' current' : ''));
    it.tabIndex = 0;
    it.append(b.name === g.current ? icon('i-check') : icon('i-branch'));
    const main = mk('div', 'main');
    const row = mk('div', 'row');
    row.append(mk('span', 'name', b.name));
    if (!b.local) row.append(mk('span', 'tag', 'origin'));
    if (b.date) row.append(mk('span', 'when', ago(b.date * 1000)));
    main.append(row);
    if (b.subject) main.append(mk('div', 'sub', b.subject));
    it.append(main);
    if (b.name !== g.current) {
      const mb = mk('button', 'small-btn merge-btn');
      mb.append(icon('i-merge'), document.createTextNode('Merge vào'));
      mb.title = `Merge ${b.name} vào ${g.current}`;
      mb.onclick = (e) => { e.stopPropagation(); doMerge(b.name); };
      it.append(mb);
    }
    it.onclick = () => doSwitch(b.name, false);
    list.append(it);
  }
  $('branch-error').hidden = true;
}
async function doSwitch(name, create) {
  if (!create && name === gitState?.current) { closePop(); return; }
  if (running) { showBranchError('Claude đang chạy, chờ xong rồi hãy đổi nhánh.'); return; }
  const r = await fetch('/api/git/switch', { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ name, create }) }).then((x) => x.json());
  if (!r.ok) { showBranchError(r.error || 'Không đổi được nhánh.'); return; }
  closePop();
  await refreshGit();
  thread.divider(`${create ? 'Tạo và chuyển sang' : 'Chuyển sang'} nhánh ${name}`);
}
async function doMerge(name, confirmed = false) {
  const g = gitState;
  if (running) { showBranchError('Claude đang chạy, chờ xong rồi hãy merge.'); return; }
  if (!confirmed && !confirm(`Merge nhánh "${name}" vào nhánh hiện tại "${g.current}"?\nNếu có conflict, Claude sẽ được nhờ giải.`)) return;
  const r = await fetch('/api/git/merge', { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ name }) }).then((x) => x.json());
  if (!r.ok && !r.conflict) { if (confirmed) thread.error(r.error || 'Merge không thành công.'); else showBranchError(r.error || 'Merge không thành công.'); return; }
  closePop();
  await refreshGit();
  if (r.ok) { thread.divider(`Đã merge ${r.ref} vào ${g.current}`); return; }
  thread.divider(`Merge ${r.ref} vào ${r.current}: ${r.files.length} file bị conflict`);
  askClaudeToResolve(r.ref, r.current, r.files);
}
function askClaudeToResolve(ref, current, files) {
  const text = [
    `Mình vừa merge nhánh \`${ref}\` vào \`${current}\` và bị conflict ở ${files.length} file:`,
    ...files.map((f) => `- ${f}`),
    '',
    'Hãy giải conflict giúp mình:',
    '1. Đọc từng file, xem hai bên (HEAD và nhánh được merge) mỗi bên đổi gì; dùng `git log`/`git diff` nếu cần biết ý định.',
    '2. Gộp sao cho giữ được thay đổi hợp lý của cả hai bên; chỗ nào hai bên mâu thuẫn thật thì chọn một và nói rõ lý do.',
    '3. Xoá hết dấu <<<<<<< ======= >>>>>>>, rồi `git add` từng file đã giải.',
    '4. Nếu là file .tex, chờ Studio build lại và kiểm tra build không lỗi.',
    '5. Hoàn tất bằng `git commit --no-edit` (không thêm dòng ghi công AI vào commit).',
    'Cuối cùng tóm tắt cách giải từng file. Nếu chỗ nào không chắc, dừng lại hỏi mình thay vì đoán.',
  ].join('\n');
  els.input.value = text;
  autosize();
  send();
}
function renderMergeBanner(g) {
  const bn = $('merge-banner');
  if (!g.merging) { bn.hidden = true; return; }
  bn.hidden = false;
  bn.innerHTML = '';
  const t = mk('div', 'mb-title');
  t.append(icon('i-merge'), document.createTextNode(g.conflicts.length ? `Đang merge, còn ${g.conflicts.length} file conflict` : 'Đang merge: đã giải hết conflict, chờ commit'));
  bn.append(t);
  if (g.mergingFrom) bn.append(mk('div', 'muted', g.mergingFrom));
  if (g.conflicts.length) { const ul = mk('ul'); g.conflicts.forEach((f) => ul.append(mk('li', null, f))); bn.append(ul); }
  const acts = mk('div', 'mb-actions');
  const abort = mk('button', 'small-btn', 'Hủy merge');
  abort.onclick = async () => {
    if (!confirm('Hủy merge và trả các file về như trước khi merge?')) return;
    const r = await fetch('/api/git/merge-abort', { method: 'POST' }).then((x) => x.json());
    if (!r.ok) thread.error(r.error || 'Không hủy được merge.');
    else thread.divider('Đã hủy merge');
    refreshGit();
  };
  const ask = mk('button', 'small-btn primary', g.conflicts.length ? 'Nhờ Claude giải' : 'Nhờ Claude commit');
  ask.onclick = () => {
    if (running) return;
    const from = (g.mergingFrom.match(/'([^']+)'/) || [])[1] || 'nhánh kia';
    if (g.conflicts.length) askClaudeToResolve(from, g.current, g.conflicts);
    else { els.input.value = 'Merge đã giải hết conflict. Kiểm tra build rồi hoàn tất bằng `git commit --no-edit`.'; autosize(); send(); }
  };
  acts.append(abort, ask);
  bn.append(acts);
}
function showBranchError(msg) { const e = $('branch-error'); e.textContent = msg; e.hidden = false; }
$('branch-btn').onclick = async () => { await refreshGit(); togglePop($('branch-btn'), $('branch-menu'), renderBranchMenu); };
$('new-branch-form').onsubmit = (e) => {
  e.preventDefault();
  const name = $('new-branch').value.trim();
  if (name) doSwitch(name, true).then(() => { $('new-branch').value = ''; });
};
serverEvents.addEventListener('git', (e) => showGit(JSON.parse(e.data)));
setInterval(refreshGit, 15000);

// ---------- chọn cuộc trò chuyện
async function loadSessions() {
  try { sessionsCache = (await fetch('/api/sessions').then((r) => r.json())).sessions || []; } catch { sessionsCache = []; }
  return sessionsCache;
}
function popRow(cls = 'pop-item') {
  const d = mk('div', cls);
  d.tabIndex = 0;
  d.setAttribute('role', 'button');
  d.addEventListener('keydown', (e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); d.click(); } });
  return d;
}
function sessionActions(x) {
  const acts = mk('div', 'acts');
  const ren = mk('button', 'act');
  ren.type = 'button';
  ren.title = 'Đổi tên';
  ren.innerHTML = '<svg class="ic"><use href="#i-pencil"/></svg>';
  ren.onclick = async (e) => {
    e.stopPropagation();
    const name = prompt('Tên mới cho cuộc trò chuyện:', (x.title || x.first || '').split('\n')[0].slice(0, 120));
    if (name == null || !name.trim()) return;
    const r = await fetch('/api/session/rename', {
      method: 'POST', headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ session: x.id, title: name.trim() }),
    }).then((v) => v.json());
    if (!r.ok) { thread.error(r.error || 'Không đổi tên được.'); return; }
    await loadSessions();
    if (x.id === currentSession) setSession(x.id, r.title);
    renderSessionMenu();
  };
  const del = mk('button', 'act danger');
  del.type = 'button';
  del.title = 'Xoá (đổi tên file, có thể khôi phục)';
  del.innerHTML = '<svg class="ic"><use href="#i-trash"/></svg>';
  del.onclick = async (e) => {
    e.stopPropagation();
    const label = (x.title || x.first || x.id).split('\n')[0];
    if (!confirm(`Xoá cuộc trò chuyện "${label}"?\nFile session được đổi tên chứ không xoá hẳn, có thể khôi phục lại.`)) return;
    const r = await fetch('/api/session/delete', {
      method: 'POST', headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ session: x.id }),
    }).then((v) => v.json());
    if (!r.ok) { thread.error(r.error || 'Không xoá được.'); return; }
    if (x.id === currentSession) { setSession(''); loadHistory(); }
    await loadSessions();
    renderSessionMenu();
  };
  acts.append(ren, del);
  return acts;
}
function renderSessionMenu() {
  const q = $('session-search').value.trim().toLowerCase();
  const list = $('session-list');
  list.innerHTML = '';
  const newItem = popRow('pop-item' + (!currentSession ? ' current' : ''));
  newItem.append(icon('i-plus'));
  const nm = mk('div', 'main');
  nm.append(mk('div', 'name', 'Cuộc trò chuyện mới'));
  newItem.append(nm);
  newItem.onclick = () => pickSession('');
  if (!q) list.append(newItem);
  if (/^[0-9a-f-]{36}$/i.test(q) && !sessionsCache.some((x) => x.id === q)) {
    const it = popRow();
    it.append(icon('i-chat'));
    const m = mk('div', 'main');
    m.append(mk('div', 'name', `Mở session ${q.slice(0, 8)}…`), mk('div', 'sub', q));
    it.append(m);
    it.onclick = () => pickSession(q);
    list.append(it);
  }
  const items = sessionsCache.filter((x) => !q || [x.title, x.first, x.last, x.id, x.branch].join(' ').toLowerCase().includes(q));
  if (!items.length && q) list.append(mk('div', 'pop-empty', 'Không có cuộc trò chuyện khớp.'));
  for (const x of items) {
    const it = popRow('pop-item' + (x.id === currentSession ? ' current' : ''));
    it.append(x.id === currentSession ? icon('i-check') : icon('i-chat'));
    const main = mk('div', 'main');
    const row = mk('div', 'row');
    row.append(mk('span', 'name', x.title || x.first.split('\n')[0] || x.id));
    if (x.agent === 'omp') row.append(mk('span', 'tag', 'omp'));
    if (x.branch) row.append(mk('span', 'tag', x.branch));
    row.append(mk('span', 'when', ago(x.updated)));
    main.append(row);
    const sn = mk('div', 'snippet');
    const last = x.last && x.last !== x.first ? x.last : '';
    if (x.title && x.first) { sn.append(mk('span', 'lbl', 'Mở đầu: '), document.createTextNode(x.first.split('\n')[0])); }
    if (last) { if (sn.childNodes.length) sn.append(document.createElement('br')); sn.append(mk('span', 'lbl', 'Gần nhất: '), document.createTextNode(last.split('\n')[0])); }
    if (sn.childNodes.length) main.append(sn);
    it.append(main, sessionActions(x));
    it.title = x.id;
    it.onclick = () => pickSession(x.id, x.agent);
    list.append(it);
  }
}
function pickSession(id, agent) {
  closePop();
  if (running) { thread.error(`${agentLabel()} đang chạy, chờ xong rồi hãy đổi cuộc trò chuyện.`); return; }
  if (agent && agent !== currentAgent) { currentAgent = agent; localStorage.setItem(AGENT_KEY, agent); syncAgentSelect(); applyAgentModel(); }
  setSession(id);
  loadHistory();
}
function syncAgentSelect() {
  const sel = $('agent-select');
  if (sel) sel.value = currentAgent;
  if (els.input) els.input.placeholder = `Nhắn cho ${agentLabel()}…`;
}
function switchAgent(agent) {
  if (running || !agent || agent === currentAgent) { syncAgentSelect(); return; }
  currentAgent = agent;
  localStorage.setItem(AGENT_KEY, agent);
  syncAgentSelect();
  applyAgentModel();
  setSession(localStorage.getItem(`${SESSION_KEY}.${agent}`) || '');
  loadHistory();
}
// ---------- chọn model cho lượt tiếp theo
const MODEL_KEY = 'studio.model';
let currentModel = '';
let modelList = null;
let modelAgent = '';
const modelFor = (agent) => localStorage.getItem(`${MODEL_KEY}.${agent}`) || '';
function modelLabel(value) {
  if (!value) return 'Model mặc định';
  const hit = (modelList || []).find((m) => m.value === value);
  return hit ? hit.label : String(value).split('/').pop();
}
function updateModelChip() {
  $('model-label').textContent = modelLabel(currentModel);
  $('model-btn').title = currentModel
    ? `Model ${currentModel} — áp dụng cho lượt tiếp theo`
    : 'Model mặc định của agent (bấm để chọn)';
}
function applyAgentModel() {
  currentModel = modelFor(currentAgent);
  modelList = null;
  modelAgent = '';
  updateModelChip();
}
async function loadModels(agent) {
  modelAgent = agent;
  modelList = null;
  try { modelList = (await fetch(`/api/models?agent=${agent}`).then((r) => r.json())).models || []; } catch { modelList = []; }
}
function pickModel(value) {
  currentModel = value;
  if (value) localStorage.setItem(`${MODEL_KEY}.${currentAgent}`, value);
  else localStorage.removeItem(`${MODEL_KEY}.${currentAgent}`);
  updateModelChip();
  closePop();
}
function renderModelMenu() {
  const q = $('model-search').value.trim().toLowerCase();
  const list = $('model-list');
  list.replaceChildren();
  const def = mk('button', 'pop-item' + (currentModel ? '' : ' current'));
  def.append(icon('i-check'));
  const dmain = mk('div', 'main');
  dmain.append(mk('div', 'name', 'Model mặc định'), mk('div', 'sub', currentAgent === 'omp' ? 'Theo cấu hình omp' : 'Theo cấu hình Claude Code'));
  def.append(dmain);
  def.onclick = () => pickModel('');
  if (!q) list.append(def);
  if (!modelList) { list.append(mk('div', 'pop-empty', 'Đang tải danh sách model…')); return; }
  const items = modelList.filter((m) => !q || `${m.label} ${m.value}`.toLowerCase().includes(q));
  if (!items.length) { list.append(mk('div', 'pop-empty', 'Không có model khớp.')); return; }
  for (const m of items.slice(0, 100)) {
    const it = mk('button', 'pop-item' + (m.value === currentModel ? ' current' : ''));
    it.append(icon(m.value === currentModel ? 'i-check' : 'i-model'));
    const main = mk('div', 'main');
    main.append(mk('div', 'name', m.label), mk('div', 'sub', m.value));
    it.append(main);
    it.onclick = () => pickModel(m.value);
    list.append(it);
  }
  if (items.length > 100) list.append(mk('div', 'pop-empty', `… và ${items.length - 100} model nữa, gõ để lọc`));
}
$('model-btn').onclick = () => {
  togglePop($('model-btn'), $('model-menu'), async () => {
    $('model-search').value = '';
    renderModelMenu();
    if (!modelList || modelAgent !== currentAgent) {
      await loadModels(currentAgent);
      if (openPop?.menu === $('model-menu')) renderModelMenu();
    }
    $('model-search').focus();
  });
};
$('model-search').addEventListener('input', renderModelMenu);
$('model-search').addEventListener('keydown', (e) => {
  if (e.key === 'Enter') $('model-list').querySelector('.pop-item')?.click();
});

$('session-btn').onclick = () => togglePop($('session-btn'), $('session-menu'), async () => {
  $('session-search').value = '';
  renderSessionMenu();
  $('session-search').focus();
  await loadSessions();
  renderSessionMenu();
});
$('session-search').addEventListener('input', renderSessionMenu);
$('session-search').addEventListener('keydown', (e) => {
  if (e.key === 'Enter') { const first = $('session-list').querySelector('.pop-item'); first?.click(); }
});

// ================================================================ khởi động
const cfg = await fetch('/api/config').then((r) => r.json());
const params = new URLSearchParams(location.search);
const agentSel = $('agent-select');
for (const a of cfg.agents || ['claude']) {
  const o = document.createElement('option');
  o.value = a;
  o.textContent = a === 'omp' ? 'omp' : 'Claude';
  agentSel.append(o);
}
agentSel.onchange = () => switchAgent(agentSel.value);
const saved = localStorage.getItem(AGENT_KEY) || cfg.defaultAgent || 'claude';
currentAgent = (cfg.agents || ['claude']).includes(saved) ? saved : 'claude';
const initial = params.get('session') || localStorage.getItem(`${SESSION_KEY}.${currentAgent}`) || cfg.defaultSession || '';
await loadSessions();
const known = initial && sessionsCache.find((x) => x.id === initial);
if (known && known.agent) currentAgent = known.agent;
applyAgentModel();
syncAgentSelect();
setSession(initial);
loadHistory();
refreshGit();
autosize();
