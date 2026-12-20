(() => {
  'use strict';

  // Every POST carries this header; the server rejects writes without it.
  const CLIENT_HEADER = { 'X-LANShare-Client': '1' };
  const ACTIVE = new Set(['queued', 'awaiting_accept', 'handshaking', 'transferring', 'retrying', 'verifying']);
  const TERMINAL = new Set(['completed', 'failed', 'cancelled']);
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
  };

  const $ = (sel, root = document) => root.querySelector(sel);
  const app = $('#app');
  const stage = $('#stage');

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

  async function apiPostJSON(url, body) {
    const res = await fetch(url, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', ...CLIENT_HEADER },
      body: body ? JSON.stringify(body) : '{}',
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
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

  function folderSVG() {
    return svgFrom(`<svg class="folder" viewBox="0 0 120 96" aria-hidden="true">
      <g filter="url(#f-soft)">
        <path d="M10 18a8 8 0 0 1 8-8h24.5a8 8 0 0 1 6 2.7l5.2 5.9a8 8 0 0 0 6 2.7H102a8 8 0 0 1 8 8V78a8 8 0 0 1-8 8H18a8 8 0 0 1-8-8z" fill="url(#g-folder-back)"/>
        <rect x="22" y="22" width="68" height="46" rx="4" fill="url(#g-page)" transform="rotate(-6 56 45)"/>
        <rect x="30" y="18" width="66" height="46" rx="4" fill="#fff" transform="rotate(4 63 41)"/>
        <path d="M38 29h28M38 36h40" stroke="#d9dbe3" stroke-width="3" stroke-linecap="round" transform="rotate(4 63 41)"/>
        <path d="M6 40a7 7 0 0 1 7-7h94a7 7 0 0 1 7 7l-3.6 39a8 8 0 0 1-8 7.3H17.6a8 8 0 0 1-8-7.3z" fill="url(#g-folder-front)"/>
        <path d="M10 40a4 4 0 0 1 4-4h92a4 4 0 0 1 4 4l-.4 5H10.4z" fill="url(#g-folder-sheen)"/>
      </g>
    </svg>`);
  }

  function dropArtSVG() {
    return svgFrom(`<svg viewBox="0 0 132 96" aria-hidden="true">
      <g filter="url(#f-soft)">
        <g class="card-l"><rect x="18" y="22" width="46" height="58" rx="8" fill="url(#g-card-teal)" transform="rotate(-14 41 80)"/></g>
        <g class="card-r"><rect x="68" y="22" width="46" height="58" rx="8" fill="url(#g-card-violet)" transform="rotate(14 91 80)"/></g>
        <rect x="42" y="12" width="48" height="62" rx="9" fill="url(#g-card-blue)"/>
        <circle cx="56" cy="30" r="5" fill="#fff" opacity=".9"/>
        <path d="M48 64l12-14 8 8 6-6 10 12z" fill="#fff" opacity=".9"/>
      </g>
    </svg>`);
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

  // ---------- State intake ----------

  function applySnapshot(data) {
    if (!data) return;
    S.node = {
      peer_id: data.peer_id,
      name: data.name,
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
    if (S.firstSnapshot) {
      S.historySeen = S.history.length;
      S.firstSnapshot = false;
    }
    renderAll();
  }

  function setHistory(records) {
    S.history = records.toSorted((a, b) => toMs(b.finished_at || b.started_at) - toMs(a.finished_at || a.started_at));
  }

  function upsertTransfer(patch) {
    if (!patch || !patch.transfer_id) return null;
    const prev = S.transfers.get(patch.transfer_id) || {};
    const job = { ...prev, ...patch };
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
      if (S.conn !== 'live') setConn('live');
    });
    on('peers', (d) => {
      S.peers = d.peers || [];
      renderPeers();
      renderPeerSheetHead();
    });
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
    const showing = isOpen(sheetEl) && S.txFocus === job.transfer_id;
    if (showing) return;
    const j = res.job;
    const name = j.file_name || 'The file';
    const view = () => openTransfer(j.transfer_id);
    const outcome = offerOutcome(j);
    if (outcome) {
      const who = j.peer_name || 'They';
      toast(outcome === 'declined' ? `${who} declined ${name}` : `${who} didn't answer`, { action: 'View', onAction: view });
    } else if (j.state === 'completed') {
      toast(j.direction === 'recv' ? `Received ${name}` : `${j.peer_name || 'They'} got ${name}`, { action: 'View', onAction: view });
    } else if (j.state === 'failed') {
      toast(`${name} didn't arrive`, { action: 'View', onAction: view });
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
  const PANELS = [peerSheet, historySheet, sheetEl];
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
    const modalOpen = isOpen(offerEl);
    const panelOpen = PANELS.some(isOpen);
    app.inert = modalOpen || panelOpen;
    for (const p of PANELS) p.inert = modalOpen || !isOpen(p);
    for (const p of POPS) p.inert = !isOpen(p);
    offerEl.inert = !modalOpen;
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
    else if (top.node === historySheet && closeHistDetail()) return true;
    else closeLayer(top.node);
    return true;
  }

  scrim.addEventListener('click', () => {
    if (isOpen(offerEl)) hideOffer();
    else {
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

  function renderOrbits() {
    const svg = $('#orbits');
    const outer = S.peers.length > 8 ? 1.42 : 1.5;
    svg.innerHTML = `<ellipse class="orbit" cx="${geo.cx}" cy="${geo.cy}" rx="${geo.rx}" ry="${geo.ry}"/>`
      + `<ellipse class="orbit is-outer" cx="${geo.cx}" cy="${geo.cy}" rx="${geo.rx * outer}" ry="${geo.ry * outer}"/>`;
  }

  function renderMe() {
    const tile = $('#me-tile');
    if (!tile.firstChild) tile.append(deviceSVG());
    $('#me-name').textContent = S.node ? S.node.name || 'This device' : 'This device';
    const label = S.conn === 'live' ? 'This device' : S.conn === 'lost' ? 'Reconnecting' : 'Connecting';
    $('#me-meta-text').textContent = label;
    $('#me').setAttribute('aria-label', `${S.node ? S.node.name : 'This device'}, node details`);
    setPos($('#me-wrap'), geo.cx, geo.cy);
  }

  function transfersForPeer(peer) {
    const addr = peerAddr(peer);
    const out = [];
    for (const j of S.transfers.values()) {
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
    const pos = peerPositions(S.peers.length);
    const existing = new Map([...list.children].map((li) => [li.dataset.id, li]));
    const keep = new Set();
    let born = 0;
    S.peers.forEach((peer, i) => {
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
      btn.querySelector('.dev-name').textContent = name;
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
    renderOrbits();
    renderLinks(pos);
    renderSearching();
  }

  function renderLinks(pos) {
    const svg = $('#links');
    let out = '';
    S.peers.forEach((peer, i) => {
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
    stage.classList.toggle('is-searching', empty && S.conn === 'live' && !!discoveryOn);
    if (!empty || !S.node) {
      p.hidden = true;
      return;
    }
    p.hidden = false;
    p.textContent = discoveryOn ? 'Looking for devices on this network' : 'Discovery is off here, so add a device by its address';
    setPos(p, geo.cx, geo.cy + geo.tileMe / 2 + (geo.phone ? 78 : 92));
  }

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
    $('#node-title').textContent = n ? n.name : 'This device';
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
    openLayer(nodePop, $('#me'), $('#refresh-btn'));
  });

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
  }

  function openPeer(id, trigger) {
    S.openPeerId = id;
    const peer = currentPeer();
    if (!peer) return;
    renderPeerSheetHead();
    const art = $('#dz-art');
    if (!art.firstChild) art.append(dropArtSVG());
    openLayer(peerSheet, trigger, $('#dropzone'));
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
  const fileInput = $('#file-input');
  dropzone.addEventListener('click', () => fileInput.click());
  fileInput.addEventListener('change', () => {
    const peer = currentPeer();
    const file = fileInput.files && fileInput.files[0];
    fileInput.value = '';
    if (peer && file) startPush(peer, file);
  });

  // ---------- Pushing ----------

  async function startPush(peer, file) {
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
      file_name: file.name,
      file_size: file.size,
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
    const form = new FormData();
    form.append('peer_id', peer.id);
    form.append('peer_addr', peerAddr(peer));
    form.append('file', file, file.name);
    const adopt = (id, extra) => {
      S.transfers.delete(localId);
      const known = S.transfers.get(id) || {};
      S.transfers.set(id, { ...job, local: false, ...extra, ...known, transfer_id: id });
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
  const sameUpload = (a, b) => baseName(a.file_name) === baseName(b.file_name) && Number(a.file_size) === Number(b.file_size);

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
    if (target && target !== dropzone) target.classList.add('is-over');
    dropzone.classList.toggle('is-over', target === dropzone);
  }

  function dropTarget(e) {
    const t = e.target instanceof Element ? e.target : null;
    if (isOpen(peerSheet)) return t && t.closest('#peer-sheet') ? dropzone : null;
    if (PANELS.some(isOpen) || isOpen(offerEl)) return null;
    return t ? t.closest('.peer') : null;
  }

  window.addEventListener('dragenter', (e) => {
    if (!hasFiles(e)) return;
    e.preventDefault();
    dragDepth += 1;
    if (!isOpen(peerSheet) && !isOpen(offerEl) && S.peers.length) document.body.classList.add('is-dragging');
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
    const peer = t === dropzone ? currentPeer() : S.peers.find((p) => p.id === t.dataset.id);
    if (!peer) return;
    if (files.length > 1) toast('One file at a time, sending the first');
    startPush(peer, files[0]);
  });

  // ---------- Transfers: pill, sheet, cancel ----------

  function visibleTransfers() {
    return [...S.transfers.values()]
      .filter((j) => ACTIVE.has(j.state) || !S.dismissed.has(j.transfer_id))
      .sort((a, b) => toMs(a.created_at) - toMs(b.created_at));
  }

  function activeTransfers() {
    return [...S.transfers.values()].filter((j) => ACTIVE.has(j.state));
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
    const covered = isOpen(sheetEl) || isOpen(offerEl) || isOpen(peerSheet) || isOpen(historySheet);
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
      text.replaceChildren(`${o.sender_name || 'Someone'} wants to send a file`, el('span', { class: 'sep', text: '·' }), `${left} s`);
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
    if (!S.transfers.has(id)) return;
    S.txFocus = id;
    S.dismissed.delete(id);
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
        v.line = ['Your file is ', el('b', { class: 'is-ok', text: `${Math.round(v.bar * 100)}%` }), ' completed'];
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
        v.line = [okLine(j.verified ? 'Verified, SHA-256 matches' : recv ? 'Saved' : 'Delivered')];
        break;
      case 'failed':
        v.title = isHashFail(j) ? "The file didn't match" : 'Transfer failed';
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
    let j = S.transfers.get(S.txFocus);
    if (!j) {
      j = list[list.length - 1];
      if (!j) {
        closeLayer(sheetEl);
        return;
      }
      S.txFocus = j.transfer_id;
    }
    if (!list.includes(j)) list = [...list, j];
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
    if (!devA.firstChild) devA.append(deviceSVG());
    if (!devB.firstChild) devB.append(deviceSVG());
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
    if (file.dataset.name !== (j.file_name || '')) {
      file.dataset.name = j.file_name || '';
      file.replaceChildren(badgeSVG(j.file_name), el('span', { class: 'tx-file-name', text: j.file_name || 'File', title: j.file_name || '' }));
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
        hash || kvRow('SHA-256', 'After it lands'),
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
    const key = `${j.transfer_id}|${active}`;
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
        actions.replaceChildren(done);
      }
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
    const j = S.transfers.get(id);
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
      await apiPostJSON(`/api/transfers/${encodeURIComponent(id)}/cancel`);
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
    if (isOpen(offerEl)) return;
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
    if (!art.firstChild) art.append(deviceSVG());
    const who = o.sender_name || 'Someone';
    const expired = o.status === 'expired' || (o.status === 'pending' && toMs(o.expires_at) <= Date.now());
    offerEl.classList.toggle('is-closed', expired);
    $('#offer-title').textContent = expired ? 'This offer expired' : `${who} wants to send you a file`;
    $('#offer-sub').textContent = expired ? `${who} can send it again` : o.sender_addr || '';
    $('#offer-file').replaceChildren(badgeSVG(o.file_name),
      el('span', { class: 'fr-text' }, el('span', { class: 'fr-name', text: o.file_name, title: o.file_name }),
        el('span', { class: 'fr-meta', text: fmtBytes(o.file_size) })));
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
    const rows = el('ul', { class: 'hist' }, S.history.map(histRow));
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
          el('span', { text: fmtWhen(r.finished_at || r.started_at) }))),
      el('div', { class: 'kv' },
        el('div', { class: 'kv-head' }, icon('info'), el('span', { text: 'Transfer details' })),
        el('dl', { class: 'kv-body' }, rows.filter(Boolean))),
    );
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
      for (const p of POPS) if (isOpen(p)) closeLayer(p, false);
    });
  });

  measure();
  renderMe();
  renderOrbits();
  syncLayers();
  refreshState()
    .catch(() => setConn('lost'))
    .finally(connect);
})();
