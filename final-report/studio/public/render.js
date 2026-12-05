// Vẽ luồng hội thoại theo kiểu Claude: văn bản markdown, dòng công cụ mở rộng được,
// thẻ kế hoạch, mốc chương. Dùng chung cho lịch sử và luồng trực tiếp.
import { marked } from '/vendor/marked.js';

const esc = (s) => String(s ?? '').replace(/[&<>"]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]));

marked.use({
  gfm: true,
  breaks: false,
  renderer: {
    html({ text }) { return esc(text); }, // không chạy HTML thô từ nội dung
    link({ href, text }) {
      const safe = /^(https?:|mailto:|#|\/)/i.test(href || '') ? href : '#';
      return `<a href="${esc(safe)}" target="_blank" rel="noreferrer">${text}</a>`;
    },
  },
});
export const md = (s) => marked.parse(String(s || ''));

const short = (p) => String(p || '').replace(/^.*?\/WebStorm\/hybridgrid\//, '').replace(/^final-report\//, '');
const el = (tag, cls, text) => { const e = document.createElement(tag); if (cls) e.className = cls; if (text != null) e.textContent = text; return e; };

const HIDDEN_TOOLS = new Set(['mcp__ccd_turn__update_plan', 'TodoWrite', 'mcp__ccd_session__mark_chapter']);

// Nhãn hiển thị cho một lời gọi công cụ: [động từ, đối tượng]
function toolTitle(name, input = {}) {
  const n = name.replace(/^mcp__[^_]+(?:_[^_]+)*?__/, '');
  switch (name) {
    case 'Read': return ['Đọc', short(input.file_path) + (input.offset ? ` · từ dòng ${input.offset}` : '')];
    case 'Edit': return ['Sửa', short(input.file_path)];
    case 'MultiEdit': return ['Sửa', short(input.file_path)];
    case 'Write': return ['Ghi', short(input.file_path)];
    case 'NotebookEdit': return ['Sửa notebook', short(input.notebook_path)];
    case 'Bash': return [input.description || 'Chạy lệnh', input.description ? '' : input.command];
    case 'Grep': return ['Tìm', `"${input.pattern}"${input.path ? ' trong ' + short(input.path) : ''}`];
    case 'Glob': return ['Tìm file', input.pattern];
    case 'Skill': return ['Dùng skill', input.skill];
    case 'Agent': case 'Task': return ['Giao subagent', input.description || ''];
    case 'WebSearch': return ['Tìm web', input.query];
    case 'WebFetch': return ['Đọc trang', input.url];
    case 'AskUserQuestion': return ['Hỏi', (input.questions || []).map((q) => q.question).join(' · ')];
    case 'ToolSearch': return ['Nạp công cụ', input.query];
  }
  if (name.startsWith('mcp__Claude_Browser__')) {
    const a = input.action ? ` ${input.action}` : '';
    if (n === 'navigate') return ['Trình duyệt', `mở ${input.url}`];
    if (n === 'browser_batch') return ['Trình duyệt', `${(input.actions || []).length} thao tác`];
    if (n === 'javascript_tool') return ['Trình duyệt', 'chạy JavaScript'];
    return ['Trình duyệt', `${n}${a}`];
  }
  return [n.replace(/_/g, ' '), ''];
}

function diffBlock(oldS, newS) {
  const pre = el('pre', 'diff');
  for (const l of String(oldS || '').split('\n')) pre.append(el('div', 'del', '- ' + l));
  for (const l of String(newS || '').split('\n')) pre.append(el('div', 'add', '+ ' + l));
  return pre;
}

function toolDetail(name, input = {}) {
  const box = el('div', 'tool-detail');
  if (name === 'Bash') box.append(el('pre', 'cmd', '$ ' + (input.command || '')));
  else if (name === 'Edit') box.append(diffBlock(input.old_string, input.new_string));
  else if (name === 'MultiEdit') (input.edits || []).forEach((e) => box.append(diffBlock(e.old_string, e.new_string)));
  else if (name === 'Write') box.append(el('pre', 'code', input.content || ''));
  else if (!['Read', 'Glob'].includes(name)) {
    const json = JSON.stringify(input, null, 2);
    if (json && json !== '{}') box.append(el('pre', 'code', json));
  }
  return box;
}

const PLAN_LABEL = { completed: '✓', in_progress: '', pending: '' };

export class Thread {
  constructor(root, scroller) {
    this.root = root;
    this.scroller = scroller;
    this.tools = new Map();
    this.plan = null; // { items, card }
    this.cur = null;
    this.curText = '';
    root.addEventListener('click', (e) => {
      const img = e.target.closest('img');
      if (!img || !root.contains(img)) return;
      const box = el('div', 'lightbox');
      const big = el('img');
      big.src = img.src;
      box.append(big);
      box.onclick = () => box.remove();
      document.body.append(box);
    });
  }

  reset() {
    this.draft = null; this.root.innerHTML = ''; this.tools.clear(); this.plan = null; this.cur = null; this.curText = ''; this.think = null; this.spark = null; }

  nearBottom() { const m = this.scroller; return m.scrollHeight - m.scrollTop - m.clientHeight < 160; }
  scroll(force = false) { if (force || this.nearBottom()) this.scroller.scrollTop = this.scroller.scrollHeight; }
  append(node) { if (this.spark && this.spark.parentNode) this.root.insertBefore(node, this.spark); else this.root.append(node); this.scroll(); return node; }

  system(text) { return this.append(el('div', 'msg system', text)); }
  error(text) { return this.append(el('div', 'msg error', text)); }
  divider(text) { const d = el('div', 'divider'); d.append(el('span', null, text)); return this.append(d); }

  // Thẻ bối cảnh ở đầu hội thoại: tin nhắn đầu tiên luôn nói rõ hội thoại này để làm gì.
  context(info) {
    const box = el('div', 'ctx-card');
    const head = el('div', 'ctx-head');
    head.append(el('span', 'ctx-label', 'Bối cảnh hội thoại'), el('span', 'ctx-purpose', info.purpose || '—'));
    box.append(head);
    if (info.text) {
      const det = el('details', 'ctx-more');
      det.append(el('summary', null, 'Claude được báo gì'));
      det.append(el('pre', null, info.text.split('\n').filter((l) => l.startsWith('- ')).join('\n')));
      box.append(det);
    }
    return this.append(box);
  }
  contextDraft(suggestions = []) {
    const box = el('div', 'ctx-card draft');
    box.append(el('div', 'ctx-label', 'Hội thoại mới · hội thoại này để làm gì?'));
    const input = el('input', 'ctx-input');
    input.placeholder = 'Ví dụ: viết mục 2.3 về lập lịch P2C (để trống thì lấy theo tin nhắn đầu)';
    input.maxLength = 300;
    input.onkeydown = (e) => { if (e.key === 'Enter' && !e.isComposing) { e.preventDefault(); document.getElementById('input')?.focus(); } };
    const chips = el('div', 'ctx-chips');
    for (const sug of suggestions) {
      const b = el('button', 'ctx-chip', sug);
      b.type = 'button';
      b.onclick = () => { input.value = sug; input.focus(); };
      chips.append(b);
    }
    box.append(input, chips);
    box.append(el('div', 'ctx-note', 'Studio gắn mục đích này cùng tên đề tài, nhánh git và thư mục nguồn vào tin nhắn đầu, để mở lại hội thoại ở đâu cũng biết bối cảnh.'));
    this.draft = { box, input };
    return this.append(box);
  }
  /** Lấy mục đích từ thẻ nháp rồi biến nó thành thẻ bối cảnh cố định. */
  takeDraftPurpose(fallback) {
    if (!this.draft) return '';
    const purpose = this.draft.input.value.trim();
    const shown = purpose || fallback;
    const box = this.draft.box;
    box.className = 'ctx-card';
    box.replaceChildren();
    const head = el('div', 'ctx-head');
    head.append(el('span', 'ctx-label', 'Bối cảnh hội thoại'), el('span', 'ctx-purpose', shown));
    box.append(head);
    this.draft = null;
    return purpose;
  }

  user(text, attachments = [], images = []) {
    this.planFinish(); // lượt trước đã xong
    const div = el('div', 'msg user');
    if (text) div.innerHTML = md(text);
    if (images.length) {
      const wrap = el('div', 'user-images');
      for (const u of images) { const img = el('img'); img.src = u; img.loading = 'lazy'; wrap.append(img); }
      div.append(wrap);
    }
    for (const a of attachments) {
      if (a.kind === 'file') {
        const fc = el(a.url ? 'a' : 'div', 'file-card');
        if (a.url) { fc.href = a.url; fc.target = '_blank'; fc.rel = 'noreferrer'; }
        const ic = el('span', 'file-ic', '');
        ic.innerHTML = '<svg class="ic"><use href="#i-file"/></svg>';
        fc.append(ic, el('span', null, a.name));
        div.append(fc);
        continue;
      }
      const card = el('div', 'quote-card');
      card.append(el('div', 'where', a.where));
      if (a.text) card.append(el('div', 'body', a.text));
      if (a.url) { const img = el('img'); img.src = a.url; img.loading = 'lazy'; card.append(img); }
      div.append(card);
    }
    this.endText();
    this.append(div);
    this.scroll(true);
    return div;
  }

  // ----- văn bản trợ lý (đầy đủ hoặc theo luồng)
  assistant(text) { this.endText(); const d = el('div', 'msg assistant md'); d.innerHTML = md(text); return this.append(d); }
  textStart() { this.endText(); this.cur = this.append(el('div', 'msg assistant md')); this.curText = ''; }
  textDelta(t) {
    if (!this.cur) this.textStart();
    this.curText += t;
    this.cur.innerHTML = md(this.curText);
    this.scroll();
  }
  endText() { this.cur = null; this.curText = ''; }

  // Suy nghĩ: có nội dung thì mở được; bản bị ẩn (chỉ có chữ ký) thì chỉ hiện "Đã suy nghĩ" như Claude.
  thinking(text) {
    this.endText();
    const d = el('details', 'thinking' + (text && text.trim() ? '' : ' empty'));
    const sum = el('summary');
    sum.append(el('span', 'sp', '✻'), el('span', null, 'Đã suy nghĩ'));
    d.append(sum);
    if (text && text.trim()) { const b = el('div', 'md'); b.innerHTML = md(text); d.append(b); }
    else sum.addEventListener('click', (e) => e.preventDefault());
    return this.append(d);
  }
  thinkingStart() {
    this.endText();
    const d = el('details', 'thinking live empty');
    const sum = el('summary');
    sum.append(el('span', 'sp', '✻'), el('span', 'lbl', 'Đang suy nghĩ…'));
    sum.addEventListener('click', (e) => { if (d.classList.contains('empty')) e.preventDefault(); });
    d.append(sum);
    this.think = { d, text: '', body: null };
    if (this.spark) { this.spark.remove(); this.spark = null; }
    return this.append(d);
  }
  thinkingDelta(t) {
    if (!this.think) this.thinkingStart();
    const th = this.think;
    th.text += t;
    if (!th.body) { th.body = el('div', 'md'); th.d.append(th.body); th.d.classList.remove('empty'); }
    th.body.innerHTML = md(th.text);
  }
  thinkingEnd() {
    if (!this.think) return;
    this.think.d.classList.remove('live');
    this.think.d.querySelector('.lbl').textContent = 'Đã suy nghĩ';
    this.think = null;
    if (this.busy) this.setBusy(true);
  }

  // ----- công cụ
  tool(id, name, input = {}) {
    if (this.tools.has(id)) return this.tools.get(id);
    this.endText();
    if (name === 'mcp__ccd_turn__update_plan') { this.planUpdate(input); this.tools.set(id, null); return null; }
    if (name === 'TodoWrite') { this.planSet((input.todos || []).map((t) => ({ content: t.content, status: t.status }))); this.tools.set(id, null); return null; }
    if (name === 'mcp__ccd_session__mark_chapter') { this.divider(input.title || ''); this.tools.set(id, null); return null; }
    const [verb, target] = toolTitle(name, input);
    const row = el('details', 'tool');
    const sum = el('summary');
    sum.append(el('span', 'dot'), el('span', 'verb', verb));
    if (target) sum.append(el('span', 'target', target));
    row.append(sum);
    const detail = toolDetail(name, input);
    row.append(detail);
    row._detail = detail;
    this.tools.set(id, row);
    return this.append(row);
  }

  toolResult(id, text, isError, images = []) {
    const row = this.tools.get(id);
    if (!row) { if (isError && !this.tools.has(id)) this.error(text); return; }
    if (images.length) {
      const prev = el('div', 'tool-preview');
      for (const u of images) { const img = el('img'); img.src = u; img.loading = 'lazy'; prev.append(img); }
      row.after(prev);
    }
    row.classList.add(isError ? 'err' : 'done');
    const t = String(text || '').trim();
    if (t && !/has been (updated|created) successfully/.test(t)) {
      const out = el('pre', 'out' + (isError ? ' err' : ''), t.length > 6000 ? t.slice(0, 6000) + '\n…' : t);
      row._detail.append(out);
    }
    if (isError) row.querySelector('summary').append(el('span', 'badge', 'lỗi'));
  }

  // ----- xin quyền
  permission(info, decide) {
    this.endText();
    const card = el('div', 'perm');
    const [verb, target] = toolTitle(info.tool_name, info.input || {});
    const isBash = String(info.tool_name).toLowerCase() === 'bash';
    const head = el('div', 'perm-head');
    head.append(el('span', 'perm-icon', '⚠'), el('span', null, `${info.agent === 'omp' ? 'omp' : 'Claude'} muốn dùng ${isBash ? 'lệnh shell' : String(info.tool_name).replace(/^mcp__[^_]+(?:_[^_]+)*?__/, '')}`));
    card.append(head);
    const desc = info.description || [verb, target].filter(Boolean).join(' ');
    if (desc) card.append(el('div', 'perm-desc', desc));
    if (info.input && Object.keys(info.input).length) card.append(toolDetail(info.tool_name, info.input));
    const row = el('div', 'perm-actions');
    const deny = el('button', 'perm-deny', 'Từ chối');
    const always = el('button', 'perm-always', info.tool_name === 'Bash' ? 'Luôn cho phép lệnh này' : 'Luôn cho phép công cụ này');
    const allow = el('button', 'perm-allow', 'Cho phép');
    row.append(deny, always, allow);
    card.append(row);
    const done = (behavior, alwaysFlag) => {
      row.querySelectorAll('button').forEach((b) => { b.disabled = true; });
      decide(behavior, alwaysFlag);
    };
    allow.onclick = () => done('allow', false);
    always.onclick = () => done('allow', true);
    deny.onclick = () => done('deny', false);
    this.perms ??= new Map();
    this.perms.set(info.id, card);
    this.append(card);
    this.scroll(true);
    allow.focus();
    return card;
  }
  permissionResolved(id, behavior, always) {
    const card = this.perms?.get(id);
    if (!card) return;
    card.classList.add('resolved', behavior);
    const actions = card.querySelector('.perm-actions');
    actions.replaceChildren(el('span', 'perm-result', behavior === 'allow' ? (always ? '✓ Đã cho phép (luôn cho phép trong lúc Studio chạy)' : '✓ Đã cho phép') : '✕ Đã từ chối'));
    card.querySelector('.tool-detail')?.remove();
  }

  // ----- kế hoạch
  planSet(items) {
    const card = el('div', 'plan');
    this.plan = { items: items.map((i) => ({ content: i.content, status: i.status || 'pending' })), card };
    this.renderPlan();
    this.append(card);
  }
  planUpdate(input) {
    if (Array.isArray(input.items)) { this.planSet(input.items); return; }
    if (!this.plan) return;
    const items = this.plan.items;
    if (input.advance) {
      const i = items.findIndex((x) => x.status === 'in_progress');
      if (i >= 0) items[i].status = 'completed';
      const j = items.findIndex((x, k) => k > i && x.status === 'pending');
      if (j >= 0) items[j].status = 'in_progress';
    }
    for (const n of input.done || []) if (items[n - 1]) items[n - 1].status = 'completed';
    if (input.start && items[input.start - 1]) {
      items.forEach((x) => { if (x.status === 'in_progress') x.status = 'completed'; });
      items[input.start - 1].status = 'in_progress';
    }
    this.renderPlan();
  }
  planFinish() {
    if (!this.plan) return;
    this.plan.items.forEach((x) => { if (x.status === 'in_progress') x.status = 'completed'; });
    this.renderPlan();
  }
  renderPlan() {
    const { items, card } = this.plan;
    card.innerHTML = '';
    const done = items.filter((x) => x.status === 'completed').length;
    const head = el('div', 'plan-head');
    head.append(el('span', null, 'Kế hoạch'), el('span', 'plan-count', `${done}/${items.length}`));
    card.append(head);
    const ul = el('ul');
    for (const it of items) {
      const li = el('li', it.status);
      li.append(el('span', 'box', PLAN_LABEL[it.status] || ''), el('span', 'txt', it.content));
      ul.append(li);
    }
    card.append(ul);
  }

  // ----- chỉ báo đang làm
  setBusy(on) {
    this.busy = on;
    if (on && this.think) return;
    if (on && !this.spark) { this.spark = el('div', 'spark', '✻'); this.root.append(this.spark); this.scroll(); }
    else if (on && this.spark && this.spark !== this.root.lastElementChild) this.root.append(this.spark);
    if (!on && this.spark) { this.spark.remove(); this.spark = null; }
  }

  meta(text) { return this.append(el('div', 'meta', text)); }

  // ----- lịch sử từ server
  replay(events) {
    for (const e of events) {
      if (e.kind === 'context') this.context(e);
      else if (e.kind === 'user') this.user(e.text, e.attachments || [], e.images || []);
      else if (e.kind === 'assistant') this.assistant(e.text);
      else if (e.kind === 'thinking') this.thinking(e.text);
      else if (e.kind === 'tool') this.tool(e.id, e.name, e.input);
      else if (e.kind === 'tool_result') this.toolResult(e.id, e.text, e.isError, e.images || []);
      else if (e.kind === 'divider') this.divider(e.text);
    }
    this.scroll(true);
  }
}
