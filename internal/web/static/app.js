(() => {
  'use strict';

  // Every POST carries this header; the server rejects writes without it.
  const CLIENT_HEADER = { 'X-LANShare-Client': '1' };
  const ACTIVE = new Set(['queued', 'awaiting_accept', 'handshaking', 'transferring', 'retrying', 'verifying']);
  const TERMINAL = new Set(['completed', 'failed', 'cancelled']);
  const PAIR_ORDER = { starting: 0, compare: 1, confirmed: 2, paired: 3, failed: 3 };
  const SVGNS = 'http://www.w3.org/2000/svg';

  const S = {
    node: null,
    conn: 'connecting',
    peers: [],
    offers: new Map(),
    transfers: new Map(),
    dismissed: new Set(),
    history: [],
    historySeen: -1,
    histDetail: null,
    files: new Map(),
    pullKeys: new Map(),
    openPeerId: null,
    txFocus: null,
    offerShown: null,
    offerHidden: new Set(),
    offerDone: new Map(),
    firstSnapshot: true,
    pendingSeq: 0,
    pushAborts: new Map(),
    batchTold: new Set(),
    shared: { status: 'loading', files: [] },
    trusted: [],
    pairing: null,
    phones: { invite: null, asking: null, phones: [] },
    ring: [],
    openBatches: new Set(),
  };

  const $ = (sel, root = document) => root.querySelector(sel);
  const app = $('#app');
  const stage = $('#stage');
  const calm = matchMedia('(prefers-reduced-motion: reduce)');
  const ghostBtn = $('#ghost-btn');
  const nameBox = $('#name-box');
  const nameEdit = $('#name-edit');
  const nameInput = $('#name-input');
  let nameEditing = false;
  let nameSaving = false;
  let nameSavedTimer = 0;
  let ghostPending = 0;

  // localStorage can be blocked; the page then just forgets.
  function store(key, value) {
    try {
      localStorage.setItem(key, value);
    } catch { /* blocked */ }
  }
  function recall(key) {
    try {
      return localStorage.getItem(key);
    } catch {
      return null;
    }
  }

  // ---------- Small helpers ----------

  function el(tag, attrs, ...kids) {
    const node = document.createElement(tag);
    if (attrs) {
      for (const [k, v] of Object.entries(attrs)) {
        if (v == null || v === false) continue;
        if (k === 'class') node.className = v;
        else if (k === 'text') node.textContent = v;
        else if (k === 'style') node.style.cssText = v;
        else node.setAttribute(k, v === true ? '' : v);
      }
    }
    for (const kid of kids.flat()) {
      if (kid == null || kid === false) continue;
      node.append(kid instanceof Node ? kid : document.createTextNode(String(kid)));
    }
    return node;
  }

  function icon(name, cls = 'icon') {
    const svg = document.createElementNS(SVGNS, 'svg');
    svg.setAttribute('class', cls);
    svg.setAttribute('aria-hidden', 'true');
    const use = document.createElementNS(SVGNS, 'use');
    use.setAttribute('href', `#i-${name}`);
    svg.append(use);
    return svg;
  }

  function svgFrom(markup) {
    const t = document.createElement('template');
    t.innerHTML = markup.trim();
    return t.content.firstElementChild;
  }

  function esc(s) {
    return String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c]);
  }

  function fmtBytes(n) {
    n = Number(n) || 0;
    if (n < 1024) return `${n} B`;
    const units = ['KB', 'MB', 'GB', 'TB'];
    let v = n / 1024;
    let i = 0;
    while (v >= 1024 && i < units.length - 1) {
      v /= 1024;
      i += 1;
    }
    return `${v >= 100 ? Math.round(v) : v.toFixed(1).replace(/\.0$/, '')} ${units[i]}`;
  }

  function fmtSpeed(bps) {
    return bps > 0 ? `${fmtBytes(bps)}/s` : '';
  }

  function fmtEta(sec) {
    sec = Math.round(Number(sec) || 0);
    if (sec <= 0) return '';
    if (sec < 60) return `${sec} s`;
    if (sec < 3600) {
      const m = Math.floor(sec / 60);
      const s = sec % 60;
      return m < 10 && s ? `${m} min ${s} s` : `${m} min`;
    }
    const h = Math.floor(sec / 3600);
    return `${h} h ${Math.round((sec % 3600) / 60)} min`;
  }

  function toMs(t) {
    if (t == null || t === '') return 0;
    if (typeof t === 'number') return t < 1e12 ? t * 1000 : t;
    const ms = Date.parse(t);
    return Number.isNaN(ms) || ms < 0 ? 0 : ms;
  }

  function fmtWhen(t) {
    const ms = toMs(t);
    if (!ms) return '';
    const d = new Date(ms);
    const now = new Date();
    const time = d.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });
    if (d.toDateString() === now.toDateString()) return time;
    const y = new Date(now);
    y.setDate(now.getDate() - 1);
    if (d.toDateString() === y.toDateString()) return `Yesterday ${time}`;
    return `${d.toLocaleDateString([], { month: 'short', day: 'numeric' })}, ${time}`;
  }

  function shortHash(h) {
    return h ? `${h.slice(0, 8)}…${h.slice(-6)}` : '';
  }

  function pct(done, total) {
    if (!total) return 0;
    return Math.max(0, Math.min(1, done / total));
  }

  function peerAddr(p) {
    if (!p) return '';
    const ip = String(p.ip || '');
    return ip.includes(':') && !ip.startsWith('[') ? `[${ip}]:${p.port}` : `${ip}:${p.port}`;
  }

  function sentence(s) {
    s = String(s || '').trim();
    return s ? s[0].toUpperCase() + s.slice(1) : s;
  }

  // ---------- API ----------

  async function apiGet(url) {
    const res = await fetch(url, { headers: { Accept: 'application/json' } });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
    return data;
  }

  async function apiPostJSON(url, body, method = 'POST') {
    const res = await fetch(url, {
      method,
      headers: { 'Content-Type': 'application/json', ...CLIENT_HEADER },
      body: body ? JSON.stringify(body) : '{}',
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw Object.assign(new Error(data.error || `HTTP ${res.status}`), { code: data.code || '' });
    return data;
  }

  async function apiPostForm(url, form, signal) {
    const res = await fetch(url, { method: 'POST', headers: { ...CLIENT_HEADER }, body: form, signal });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
    return data;
  }

  // ---------- Illustrations ----------

  function deviceSVG(cls = 'dev') {
    return svgFrom(`<svg class="${cls}" viewBox="0 0 120 82" aria-hidden="true">
      <rect class="d-shell" x="15" y="5" width="90" height="61" rx="7"/>
      <rect class="d-glass" x="21" y="11" width="78" height="49" rx="2.5"/>
      <circle class="d-cam" cx="60" cy="8" r="1.2"/>
      <path class="d-base" d="M3 66h114v3.2a6.8 6.8 0 0 1-6.8 6.8H9.8A6.8 6.8 0 0 1 3 69.2z"/>
      <path class="d-notch" d="M49 66h22v1.6a2.4 2.4 0 0 1-2.4 2.4H51.4A2.4 2.4 0 0 1 49 67.6z"/>
    </svg>`);
  }

  function phoneSVG() {
    return svgFrom(`<svg class="dev" viewBox="0 0 120 82" aria-hidden="true">
      <rect class="d-shell" x="39" y="2" width="42" height="76" rx="9"/>
      <rect class="d-glass" x="43" y="6" width="34" height="68" rx="5.5"/>
      <rect class="d-notch" x="54" y="9" width="12" height="3" rx="1.5"/>
    </svg>`);
  }

  const isPhone = (id) => String(id || '').startsWith('phone-');

  // Puts the right drawing in a slot, and leaves it alone when it is there already.
  function setArt(slot, phone) {
    const kind = phone ? 'phone' : 'computer';
    if (slot.dataset.kind === kind) return;
    slot.dataset.kind = kind;
    slot.replaceChildren(phone ? phoneSVG() : deviceSVG());
  }

  // The documents: glossy 64 x 80 cards with a cut corner. Gradients, clips and the card outline live in index.html.
  const DOC_INK = {
    teal: { edge: '#2f8f7c', shade: '#0d4a40' },
    blue: { edge: '#4a68bd', shade: '#1b2f6b' },
    violet: { edge: '#7950b4', shade: '#3d2168' },
  };

  const DOC_FACE = {
    // A page of writing with a small chart.
    text: `<g fill="none" stroke="#fff" stroke-linecap="round">
        <path d="M11 17h17" stroke-width="4.200"/>
        <path d="M11 29h38M11 37h42M11 45h30" stroke-width="2.600" stroke-opacity=".85"/>
      </g>
      <path d="M11 68v-7a1.500 1.500 0 0 1 1.500-1.500h3a1.500 1.500 0 0 1 1.500 1.500v7zM20.500 68V56.500a1.500 1.500 0 0 1 1.500-1.500h3a1.500 1.500 0 0 1 1.500 1.500V68zM30 68v-5a1.500 1.500 0 0 1 1.500-1.500h3A1.500 1.500 0 0 1 36 63v5z" fill="#fff" fill-opacity=".8"/>`,
    // A photo: low sun, a snow peak, pines, and the lake that mirrors them.
    photo: `<g clip-path="url(#c-shot)">
        <path fill="url(#g-sky)" d="M5 5h54v44H5z"/>
        <circle cx="19" cy="24" r="9" fill="#fff" opacity=".22"/><circle cx="19" cy="24" r="5.200" fill="#fff6df"/>
        <path d="M30 14.500c1.500-1.900 4.300-1.700 5.200.2 1.900-.6 3.600.5 3.700 2.100H28.300c0-1.200.7-2 1.700-2.300z" fill="#fff" opacity=".75"/>
        <path d="M5 45l9-9 6 5 17-19.500L52 38l7-5v16H5z" fill="url(#g-peak)"/>
        <path d="M37 21.500l-7.400 8.500 3.600-.8 2.300 2.900 2.600-3.500 3.500 2.300.6-3z" fill="#fff"/>
        <path d="M37 21.500l5.200 6.400L52 38l7-5v16H40l-4-14z" fill="#33508f" opacity=".28"/>
        <path d="M5 46c8-5 15-3.500 21-1.200S44 43 59 40v10H5z" fill="url(#g-hill)"/>
        <path d="M46.500 44l2.700-7 2.700 7zM51.500 43.500l3.200-8.500 3.200 8.500zM9 45.500l2.200-5.500 2.200 5.500z" fill="#174a4a"/>
        <path fill="url(#g-lake)" d="M5 48.500h54V66H5z"/>
        <path d="M23 48.500h27L38.500 60z" fill="#2f4f96" opacity=".22"/>
        <path d="M14 52h10M16.500 55h5.500M15 58.200h9" stroke="#fff3dc" stroke-width="1.300" stroke-linecap="round" opacity=".85"/>
        <path d="M36 54.500h14M30 61h12" stroke="#fff" stroke-width=".9" stroke-linecap="round" opacity=".4"/>
      </g>
      <path d="M10 5h33.200a4 4 0 0 1 2.800 1.200L57.800 18a4 4 0 0 1 1.200 2.800V60a5 5 0 0 1-5 5H10a5 5 0 0 1-5-5V10a5 5 0 0 1 5-5z" fill="none" stroke="#24408a" stroke-opacity=".28" stroke-width=".8"/>
      <path d="M9 72.500h20" stroke="#fff" stroke-width="2.600" stroke-linecap="round" opacity=".9"/>`,
    // A recording, a third of the way through.
    audio: `<g fill="none" stroke="#fff" stroke-width="3" stroke-linecap="round">
        <path d="M10.500 40v4M16.600 34v16M22.700 28v28" />
        <path d="M28.800 36v12M34.900 25v34M41 31v22M47.100 36.500v11M53.200 40v4" stroke-opacity=".62"/>
      </g>
      <circle cx="47" cy="65.500" r="8" fill="#fff"/><path d="M44.700 62v7l5.700-3.500z" fill="#7d53bb" stroke="#7d53bb" stroke-width="1" stroke-linejoin="round"/>
      <path d="M11 66h15" stroke="#fff" stroke-width="2.600" stroke-linecap="round" stroke-opacity=".85"/>`,
  };

  function docBody(tone, face) {
    const ink = DOC_INK[tone];
    return `<use href="#a-doc" y="3.200" fill="${ink.edge}"/><use href="#a-doc" y="1.700" fill="${ink.edge}" opacity=".7"/>
      <use href="#a-doc" fill="url(#g-${tone})"/>
      ${DOC_FACE[face]}
      <g clip-path="url(#c-doc)">
        <path d="M0 0h52L14 80H0z" fill="url(#g-gloss)" opacity=".7"/>
        <path d="M45 1.500v12a7.500 7.500 0 0 0 7.500 7.500H66" fill="none" stroke="${ink.shade}" stroke-opacity=".28" stroke-width="3" filter="url(#f-blur-3)"/>
      </g>
      <path d="M46.500.8v10.700a6 6 0 0 0 6 6h10.700a7 7 0 0 0-1.250-2.850l-12.600-12.600A7 7 0 0 0 46.500.8z" fill="url(#g-${tone})"/>
      <path d="M46.500.8v10.700a6 6 0 0 0 6 6h10.700a7 7 0 0 0-1.250-2.850l-12.600-12.600A7 7 0 0 0 46.500.8z" fill="url(#g-flap)"/>
      <use href="#a-doc" fill="none" stroke="url(#g-rim)" stroke-width="2.400" clip-path="url(#c-doc)"/>`;
  }

  // One document as its own layer, so moving it is a transform on the compositor and never a repaint.
  function docSVG(tone, face) {
    return `<svg viewBox="-14 -10 92 112" aria-hidden="true">
      <use href="#a-doc" y="9" fill="${DOC_INK[tone].shade}" opacity=".34" filter="url(#f-blur-6)"/>
      <use href="#a-doc" y="4" fill="${DOC_INK[tone].shade}" opacity=".3" filter="url(#f-blur-3)"/>
      ${docBody(tone, face)}
    </svg>`;
  }

  // Same material: two of those documents in a folder with a thick, slightly translucent front.
  function folderSVG() {
    const back = 'M12 20a9 9 0 0 1 9-9h27.500a9 9 0 0 1 6.700 3l5.300 5.900a9 9 0 0 0 6.700 3H119a9 9 0 0 1 9 9V92a9 9 0 0 1-9 9H21a9 9 0 0 1-9-9z';
    const front = 'M6.500 52a8 8 0 0 1 8-8.700h111a8 8 0 0 1 8 8.700l-4.100 44.800a9 9 0 0 1-9 8.200H19.600a9 9 0 0 1-9-8.200z';
    return svgFrom(`<svg class="folder" viewBox="0 0 140 122" aria-hidden="true">
      <clipPath id="c-f-back"><path d="${back}"/></clipPath><clipPath id="c-f-front"><path d="${front}"/></clipPath>
      <ellipse cx="70" cy="108" rx="66" ry="12" fill="url(#g-ground)"/>
      <path d="${back}" transform="translate(0 2.500)" fill="#2f5aa6"/>
      <path d="${back}" fill="url(#g-folder-back)"/>
      <path d="${back}" fill="none" stroke="url(#g-rim)" stroke-width="2.400" clip-path="url(#c-f-back)"/>
      <g class="f-doc f-doc-l"><g transform="translate(23 8) rotate(-7 32 40) scale(.86)">${docBody('teal', 'text')}</g></g>
      <g class="f-doc f-doc-r"><g transform="translate(62 5) rotate(6 32 40) scale(.86)">${docBody('violet', 'audio')}</g></g>
      <path d="${front}" transform="translate(0 -3)" fill="#1b2f6b" opacity=".3" filter="url(#f-blur-3)"/>
      <path d="${front}" transform="translate(0 3)" fill="#3d68b8"/>
      <path d="${front}" fill="url(#g-folder-front)" fill-opacity=".94"/>
      <path d="M15 43.300h75L52 105H19.600a9 9 0 0 1-9-8.200L6.500 52a8 8 0 0 1 8-8.700z" fill="url(#g-gloss)" opacity=".7"/>
      <path d="${front}" fill="none" stroke="url(#g-rim)" stroke-width="3" clip-path="url(#c-f-front)"/>
      <path d="M52 92h36" stroke="#fff" stroke-width="3" stroke-linecap="round" opacity=".55"/>
    </svg>`);
  }

  function dropArt() {
    const doc = (cls, tone, face) => {
      const span = el('span', { class: `doc ${cls}` });
      span.append(svgFrom(docSVG(tone, face)));
      return span;
    };
    return el('span', { class: 'docs' },
      el('span', { class: 'docs-ground' }),
      doc('doc-l', 'teal', 'text'),
      doc('doc-r', 'violet', 'audio'),
      doc('doc-c', 'blue', 'photo'),
      // Where the incoming file will land; only there while something is held over the zone.
      svgFrom('<svg class="docs-slot" viewBox="-6 -6 76 92" aria-hidden="true"><use href="#a-doc" class="slot-face"/><path class="slot-plus" d="M32 30v20M22 40h20"/></svg>'));
  }

  const TYPE_COLORS = [
    [/^(pdf)$/, '#e5484d'],
    [/^(doc|docx|odt|rtf|pages)$/, '#3f73d9'],
    [/^(xls|xlsx|csv|ods|numbers)$/, '#24a148'],
    [/^(ppt|pptx|odp|key)$/, '#e8743b'],
    [/^(zip|rar|7z|tar|gz|tgz|bz2|xz)$/, '#d6951a'],
    [/^(iso|img|dmg|vmdk|vdi|qcow2|ova)$/, '#8a63d2'],
    [/^(png|jpg|jpeg|gif|webp|svg|heic|bmp|tif|tiff)$/, '#df5c97'],
    [/^(mp4|mov|mkv|avi|webm)$/, '#7357d8'],
    [/^(mp3|wav|flac|aac|ogg|m4a)$/, '#13a3a8'],
    [/^(js|ts|go|py|c|h|cpp|rs|java|json|html|css|sh)$/, '#2f8fd1'],
    [/^(exe|msi|apk|deb|rpm|bin)$/, '#56565c'],
  ];

  function extOf(name) {
    const m = /\.([a-z0-9]{1,6})$/i.exec(name || '');
    return m ? m[1].toLowerCase() : '';
  }

  function badgeSVG(name) {
    const ext = extOf(name);
    let color = '#8e8e95';
    for (const [re, c] of TYPE_COLORS) if (re.test(ext)) color = c;
    const label = (ext || 'file').slice(0, 4).toUpperCase();
    const w = Math.max(18, 6 + label.length * 4.6);
    return svgFrom(`<svg class="badge" viewBox="0 0 30 36" aria-hidden="true">
      <path class="b-page" d="M6 1.5h13.2L27 9.3V32a2.5 2.5 0 0 1-2.5 2.5H6A2.5 2.5 0 0 1 3.5 32V4A2.5 2.5 0 0 1 6 1.5z"/>
      <path class="b-fold" d="M19 1.5v5.6a2.2 2.2 0 0 0 2.2 2.2H27"/>
      <rect x="0" y="17" width="${w}" height="10" rx="2.6" fill="${color}"/>
      <text x="${w / 2}" y="24.4" text-anchor="middle" font-size="6.4" font-weight="700" fill="#fff" font-family="Inter, system-ui, sans-serif" letter-spacing=".2">${esc(label)}</text>
    </svg>`);
  }

  // One badge for a file, two overlapped for a batch.
  function badgeFor(j) {
    const names = j.names || [];
    if (names.length < 2) return badgeSVG(names[0] || j.file_name);
    return el('span', { class: 'badge-pile', 'aria-hidden': 'true' }, badgeSVG(names[1]), badgeSVG(names[0]));
  }

  // ---------- Batches: many files behind one approval, shown as one transfer ----------

  // The files of a batch go one after another, so between two of them nothing is active.
  const BATCH_GAP = 20000;
  const batchKey = (id) => `b:${id}`;

  function views() {
    const out = [];
    const groups = new Map();
    for (const j of S.transfers.values()) {
      if (!j.batch_id) out.push(j);
      else if (groups.has(j.batch_id)) groups.get(j.batch_id).push(j);
      else groups.set(j.batch_id, [j]);
    }
    for (const list of groups.values()) out.push(batchView(list));
    return out;
  }

  // Takes a transfer id or a batch key; a file of a batch answers with its batch.
  function viewOf(id) {
    const key = String(id || '');
    const batch = key.startsWith('b:') ? key.slice(2) : (S.transfers.get(key) || {}).batch_id;
    if (!batch) return S.transfers.get(key);
    const list = [...S.transfers.values()].filter((j) => j.batch_id === batch);
    return list.length ? batchView(list) : undefined;
  }

  let gapTimer = 0;
  function batchView(list) {
    list.sort((a, b) => (a.batch_index || 0) - (b.batch_index || 0));
    const head = list[0];
    const count = Number(head.batch_count) || list.length;
    const seen = (j) => j.seen_at || toMs(j.completed_at || j.updated_at || j.created_at);
    const last = list.reduce((a, b) => (seen(b) >= seen(a) ? b : a));
    const run = list.find((j) => ACTIVE.has(j.state));
    const ok = list.filter((j) => j.state === 'completed');
    const bad = list.find((j) => j.state === 'failed');
    const bytes = list.reduce((sum, j) => sum + (j.state === 'completed' ? Number(j.file_size) || 0 : Number(j.bytes_transferred) || 0), 0);
    let error = bad ? bad.error : '';
    let state;
    if (run) state = run.state === 'retrying' || (list.length === 1 && !bytes) ? run.state : 'transferring';
    else if (list.some((j) => j.state === 'cancelled')) state = 'cancelled';
    else if (list.length >= count) state = bad ? 'failed' : 'completed';
    else if (list.length === 1 && bad && !bytes) state = 'failed';
    else if (Date.now() - seen(last) > BATCH_GAP) {
      state = 'failed';
      error = error || 'The rest never arrived';
    } else {
      state = 'transferring';
      clearTimeout(gapTimer);
      gapTimer = setTimeout(renderTransfers, BATCH_GAP + 500);
    }
    const cur = run || last;
    const total = Number(head.batch_bytes) || 0;
    const speed = Number(cur.speed_bps) || 0;
    return {
      transfer_id: batchKey(head.batch_id),
      batch_id: head.batch_id,
      members: list,
      names: list.map((j) => j.file_name),
      count,
      ok: ok.length,
      index: cur.batch_index || 1,
      direction: head.direction,
      kind: head.kind,
      peer_id: head.peer_id,
      peer_name: head.peer_name,
      peer_addr: head.peer_addr,
      file_name: head.batch_name || `${count} files`,
      file_size: total,
      bytes_transferred: Math.min(bytes, total),
      speed_bps: speed,
      eta_seconds: speed > 0 ? (total - bytes) / speed : 0,
      worker_pid: cur.worker_pid,
      state,
      error,
      verified: ok.length === count && ok.every((j) => j.verified),
      created_at: head.created_at,
      completed_at: last.completed_at,
      updated_at: last.updated_at,
    };
  }

  // ---------- State intake ----------

  function applySnapshot(data) {
    if (!data) return;
    S.node = {
      peer_id: data.peer_id,
      // A change still on its way to the node wins over the snapshot that crossed it.
      name: nameSaving ? S.node.name : data.name,
      name_is_default: nameSaving ? false : !!data.name_is_default,
      ghost: ghostPending ? S.node.ghost : !!data.ghost,
      pid: data.pid,
      ppid: data.ppid,
      tcp_port: data.tcp_port,
      discovery_port: data.discovery_port,
      ui_addr: data.ui_addr,
    };
    S.peers = Array.isArray(data.peers) ? data.peers : [];
    const offers = Array.isArray(data.offers) ? data.offers : [];
    S.offers = new Map(offers.map((o) => [o.transfer_id, o]));
    if (isOpen(offerEl) && S.offerShown) {
      const cur = S.offers.get(S.offerShown);
      if (!cur) closeOffer(false);
      else if (cur.status !== 'pending') renderOffer();
    }
    const next = new Map();
    for (const j of data.transfers || []) {
      next.set(j.transfer_id, { ...(S.transfers.get(j.transfer_id) || {}), ...j });
      if (S.firstSnapshot && TERMINAL.has(j.state)) S.dismissed.add(j.transfer_id);
    }
    for (const [id, j] of S.transfers) if (j.local && !next.has(id)) next.set(id, j);
    S.transfers = next;
    setHistory(data.history || []);
    const first = S.firstSnapshot;
    if (first) {
      S.historySeen = S.history.length;
      S.firstSnapshot = false;
    }
    S.trusted = data.trusted || [];
    bee.sync(true);
    applyPhones(data.phones || {});
    renderAll();
    if (data.pairing) onPairing(data.pairing);
    if (first) askForName();
  }

  // Name and ghost only, from the "node" event or a POST /api/node reply.
  function applyNode(data) {
    if (!data || !S.node) return;
    if (!nameSaving && typeof data.name === 'string') {
      S.node.name = data.name;
      S.node.name_is_default = !!data.name_is_default;
    }
    if (!ghostPending && typeof data.ghost === 'boolean') S.node.ghost = data.ghost;
    renderMe();
    renderNodePop();
    renderSearching();
    renderPhones();
  }

  function setHistory(records) {
    S.history = records.toSorted((a, b) => toMs(b.finished_at || b.started_at) - toMs(a.finished_at || a.started_at));
  }

  function upsertTransfer(patch) {
    if (!patch || !patch.transfer_id) return null;
    const prev = S.transfers.get(patch.transfer_id) || {};
    const job = { ...prev, ...patch, seen_at: Date.now() };
    S.transfers.set(job.transfer_id, job);
    return { job, prev };
  }

  async function refreshState() {
    const data = await apiGet('/api/state');
    applySnapshot(data);
    return data;
  }

  // ---------- Live events ----------

  let es = null;
  let backoff = 1000;
  let reconnectTimer = 0;

  function setConn(conn) {
    S.conn = conn;
    app.dataset.conn = conn;
    renderMe();
    renderNodePop();
    renderSearching();
  }

  function connect() {
    clearTimeout(reconnectTimer);
    if (es) es.close();
    es = new EventSource('/api/events');
    es.onopen = () => {
      backoff = 1000;
      setConn('live');
    };
    es.onerror = () => {
      es.close();
      es = null;
      setConn('lost');
      reconnectTimer = setTimeout(async () => {
        try {
          await refreshState();
        } catch {
          /* still down; the next attempt tries again */
        }
        connect();
      }, backoff);
      backoff = Math.min(backoff * 2, 4000);
    };
    const on = (name, fn) => es.addEventListener(name, (e) => {
      let data = null;
      try {
        data = JSON.parse(e.data);
      } catch {
        return;
      }
      fn(data);
    });
    on('snapshot', (d) => {
      applySnapshot(d);
      // The node came back without the pairing that was on screen, so it is over.
      const p = S.pairing;
      if (p && p.id && !d.pairing && PAIR_ORDER[p.state] < 3) onPairing({ ...p, state: 'failed', reason: 'LOST' });
      if (S.conn !== 'live') setConn('live');
    });
    on('peers', (d) => {
      S.peers = d.peers || [];
      renderPeers();
      renderPeerSheetHead();
    });
    on('node', applyNode);
    on('shared', (d) => applyShared(d.files));
    on('pairing', onPairing);
    on('trusted', (d) => applyTrusted(d.devices));
    on('phones', applyPhones);
    on('offer', onOffer);
    on('progress', onProgress);
    on('transfer_done', onTransferDone);
    on('history', (d) => {
      setHistory(d.records || []);
      if (isOpen(historySheet)) {
        renderHistory();
        if (S.histDetail) renderHistDetail();
        S.historySeen = S.history.length;
      }
      renderHistoryDot();
    });
  }

  let resyncTimer = 0;
  function resyncSoon() {
    clearTimeout(resyncTimer);
    resyncTimer = setTimeout(() => refreshState().catch(() => {}), 400);
  }

  function onProgress(p) {
    const known = S.transfers.has(p.transfer_id);
    const patch = {
      transfer_id: p.transfer_id,
      state: p.state,
      bytes_transferred: p.bytes_transferred,
      speed_bps: p.speed_bps,
      eta_seconds: p.eta_seconds,
    };
    if (p.worker_pid) patch.worker_pid = p.worker_pid;
    if (p.total_bytes) patch.file_size = p.total_bytes;
    if (p.sha256) patch.sha256 = p.sha256;
    if (p.verified) patch.verified = true;
    if (p.error) patch.error = p.error;
    for (const k of ['batch_id', 'batch_index', 'batch_count', 'batch_name', 'batch_bytes']) if (p[k]) patch[k] = p[k];
    for (const k of Object.keys(patch)) if (patch[k] === undefined) delete patch[k];
    upsertTransfer(patch);
    if (!known) resyncSoon();
    renderTransfers();
  }

  function onTransferDone(d) {
    const job = { ...(d.job || {}), transfer_id: d.transfer_id, state: d.state || (d.job && d.job.state) };
    const res = upsertTransfer(job);
    if (!res) return;
    // The page's placeholder for this push gives way to the node's record.
    const local = res.job.direction === 'send' ? pendingPushFor(res.job) : null;
    if (local) {
      S.transfers.delete(local.transfer_id);
      if (S.txFocus === local.transfer_id) S.txFocus = job.transfer_id;
    }
    renderTransfers();
    // A batch speaks once, when its last file is in.
    const j = viewOf(job.transfer_id);
    if (ACTIVE.has(j.state) || (j.members && S.batchTold.has(j.transfer_id))) return;
    if (j.members) S.batchTold.add(j.transfer_id);
    if (isOpen(sheetEl) && S.txFocus === j.transfer_id) return;
    const name = j.file_name || 'The file';
    const view = () => openTransfer(j.transfer_id);
    const outcome = offerOutcome(j);
    if (outcome) {
      const who = j.peer_name || 'They';
      toast(outcome === 'declined' ? `${who} declined ${name}` : `${who} didn't answer`, { action: 'View', onAction: view });
    } else if (j.state === 'completed') {
      toast(j.direction === 'recv' ? `Received ${name}` : `${j.peer_name || 'They'} got ${name}`, { action: 'View', onAction: view });
    } else if (j.state === 'failed') {
      toast(j.members && j.ok ? `${j.ok} of ${j.count} files arrived` : `${name} didn't arrive`, { action: 'View', onAction: view });
    } else if (j.state === 'cancelled' && j.direction === 'recv' && j.kind === 'push') {
      toast(`${j.peer_name || 'The sender'} cancelled ${name}`);
    }
  }

  function onOffer(o) {
    if (!o || !o.transfer_id) return;
    S.offers.set(o.transfer_id, o);
    if (S.offerShown === o.transfer_id && o.status !== 'pending') {
      if (o.status === 'expired') renderOffer();
      else if (!S.offerDone.has(o.transfer_id)) closeOffer();
    }
    pumpOffers();
    renderPill();
  }

  // ---------- Overlay stack ----------

  const sheetEl = $('#transfer-sheet');
  const peerSheet = $('#peer-sheet');
  const historySheet = $('#history-sheet');
  const offerEl = $('#offer');
  const nodePop = $('#node-pop');
  const addPop = $('#add-pop');
  const scrim = $('#scrim');
  const mineSheet = $('#mine-sheet');
  const allSheet = $('#all-sheet');
  const PANELS = [peerSheet, historySheet, sheetEl, mineSheet, allSheet, $('#paired-sheet'), $('#phones-sheet')];
  const MODALS = [offerEl, $('#pair'), $('#phone-ask')];
  const POPS = [nodePop, addPop];
  const stack = [];

  function isOpen(node) {
    return node.hasAttribute('data-open');
  }

  function focusables(root) {
    return [...root.querySelectorAll('button, [href], input, [tabindex]:not([tabindex="-1"])')].filter(
      (n) => !n.disabled && n.tabIndex >= 0 && !n.closest('[hidden], [inert]') && n.getClientRects().length,
    );
  }

  function syncLayers() {
    const modalOpen = MODALS.some(isOpen);
    const panelOpen = PANELS.some(isOpen);
    app.inert = modalOpen || panelOpen;
    for (const p of PANELS) p.inert = modalOpen || !isOpen(p);
    for (const p of POPS) p.inert = !isOpen(p);
    for (const m of MODALS) m.inert = !isOpen(m);
    if (modalOpen || panelOpen) {
      scrim.setAttribute('data-open', '');
      scrim.dataset.level = modalOpen ? 'modal' : 'panel';
    } else {
      scrim.removeAttribute('data-open');
    }
    $('#me').setAttribute('aria-expanded', String(isOpen(nodePop)));
    $('#add-link').setAttribute('aria-expanded', String(isOpen(addPop)));
    renderPill();
  }

  function openLayer(node, trigger, focusTarget) {
    for (const p of POPS) if (p !== node && isOpen(p)) closeLayer(p, false);
    if (PANELS.includes(node)) for (const p of PANELS) if (p !== node && isOpen(p)) closeLayer(p, false);
    const i = stack.findIndex((s) => s.node === node);
    const prior = i >= 0 ? stack.splice(i, 1)[0] : null;
    stack.push({ node, trigger: trigger || (prior && prior.trigger) || document.activeElement });
    node.setAttribute('data-open', '');
    syncLayers();
    requestAnimationFrame(() => {
      const target = focusTarget || focusables(node)[0];
      if (target) target.focus({ preventScroll: true });
    });
  }

  function closeLayer(node, restore = true) {
    if (!node || !isOpen(node)) return;
    node.removeAttribute('data-open');
    const i = stack.findIndex((s) => s.node === node);
    const entry = i >= 0 ? stack.splice(i, 1)[0] : null;
    if (node === peerSheet) S.openPeerId = null;
    if (node === nodePop) leaveNodePop();
    if (node === phonesSheet) leavePhones();
    syncLayers();
    if (restore && entry && entry.trigger && document.contains(entry.trigger)) {
      requestAnimationFrame(() => {
        if (!entry.trigger.closest('[inert]')) entry.trigger.focus({ preventScroll: true });
      });
    }
  }

  function closeTop() {
    const top = stack[stack.length - 1];
    if (!top) return false;
    if (top.node === offerEl) hideOffer();
    else if (top.node === pairEl) hidePairing();
    else if (top.node === askEl) answerPhone(false);
    else if (top.node === historySheet && closeHistDetail()) return true;
    else closeLayer(top.node);
    return true;
  }

  scrim.addEventListener('click', () => {
    if (isOpen(offerEl)) hideOffer();
    else if (isOpen(pairEl)) {
      // A stray click must not answer for the user; only a finished pairing closes this way.
      if (PAIR_ORDER[S.pairing.state] === 3) hidePairing();
    } else if (!isOpen(askEl)) {
      const panel = stack.toReversed().find((s) => PANELS.includes(s.node));
      if (panel) closeLayer(panel.node);
    }
  });

  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') {
      if (closeTop()) e.preventDefault();
      return;
    }
    if (e.key === 'Tab') {
      const top = stack[stack.length - 1];
      if (!top || POPS.includes(top.node)) return;
      const list = focusables(top.node);
      if (!list.length) return;
      const first = list[0];
      const last = list[list.length - 1];
      if (e.shiftKey && document.activeElement === first) {
        e.preventDefault();
        last.focus();
      } else if (!e.shiftKey && document.activeElement === last) {
        e.preventDefault();
        first.focus();
      }
    }
  });

  document.addEventListener('pointerdown', (e) => {
    for (const p of POPS) {
      if (!isOpen(p)) continue;
      if (p.contains(e.target)) continue;
      if (p === nodePop && e.target.closest('#me')) continue;
      if (p === addPop && e.target.closest('#add-link')) continue;
      closeLayer(p, false);
    }
  });

  for (const btn of document.querySelectorAll('[data-close]')) {
    btn.addEventListener('click', () => closeLayer(btn.closest('.drawer, .sheet, .pop')));
  }

  function placePop(pop, anchor, where) {
    pop.style.visibility = 'hidden';
    pop.style.transition = 'none';
    pop.setAttribute('data-open', '');
    const w = pop.offsetWidth;
    const h = pop.offsetHeight;
    pop.removeAttribute('data-open');
    pop.style.visibility = '';
    void pop.offsetWidth;
    pop.style.transition = '';
    const r = anchor.getBoundingClientRect();
    const vw = window.innerWidth;
    const vh = window.innerHeight;
    let left = r.left + r.width / 2 - w / 2;
    left = Math.max(12, Math.min(vw - w - 12, left));
    pop.style.left = `${Math.round(left)}px`;
    if (where === 'above') {
      // Anchored by its bottom edge so it grows upward when the form reveals more.
      pop.style.top = 'auto';
      pop.style.bottom = `${Math.round(vh - r.top + 10)}px`;
      pop.style.setProperty('--origin', 'bottom center');
    } else {
      let top = r.bottom + 12;
      if (top + h > vh - 12) top = Math.max(12, vh - h - 12);
      pop.style.bottom = 'auto';
      pop.style.top = `${Math.round(top)}px`;
      pop.style.setProperty('--origin', 'top center');
    }
  }

  // ---------- Home stage ----------

  const geo = { cx: 0, cy: 0, rx: 0, ry: 0, tileMe: 148, tilePeer: 92, phone: false };

  function measure() {
    const w = window.innerWidth;
    const h = window.innerHeight;
    geo.phone = w < 640;
    geo.tileMe = geo.phone ? 112 : 148;
    geo.tilePeer = geo.phone ? 72 : 92;
    const topRes = geo.phone ? 64 : 76;
    const botRes = geo.phone ? 112 : 124;
    const avail = h - topRes - botRes;
    geo.cx = w / 2;
    geo.cy = topRes + avail / 2 - (geo.phone ? 6 : 10);
    geo.ry = Math.max(120, avail / 2 - geo.tilePeer / 2 - (geo.phone ? 28 : 34));
    const ratio = Math.max(0.85, Math.min(1.5, w / h));
    geo.rx = Math.min(geo.ry * ratio, w / 2 - (geo.phone ? 58 : 110));
  }

  function setPos(node, x, y) {
    node.style.setProperty('--x', x.toFixed(1));
    node.style.setProperty('--y', y.toFixed(1));
  }

  function peerPositions(n) {
    const out = [];
    if (!n) return out;
    const inner = Math.min(n, 8);
    const start = n <= 2 ? -18 : -90 + 180 / inner - 20;
    for (let i = 0; i < n; i += 1) {
      const outer = i >= 8;
      const k = outer ? n - 8 : inner;
      const idx = outer ? i - 8 : i;
      const ring = outer ? 1.42 : 1;
      const a = ((start + (idx * 360) / k + (outer ? 180 / k : 0)) * Math.PI) / 180;
      out.push({ x: geo.cx + Math.cos(a) * geo.rx * ring, y: geo.cy + Math.sin(a) * geo.ry * ring });
    }
    return out;
  }

  // The ring holds a readable handful: whoever is in a transfer, then whoever you dealt with last.
  // Devices keep their place while they stay, so a crowd coming and going doesn't shuffle it.
  function ringPeers() {
    const cap = geo.phone ? 6 : 8;
    if (S.peers.length <= cap) return S.peers;
    const room = cap - 1;
    const byId = new Map(S.peers.map((p) => [p.id, p]));
    const busy = new Set(S.peers.filter((p) => transfersForPeer(p).length).map((p) => p.id));
    const last = new Map();
    for (const r of S.history) if (r.peer_id && !last.has(r.peer_id)) last.set(r.peer_id, toMs(r.finished_at || r.started_at));
    const ranked = S.peers.toSorted((a, b) => busy.has(b.id) - busy.has(a.id) || (last.get(b.id) || 0) - (last.get(a.id) || 0));
    const ring = S.ring.filter((id) => byId.has(id)).slice(0, room);
    for (const p of ranked) {
      if (ring.includes(p.id)) continue;
      if (ring.length < room) ring.push(p.id);
      else if (busy.has(p.id)) {
        const i = ring.findLastIndex((id) => !busy.has(id));
        if (i >= 0) ring[i] = p.id;
      }
    }
    S.ring = ring;
    return ring.map((id) => byId.get(id));
  }

  function renderMore(list, pos, rest) {
    let li = list.querySelector('.is-more');
    if (!rest) {
      if (li) li.remove();
      return;
    }
    if (!li) {
      const btn = el('button', { class: 'more', type: 'button', 'aria-haspopup': 'dialog', 'aria-controls': 'all-sheet' },
        el('span', { class: 'tile tile-peer tile-more' }), el('span', { class: 'dev-name', text: 'All devices' }));
      btn.addEventListener('click', () => openAll(btn));
      li = el('li', { class: 'peer-item is-more' }, btn);
    }
    list.append(li);
    li.querySelector('.tile').textContent = `+${rest}`;
    li.firstElementChild.setAttribute('aria-label', `All devices, ${rest} more`);
    setPos(li, pos.x, pos.y);
  }

  function renderOrbits() {
    const svg = $('#orbits');
    const outer = 1.5;
    svg.innerHTML = `<ellipse class="orbit" cx="${geo.cx}" cy="${geo.cy}" rx="${geo.rx}" ry="${geo.ry}"/>`
      + `<ellipse class="orbit is-outer" cx="${geo.cx}" cy="${geo.cy}" rx="${geo.rx * outer}" ry="${geo.ry * outer}"/>`;
  }

  function renderMe() {
    const tile = $('#me-tile');
    if (!tile.firstChild) tile.append(deviceSVG());
    $('#me-name').textContent = S.node ? S.node.name || 'This device' : 'This device';
    const hidden = !!(S.node && S.node.ghost);
    const label = S.conn === 'live' ? (hidden ? 'Hidden' : 'This device') : S.conn === 'lost' ? 'Reconnecting' : 'Connecting';
    $('#me-meta-text').textContent = label;
    $('#me').setAttribute('aria-label', `${S.node ? S.node.name : 'This device'}${hidden ? ', hidden' : ''}, node details`);
    $('#me-wrap').classList.toggle('is-ghost', hidden);
    ghostBtn.setAttribute('aria-pressed', String(hidden));
    ghostBtn.dataset.tip = hidden ? 'Stop hiding' : 'Hide this device';
    setPos($('#me-wrap'), geo.cx, geo.cy);
  }

  function transfersForPeer(peer) {
    const addr = peerAddr(peer);
    const out = [];
    for (const j of views()) {
      if (!ACTIVE.has(j.state)) continue;
      if ((j.peer_id && j.peer_id === peer.id) || (j.peer_addr && j.peer_addr === addr)) out.push(j);
    }
    return out;
  }

  function peerStatus(peer) {
    const list = transfersForPeer(peer);
    if (!list.length) return null;
    let done = 0;
    let total = 0;
    for (const j of list) {
      done += Number(j.bytes_transferred) || 0;
      total += Number(j.file_size) || 0;
    }
    const p = pct(done, total);
    const j = list[0];
    const recv = j.direction === 'recv';
    let text;
    let tone = 'busy';
    if (list.length > 1) text = `${list.length} files · ${Math.round(p * 100)}%`;
    else if (j.state === 'awaiting_accept') text = 'Waiting for them';
    else if (j.state === 'queued' || j.state === 'handshaking') text = 'Connecting';
    else if (j.state === 'retrying') {
      text = 'Reconnecting';
      tone = 'warn';
    } else if (j.state === 'verifying') text = 'Checking';
    else text = `${recv ? 'Receiving' : 'Sending'} · ${Math.round(p * 100)}%`;
    return {
      p, text, tone, recv,
      moving: list.some((x) => x.state === 'transferring' || x.state === 'handshaking'),
      paused: list.every((x) => x.state === 'retrying'),
    };
  }

  function renderPeers() {
    measure();
    const list = $('#peers');
    const shown = ringPeers();
    const rest = S.peers.length - shown.length;
    const pos = peerPositions(shown.length + (rest ? 1 : 0));
    const existing = new Map([...list.querySelectorAll('.peer-item:not(.is-more)')].map((li) => [li.dataset.id, li]));
    const keep = new Set();
    let born = 0;
    shown.forEach((peer, i) => {
      keep.add(peer.id);
      let li = existing.get(peer.id);
      const fresh = !li;
      if (fresh) {
        li = el('li', { class: 'peer-item', 'data-id': peer.id });
        const btn = el('button', { class: 'peer', type: 'button', 'data-id': peer.id, 'aria-haspopup': 'dialog', 'aria-controls': 'peer-sheet' });
        const tile = el('span', { class: 'tile tile-peer' });
        tile.append(deviceSVG(), svgFrom('<svg class="peer-ring" viewBox="0 0 40 40" aria-hidden="true"><circle class="pr-track" cx="20" cy="20" r="18.5"/><circle class="pr-fill" cx="20" cy="20" r="18.5" pathLength="100"/></svg>'));
        btn.append(tile, el('span', { class: 'dev-name' }), el('span', { class: 'dev-meta' }));
        li.append(btn);
        list.append(li);
      }
      const btn = li.firstElementChild;
      const st = peerStatus(peer);
      const name = peer.name || peerAddr(peer);
      btn.querySelector('.dev-name').replaceChildren(name, ...(peer.fingerprint ? [icon('shield-check')] : []));
      const meta = btn.querySelector('.dev-meta');
      meta.textContent = st ? st.text : peerAddr(peer);
      meta.classList.toggle('is-busy', !!st && st.tone === 'busy');
      meta.classList.toggle('is-warn', !!st && st.tone === 'warn');
      btn.classList.toggle('is-busy', !!st);
      btn.style.setProperty('--p', st ? st.p.toFixed(3) : '0');
      btn.setAttribute('aria-label', `${name}, ${st ? st.text : peerAddr(peer)}. Send or browse files`);
      const pt = pos[i];
      setPos(li, pt.x, pt.y);
      if (fresh) {
        li.style.setProperty('--dx', (geo.cx - pt.x).toFixed(1));
        li.style.setProperty('--dy', (geo.cy - pt.y).toFixed(1));
        li.style.animationDelay = `${born * 80}ms`;
        born += 1;
        li.classList.add('is-new');
        li.addEventListener('animationend', () => {
          li.classList.remove('is-new');
          li.style.animationDelay = '';
        }, { once: true });
      }
    });
    for (const [id, li] of existing) if (!keep.has(id)) li.remove();
    renderMore(list, pos[shown.length], rest);
    if (isOpen(allSheet)) renderAllList();
    renderOrbits();
    renderLinks(shown, pos);
    placeRest(pos);
    renderSearching();
  }

  function renderLinks(shown, pos) {
    const svg = $('#links');
    let out = '';
    shown.forEach((peer, i) => {
      const st = peerStatus(peer);
      if (!st) return;
      const pt = pos[i];
      const dx = pt.x - geo.cx;
      const dy = pt.y - geo.cy;
      const len = Math.hypot(dx, dy) || 1;
      const ux = dx / len;
      const uy = dy / len;
      const a = { x: geo.cx + ux * (geo.tileMe / 2 + 14), y: geo.cy + uy * (geo.tileMe / 2 + 14) };
      const b = { x: pt.x - ux * (geo.tilePeer / 2 + 16), y: pt.y - uy * (geo.tilePeer / 2 + 16) };
      const [from, to] = st.recv ? [b, a] : [a, b];
      const d = `M${from.x.toFixed(1)} ${from.y.toFixed(1)}L${to.x.toFixed(1)} ${to.y.toFixed(1)}`;
      out += `<path class="link-base" d="${d}"/>`;
      if (st.moving || st.paused) out += `<path class="link-line${st.paused ? ' is-paused' : ''}" d="${d}"/>`;
    });
    svg.innerHTML = out;
  }

  function renderSearching() {
    const p = $('#searching');
    const empty = S.peers.length === 0;
    const discoveryOn = S.node && Number(S.node.discovery_port) > 0;
    // The rings are this device announcing itself, so a hidden one sends none.
    stage.classList.toggle('is-searching', empty && S.conn === 'live' && !!discoveryOn && !S.node.ghost);
    bee.sync();
    if (!empty || !S.node) {
      p.hidden = true;
      return;
    }
    p.hidden = false;
    p.textContent = discoveryOn ? 'Looking for devices on this network' : 'Discovery is off here, so add a device by its address';
    setPos(p, geo.cx, geo.cy + geo.tileMe / 2 + (geo.phone ? 78 : 92));
  }

  // ---------- The bee ----------

  // Four motions: a flutter on hover, a signal pulse while nobody is around, a page leaving when a send starts
  // with the stripes filling to the real percentage, and one wingbeat when it lands.
  const bee = (() => {
    const root = $('#bee');
    const pages = [...root.querySelectorAll('.w1')];
    const lower = [...root.querySelectorAll('.w2')];
    const arcs = [...root.querySelectorAll('.arc')];
    const head = root.querySelector('.head');
    const flight = window.createBeeFlight({ button: $('#bee-btn'), svg: root, calm });
    const seen = new Map(); // transfer id -> 'going' or 'done'
    let round = new Set(); // sends since the bee was last idle, so a batch fills once
    let signal = [];
    let hold = 0;
    let level = 1;
    let gone = null;
    let beat = null;
    let flutter = null;

    const play = (node, frames, opts) => node.animate(frames, { easing: 'cubic-bezier(.22,1,.36,1)', ...opts });

    // A beat folds the pages toward the body and lets them spring open. Beats add up, so one can land on another.
    function flap(iterations, duration, deg) {
      const opts = { iterations, duration, easing: 'ease-in-out', composite: 'add' };
      const rest = { transform: 'none' };
      const runs = pages.map((n) => play(n, [rest, { transform: `rotate(${deg}deg) scaleX(.86)` }, rest], opts));
      for (const n of lower) play(n, [rest, { transform: `rotate(${-deg * 0.7}deg)` }, rest], opts);
      return runs[0];
    }

    const busy = (run) => !!run && run.playState === 'running';

    function hover() {
      if (calm.matches || busy(flutter)) return;
      flutter = play(
        head,
        [{ transform: 'none' }, { transform: 'rotate(-9deg)' }, { transform: 'rotate(5deg)' }, { transform: 'none' }],
        { duration: 520 },
      );
      flap(2, 190, 13);
    }

    function pulse(on) {
      if (on === signal.length > 0) return;
      if (on) {
        signal = arcs.map((a, i) =>
          play(a, [{ opacity: 0.2 }, { opacity: 1, offset: 0.3 }, { opacity: 1, offset: 0.6 }, { opacity: 0.2 }], {
            duration: 1300, delay: i * 130, iterations: Infinity, easing: 'ease-in-out', fill: 'backwards',
          }));
        return;
      }
      // Picks up from whatever each stripe shows now.
      const now = arcs.map((a) => getComputedStyle(a).opacity);
      for (const run of signal) run.cancel();
      signal = [];
      if (!calm.matches) arcs.forEach((a, i) => play(a, { opacity: [now[i], getComputedStyle(a).opacity] }, { duration: 320 }));
    }

    function leave() {
      flight.recall(); // the bee shows the send's progress, so it comes home for one
      if (calm.matches || busy(gone)) return;
      const page = pages[0];
      const copy = page.cloneNode(true);
      copy.removeAttribute('class');
      copy.style.transformOrigin = '66px 52px';
      root.append(copy);
      flap(6, 150, 9);
      gone = play(
        copy,
        [
          { transform: 'none', opacity: 1 },
          { transform: 'translate(16px,-10px) rotate(8deg)', opacity: 1, offset: 0.35 },
          { transform: 'translate(120px,-62px) rotate(26deg) scale(.8)', opacity: 0 },
        ],
        { duration: 1000, easing: 'cubic-bezier(.5,0,.7,.4)', fill: 'forwards' },
      );
      const clear = () => copy.remove();
      gone.finished.then(clear, clear);
      const away = { opacity: 0, transform: 'rotate(-34deg) scale(.35)' };
      play(page, [away, { ...away, offset: 0.5 }, { opacity: 1, transform: 'none' }], { duration: 1700 });
      // The stripes drain as the page lifts, then fill with what has really been sent.
      hold = performance.now() + 250;
      setTimeout(stripes, 260);
    }

    async function land() {
      if (calm.matches) return;
      // A small file can arrive before its page has left the screen.
      if (busy(gone)) await gone.finished.catch(() => {});
      if (busy(beat)) return;
      arcs.forEach((a, i) =>
        play(a, [{ transform: 'none' }, { transform: 'scale(1.1)' }, { transform: 'none' }], { duration: 520, delay: i * 45 }));
      beat = flap(1, 360, 15);
    }

    // Each stripe carries a quarter of the transfer, tail first. At rest they are all solid.
    function stripes() {
      let done = 0;
      let total = 0;
      let going = false;
      for (const id of round) {
        const t = viewOf(id);
        if (!t) continue;
        if (seen.get(id) === 'going') going = true;
        const size = Number(t.file_size) || 0;
        total += size;
        done += t.state === 'completed' ? size : Math.min(size, Number(t.bytes_transferred) || 0);
      }
      if (!going) round = new Set();
      let p = going && total > 0 ? done / total : 1;
      if (performance.now() < hold) p = 0;
      const jump = Math.abs(p - level) > 0.5;
      level = p;
      arcs.forEach((a, i) => {
        a.style.transitionDelay = jump ? `${i * 90}ms` : '';
        a.style.opacity = String(0.2 + 0.8 * Math.max(0, Math.min(1, p * arcs.length - i)));
      });
      return going;
    }

    // Reads the node's own send records. A snapshot only catches the bee up, so old sends never play.
    function sync(replay = false) {
      for (const t of views()) {
        const id = t.transfer_id;
        const was = seen.get(id);
        if (t.local || t.direction !== 'send' || was === 'done') continue;
        const landed = t.state === 'completed';
        if (!was && (t.state === 'transferring' || t.state === 'verifying' || (landed && !replay))) {
          seen.set(id, 'going');
          round.add(id);
          if (!replay) leave();
        }
        if (!TERMINAL.has(t.state)) continue;
        const flew = seen.get(id) === 'going';
        seen.set(id, 'done');
        if (landed && flew) land();
      }
      const going = stripes();
      pulse(!going && !calm.matches && stage.classList.contains('is-searching'));
    }

    root.closest('.mark').addEventListener('mouseenter', hover);
    calm.addEventListener('change', () => sync(true));
    return { sync };
  })();

  // ---------- Node popover ----------

  function kvRow(label, value, opts = {}) {
    const dd = el('dd', { class: opts.cls || null });
    const shown = value instanceof Node ? value : el('span', { class: opts.mono ? 'mono' : null, text: value, title: opts.title || null });
    dd.append(shown);
    if (opts.copy) {
      // The value briefly reads "Copied" in green, then returns: the confirmation sits where the eye already is.
      const done = el('span', { class: 'copied', 'aria-hidden': 'true', text: 'Copied' });
      const btn = el('button', { class: 'copy-btn', type: 'button', 'aria-label': `Copy ${label}` }, icon('copy'));
      let timer = 0;
      btn.addEventListener('click', async (e) => {
        e.stopPropagation();
        try {
          await navigator.clipboard.writeText(opts.copy);
          clearTimeout(timer);
          dd.classList.add('is-copied');
          btn.classList.add('is-done');
          btn.setAttribute('aria-label', `${label} copied`);
          btn.replaceChildren(icon('check'));
          timer = setTimeout(() => {
            dd.classList.remove('is-copied');
            btn.classList.remove('is-done');
            btn.setAttribute('aria-label', `Copy ${label}`);
            btn.replaceChildren(icon('copy'));
          }, 1600);
        } catch {
          toast('Copy is blocked in this browser');
        }
      });
      dd.classList.add('has-copy');
      dd.append(done, btn);
    }
    return el('div', { class: 'kv-row' }, el('dt', { text: label }), dd);
  }

  function renderNodePop() {
    const n = S.node;
    // Only the resting title is written here; an open edit keeps what the user typed.
    $('#node-title').textContent = n ? n.name : 'This device';
    nameEdit.disabled = !n;
    const live = $('#node-live');
    live.classList.toggle('is-live', S.conn === 'live');
    live.classList.toggle('is-lost', S.conn === 'lost');
    $('#node-live-text').textContent = S.conn === 'live' ? 'Live' : S.conn === 'lost' ? 'Reconnecting' : 'Connecting';
    const kv = $('#node-kv');
    if (!n) {
      kv.replaceChildren(kvRow('Status', 'Waiting for the node'));
      return;
    }
    const disc = Number(n.discovery_port) > 0;
    kv.replaceChildren(
      kvRow('Transfer port', `tcp ${n.tcp_port}`, { mono: true }),
      kvRow('Discovery port', disc ? `udp ${n.discovery_port}` : 'Off', { mono: disc }),
      kvRow('Process ID', String(n.pid), { mono: true }),
      kvRow('Parent process', String(n.ppid), { mono: true }),
      kvRow('This page', n.ui_addr || location.host, { mono: true }),
    );
  }

  $('#me').addEventListener('click', () => {
    if (isOpen(nodePop)) {
      closeLayer(nodePop);
      return;
    }
    renderNodePop();
    placePop(nodePop, $('#me-tile'), 'below');
    openLayer(nodePop, $('#me'), $('#share-open'));
    loadShared();
  });

  const nodeMore = $('#node-more');
  nodeMore.addEventListener('click', () => {
    const open = nodeMore.getAttribute('aria-expanded') !== 'true';
    nodeMore.setAttribute('aria-expanded', String(open));
    const fold = $('#node-details');
    // Grow downward while there is room, and slide up by whatever is missing.
    const grow = open ? fold.firstElementChild.scrollHeight : 0;
    const over = nodePop.offsetTop + nodePop.offsetHeight + grow + 12 - window.innerHeight;
    nodePop.style.setProperty('--lift', `${open ? -Math.max(0, Math.min(over, nodePop.offsetTop - 12)) : 0}px`);
    fold.classList.toggle('is-open', open);
    fold.inert = !open;
  });

  // ---------- Your shared files ----------

  async function loadShared() {
    try {
      applyShared((await apiGet('/api/shared')).files);
    } catch (err) {
      S.shared = { status: 'error', files: [] };
      renderShared();
    }
  }

  function applyShared(files) {
    S.shared = { status: 'ok', files: files || [] };
    renderShared();
  }

  function renderShared() {
    const { status, files } = S.shared;
    const n = files.length;
    $('#share-count').textContent = status !== 'ok' ? '' : n ? `${n} ${n === 1 ? 'file' : 'files'}` : 'None yet';
    if (!isOpen(mineSheet)) return;
    const list = $('#mine-files');
    $('#mine-head').hidden = !n;
    if (status === 'loading') {
      list.replaceChildren(skeleton(), skeleton());
      return;
    }
    if (status === 'error' || !n) {
      list.replaceChildren(el('li', { class: 'empty' },
        folderSVG(),
        el('p', { class: 'empty-title', text: status === 'error' ? "Couldn't read your shared folder" : "You're not sharing anything" }),
        el('p', { class: 'empty-sub', text: status === 'error' ? 'Close this and open it again to retry' : 'Files you add stay here for others to download whenever they like' })));
      return;
    }
    const prev = new Map([...list.querySelectorAll('.file-row')].map((r) => [r.dataset.rel, r]));
    list.replaceChildren(...files.map((f, i) => {
      if (prev.has(f.rel_path)) return prev.get(f.rel_path);
      const drop = el('button', { class: 'icon-btn', type: 'button', 'aria-label': `Stop sharing ${f.name}` }, icon('x'));
      drop.addEventListener('click', () => unshare(f, drop));
      const folder = f.rel_path.includes('/') ? f.rel_path.slice(0, f.rel_path.lastIndexOf('/')) : '';
      return el('li', { class: 'file-row', 'data-rel': f.rel_path, style: `--i:${Math.min(i, 12)}` },
        badgeSVG(f.name),
        el('span', { class: 'fr-text' }, el('span', { class: 'fr-name', text: f.name, title: f.rel_path }),
          el('span', { class: 'fr-meta' }, el('span', { text: fmtBytes(f.size) }),
            folder ? el('span', { class: 'dot', text: '·' }) : null, folder ? el('span', { text: folder }) : null)),
        drop);
    }));
  }

  async function unshare(f, btn) {
    if (btn.getAttribute('aria-disabled') === 'true') return;
    btn.setAttribute('aria-disabled', 'true');
    try {
      const res = await apiPostJSON('/api/shared', { rel_path: f.rel_path }, 'DELETE');
      applyShared(S.shared.files.filter((x) => x.rel_path !== f.rel_path));
      toast(res.permanent ? `${f.name} was deleted. This drive has no Recycle Bin` : `${f.name} is in the Recycle Bin`);
      const next = $('#mine-files .icon-btn');
      (next || $('#mine-pick')).focus({ preventScroll: true });
    } catch (err) {
      btn.removeAttribute('aria-disabled');
      toast(`Couldn't remove it: ${sentence(err.message)}`);
    }
  }

  async function addShared(items) {
    if (!items.length) return;
    mineZone.classList.add('is-busy');
    try {
      const res = await apiPostForm('/api/shared', uploadForm(items));
      const n = (res.added || items).length;
      toast(n === 1 ? `Sharing ${(res.added || [{ name: items[0].file.name }])[0].name}` : `Sharing ${n} files`);
      await loadShared();
    } catch (err) {
      toast(`Couldn't share: ${sentence(err.message)}`);
    } finally {
      mineZone.classList.remove('is-busy');
    }
  }

  function openMine(trigger) {
    const art = $('#mine-art');
    if (!art.firstChild) art.append(dropArt());
    openLayer(mineSheet, trigger, $('#mine-pick'));
    renderShared();
    loadShared();
  }

  $('#share-open').addEventListener('click', () => {
    closeLayer(nodePop, false);
    openMine($('#me'));
  });
  $('#mine-reveal').addEventListener('click', () => {
    apiPostJSON('/api/shared/reveal').catch((err) => toast(sentence(err.message)));
  });

  // ---------- All devices: the crowd behind the ring ----------

  const allFind = $('#all-find');
  const allList = $('#all-list');

  function openAll(trigger) {
    allFind.value = '';
    openLayer(allSheet, trigger, allFind);
    renderAllList();
    allList.parentElement.scrollTop = 0;
  }

  function renderAllList() {
    const q = allFind.value.trim().toLowerCase();
    const list = S.peers
      .filter((p) => !q || `${p.name || ''} ${peerAddr(p)}`.toLowerCase().includes(q))
      .toSorted((a, b) => (a.name || '').localeCompare(b.name || '', undefined, { numeric: true }));
    $('#all-meta').textContent = `${S.peers.length} on this network`;
    if (!list.length) {
      allList.replaceChildren(el('li', { class: 'empty' }, el('p', { class: 'empty-title', text: 'No device by that name' }),
        el('p', { class: 'empty-sub', text: 'You can also search by address' })));
      return;
    }
    // Rows are kept by id so a beacon arriving doesn't take the keyboard's place away.
    const prev = new Map([...allList.querySelectorAll('.dev-row')].map((r) => [r.dataset.id, r]));
    const rows = list.map((p) => {
      let li = prev.get(p.id);
      if (!li) {
        const btn = el('button', { type: 'button' }, el('span', { class: 'head-dev', 'aria-hidden': 'true' }),
          el('span', { class: 'fr-text' }, el('span', { class: 'fr-name' }), el('span', { class: 'fr-meta' })));
        btn.querySelector('.head-dev').append(deviceSVG());
        btn.addEventListener('click', () => openPeer(p.id, $('.more') || $('#me')));
        li = el('li', { class: 'dev-row', 'data-id': p.id }, btn);
      }
      const st = peerStatus(p);
      li.querySelector('.fr-name').textContent = p.name || peerAddr(p);
      li.querySelector('.fr-meta').textContent = st ? st.text : peerAddr(p);
      return li;
    });
    const same = rows.length === allList.children.length && rows.every((r, i) => r === allList.children[i]);
    if (!same) allList.replaceChildren(...rows);
  }

  allFind.addEventListener('input', () => {
    renderAllList();
    allList.parentElement.scrollTop = 0;
  });
  allSheet.addEventListener('keydown', (e) => {
    const rows = [...allList.querySelectorAll('.dev-row > button')];
    if (!rows.length) return;
    const i = rows.indexOf(document.activeElement);
    if (e.key === 'Enter' && document.activeElement === allFind) {
      e.preventDefault();
      rows[0].click();
    } else if (e.key === 'ArrowDown') {
      e.preventDefault();
      rows[Math.min(rows.length - 1, i + 1)].focus();
    } else if (e.key === 'ArrowUp' && i >= 0) {
      e.preventDefault();
      (i ? rows[i - 1] : allFind).focus();
    }
  });

  // ---------- Rename, in the popover's own title ----------

  const NAMED_KEY = 'lanshare.named';

  function startNameEdit() {
    if (!S.node || nameEditing) return;
    nameEditing = true;
    clearTimeout(nameSavedTimer);
    nameBox.classList.remove('is-saved');
    nameInput.value = S.node.name || '';
    nameInput.hidden = false;
    nameBox.classList.add('is-editing');
    showNameError('');
    nameEdit.setAttribute('aria-label', 'Save name');
    nameInput.focus({ preventScroll: true });
    nameInput.setSelectionRange(nameInput.value.length, nameInput.value.length);
  }

  function stopNameEdit(refocus) {
    if (!nameEditing) return;
    nameEditing = false;
    nameBox.classList.remove('is-editing');
    nameInput.hidden = true;
    nameEdit.setAttribute('aria-label', 'Rename this device');
    showNameError('');
    $('#name-hint').classList.remove('is-open');
    if (refocus) nameEdit.focus({ preventScroll: true });
  }

  function showNameError(msg) {
    // The line keeps its words while it folds away.
    if (msg) $('#name-error span').textContent = msg;
    $('#name-error-wrap').classList.toggle('is-open', !!msg);
    nameInput.setAttribute('aria-invalid', String(!!msg));
  }

  // how: 'enter' keeps the popover's focus, 'blur' leaves it where the user went, 'close' cannot show an error.
  async function commitName(how) {
    if (!nameEditing) return;
    const name = nameInput.value.trim();
    if (!name) {
      if (how === 'close') stopNameEdit(false);
      else showNameError('Give this device a name');
      return;
    }
    const before = { name: S.node.name, name_is_default: S.node.name_is_default };
    // Pressing Enter on the suggested name keeps it for good; clicking away from it does not.
    const keep = (how === 'enter' || how === 'tap') && before.name_is_default;
    stopNameEdit(how === 'enter');
    if (name === before.name && !keep) return;
    nameSaving = true;
    S.node.name = name;
    renderMe();
    renderNodePop();
    let saved = null;
    let failed = null;
    try {
      saved = await apiPostJSON('/api/node', { name });
    } catch (err) {
      failed = err;
    }
    nameSaving = false;
    if (!failed) {
      applyNode(saved);
      nameBox.classList.add('is-saved');
      nameSavedTimer = setTimeout(() => nameBox.classList.remove('is-saved'), 1600);
      return;
    }
    Object.assign(S.node, before);
    renderMe();
    renderNodePop();
    const why = failed instanceof TypeError ? "The node isn't answering, so the name didn't change" : sentence(failed.message);
    if (isOpen(nodePop) && !nameEditing) {
      startNameEdit();
      nameInput.value = name;
      showNameError(why);
    } else {
      toast(why);
    }
  }

  function leaveNodePop() {
    commitName('close');
    $('#name-hint').classList.remove('is-open');
    if (asking) {
      asking = false;
      store(NAMED_KEY, '1');
    }
  }

  // First launch: the node named itself after the computer, so ask once, with that name ready to replace.
  let asking = false;
  function askForName() {
    if (!S.node || !S.node.name_is_default || recall(NAMED_KEY) || stack.length) return;
    asking = true;
    renderNodePop();
    $('#name-hint').classList.add('is-open');
    placePop(nodePop, $('#me-tile'), 'below');
    openLayer(nodePop, $('#me'), nameInput);
    startNameEdit();
  }

  // Keep focus in the name while the check is pressed, so blur doesn't save first and reopen it.
  nameEdit.addEventListener('pointerdown', (e) => {
    if (nameEditing) e.preventDefault();
  });
  nameEdit.addEventListener('mousedown', (e) => {
    if (nameEditing) e.preventDefault();
  });
  nameEdit.addEventListener('click', (e) => {
    // A mouse or finger leaves no focus ring behind; the keyboard keeps its place.
    if (nameEditing) commitName(e.detail ? 'tap' : 'enter');
    else startNameEdit();
  });
  nameInput.addEventListener('input', () => {
    if (nameInput.value.trim()) showNameError('');
  });
  nameInput.addEventListener('blur', () => {
    if (document.hasFocus()) commitName('blur');
  });
  nameInput.addEventListener('keydown', (e) => {
    if (e.isComposing) return;
    if (e.key === 'Enter') {
      e.preventDefault();
      commitName('enter');
    } else if (e.key === 'Escape') {
      // Esc undoes the edit only; the popover stays.
      e.preventDefault();
      e.stopPropagation();
      stopNameEdit(true);
    }
  });

  // ---------- Ghost mode ----------

  // Taps answer at once and reach the node in order; only the last one decides what the page falls back to.
  let ghostQueue = Promise.resolve();
  let ghostKnown = false;
  function setGhost(on) {
    if (!S.node) {
      toast("The node isn't answering yet");
      return;
    }
    if (!ghostPending) ghostKnown = S.node.ghost;
    ghostPending += 1;
    S.node.ghost = on;
    renderMe();
    renderSearching();
    toast(on ? "You're hidden. Nobody can see you, browse your files or send to you" : "You're visible again");
    ghostQueue = ghostQueue.then(async () => {
      let failed = false;
      try {
        ghostKnown = !!(await apiPostJSON('/api/node', { ghost: on })).ghost;
      } catch {
        failed = true;
      }
      ghostPending -= 1;
      if (ghostPending) return;
      applyNode({ ghost: ghostKnown });
      if (failed) toast(ghostKnown ? "That didn't go through. You're still hidden" : "That didn't go through. You're still visible");
    });
  }

  ghostBtn.addEventListener('click', () => setGhost(!(S.node && S.node.ghost)));

  // ---------- Theme: a sun or moon on your own small orbit ----------

  const THEME_KEY = 'lanshare.theme';
  const root = document.documentElement;
  const body = $('#theme-body');
  const systemDark = matchMedia('(prefers-color-scheme: dark)');

  // Angles are degrees from the top of the ring: negative is the day half, positive the night half.
  const REACH = 132;
  const rest = { light: -48, dark: 48, key: '' };
  const orbit = { a: 0, v: 0, target: 0, raf: 0, t: 0, held: false };

  // Where the sun and the moon settle: the usual spot, or the nearest one on their half that clears every device.
  function placeRest(pos) {
    const key = `${geo.cx} ${geo.cy} ${geo.rx} ${geo.ry} ${S.peers.map((p) => p.name || p.ip).join('|')}`;
    if (key === rest.key) return;
    const jump = !rest.key;
    rest.key = key;
    const items = [...$('#peers').children];
    // Half the 44px hit area and a little air. Text keeps room for a status like "Waiting for them".
    const need = 28;
    const blocks = pos.map((p, i) => ({ ...p, half: Math.max(items[i] ? items[i].offsetWidth : 0, 124) / 2 }));
    const clearance = (a) => {
      const x = geo.cx + Math.sin((a * Math.PI) / 180) * (geo.tileMe / 2 + 24);
      const y = geo.cy - Math.cos((a * Math.PI) / 180) * (geo.tileMe / 2 + 24);
      let least = Infinity;
      for (const b of blocks) {
        const text = b.y + geo.tilePeer / 2;
        const dx = Math.max(0, Math.abs(x - b.x) - b.half);
        const dy = Math.max(0, text - y, y - text - 46);
        least = Math.min(least, Math.hypot(x - b.x, y - b.y) - geo.tilePeer / 2, Math.hypot(dx, dy));
      }
      return least;
    };
    const usual = geo.phone ? 38 : 48;
    for (const [side, sign] of [['light', -1], ['dark', 1]]) {
      let best = { a: usual, room: -Infinity };
      for (let off = 0; off <= 72 && best.room < need; off += 3) {
        for (const a of off ? [usual - off, usual + off] : [usual]) {
          if (a < 12 || a > 116) continue;
          const room = Math.min(need, clearance(sign * a));
          if (room > best.room) best = { a, room };
        }
      }
      rest[side] = sign * best.a;
    }
    if (!grab) sendBody(theme, jump);
  }

  function paintBody() {
    body.style.setProperty('--a', `${orbit.a.toFixed(2)}deg`);
  }

  function stepBody(now) {
    const dt = Math.min(0.032, Math.max(0.001, (now - orbit.t) / 1000));
    orbit.t = now;
    // A spring just under critical, so a new target mid-flight bends the path instead of restarting it.
    orbit.v += (-110 * (orbit.a - orbit.target) - 19 * orbit.v) * dt;
    orbit.a += orbit.v * dt;
    if (Math.abs(orbit.a - orbit.target) < 0.05 && Math.abs(orbit.v) < 0.5) {
      orbit.a = orbit.target;
      orbit.v = 0;
      orbit.raf = 0;
    } else {
      orbit.raf = requestAnimationFrame(stepBody);
    }
    paintBody();
  }

  function sendBody(theme, jump) {
    orbit.target = rest[theme];
    if (jump || calm.matches) {
      cancelAnimationFrame(orbit.raf);
      orbit.raf = 0;
      orbit.a = orbit.target;
      orbit.v = 0;
      paintBody();
    } else if (!orbit.raf) {
      orbit.t = performance.now();
      orbit.raf = requestAnimationFrame(stepBody);
    }
  }

  let theme = root.dataset.theme === 'dark' ? 'dark' : 'light';
  let spread = null;

  function paintTheme(next) {
    // Colours flip in one frame; a per-element colour fade would lag behind the spreading edge.
    root.classList.add('is-flipping');
    root.dataset.theme = next;
    $('meta[name="color-scheme"]').content = next;
    void root.offsetWidth;
    root.classList.remove('is-flipping');
  }

  function setTheme(next, opts = {}) {
    if (opts.keep) store(THEME_KEY, next);
    if (next === theme) return;
    theme = next;
    body.setAttribute('aria-checked', String(next === 'dark'));
    body.dataset.shows = next;
    if (spread) {
      // Changed your mind mid-spread: the same circle runs the other way from where it is.
      if (spread.anim) spread.anim.reverse();
      return;
    }
    if (!document.startViewTransition || calm.matches || document.hidden || opts.plain) {
      paintTheme(next);
      return;
    }
    const r = body.getBoundingClientRect();
    const x = r.left + r.width / 2;
    const y = r.top + r.height / 2;
    const far = Math.hypot(Math.max(x, innerWidth - x), Math.max(y, innerHeight - y));
    const run = { from: next === 'dark' ? 'light' : 'dark', to: next, anim: null };
    spread = run;
    root.classList.add('is-spreading');
    const vt = document.startViewTransition(() => paintTheme(run.to));
    vt.ready.then(() => {
      run.anim = root.animate(
        { clipPath: [`circle(9px at ${x}px ${y}px)`, `circle(${far}px at ${x}px ${y}px)`] },
        { duration: 720, easing: 'cubic-bezier(0.5, 0, 0.2, 1)', fill: 'both', pseudoElement: '::view-transition-new(root)' },
      );
      run.anim.onfinish = () => {
        if (theme !== run.to) paintTheme(run.from);
      };
      if (theme !== run.to) run.anim.reverse();
    }).catch(() => {});
    vt.finished.finally(() => {
      spread = null;
      root.classList.remove('is-spreading');
      if (root.dataset.theme !== theme) paintTheme(theme);
    });
  }

  function chooseTheme(next) {
    setTheme(next, { keep: true });
    sendBody(next);
  }

  function skyAngle(e) {
    const c = $('#me-tile').getBoundingClientRect();
    return (Math.atan2(e.clientX - (c.left + c.width / 2), c.top + c.height / 2 - e.clientY) * 180) / Math.PI;
  }

  const wrap = (a) => ((a % 360) + 540) % 360 - 180;
  let grab = null;

  body.addEventListener('pointerdown', (e) => {
    if (e.button !== 0) return;
    grab = { id: e.pointerId, x: e.clientX, y: e.clientY, off: 0, moved: false };
    body.setPointerCapture(e.pointerId);
  });
  body.addEventListener('pointermove', (e) => {
    if (!grab || e.pointerId !== grab.id) return;
    if (!grab.moved) {
      if (Math.hypot(e.clientX - grab.x, e.clientY - grab.y) < 5) return;
      grab.moved = true;
      grab.off = wrap(skyAngle(e) - orbit.a);
      cancelAnimationFrame(orbit.raf);
      orbit.raf = 0;
      body.classList.add('is-held');
      root.classList.add('is-turning');
    }
    let a = wrap(skyAngle(e) - grab.off);
    // Past an end of the open ring, stay at that end instead of jumping to the other one.
    if (Math.abs(a) > REACH) a = Math.sign(orbit.a || a) * REACH;
    orbit.v = 0;
    orbit.a = a;
    paintBody();
    if (Math.abs(a) > 3) setTheme(a > 0 ? 'dark' : 'light', { keep: true });
  });
  function letGo(e) {
    if (!grab || e.pointerId !== grab.id) return;
    const { moved } = grab;
    grab = null;
    body.classList.remove('is-held');
    root.classList.remove('is-turning');
    if (!moved) return;
    // The click that follows a drag is not a toggle.
    body.dataset.dragged = '1';
    setTimeout(() => delete body.dataset.dragged, 0);
    sendBody(theme);
  }
  body.addEventListener('pointerup', letGo);
  body.addEventListener('pointercancel', letGo);
  body.addEventListener('lostpointercapture', letGo);
  body.addEventListener('click', () => {
    if (body.dataset.dragged) return;
    chooseTheme(theme === 'dark' ? 'light' : 'dark');
  });
  body.addEventListener('keydown', (e) => {
    if (e.key === 'ArrowLeft') chooseTheme('light');
    else if (e.key === 'ArrowRight') chooseTheme('dark');
    else return;
    e.preventDefault();
  });

  systemDark.addEventListener('change', (e) => {
    if (recall(THEME_KEY)) return;
    setTheme(e.matches ? 'dark' : 'light', { plain: true });
    sendBody(theme);
  });
  // Another tab changed it.
  window.addEventListener('storage', (e) => {
    if (e.key !== THEME_KEY || (e.newValue !== 'light' && e.newValue !== 'dark')) return;
    setTheme(e.newValue, { plain: true });
    sendBody(theme);
  });

  function drawSky() {
    // The ring's dots: 98 of the 110-unit half box, open for the name at the bottom.
    const dots = (sign) => {
      let out = '';
      for (let d = 2.6; d <= REACH; d += 5.2) {
        const a = (sign * d * Math.PI) / 180;
        const fade = Math.min(1, (REACH + 4 - d) / 34);
        out += `<circle cx="${(Math.sin(a) * 98).toFixed(2)}" cy="${(-Math.cos(a) * 98).toFixed(2)}" r="1.100" opacity="${fade.toFixed(2)}"/>`;
      }
      return out;
    };
    $('.sky-day').innerHTML = dots(-1);
    $('.sky-night').innerHTML = dots(1);
    body.setAttribute('aria-checked', String(theme === 'dark'));
    body.dataset.shows = theme;
    sendBody(theme, true);
  }

  $('#refresh-btn').addEventListener('click', async () => {
    const btn = $('#refresh-btn');
    if (btn.getAttribute('aria-disabled') === 'true') return;
    btn.setAttribute('aria-disabled', 'true');
    btn.replaceChildren(el('span', { class: 'spinner', 'aria-hidden': 'true' }), el('span', { text: 'Refreshing' }));
    const t0 = performance.now();
    let ok = true;
    try {
      await refreshState();
    } catch {
      ok = false;
    }
    await new Promise((r) => setTimeout(r, Math.max(0, 450 - (performance.now() - t0))));
    btn.replaceChildren(icon(ok ? 'check' : 'alert'), el('span', { text: ok ? 'Up to date' : 'Node not answering' }));
    setTimeout(() => {
      btn.removeAttribute('aria-disabled');
      btn.replaceChildren(icon('refresh'), el('span', { text: 'Refresh' }));
    }, 1400);
  });

  // ---------- Add by address ----------

  const addAddr = $('#add-addr');
  const addName = $('#add-name');
  const addErr = $('#add-error');

  function showAddError(msg) {
    addErr.hidden = !msg;
    addErr.querySelector('span').textContent = msg || '';
    addAddr.setAttribute('aria-invalid', msg ? 'true' : 'false');
  }

  $('#add-link').addEventListener('click', () => {
    if (isOpen(addPop)) {
      closeLayer(addPop);
      return;
    }
    placePop(addPop, $('#add-link'), 'above');
    openLayer(addPop, $('#add-link'), addAddr);
  });

  addAddr.addEventListener('input', () => {
    const has = addAddr.value.trim().length > 0;
    $('#add-name-wrap').classList.toggle('is-open', has);
    addName.tabIndex = has ? 0 : -1;
    if (!addErr.hidden) showAddError('');
  });

  addPop.addEventListener('submit', async (e) => {
    e.preventDefault();
    const addr = addAddr.value.trim();
    const name = addName.value.trim();
    const m = /^(\[[0-9a-f:]+\]|[a-z0-9.-]+):(\d{1,5})$/i.exec(addr);
    if (!addr) {
      showAddError('Type the address shown on the other device, like 192.168.1.50:9000');
      addAddr.focus();
      return;
    }
    if (!m || Number(m[2]) < 1 || Number(m[2]) > 65535) {
      showAddError('Use an address and port, like 192.168.1.50:9000');
      addAddr.focus();
      return;
    }
    const btn = $('#add-submit');
    if (btn.getAttribute('aria-disabled') === 'true') return;
    btn.setAttribute('aria-disabled', 'true');
    btn.replaceChildren(el('span', { class: 'spinner', 'aria-hidden': 'true' }), el('span', { text: 'Adding' }));
    try {
      const peer = await apiPostJSON('/api/peers', { addr, name });
      if (peer && peer.id && !S.peers.some((p) => p.id === peer.id)) S.peers.push(peer);
      renderPeers();
      closeLayer(addPop);
      addAddr.value = '';
      addName.value = '';
      $('#add-name-wrap').classList.remove('is-open');
      addName.tabIndex = -1;
      showAddError('');
      toast(`Added ${(peer && peer.name) || addr}`);
    } catch (err) {
      showAddError(sentence(err.message));
    } finally {
      btn.removeAttribute('aria-disabled');
      btn.replaceChildren(el('span', { text: 'Add device' }));
    }
  });

  // ---------- Pairing: the same six digits on two screens ----------

  const pairEl = $('#pair');
  const pairGone = new Set(); // finished or waved away; late events about them are ignored
  let pairAbort = false; // cancelled before the node had an id for it

  function startPairing(peer, trigger) {
    S.pairing = { id: '', state: 'starting', peer_name: peer.name || peerAddr(peer) };
    pairAbort = false;
    showPairing(trigger);
    apiPostJSON('/api/pairings', { peer_id: peer.id }).then(onPairing, (err) => {
      if (!S.pairing || S.pairing.state !== 'starting') return;
      S.pairing = { ...S.pairing, state: 'failed', reason: err.code === 'PAIRING_BUSY' ? 'BUSY' : 'UNREACHABLE' };
      renderPairing();
    });
  }

  function onPairing(p) {
    if (!p || !p.id || pairGone.has(p.id)) return;
    if (pairAbort && !p.incoming) {
      pairAbort = false;
      pairGone.add(p.id);
      apiPostJSON(`/api/pairings/${encodeURIComponent(p.id)}`, { match: false }).catch(() => {});
      return;
    }
    const cur = S.pairing;
    // The reply to "start" can arrive after the events it caused.
    if (cur && cur.id === p.id && PAIR_ORDER[p.state] < PAIR_ORDER[cur.state]) return;
    if (!cur && PAIR_ORDER[p.state] > 1) return;
    S.pairing = p;
    if (isOpen(pairEl)) renderPairing();
    else if (!isOpen(offerEl)) showPairing();
  }

  function showPairing(trigger) {
    renderPairing();
    openLayer(pairEl, trigger, pairEl.querySelector('.btn-primary') || undefined);
  }

  const pairCopy = {
    starting: (who) => [`Contacting ${who}`, 'Both screens will show the same code'],
    compare: (who, p) => [p.incoming ? `${who} wants to pair` : `Does ${who} show this code?`, p.incoming ? 'Only say yes if its screen shows this code' : 'Look at its screen before you answer'],
    confirmed: (who) => [`Waiting for ${who}`, 'Someone has to say yes there too'],
    paired: (who) => [`Paired with ${who}`, 'Its files now arrive without asking'],
    DECLINED: (who) => [`Not paired with ${who}`, 'The codes differed, or someone cancelled'],
    EXPIRED: (who) => [`Not paired with ${who}`, 'Nobody answered in time'],
    LOST: (who) => [`Lost contact with ${who}`, 'Try again when it is back'],
    NOT_SAVED: () => ["Couldn't save the pairing", 'Check that this disk has space'],
    BUSY: (who) => [`${who} is busy`, 'A pairing is already on screen there or here'],
    UNREACHABLE: (who) => [`Couldn't reach ${who}`, 'Check that LANShare is open there'],
  };

  function renderPairing() {
    const p = S.pairing;
    if (!p) return;
    const who = p.peer_name || 'That device';
    pairEl.dataset.state = p.state;
    for (const id of ['#pair-a', '#pair-b']) if (!$(id).firstChild) $(id).append(deviceSVG());
    $('#pair-me').textContent = S.node ? S.node.name : 'This device';
    $('#pair-them').textContent = who;
    pairEl.querySelector('.duo').classList.toggle('is-moving', p.state === 'starting' || p.state === 'confirmed');
    const mid = $('#pair-mid');
    const look = { paired: ['is-ok draw', 'check'], failed: ['is-muted', 'x'] }[p.state] || ['', 'shield'];
    if (mid.dataset.look !== look[1]) {
      mid.dataset.look = look[1];
      mid.className = `duo-mid ${look[0]}`;
      mid.replaceChildren(icon(look[1]));
    }
    const code = $('#pair-code');
    const digits = p.code || '······';
    if (code.dataset.code !== digits && p.state !== 'failed') {
      code.dataset.code = digits;
      code.setAttribute('role', 'img');
      code.setAttribute('aria-label', p.code ? `Code ${[...p.code].join(' ')}` : 'Waiting for the code');
      code.replaceChildren(...[...digits].map((d, i) => el('span', { class: p.code ? null : 'is-wait', style: `--i:${i}`, text: d })));
    }
    const [title, sub] = (pairCopy[p.state === 'failed' ? p.reason : p.state] || pairCopy.LOST)(who, p);
    $('#pair-title').textContent = title;
    $('#pair-sub').textContent = sub;
    const actions = $('#pair-actions');
    const key = `${p.id}|${p.state}`;
    if (actions.dataset.key === key) return;
    actions.dataset.key = key;
    const btn = (cls, text, fn) => {
      const b = el('button', { class: `btn ${cls}`, type: 'button', text });
      b.addEventListener('click', fn);
      return b;
    };
    if (p.state === 'compare') {
      actions.replaceChildren(btn('btn-secondary', 'No', hidePairing), btn('btn-primary', 'Same code', () => answerPairing(p)));
    } else if (p.state === 'paired' || p.state === 'failed') {
      actions.replaceChildren(btn('btn-primary', p.state === 'paired' ? 'Done' : 'Close', hidePairing));
    } else {
      actions.replaceChildren(btn('btn-secondary', 'Cancel', hidePairing));
    }
    if (isOpen(pairEl)) requestAnimationFrame(() => actions.lastElementChild.focus({ preventScroll: true }));
  }

  function answerPairing(p) {
    onPairing({ ...p, state: 'confirmed' });
    apiPostJSON(`/api/pairings/${encodeURIComponent(p.id)}`, { match: true }).catch(() => onPairing({ ...p, state: 'failed', reason: 'LOST' }));
  }

  // Closing it while it is still open means no.
  function hidePairing() {
    const p = S.pairing;
    S.pairing = null;
    if (p && p.id) pairGone.add(p.id);
    if (p && p.state === 'starting') pairAbort = true;
    else if (p && (p.state === 'compare' || p.state === 'confirmed')) {
      apiPostJSON(`/api/pairings/${encodeURIComponent(p.id)}`, { match: false }).catch(() => {});
    }
    closeLayer(pairEl);
    setTimeout(pumpOffers, 450);
  }

  // ---------- Paired devices ----------

  const pairedSheet = $('#paired-sheet');

  function applyTrusted(devices) {
    S.trusted = devices || [];
    renderPaired();
    renderPairRow();
  }

  function autoSwitch(d) {
    const sw = el('button', { class: 'switch', type: 'button', role: 'switch', 'aria-checked': String(d.auto_accept), 'aria-label': `Accept files from ${d.name} without asking` });
    sw.addEventListener('click', async () => {
      const on = sw.getAttribute('aria-checked') !== 'true';
      sw.setAttribute('aria-checked', String(on));
      try {
        await apiPostJSON(`/api/trusted/${encodeURIComponent(d.fingerprint)}`, { auto_accept: on });
      } catch (err) {
        sw.setAttribute('aria-checked', String(!on));
        toast(`Couldn't change it: ${sentence(err.message)}`);
      }
    });
    return sw;
  }

  async function unpair(d) {
    try {
      await apiPostJSON(`/api/trusted/${encodeURIComponent(d.fingerprint)}`, null, 'DELETE');
      toast(`${d.name} will be asked about again`);
    } catch (err) {
      toast(`Couldn't unpair: ${sentence(err.message)}`);
    }
  }

  // Rows stay while they only change, so a switch keeps its focus and its slide.
  function renderPaired() {
    const n = S.trusted.length;
    $('#paired-open').hidden = !n;
    $('#paired-count').textContent = String(n);
    const list = $('#paired-list');
    if (!n) {
      list.replaceChildren();
      if (isOpen(pairedSheet)) closeLayer(pairedSheet);
      return;
    }
    const prev = new Map([...list.children].map((r) => [r.dataset.key, r]));
    const rows = S.trusted.map((d, i) => {
      let li = prev.get(d.fingerprint);
      if (!li) {
        const drop = el('button', { class: 'icon-btn', type: 'button', 'aria-label': `Unpair ${d.name}` }, icon('x'));
        drop.addEventListener('click', () => unpair(d));
        li = el('li', { class: 'file-row', 'data-key': d.fingerprint, style: `--i:${Math.min(i, 12)}` },
          el('span', { class: 'head-dev', 'aria-hidden': 'true' }),
          el('span', { class: 'fr-text' }, el('span', { class: 'fr-name' }), el('span', { class: 'fr-meta' })), autoSwitch(d), drop);
        li.querySelector('.head-dev').append(deviceSVG());
      }
      li.querySelector('.fr-name').textContent = d.name;
      li.querySelector('.fr-meta').textContent = d.auto_accept ? "Doesn't ask" : 'Asks first';
      li.querySelector('.switch').setAttribute('aria-checked', String(d.auto_accept));
      return li;
    });
    if (rows.length !== list.children.length || rows.some((r, i) => r !== list.children[i])) list.replaceChildren(...rows);
  }

  $('#paired-open').addEventListener('click', () => {
    closeLayer(nodePop, false);
    openLayer(pairedSheet, $('#me'));
  });

  // ---------- Phones ----------

  const phonesSheet = $('#phones-sheet');
  const askEl = $('#phone-ask');
  const MAX_CODES = 5; // about ten minutes of an open drawer, then a click asks for the next one
  let codes = 0;
  let wantCode = false;
  let codeBusy = false;
  let codeError = null;

  function applyPhones(d) {
    const before = S.phones.phones.length;
    S.phones = { invite: d.invite || null, asking: d.asking || null, phones: d.phones || [] };
    if (S.phones.phones.length > before) wantCode = false;
    if (isOpen(askEl) && !S.phones.asking) {
      closeLayer(askEl);
      setTimeout(pumpOffers, 450);
    } else pumpOffers();
    renderPhones();
  }

  function openPhones() {
    codes = 0;
    codeError = null;
    wantCode = !S.phones.phones.length;
    openLayer(phonesSheet, $('#me'));
    renderPhones();
  }

  function leavePhones() {
    wantCode = false;
    if (S.phones.invite) apiPostJSON('/api/phones', null, 'DELETE').catch(() => {});
  }

  async function newCode() {
    codeBusy = true;
    codes += 1;
    try {
      applyPhones(await apiPostJSON('/api/phones', null));
      codeError = null;
    } catch (err) {
      codeError = err;
    }
    codeBusy = false;
    // The drawer may have closed while the code was on its way.
    if (!isOpen(phonesSheet)) leavePhones();
    renderPhones();
  }

  function showPhoneAsk() {
    setArt($('#ask-a'), true);
    setArt($('#ask-b'), false);
    $('#ask-title').textContent = `${S.phones.asking.name} wants to connect`;
    // The safe answer has the focus, so a stray Enter lets nobody in.
    openLayer(askEl, document.activeElement, $('#ask-no'));
  }

  async function answerPhone(allow) {
    const p = S.phones.asking;
    if (!p) return;
    try {
      await apiPostJSON(`/api/phones/${encodeURIComponent(p.id)}`, { allow });
    } catch {
      toast(`${p.name} stopped waiting`);
      closeLayer(askEl);
    }
  }

  async function dropPhone(p) {
    try {
      await apiPostJSON(`/api/phones/${encodeURIComponent(p.id)}`, null, 'DELETE');
    } catch (err) {
      toast(`Couldn't disconnect it: ${sentence(err.message)}`);
    }
  }

  function renderPhones() {
    const { invite, asking, phones } = S.phones;
    $('#phones-label').textContent = phones.length ? 'Phones' : 'Connect a phone';
    $('#phones-count').textContent = phones.length ? String(phones.length) : '';
    if (!isOpen(phonesSheet)) return;
    $('#phones-title').textContent = phones.length ? 'Phones' : 'Connect a phone';

    const hidden = !!(S.node && S.node.ghost);
    if (wantCode && !hidden && !invite && !asking && !codeBusy && !codeError && codes < MAX_CODES) newCode();
    if (invite) {
      const edge = invite.qr_size + 8; // the quiet zone cameras need
      $('#qr').setAttribute('viewBox', `-4 -4 ${edge} ${edge}`);
      $('#qr path').setAttribute('d', invite.qr_path);
    }
    let v;
    if (hidden) v = ['off', "You're hidden", "Phones can't connect in ghost mode", 'Turn off ghost mode'];
    else if (asking) v = ['wait', `${asking.name} is asking`, ''];
    else if (invite) v = ['live', "Scan with the phone's camera", 'Both need to be on the same Wi-Fi'];
    else if (codeError) v = ['off', codeError.code === 'NO_NETWORK' ? 'No network' : "Couldn't make a code", codeError.code === 'NO_NETWORK' ? 'Join a Wi-Fi network first' : sentence(codeError.message), 'Try again'];
    else if (codeBusy) v = ['wait', 'Making a code', ''];
    else if (phones.length) v = ['off', '', '', 'Connect another phone'];
    else v = ['wait', 'This code ran out', '', 'New code'];
    $('#qr-box').dataset.state = v[0];
    $('#qr-title').textContent = v[1];
    $('#qr-sub').textContent = v[2];
    const b = $('#qr-btn');
    b.hidden = !v[3];
    b.textContent = v[3] || '';

    const list = $('#phones-list');
    const prev = new Map([...list.children].map((r) => [r.dataset.key, r]));
    list.replaceChildren(...phones.map((p) => {
      let li = prev.get(p.id);
      if (li) return li;
      const drop = el('button', { class: 'text-btn', type: 'button', text: 'Disconnect', 'aria-label': `Disconnect ${p.name}` });
      drop.addEventListener('click', () => dropPhone(p));
      li = el('li', { class: 'file-row', 'data-key': p.id }, el('span', { class: 'head-dev', 'aria-hidden': 'true' }),
        el('span', { class: 'fr-text' }, el('span', { class: 'fr-name', text: p.name }), el('span', { class: 'fr-meta', text: 'Connected' })), drop);
      li.querySelector('.head-dev').append(phoneSVG());
      return li;
    }));
  }

  $('#qr-btn').addEventListener('click', async () => {
    if (S.node && S.node.ghost) {
      setGhost(false);
      await ghostQueue; // the node refuses a code until it is visible again
      if (!isOpen(phonesSheet)) return;
    }
    codes = 0;
    codeError = null;
    wantCode = true;
    renderPhones();
  });
  $('#phones-open').addEventListener('click', () => {
    closeLayer(nodePop, false);
    openPhones();
  });
  $('#add-phone').addEventListener('click', () => {
    closeLayer(addPop, false);
    openPhones();
  });
  $('#ask-yes').addEventListener('click', () => answerPhone(true));
  $('#ask-no').addEventListener('click', () => answerPhone(false));

  // The peer drawer's one line about trust: an offer to pair, or the switch once paired.
  function renderPairRow() {
    const peer = currentPeer();
    if (!peer) return;
    const row = $('#pair-row');
    const d = S.trusted.find((t) => t.fingerprint === peer.fingerprint);
    $('#peer-warn').hidden = !peer.name_borrowed;
    $('#peer-warn span').textContent = `This isn't the ${peer.name} you paired with. It only uses the same name`;
    const key = `${peer.id}|${d ? d.fingerprint : ''}`;
    if (row.dataset.key !== key) {
      row.dataset.key = key;
      row.classList.toggle('is-paired', !!d);
      const text = el('span', { class: 'fr-text' }, el('span', { class: 'fr-name', text: d ? 'Paired' : 'Is this device yours?' }),
        el('span', { class: 'fr-meta', text: d ? 'Accept its files without asking' : 'Pair it and its files stop asking' }));
      if (d) row.replaceChildren(icon('shield-check'), text, autoSwitch(d));
      else {
        const btn = el('button', { class: 'btn', type: 'button', text: 'Pair' });
        btn.addEventListener('click', () => startPairing(currentPeer() || peer, btn));
        row.replaceChildren(icon('shield'), text, btn);
      }
    } else if (d) row.querySelector('.switch').setAttribute('aria-checked', String(d.auto_accept));
  }

  // ---------- Peer drawer ----------

  function currentPeer() {
    return S.peers.find((p) => p.id === S.openPeerId) || null;
  }

  function renderPeerSheetHead() {
    const peer = currentPeer();
    if (!peer) return;
    const head = $('#peer-head-dev');
    if (!head.firstChild) head.append(deviceSVG());
    $('#peer-title').textContent = peer.name || peerAddr(peer);
    $('#peer-meta').textContent = `${peerAddr(peer)} · ${peer.manual ? 'Added by you' : 'Found on this network'}`;
    renderPairRow();
  }

  function openPeer(id, trigger) {
    S.openPeerId = id;
    const peer = currentPeer();
    if (!peer) return;
    renderPeerSheetHead();
    const art = $('#dz-art');
    if (!art.firstChild) art.append(dropArt());
    openLayer(peerSheet, trigger, $('#dz-pick'));
    S.openPeerId = id;
    loadFiles(peer);
  }

  async function loadFiles(peer) {
    const cached = S.files.get(peer.id);
    if (!cached || cached.status !== 'ok') S.files.set(peer.id, { status: 'loading', files: [] });
    renderFiles();
    try {
      const data = await apiGet(`/api/peers/${encodeURIComponent(peer.id)}/files`);
      S.files.set(peer.id, { status: 'ok', files: data.files || [] });
    } catch (err) {
      S.files.set(peer.id, { status: 'error', files: [], error: err.message });
    }
    if (S.openPeerId === peer.id) renderFiles();
  }

  function pullFor(peer, file) {
    const id = S.pullKeys.get(`${peer.id}|${file.rel_path}`);
    if (id && S.transfers.has(id)) return S.transfers.get(id);
    const addr = peerAddr(peer);
    let best = null;
    for (const j of S.transfers.values()) {
      if (j.kind !== 'pull' || j.direction !== 'recv') continue;
      if (j.file_name !== file.name) continue;
      if (j.peer_id !== peer.id && j.peer_addr !== addr) continue;
      if (S.dismissed.has(j.transfer_id) && !ACTIVE.has(j.state)) continue;
      if (!best || toMs(j.created_at) > toMs(best.created_at)) best = j;
    }
    return best;
  }

  function skeleton() {
    return el('li', { class: 'skeleton-row', 'aria-hidden': 'true' },
      el('span', { class: 'sk', style: 'width:30px;height:36px;border-radius:7px' }),
      el('span', { style: 'flex:1;display:flex;flex-direction:column;gap:8px' },
        el('span', { class: 'sk', style: 'width:58%;height:12px' }),
        el('span', { class: 'sk', style: 'width:32%;height:10px' })),
      el('span', { class: 'sk', style: 'width:36px;height:36px;border-radius:50%' }));
  }

  function renderFiles() {
    const peer = currentPeer();
    const list = $('#peer-files');
    const title = $('#files-title');
    if (!peer) return;
    const entry = S.files.get(peer.id) || { status: 'loading', files: [] };
    title.hidden = false;
    if (entry.status === 'loading') {
      list.setAttribute('aria-busy', 'true');
      list.replaceChildren(skeleton(), skeleton(), skeleton());
      return;
    }
    list.removeAttribute('aria-busy');
    if (entry.status === 'error') {
      title.hidden = true;
      const retry = el('button', { class: 'btn btn-secondary', type: 'button' }, icon('refresh'), el('span', { text: 'Try again' }));
      retry.addEventListener('click', () => loadFiles(peer));
      list.replaceChildren(el('li', { class: 'empty is-error' },
        el('span', { class: 'empty-icon' }, icon('alert')),
        el('p', { class: 'empty-title', text: `Couldn't reach ${peer.name || 'this device'}` }),
        el('p', { class: 'empty-sub', text: 'It may be off or on another network. Sending to it can still work once it is back.' }),
        retry));
      return;
    }
    if (!entry.files.length) {
      title.hidden = true;
      list.replaceChildren(el('li', { class: 'empty' },
        folderSVG(),
        el('p', { class: 'empty-title', text: 'Nothing shared yet' }),
        el('p', { class: 'empty-sub', text: `Files ${peer.name || 'they'} put in their shared folder show up here` })));
      return;
    }
    const prev = new Map([...list.querySelectorAll('.file-row')].map((r) => [r.dataset.rel, r]));
    const rows = entry.files.map((f, i) => fileRow(peer, f, i, prev.get(f.rel_path)));
    list.replaceChildren(...rows);
  }

  function fileRow(peer, f, i, old) {
    const job = pullFor(peer, f);
    const row = old || el('li', { class: 'file-row', 'data-rel': f.rel_path, style: `--i:${i}` });
    if (old) row.style.animation = 'none';
    const state = job ? job.state : null;
    const meta = el('span', { class: 'fr-meta' });
    let action;
    if (job && ACTIVE.has(state)) {
      const p = pct(job.bytes_transferred, job.file_size || f.size);
      const label = state === 'transferring' ? `${Math.round(p * 100)}%`
        : state === 'verifying' ? 'Checking' : state === 'retrying' ? 'Retrying' : 'Starting';
      meta.append(el('span', { class: 'mini-bar' }, el('span', { style: `--p:${state === 'verifying' ? 1 : p.toFixed(3)}` })), el('span', { text: label }));
      action = el('button', { class: 'icon-btn', type: 'button', 'aria-label': `Cancel ${f.name}` }, icon('x'));
      action.addEventListener('click', () => cancelTransfer(job.transfer_id));
    } else {
      if (job && state === 'completed') {
        meta.classList.add('is-ok');
        meta.append(icon('shield-check'), el('span', { text: job.verified ? 'Saved and verified' : 'Saved' }));
      } else if (job && state === 'failed') {
        meta.classList.add('is-bad');
        meta.append(icon('alert'), el('span', { text: humanError(job) }));
      } else {
        meta.append(el('span', { text: fmtBytes(f.size) }));
        const when = fmtWhen(f.mod_time_unix);
        if (when) meta.append(el('span', { class: 'dot', text: '·' }), el('span', { text: when }));
      }
      action = el('button', { class: 'icon-btn', type: 'button', 'aria-label': `Download ${f.name}` }, icon('download'));
      action.addEventListener('click', () => startPull(peer, f, action));
    }
    const text = el('span', { class: 'fr-text' }, el('span', { class: 'fr-name', text: f.name, title: f.rel_path }), meta);
    const kids = [badgeSVG(f.name), text];
    if (job) {
      const more = el('button', { class: 'row-more', type: 'button', 'aria-label': `Details for ${f.name}` }, icon('info'));
      more.addEventListener('click', () => openTransfer(job.transfer_id, more));
      kids.push(more);
    }
    kids.push(action);
    row.replaceChildren(...kids);
    return row;
  }

  async function startPull(peer, f, btn) {
    if (btn.getAttribute('aria-disabled') === 'true') return;
    btn.setAttribute('aria-disabled', 'true');
    btn.replaceChildren(el('span', { class: 'spinner', 'aria-hidden': 'true' }));
    try {
      const res = await apiPostJSON('/api/transfers/pull', { peer_id: peer.id, peer_addr: peerAddr(peer), rel_path: f.rel_path });
      const job = res.job || {};
      const id = res.transfer_id || job.transfer_id;
      const known = S.transfers.get(id) || {};
      const merged = {
        direction: 'recv',
        kind: 'pull',
        peer_id: peer.id,
        peer_name: peer.name,
        peer_addr: peerAddr(peer),
        file_name: f.name,
        state: res.state || 'queued',
        created_at: new Date().toISOString(),
        ...job,
        ...known,
        file_size: known.file_size || job.file_size || f.size || 0,
        transfer_id: id,
      };
      S.transfers.set(id, merged);
      S.pullKeys.set(`${peer.id}|${f.rel_path}`, id);
      S.dismissed.delete(id);
      renderTransfers();
    } catch (err) {
      toast(`Couldn't start: ${sentence(err.message)}`);
      renderFiles();
    }
  }

  const dropzone = $('#dropzone');
  const mineZone = $('#mine-zone');
  const fileInput = $('#file-input');
  const folderInput = $('#folder-input');
  let picking = null; // the drop zone a picker was opened from

  for (const zone of [dropzone, mineZone]) {
    zone.addEventListener('click', (e) => {
      picking = zone;
      (e.target.closest('[data-folder]') ? folderInput : fileInput).click();
    });
  }
  for (const input of [fileInput, folderInput]) {
    input.addEventListener('change', () => {
      const items = [...input.files].map((file) => ({ file, path: file.webkitRelativePath || file.name }));
      input.value = '';
      take(picking, items);
    });
  }

  const MAX_FILES = 1000;
  const JUNK = /^(thumbs\.db|desktop\.ini|\.ds_store)$/i;

  // Files for a drop zone, or for a device when they were dropped straight onto it.
  function take(zone, all, onPeer) {
    const items = all.filter((x) => !JUNK.test(x.file.name));
    if (!items.length) {
      toast(all.length ? 'Nothing to send in there' : 'That folder is empty');
      return;
    }
    if (items.length > MAX_FILES) {
      toast(`That's ${items.length} files. ${MAX_FILES} at a time is the most`);
      return;
    }
    if (zone === mineZone) {
      addShared(items);
      return;
    }
    const peer = onPeer || currentPeer();
    if (peer) startPush(peer, items);
  }

  function uploadForm(items) {
    const form = new FormData();
    for (const { file, path } of items) {
      form.append('path', path);
      form.append('file', file, file.name);
    }
    return form;
  }

  // Entries must be taken while the drop event runs; reading folders can wait.
  function readDrop(dt) {
    const entries = [...dt.items].filter((i) => i.kind === 'file').map((i) => (i.webkitGetAsEntry ? i.webkitGetAsEntry() : null));
    const plain = [...dt.files].map((file) => ({ file, path: file.name }));
    if (!entries.some((x) => x && x.isDirectory)) return Promise.resolve(plain);
    const out = [];
    const walk = async (entry, dir) => {
      if (!entry || out.length > MAX_FILES) return;
      if (entry.isFile) {
        const file = await new Promise((ok, no) => entry.file(ok, no));
        out.push({ file, path: dir + entry.name });
        return;
      }
      const reader = entry.createReader();
      for (;;) {
        const some = await new Promise((ok, no) => reader.readEntries(ok, no));
        if (!some.length) return;
        for (const x of some) await walk(x, `${dir}${entry.name}/`);
      }
    };
    return entries.reduce((p, x) => p.then(() => walk(x, '')), Promise.resolve()).then(() => out);
  }

  // ---------- Pushing ----------

  async function startPush(peer, items) {
    const batch = items.length > 1 || items[0].path.includes('/');
    const tops = new Set(items.map((x) => (x.path.includes('/') ? x.path.split('/')[0] : null)));
    const bytes = items.reduce((sum, x) => sum + x.file.size, 0);
    S.pendingSeq += 1;
    const localId = `local-${S.pendingSeq}`;
    const job = {
      transfer_id: localId,
      local: true,
      direction: 'send',
      kind: 'push',
      peer_id: peer.id,
      peer_name: peer.name,
      peer_addr: peerAddr(peer),
      file_name: !batch ? items[0].file.name : tops.size === 1 && !tops.has(null) ? [...tops][0] : `${items.length} files`,
      file_size: bytes,
      ...(batch ? { batch_count: items.length, batch_bytes: bytes, names: items.slice(0, 2).map((x) => x.file.name) } : {}),
      bytes_transferred: 0,
      // The node holds this request open until the receiver answers the offer.
      state: 'awaiting_accept',
      created_at: new Date().toISOString(),
    };
    const abort = new AbortController();
    S.pushAborts.set(localId, abort);
    S.transfers.set(localId, job);
    if (isOpen(peerSheet)) closeLayer(peerSheet, false);
    openTransfer(localId);
    // The device goes first: the node reads the form in order.
    const form = new FormData();
    form.append('peer_id', peer.id);
    form.append('peer_addr', peerAddr(peer));
    for (const [k, v] of uploadForm(items)) form.append(k, v);
    const adopt = (id, extra) => {
      S.transfers.delete(localId);
      const known = S.transfers.get(id) || {};
      S.transfers.set(id, { ...job, local: false, names: null, ...extra, ...known, transfer_id: id, seen_at: Date.now() });
      if (S.txFocus === localId) S.txFocus = id;
      renderTransfers();
    };
    try {
      const res = await apiPostForm('/api/transfers/push', form, abort.signal);
      const id = res.transfer_id || (res.job && res.job.transfer_id);
      adopt(id, { state: res.state || 'handshaking', ...(res.job || {}) });
    } catch (err) {
      // A declined or expired offer comes back as an error, but the node also
      // reports the real job over SSE. Prefer that record.
      const real = realJobFor(job);
      if (real) adopt(real.transfer_id, {});
      else if (abort.signal.aborted) {
        S.transfers.set(localId, { ...job, state: 'cancelled', completed_at: new Date().toISOString() });
        renderTransfers();
      } else {
        S.transfers.set(localId, { ...job, state: 'failed', error: err.message, completed_at: new Date().toISOString() });
        renderTransfers();
      }
    } finally {
      S.pushAborts.delete(localId);
    }
  }

  // The node may stage an upload as "name (1).ext" when the name is taken.
  const baseName = (n) => String(n || '').replace(/ \(\d+\)(?=\.[^.]*$|$)/, '');
  const uploadKey = (j) => (j.batch_count ? `${j.batch_count}|${j.batch_bytes || 0}` : `${baseName(j.file_name)}|${Number(j.file_size)}`);
  const sameUpload = (a, b) => uploadKey(a) === uploadKey(b);

  // The node's own record of a push this page started, if it has one yet.
  function realJobFor(local) {
    const since = toMs(local.created_at) - 3000;
    let best = null;
    for (const j of S.transfers.values()) {
      if (j.local || j.direction !== 'send' || !sameUpload(j, local)) continue;
      if (toMs(j.created_at) < since) continue;
      if (!best || toMs(j.created_at) > toMs(best.created_at)) best = j;
    }
    return best;
  }

  function pendingPushFor(j) {
    for (const t of S.transfers.values()) {
      if (t.local && t.direction === 'send' && sameUpload(t, j) && S.pushAborts.has(t.transfer_id)) return t;
    }
    return null;
  }

  // ---------- Drag and drop ----------

  let dragDepth = 0;
  const hasFiles = (e) => e.dataTransfer && [...(e.dataTransfer.types || [])].includes('Files');

  function setOver(target) {
    for (const p of document.querySelectorAll('.peer.is-over')) if (p !== target) p.classList.remove('is-over');
    $('#me').classList.toggle('is-over', !!target && target.id === 'me');
    if (target && target.matches('.peer')) target.classList.add('is-over');
    for (const zone of [dropzone, mineZone]) zone.classList.toggle('is-over', target === zone);
  }

  function dropTarget(e) {
    const t = e.target instanceof Element ? e.target : null;
    if (isOpen(peerSheet)) return t && t.closest('#peer-sheet') ? dropzone : null;
    if (isOpen(mineSheet)) return t && t.closest('#mine-sheet') ? mineZone : null;
    if (PANELS.some(isOpen) || MODALS.some(isOpen)) return null;
    return t ? t.closest('.peer, #me') : null;
  }

  window.addEventListener('dragenter', (e) => {
    if (!hasFiles(e)) return;
    e.preventDefault();
    dragDepth += 1;
    if (!isOpen(peerSheet) && !MODALS.some(isOpen) && S.peers.length) document.body.classList.add('is-dragging');
  });
  window.addEventListener('dragover', (e) => {
    if (!hasFiles(e)) return;
    e.preventDefault();
    const t = dropTarget(e);
    e.dataTransfer.dropEffect = t ? 'copy' : 'none';
    setOver(t);
  });
  window.addEventListener('dragleave', (e) => {
    if (!hasFiles(e)) return;
    dragDepth = Math.max(0, dragDepth - 1);
    if (dragDepth === 0 || !e.relatedTarget) {
      dragDepth = 0;
      document.body.classList.remove('is-dragging');
      setOver(null);
    }
  });
  window.addEventListener('drop', (e) => {
    if (!hasFiles(e)) return;
    e.preventDefault();
    dragDepth = 0;
    document.body.classList.remove('is-dragging');
    const t = dropTarget(e);
    setOver(null);
    const files = e.dataTransfer.files;
    if (!t || !files || !files.length) {
      if (!isOpen(peerSheet) && files && files.length) toast(S.peers.length ? 'Drop it on a device' : 'Add a device first');
      return;
    }
    const onZone = t === dropzone || t === mineZone;
    const peer = t === dropzone ? currentPeer() : S.peers.find((p) => p.id === t.dataset.id);
    // Dropping on your own device shares the files.
    if (t.id === 'me') openMine($('#me'));
    else if (!peer && t !== mineZone) return;
    if (onZone) {
      t.classList.add('is-caught');
      setTimeout(() => t.classList.remove('is-caught'), 700);
    }
    readDrop(e.dataTransfer)
      .then((items) => take(t.id === 'me' ? mineZone : t, items, peer))
      .catch(() => toast("Couldn't read that folder"));
  });

  // ---------- Transfers: pill, sheet, cancel ----------

  function visibleTransfers() {
    const gone = (j) => S.dismissed.has(j.transfer_id) || (j.members && j.members.every((m) => S.dismissed.has(m.transfer_id)));
    return views()
      .filter((j) => ACTIVE.has(j.state) || !gone(j))
      .sort((a, b) => toMs(a.created_at) - toMs(b.created_at));
  }

  function activeTransfers() {
    return views().filter((j) => ACTIVE.has(j.state));
  }

  function renderTransfers() {
    for (const t of [...S.transfers.values()]) {
      if (!t.local || !S.pushAborts.has(t.transfer_id)) continue;
      const real = realJobFor(t);
      if (!real) continue;
      S.transfers.delete(t.transfer_id);
      if (S.txFocus === t.transfer_id) S.txFocus = real.transfer_id;
    }
    renderPeers();
    renderPill();
    if (isOpen(sheetEl)) renderSheet();
    if (isOpen(peerSheet)) renderFiles();
  }

  function pendingOffers() {
    const now = Date.now();
    return [...S.offers.values()].filter((o) => o.status === 'pending' && toMs(o.expires_at) > now);
  }

  function renderPill() {
    const pill = $('#pill');
    const text = $('#pill-text');
    const active = activeTransfers();
    const offers = pendingOffers().filter((o) => S.offerHidden.has(o.transfer_id));
    const covered = PANELS.some(isOpen) || MODALS.some(isOpen);
    const waiting = pendingOffers().length;
    document.title = waiting ? `(${waiting}) LANShare` : 'LANShare';
    pill.classList.remove('is-offer', 'is-warn');
    if (covered || (!active.length && !offers.length)) {
      pill.hidden = true;
      return;
    }
    pill.hidden = false;
    if (offers.length) {
      const o = offers[0];
      const left = Math.max(0, Math.ceil((toMs(o.expires_at) - Date.now()) / 1000));
      const total = Math.max(1, (toMs(o.expires_at) - toMs(o.created_at)) / 1000);
      pill.classList.add('is-offer');
      pill.style.setProperty('--p', (left / total).toFixed(3));
      text.replaceChildren(`${o.sender_name || 'Someone'} wants to send ${o.batch_count > 1 ? `${o.batch_count} files` : 'a file'}`, el('span', { class: 'sep', text: '·' }), `${left} s`);
      pill.dataset.kind = 'offer';
      pill.setAttribute('aria-label', `${o.sender_name || 'Someone'} wants to send ${o.file_name}, ${left} seconds left`);
      return;
    }
    let done = 0;
    let total = 0;
    for (const j of active) {
      done += Number(j.bytes_transferred) || 0;
      total += Number(j.file_size) || 0;
    }
    const p = pct(done, total);
    pill.style.setProperty('--p', p.toFixed(3));
    if (active.every((j) => j.state === 'retrying')) pill.classList.add('is-warn');
    const label = active.length === 1 ? active[0].file_name || '1 transfer' : `${active.length} transfers`;
    const j = active[0];
    const suffix = active.length === 1 && (j.state === 'awaiting_accept' || j.state === 'queued') ? 'Waiting' : `${Math.round(p * 100)}%`;
    text.replaceChildren(label, el('span', { class: 'sep', text: '·' }), suffix);
    pill.dataset.kind = 'transfer';
    pill.setAttribute('aria-label', `${label}, ${suffix}. Open transfer`);
  }

  $('#pill').addEventListener('click', () => {
    const pill = $('#pill');
    if (pill.dataset.kind === 'offer') {
      const o = pendingOffers().find((x) => S.offerHidden.has(x.transfer_id));
      if (o) {
        S.offerHidden.delete(o.transfer_id);
        showOffer(o, pill);
      }
      return;
    }
    const active = activeTransfers().sort((a, b) => toMs(a.created_at) - toMs(b.created_at));
    if (active.length) openTransfer(active[0].transfer_id, pill);
  });

  function openTransfer(id, trigger) {
    const view = viewOf(id);
    if (!view) return;
    S.txFocus = view.transfer_id;
    for (const j of [view, ...(view.members || [])]) S.dismissed.delete(j.transfer_id);
    $('#toast').removeAttribute('data-open');
    renderSheet();
    if (!isOpen(sheetEl)) openLayer(sheetEl, trigger);
  }

  // A push the receiver never took: 'declined' or 'expired', else ''.
  function offerOutcome(j) {
    if (j.direction !== 'send' || Number(j.bytes_transferred) > 0) return '';
    const e = String(j.error || '').toLowerCase();
    if (e.includes('expired') || e.includes('timed out')) return 'expired';
    if (e.includes('rejected') || e.includes('declined')) return 'declined';
    return '';
  }

  function humanError(j) {
    const e = String(j.error || '').toLowerCase();
    const who = j.peer_name || 'They';
    if (!e) return 'It stopped before the end';
    if (e.includes('expired')) return `${who} didn't answer in time`;
    if (e.includes('rejected') || e.includes('declined')) return `${who} declined`;
    if (e.includes('verification') || e.includes('mismatch') || e.includes('sha')) return "SHA-256 didn't match what was sent";
    if (e.includes('refused') || e.includes('dial') || e.includes('connect')) return `Couldn't reach ${j.peer_name || 'the device'}`;
    if (e.includes('cancel')) return 'Cancelled';
    return sentence(j.error);
  }

  function isHashFail(j) {
    const e = String(j.error || '').toLowerCase();
    return j.state === 'failed' && (e.includes('verification') || e.includes('mismatch') || e.includes('sha'));
  }

  function okLine(text) {
    return el('span', { class: 'is-ok', style: 'display:inline-flex;gap:6px;align-items:center' }, icon('shield-check'), text);
  }

  function sheetView(j) {
    const recv = j.direction === 'recv';
    const who = j.peer_name || 'the other device';
    const v = { tone: 'ok', mid: 'wifi', midCls: '', moving: false, bar: pct(j.bytes_transferred, j.file_size), indeterminate: false, line: [''], lineCls: '' };
    const outcome = offerOutcome(j);
    if (outcome && !ACTIVE.has(j.state)) {
      v.title = outcome === 'declined' ? `${who} declined` : `${who} didn't answer`;
      v.tone = 'muted';
      v.mid = 'ban';
      v.midCls = 'is-muted';
      v.line = [outcome === 'declined' ? 'Nothing was sent. You can try again.' : 'The offer ran out after 60 s. Nothing was sent.'];
      return v;
    }
    switch (j.state) {
      case 'queued':
        v.title = 'Getting ready';
        v.indeterminate = true;
        v.line = [j.local ? 'Handing the file to the node' : 'Waiting to start'];
        break;
      case 'awaiting_accept':
        v.title = `Waiting for ${who}`;
        v.indeterminate = true;
        v.line = ['They have 60 s to accept'];
        break;
      case 'handshaking':
        v.title = `Connecting to ${who}`;
        v.moving = true;
        v.indeterminate = true;
        v.line = ['Opening a connection'];
        break;
      case 'transferring':
        v.title = recv ? `Receiving from ${who}` : `Sending to ${who}`;
        v.moving = true;
        v.line = [j.members ? `File ${j.index} of ${j.count}, ` : 'Your file is ', el('b', { class: 'is-ok', text: `${Math.round(v.bar * 100)}%` }), ' completed'];
        break;
      case 'retrying':
        v.title = `Reconnecting to ${who}`;
        v.tone = 'warn';
        v.mid = 'refresh';
        v.midCls = 'is-warn';
        v.line = [icon('refresh'), 'Connection dropped, trying again'];
        v.lineCls = 'is-warn';
        break;
      case 'verifying':
        v.title = 'Checking the file';
        v.mid = 'shield';
        v.bar = 1;
        v.line = ['Comparing SHA-256'];
        break;
      case 'completed':
        v.title = recv ? `Received from ${who}` : `Sent to ${who}`;
        v.mid = 'check';
        v.midCls = 'is-ok draw';
        v.bar = 1;
        v.line = [okLine(j.verified ? (j.members ? `All ${j.count} verified` : 'Verified, SHA-256 matches') : recv ? 'Saved' : 'Delivered')];
        break;
      case 'failed':
        v.title = j.members && j.ok ? `${j.ok} of ${j.count} files arrived` : isHashFail(j) ? "The file didn't match" : 'Transfer failed';
        v.tone = 'bad';
        v.mid = 'x';
        v.midCls = 'is-bad';
        v.line = [icon('alert'), humanError(j)];
        v.lineCls = 'is-bad';
        break;
      case 'cancelled':
        v.title = 'Transfer cancelled';
        v.tone = 'muted';
        v.mid = 'ban';
        v.midCls = 'is-muted';
        v.line = [`Stopped at ${fmtBytes(j.bytes_transferred)} of ${fmtBytes(j.file_size)}`];
        break;
      default:
        v.title = j.state ? sentence(j.state.replace(/_/g, ' ')) : 'Transfer';
    }
    return v;
  }

  function renderSheet() {
    let list = visibleTransfers();
    let j = viewOf(S.txFocus);
    if (!j) {
      j = list[list.length - 1];
      if (!j) {
        closeLayer(sheetEl);
        return;
      }
    }
    S.txFocus = j.transfer_id;
    if (!list.some((t) => t.transfer_id === j.transfer_id)) list = [...list, j];
    const tabs = $('#tx-tabs');
    tabs.hidden = list.length < 2;
    if (list.length > 1) {
      tabs.replaceChildren(...list.map((t) => {
        const sel = t.transfer_id === j.transfer_id;
        const b = el('button', { class: 'tx-tab', type: 'button', role: 'tab', 'aria-selected': String(sel), tabindex: sel ? '0' : '-1', text: t.file_name || 'File', title: t.file_name || '' });
        b.addEventListener('click', () => {
          S.txFocus = t.transfer_id;
          renderSheet();
        });
        return b;
      }));
    }
    const v = sheetView(j);
    sheetEl.dataset.tone = v.tone;
    sheetEl.dataset.state = j.state;
    $('#tx-title').textContent = v.title;

    const recv = j.direction === 'recv';
    const me = (S.node && S.node.name) || 'This device';
    const them = j.peer_name || j.peer_addr || 'Other device';
    const devA = $('#tx-dev-a');
    const devB = $('#tx-dev-b');
    setArt(devA, recv && isPhone(j.peer_id));
    setArt(devB, false);
    sheetEl.querySelector('.trust').hidden = isPhone(j.peer_id);
    $('#tx-cap-a').textContent = 'From';
    $('#tx-cap-b').textContent = 'To';
    $('#tx-name-a').textContent = recv ? them : me;
    $('#tx-name-b').textContent = recv ? me : them;
    $('#tx-duo').classList.toggle('is-moving', v.moving);
    const mid = $('#tx-mid');
    const midKey = `${j.transfer_id}|${v.mid}|${v.midCls}`;
    if (mid.dataset.key !== midKey) {
      mid.dataset.key = midKey;
      mid.className = `duo-mid ${v.midCls}`;
      mid.replaceChildren(icon(v.mid));
    }

    const file = $('#tx-file');
    const fileKey = `${j.file_name || ''}|${(j.names || []).slice(0, 2).join('|')}`;
    if (file.dataset.name !== fileKey) {
      file.dataset.name = fileKey;
      file.replaceChildren(badgeFor(j),el('span', { class: 'tx-file-name', text: j.file_name || 'File', title: j.file_name || '' }));
    }

    const bar = $('#tx-bar');
    bar.classList.toggle('is-indeterminate', v.indeterminate);
    $('#tx-fill').style.setProperty('--p', v.bar.toFixed(4));
    if (v.indeterminate) bar.removeAttribute('aria-valuenow');
    else bar.setAttribute('aria-valuenow', String(Math.round(v.bar * 100)));
    const line = $('#tx-line');
    line.className = `tx-line ${v.lineCls}`;
    line.replaceChildren(...v.line);

    const active = ACTIVE.has(j.state);
    const pid = kvRow('Worker PID', j.worker_pid ? String(j.worker_pid) : 'Not started yet', { mono: !!j.worker_pid });
    const hash = j.sha256
      ? kvRow('SHA-256', shortHash(j.sha256), { mono: true, copy: j.sha256, title: j.sha256, cls: isHashFail(j) ? 'is-bad' : j.verified ? 'is-ok' : null })
      : null;
    let rows;
    if (active) {
      const left = j.state === 'transferring' ? fmtEta(j.eta_seconds) || 'Working it out'
        : j.state === 'verifying' ? 'Almost there' : 'Not started yet';
      rows = [
        kvRow('Time left', left),
        kvRow('Speed', fmtSpeed(j.speed_bps) || 'Waiting'),
        kvRow('Size', `${fmtBytes(j.bytes_transferred)} of ${fmtBytes(j.file_size)}`),
        pid,
        j.members ? kvRow('Arrived', `${j.ok} of ${j.count} files`) : hash || kvRow('SHA-256', 'After it lands'),
      ];
    } else if (j.state === 'completed') {
      rows = [
        kvRow('Took', took(j) || 'Under a second'),
        kvRow('Average speed', avgSpeed(j) || 'Instant'),
        kvRow('Size', fmtBytes(j.file_size)),
        pid,
        hash,
        recv && j.file_path ? kvRow('Saved to', j.file_path, { mono: true, title: j.file_path }) : null,
      ];
    } else if (offerOutcome(j)) {
      rows = [
        kvRow('Size', fmtBytes(j.file_size)),
        kvRow('Ended', fmtWhen(j.completed_at || j.updated_at) || 'Just now'),
      ];
    } else {
      rows = [
        kvRow('Got', `${fmtBytes(j.bytes_transferred)} of ${fmtBytes(j.file_size)}`),
        kvRow('Ended', fmtWhen(j.completed_at || j.updated_at) || 'Just now'),
        pid,
        hash,
      ];
    }
    $('#tx-kv').replaceChildren(...rows.filter(Boolean));

    const actions = $('#tx-actions');
    const landed = recv && (j.members ? j.members.find((m) => m.state === 'completed') : j.state === 'completed' && j);
    const key = `${j.transfer_id}|${active}|${landed ? landed.transfer_id : ''}`;
    if (actions.dataset.key !== key) {
      actions.dataset.key = key;
      if (active) {
        const cancel = el('button', { class: 'btn btn-secondary', type: 'button', text: 'Cancel transfer' });
        cancel.addEventListener('click', () => cancelTransfer(j.transfer_id, cancel));
        const hide = el('button', { class: 'btn btn-primary', type: 'button', text: 'Hide' });
        hide.addEventListener('click', () => closeLayer(sheetEl));
        actions.replaceChildren(cancel, hide);
      } else {
        const done = el('button', { class: 'btn btn-primary', type: 'button', text: 'Done' });
        done.addEventListener('click', () => dismissTransfer(j.transfer_id));
        actions.replaceChildren(...(landed ? [foundButton(landed, !!j.members)] : []), done);
      }
    }
  }

  // What to do with a file that arrived: open it, or point at it when it can't or shouldn't be opened.
  function foundButton(j, folderOnly) {
    const reveal = folderOnly || RUNS.test(j.file_name || '');
    const btn = el('button', { class: 'btn btn-secondary', type: 'button', text: reveal ? 'Show in folder' : 'Open' });
    btn.addEventListener('click', () => useReceived(j.transfer_id, reveal ? 'reveal' : 'open'));
    return btn;
  }

  // A hint for which button to offer. The node keeps the real list and refuses on its own.
  const RUNS = /\.(exe|com|bat|cmd|ps1|vbs|js|msi|scr|lnk|url|reg|jar|hta|iso|dll|py)$|^[^.]+$/i;

  async function useReceived(id, how) {
    try {
      await apiPostJSON(`/api/history/${encodeURIComponent(id)}/${how}`);
    } catch (err) {
      if (err.code === 'OPEN_BLOCKED') {
        toast('This kind of file can run programs, so it opens from its folder', { action: 'Show in folder', onAction: () => useReceived(id, 'reveal') });
      } else if (err.code === 'FILE_MISSING') toast('It was moved or deleted since it arrived');
      else toast(sentence(err.message));
    }
  }

  function took(j) {
    const t = (toMs(j.completed_at || j.updated_at) - toMs(j.created_at)) / 1000;
    if (!(t >= 1)) return '';
    return fmtEta(t);
  }

  function avgSpeed(j) {
    const t = (toMs(j.completed_at || j.updated_at) - toMs(j.created_at)) / 1000;
    if (!(t > 0.5) || !j.file_size) return '';
    return fmtSpeed(j.file_size / t);
  }

  function dismissTransfer(id) {
    S.dismissed.add(id);
    const j = S.transfers.get(id);
    if (j && j.local) S.transfers.delete(id);
    const rest = visibleTransfers();
    if (rest.length) {
      S.txFocus = rest[rest.length - 1].transfer_id;
      renderSheet();
    } else {
      closeLayer(sheetEl);
    }
    renderTransfers();
  }

  async function cancelTransfer(id, btn) {
    const j = viewOf(id);
    if (!j) return;
    if (j.local) {
      const abort = S.pushAborts.get(id);
      if (abort) abort.abort();
      upsertTransfer({ transfer_id: id, state: 'cancelled', completed_at: new Date().toISOString() });
      renderTransfers();
      return;
    }
    if (btn) {
      if (btn.getAttribute('aria-disabled') === 'true') return;
      btn.setAttribute('aria-disabled', 'true');
      btn.textContent = 'Cancelling';
    }
    try {
      await apiPostJSON(j.members ? `/api/transfers/batch/${encodeURIComponent(j.batch_id)}/cancel` : `/api/transfers/${encodeURIComponent(id)}/cancel`);
    } catch (err) {
      toast(`Couldn't cancel: ${sentence(err.message)}`);
      if (btn) {
        btn.removeAttribute('aria-disabled');
        btn.textContent = 'Cancel transfer';
      }
    }
  }

  // ---------- Offers ----------

  let ticker = 0;
  function ensureTicker() {
    const need = isOpen(offerEl) || pendingOffers().some((o) => S.offerHidden.has(o.transfer_id));
    if (need && !ticker) ticker = setInterval(tick, 250);
    if (!need && ticker) {
      clearInterval(ticker);
      ticker = 0;
    }
  }

  function tick() {
    const now = Date.now();
    for (const o of S.offers.values()) {
      if (o.status === 'pending' && toMs(o.expires_at) <= now) {
        o.status = 'expired';
        if (S.offerShown === o.transfer_id) renderOffer();
      }
    }
    if (isOpen(offerEl)) renderOfferClock();
    renderPill();
    ensureTicker();
  }

  function pumpOffers() {
    if (MODALS.some(isOpen)) return;
    if (S.pairing) {
      showPairing();
      return;
    }
    if (S.phones.asking) {
      showPhoneAsk();
      return;
    }
    const next = pendingOffers().find((o) => !S.offerHidden.has(o.transfer_id) && !S.offerDone.has(o.transfer_id));
    if (next) showOffer(next);
    ensureTicker();
  }

  function showOffer(o, trigger) {
    S.offerShown = o.transfer_id;
    renderOffer();
    for (const p of POPS) if (isOpen(p)) closeLayer(p, false);
    stack.push({ node: offerEl, trigger: trigger || document.activeElement });
    offerEl.setAttribute('data-open', '');
    syncLayers();
    requestAnimationFrame(() => {
      const accept = offerEl.querySelector('.btn-primary');
      if (accept) accept.focus({ preventScroll: true });
    });
    ensureTicker();
  }

  function renderOfferClock() {
    const o = S.offers.get(S.offerShown);
    if (!o) return;
    const total = Math.max(1, toMs(o.expires_at) - toMs(o.created_at));
    const leftMs = o.status === 'pending' ? Math.max(0, toMs(o.expires_at) - Date.now()) : 0;
    $('#ttl-fill').style.strokeDashoffset = (100 * (1 - leftMs / total)).toFixed(2);
    const secs = Math.ceil(leftMs / 1000);
    $('#offer-secs').textContent = `${secs} s`;
    offerEl.classList.toggle('is-urgent', o.status === 'pending' && secs <= 10);
  }

  function renderOffer() {
    const o = S.offers.get(S.offerShown);
    if (!o) return;
    const art = $('#offer-art');
    setArt(art, isPhone(o.sender_id));
    // Nothing to compare a phone's file with, so no promise about it.
    offerEl.querySelector('.trust').hidden = isPhone(o.sender_id);
    const who = o.sender_name || 'Someone';
    const expired = o.status === 'expired' || (o.status === 'pending' && toMs(o.expires_at) <= Date.now());
    offerEl.classList.toggle('is-closed', expired);
    $('#offer-title').textContent = expired ? 'This offer expired' : `${who} wants to send you ${o.batch_count > 1 ? `${o.batch_count} files` : 'a file'}`;
    const borrowed = !expired && !!o.name_borrowed;
    $('#offer-sub').classList.toggle('is-warn', borrowed);
    $('#offer-sub').textContent = expired ? `${who} can send it again`
      : borrowed ? `This isn't the ${who} you paired with`
        : o.trusted ? 'Paired device' : o.sender_addr || '';
    const inside = o.batch_files || [];
    const few = inside.slice(0, inside.length > 4 ? 3 : 4);
    const more = (o.batch_count || 0) - few.length;
    // "12 files" is already the title, so the card then only carries the size.
    const named = !inside.length || o.file_name !== `${o.batch_count} files`;
    $('#offer-file').replaceChildren(badgeFor({ file_name: o.file_name, names: inside.map((f) => f.name) }),
      el('span', { class: 'fr-text' }, el('span', { class: 'fr-name', text: named ? o.file_name : `${fmtBytes(o.file_size)} in all`, title: named ? o.file_name : null }),
        named ? el('span', { class: 'fr-meta', text: fmtBytes(o.file_size) }) : null));
    $('#offer-list').hidden = !few.length;
    $('#offer-list').replaceChildren(
      ...few.map((f) => el('li', null, el('span', { text: f.name, title: f.name }), el('span', { text: fmtBytes(f.size) }))),
      ...(more > 0 ? [el('li', { class: 'is-rest', text: `and ${more} more` })] : []),
    );
    const actions = $('#offer-actions');
    const key = `${o.transfer_id}|${expired}`;
    if (actions.dataset.key !== key) {
      actions.dataset.key = key;
      if (expired) {
        const close = el('button', { class: 'btn btn-primary', type: 'button', text: 'Close' });
        close.addEventListener('click', () => {
          S.offerDone.set(o.transfer_id, 'expired');
          closeOffer();
        });
        actions.replaceChildren(close);
        if (isOpen(offerEl)) requestAnimationFrame(() => close.focus({ preventScroll: true }));
      } else {
        const decline = el('button', { class: 'btn btn-secondary', type: 'button', text: 'Decline' });
        const accept = el('button', { class: 'btn btn-primary', type: 'button', text: 'Accept' });
        decline.addEventListener('click', () => answerOffer(o, false, decline));
        accept.addEventListener('click', () => answerOffer(o, true, accept));
        actions.replaceChildren(decline, accept);
      }
    }
    renderOfferClock();
  }

  async function answerOffer(o, yes, btn) {
    if (btn.getAttribute('aria-disabled') === 'true') return;
    btn.setAttribute('aria-disabled', 'true');
    btn.textContent = yes ? 'Accepting' : 'Declining';
    try {
      const res = await apiPostJSON(`/api/offers/${encodeURIComponent(o.transfer_id)}/${yes ? 'accept' : 'reject'}`);
      S.offerDone.set(o.transfer_id, yes ? 'accepted' : 'rejected');
      o.status = yes ? 'accepted' : 'rejected';
      closeOffer(false);
      if (yes) {
        const job = res.job || {};
        const id = res.transfer_id || job.transfer_id || o.transfer_id;
        const known = S.transfers.get(id) || {};
        S.transfers.set(id, {
          direction: 'recv',
          kind: 'push',
          peer_id: o.sender_id,
          peer_name: o.sender_name,
          peer_addr: o.sender_addr,
          file_name: o.file_name,
          state: 'handshaking',
          created_at: new Date().toISOString(),
          ...job,
          ...known,
          file_size: known.file_size || job.file_size || o.file_size || 0,
          transfer_id: id,
        });
        renderTransfers();
        openTransfer(id);
      } else {
        toast(`Declined ${o.file_name}`);
      }
    } catch (err) {
      btn.removeAttribute('aria-disabled');
      btn.textContent = yes ? 'Accept' : 'Decline';
      toast(sentence(err.message));
      if (/expired|not found|no longer/i.test(err.message)) {
        o.status = 'expired';
        renderOffer();
      }
    }
  }

  function hideOffer() {
    const o = S.offers.get(S.offerShown);
    if (o && o.status === 'pending') S.offerHidden.add(o.transfer_id);
    else if (o) S.offerDone.set(o.transfer_id, o.status);
    closeOffer();
  }

  function closeOffer(restore = true) {
    if (!isOpen(offerEl)) return;
    offerEl.removeAttribute('data-open');
    const i = stack.findIndex((s) => s.node === offerEl);
    const entry = i >= 0 ? stack.splice(i, 1)[0] : null;
    S.offerShown = null;
    syncLayers();
    if (restore && entry && entry.trigger && document.contains(entry.trigger)) {
      requestAnimationFrame(() => {
        if (!entry.trigger.closest('[inert]')) entry.trigger.focus({ preventScroll: true });
      });
    }
    ensureTicker();
    setTimeout(pumpOffers, 450);
  }

  // ---------- History ----------

  function renderHistoryDot() {
    const unseen = S.historySeen >= 0 && S.history.length > S.historySeen && !isOpen(historySheet);
    $('#history-dot').hidden = !unseen;
    $('#history-btn').setAttribute('aria-label', unseen ? 'History, new items' : 'History');
  }

  function histState(r) {
    if (r.state === 'completed') return { cls: 'is-ok', icon: 'check', pill: r.verified ? 'shield-check' : 'check', label: r.verified ? 'Verified' : 'Completed' };
    if (r.state === 'cancelled') return { cls: 'is-muted', icon: 'ban', pill: 'ban', label: 'Cancelled' };
    return { cls: 'is-bad', icon: 'x', pill: 'alert', label: isHashFail(r) ? "Hash didn't match" : 'Failed' };
  }

  function renderHistory() {
    const root = $('#history-scroll');
    if (!S.history.length) {
      const btn = el('button', { class: 'btn btn-secondary', type: 'button', text: S.peers.length ? 'Send a file' : 'Add by address' });
      btn.addEventListener('click', () => {
        closeLayer(historySheet, false);
        if (S.peers.length) openPeer(S.peers[0].id, $('#history-btn'));
        else $('#add-link').click();
      });
      root.replaceChildren(el('div', { class: 'empty is-tall' },
        folderSVG(),
        el('p', { class: 'empty-title', text: 'Nothing sent or received yet' }),
        el('p', { class: 'empty-sub', text: 'Every file you send or receive lands here with its SHA-256' }),
        btn));
      return;
    }
    const recv = S.history.filter((r) => r.state === 'completed' && r.direction === 'recv');
    const sent = S.history.filter((r) => r.state === 'completed' && r.direction === 'send');
    const fail = S.history.filter((r) => r.state !== 'completed');
    const sum = (rs) => rs.reduce((a, r) => a + (Number(r.file_size) || 0), 0);
    const moved = sum(recv) + sum(sent);
    const parts = [
      ['c-recv', 'Received', recv],
      ['c-sent', 'Sent', sent],
      ['c-fail', "Didn't finish", fail],
    ];
    const seg = el('div', { class: 'seg', role: 'img', 'aria-label': `${recv.length} received, ${sent.length} sent, ${fail.length} didn't finish` });
    for (const [cls, , rs] of parts) if (rs.length) seg.append(el('i', { class: cls, style: `--w:${rs.length}` }));
    const legend = el('ul', { class: 'legend' }, parts.map(([cls, label, rs]) => el('li', null,
      el('i', { class: cls }), el('span', { text: label }),
      el('span', { text: !rs.length ? 'None' : cls === 'c-fail' ? `${rs.length}` : `${rs.length} · ${fmtBytes(sum(rs))}` }))));
    const rows = el('ul', { class: 'hist' }, histGroups().map((g) => (g.length > 1 ? histBatch(g) : histRow(g[0]))));
    const keep = root.scrollTop;
    root.replaceChildren(
      el('div', { class: 'summary' },
        el('div', { class: 'moved-top' }, el('h3', { text: 'Moved' }), el('span', { text: fmtBytes(moved) })),
        seg, legend),
      el('h3', { class: 'hist-head', text: 'Files' }),
      rows,
    );
    root.scrollTop = keep;
  }

  function histWho(r) {
    return `${r.direction === 'recv' ? 'From' : 'To'} ${r.peer_name || r.peer_addr || 'a device'}`;
  }

  // Records newest first; the files of one batch sit together where its newest one is.
  function histGroups() {
    const out = [];
    const byBatch = new Map();
    for (const r of S.history) {
      const g = r.batch_id && byBatch.get(r.batch_id);
      if (g) g.push(r);
      else {
        const fresh = [r];
        out.push(fresh);
        if (r.batch_id) byBatch.set(r.batch_id, fresh);
      }
    }
    return out;
  }

  function histBatch(g) {
    const files = g.toSorted((a, b) => (a.batch_index || 0) - (b.batch_index || 0));
    const r = g[0];
    const count = Number(r.batch_count) || g.length;
    const ok = files.filter((x) => x.state === 'completed').length;
    const st = ok === count ? histState(files[0]) : histState({ state: files.some((x) => x.state === 'failed') ? 'failed' : 'cancelled' });
    const name = r.batch_name || `${count} files`;
    const open = S.openBatches.has(r.batch_id);
    const bytes = files.reduce((a, x) => a + (Number(x.file_size) || 0), 0);
    const btn = el('button', { type: 'button', 'aria-expanded': String(open), 'aria-label': `${name}, ${ok} of ${count} files, ${histWho(r)}` },
      badgeFor({ names: files.map((x) => x.file_name) }),
      el('span', { class: 'fr-text' },
        el('span', { class: 'fr-name' }, name, icon('chevron', 'icon hist-chev')),
        el('span', { class: 'fr-meta' },
          el('span', { text: histWho(r) }),
          el('span', { class: 'dot', text: '·' }),
          el('span', { text: ok === count ? fmtBytes(bytes) : `${ok} of ${count} arrived` }))),
      el('span', { class: `hist-state ${st.cls}`, title: st.label }, icon(st.icon)));
    const inner = el('div', { class: 'reveal-inner' }, el('ul', { class: 'hist hist-in' }, files.map(histRow)));
    const fold = el('div', { class: `reveal${open ? ' is-open' : ''}` }, inner);
    inner.inert = !open;
    btn.addEventListener('click', () => {
      const now = !S.openBatches.has(r.batch_id);
      if (now) S.openBatches.add(r.batch_id);
      else S.openBatches.delete(r.batch_id);
      btn.setAttribute('aria-expanded', String(now));
      fold.classList.toggle('is-open', now);
      inner.inert = !now;
    });
    return el('li', { class: 'hist-row hist-batch' }, btn, fold);
  }

  function histRow(r) {
    const st = histState(r);
    const li = el('li', { class: 'hist-row', 'data-id': r.transfer_id });
    const btn = el('button', { type: 'button', 'aria-label': `${r.file_name}, ${st.label}, ${histWho(r)}` },
      badgeSVG(r.file_name),
      el('span', { class: 'fr-text' },
        el('span', { class: 'fr-name', text: r.file_name }),
        el('span', { class: 'fr-meta' },
          el('span', { text: histWho(r) }),
          el('span', { class: 'dot', text: '·' }),
          el('span', { text: fmtWhen(r.finished_at || r.started_at) }))),
      el('span', { class: `hist-state ${st.cls}`, title: st.label }, icon(st.icon)));
    btn.addEventListener('click', () => openHistDetail(r.transfer_id, btn));
    li.append(btn);
    return li;
  }

  // ---------- History: pushed detail view ----------

  const histBack = $('#history-back');
  let histTrigger = null;

  function histDirection(r) {
    const recv = r.direction === 'recv';
    const who = r.peer_name || r.peer_addr || 'the other device';
    if (r.kind === 'pull') return recv ? `You downloaded it from ${who}` : `${who} downloaded it from you`;
    return recv ? `${who} sent it to you` : `You sent it to ${who}`;
  }

  function histDuration(r) {
    const a = toMs(r.started_at);
    const b = toMs(r.finished_at);
    if (!a || !b || b < a) return '';
    return b - a < 1000 ? 'Under a second' : fmtEta((b - a) / 1000);
  }

  function renderHistDetail() {
    const r = S.history.find((x) => x.transfer_id === S.histDetail);
    if (!r) {
      closeHistDetail(false);
      return;
    }
    const st = histState(r);
    const done = r.state === 'completed';
    $('#history-file').textContent = r.file_name || 'File';
    $('#history-file').title = r.file_name || '';
    const why = !done && r.error && !/cancel/i.test(r.error) ? humanError(r) : '';
    const rows = [
      kvRow('Size', done ? fmtBytes(r.file_size) : `${fmtBytes(r.bytes_transferred)} of ${fmtBytes(r.file_size)}`),
      kvRow('Direction', histDirection(r), { title: histDirection(r) }),
      why ? kvRow('What happened', why, { cls: 'is-bad', title: why }) : null,
      r.sha256
        ? kvRow('SHA-256', shortHash(r.sha256), { mono: true, copy: r.sha256, title: r.sha256, cls: isHashFail(r) ? 'is-bad' : null })
        : kvRow('SHA-256', done ? 'Not recorded' : 'Never computed'),
      r.worker_pid ? kvRow('Worker PID', String(r.worker_pid), { mono: true }) : null,
      kvRow('Started', fmtWhen(r.started_at) || 'Unknown'),
      r.finished_at ? kvRow('Finished', fmtWhen(r.finished_at)) : null,
      histDuration(r) ? kvRow('Duration', histDuration(r)) : null,
    ];
    $('#history-detail').replaceChildren(
      el('div', { class: 'hd-hero' },
        el('span', { class: 'hd-art' }, badgeSVG(r.file_name)),
        el('span', { class: `hd-pill ${st.cls}` }, icon(st.pill), st.label),
        el('p', { class: 'hd-meta' },
          el('span', { text: histWho(r) }),
          el('span', { class: 'dot', text: '·' }),
          el('span', { text: fmtWhen(r.finished_at || r.started_at) })),
        done && r.direction === 'recv' ? histActions(r) : null),
      el('div', { class: 'kv' },
        el('div', { class: 'kv-head' }, icon('info'), el('span', { text: 'Transfer details' })),
        el('dl', { class: 'kv-body' }, rows.filter(Boolean))),
    );
  }

  function histActions(r) {
    const box = el('div', { class: 'hd-actions' });
    if (!RUNS.test(r.file_name || '')) box.append(foundButton(r, false));
    box.append(foundButton(r, true));
    return box;
  }

  function openHistDetail(id, trigger) {
    S.histDetail = id;
    histTrigger = trigger || null;
    renderHistDetail();
    $('#history-detail').scrollTop = 0;
    historySheet.dataset.view = 'detail';
    $('#history-scroll').inert = true;
    $('#history-detail').inert = false;
    histBack.tabIndex = 0;
    requestAnimationFrame(() => histBack.focus({ preventScroll: true }));
  }

  function closeHistDetail(restore = true) {
    if (historySheet.dataset.view !== 'detail') return false;
    S.histDetail = null;
    historySheet.dataset.view = 'list';
    $('#history-scroll').inert = false;
    $('#history-detail').inert = true;
    histBack.tabIndex = -1;
    if (restore) {
      const id = histTrigger && histTrigger.closest('.hist-row') ? histTrigger.closest('.hist-row').dataset.id : '';
      const row = id ? $(`.hist-row[data-id="${CSS.escape(id)}"] > button`) : null;
      requestAnimationFrame(() => {
        const target = row || focusables(historySheet)[0];
        if (target) target.focus({ preventScroll: true });
      });
    }
    return true;
  }

  histBack.addEventListener('click', () => closeHistDetail());

  $('#history-btn').addEventListener('click', () => {
    closeHistDetail(false);
    renderHistory();
    S.historySeen = S.history.length;
    openLayer(historySheet, $('#history-btn'));
    renderHistoryDot();
  });

  // ---------- Peers: click ----------

  $('#peers').addEventListener('click', (e) => {
    const btn = e.target.closest('.peer');
    if (btn) openPeer(btn.dataset.id, btn);
  });

  // ---------- Tabs keyboard ----------

  $('#tx-tabs').addEventListener('keydown', (e) => {
    if (e.key !== 'ArrowRight' && e.key !== 'ArrowLeft') return;
    const tabs = [...$('#tx-tabs').children];
    const i = tabs.indexOf(document.activeElement);
    if (i < 0) return;
    const n = (i + (e.key === 'ArrowRight' ? 1 : tabs.length - 1)) % tabs.length;
    tabs[n].click();
    requestAnimationFrame(() => {
      const fresh = $('#tx-tabs').children[n];
      if (fresh) fresh.focus();
    });
  });

  // ---------- Toast ----------

  let toastTimer = 0;
  function toast(text, opts = {}) {
    const t = $('#toast');
    const btn = $('#toast-action');
    $('#toast-text').textContent = text;
    btn.hidden = !opts.action;
    btn.onclick = null;
    if (opts.action) {
      btn.textContent = opts.action;
      btn.onclick = () => {
        t.removeAttribute('data-open');
        opts.onAction();
      };
    }
    t.setAttribute('data-open', '');
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => t.removeAttribute('data-open'), opts.action ? 5200 : 3000);
  }

  // ---------- Render all and boot ----------

  function renderAll() {
    measure();
    renderMe();
    renderPeers();
    renderPill();
    renderNodePop();
    renderPaired();
    renderHistoryDot();
    if (isOpen(sheetEl)) renderSheet();
    if (isOpen(peerSheet)) {
      renderPeerSheetHead();
      renderFiles();
    }
    if (isOpen(historySheet)) {
      renderHistory();
      if (S.histDetail) renderHistDetail();
    }
    pumpOffers();
  }

  let resizeRaf = 0;
  window.addEventListener('resize', () => {
    cancelAnimationFrame(resizeRaf);
    resizeRaf = requestAnimationFrame(() => {
      measure();
      renderMe();
      renderPeers();
      if (!orbit.raf && !grab) sendBody(theme, true);
      // A phone keyboard resizes the window too, so a name being typed keeps its popover.
      for (const p of POPS) if (isOpen(p) && !(p === nodePop && nameEditing)) closeLayer(p, false);
    });
  });

  measure();
  drawSky();
  renderMe();
  renderOrbits();
  syncLayers();
  refreshState()
    .catch(() => setConn('lost'))
    .finally(connect);
})();
