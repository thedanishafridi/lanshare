(() => {
  'use strict';

  const CLIENT_HEADER = { 'X-LANShare-Client': '1' };

  const state = {
    node: null,
    peers: [],
    offers: [],
    transfers: new Map(),
    history: [],
    selectedPeer: null,
    activeOfferId: null,
    offerCountdownTimer: null,
    eventSource: null,
    reconnectDelayMs: 1000,
    pendingUploadPeer: null,
  };

  const els = {
    nodeMeta: document.getElementById('node-meta'),
    sseStatus: document.getElementById('sse-status'),
    refreshBtn: document.getElementById('refresh-btn'),
    manualPeerForm: document.getElementById('manual-peer-form'),
    manualPeerAddr: document.getElementById('manual-peer-addr'),
    manualPeerName: document.getElementById('manual-peer-name'),
    peersGrid: document.getElementById('peers-grid'),
    browserPeerLabel: document.getElementById('browser-peer-label'),
    filesList: document.getElementById('files-list'),
    transfersList: document.getElementById('transfers-list'),
    historyBody: document.getElementById('history-body'),
    toast: document.getElementById('toast'),
    offerModal: document.getElementById('offer-modal'),
    offerDetails: document.getElementById('offer-details'),
    offerCountdown: document.getElementById('offer-countdown'),
    offerTtlFill: document.getElementById('offer-ttl-fill'),
    hiddenFileInput: document.getElementById('hidden-file-input'),
  };

  const SVG_NS = 'http://www.w3.org/2000/svg';

  // icon returns an inline <svg> that references a Lucide symbol from the sprite in index.html.
  function icon(name, extraClass) {
    const svg = document.createElementNS(SVG_NS, 'svg');
    svg.setAttribute('class', extraClass ? `icon ${extraClass}` : 'icon');
    svg.setAttribute('aria-hidden', 'true');
    const use = document.createElementNS(SVG_NS, 'use');
    use.setAttribute('href', `#i-${name}`);
    svg.appendChild(use);
    return svg;
  }

  function el(tag, className, text) {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined && text !== null) node.textContent = text;
    return node;
  }

  // emptyState renders the designed empty block: an icon and one short line.
  function emptyState(iconName, line, opts = {}) {
    const box = el('div', 'empty-state');
    box.appendChild(icon(iconName, opts.error ? 'empty-icon is-error' : 'empty-icon'));
    box.appendChild(el('p', 'empty', line));
    if (opts.sub) box.appendChild(el('p', 'empty-sub', opts.sub));
    return box;
  }

  // iconButton builds a button with a leading icon and a text label.
  function iconButton(iconName, label, className) {
    const btn = el('button', className);
    btn.type = 'button';
    btn.append(icon(iconName), el('span', '', label));
    return btn;
  }

  function isActiveState(st) {
    return !['completed', 'failed', 'cancelled'].includes(st);
  }

  function stateIcon(st) {
    switch (st) {
      case 'completed': return 'check';
      case 'failed': return 'alert';
      case 'cancelled': return 'x';
      case 'retrying': return 'refresh';
      default: return 'arrows';
    }
  }

  let toastTimer = null;
  function showToast(msg) {
    els.toast.textContent = msg;
    els.toast.hidden = false;
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => { els.toast.hidden = true; }, 3500);
  }

  function formatBytes(bytes) {
    if (!Number.isFinite(bytes) || bytes < 0) return '0 B';
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    let v = bytes;
    let idx = 0;
    while (v >= 1024 && idx < units.length - 1) {
      v /= 1024;
      idx++;
    }
    return `${v.toFixed(idx === 0 ? 0 : 1)} ${units[idx]}`;
  }

  function formatSpeed(bps) {
    if (!bps || bps <= 0) return '--';
    return `${formatBytes(bps)}/s`;
  }

  function formatETA(sec) {
    if (!sec || !Number.isFinite(sec) || sec <= 0) return '--';
    if (sec < 60) return `${Math.ceil(sec)}s`;
    const m = Math.floor(sec / 60);
    const s = Math.ceil(sec % 60);
    return `${m}m ${s}s`;
  }

  function statePillClass(st) {
    switch (st) {
      case 'completed': return 'pill pill-ok';
      case 'failed': return 'pill pill-danger';
      case 'cancelled': return 'pill pill-warn';
      case 'retrying': return 'pill pill-warn';
      default: return 'pill pill-info';
    }
  }

  async function apiPostJSON(url, body) {
    const res = await fetch(url, {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        ...CLIENT_HEADER,
      },
      body: body ? JSON.stringify(body) : '{}',
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) {
      throw new Error(data.error || `HTTP ${res.status}`);
    }
    return data;
  }

  async function refreshState() {
    const res = await fetch('/api/state');
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    applySnapshot(await res.json());
  }

  function applySnapshot(snap) {
    state.node = snap;
    state.peers = snap.peers || [];
    state.offers = snap.offers || [];
    state.history = snap.history || [];
    state.transfers.clear();
    for (const job of (snap.transfers || [])) {
      state.transfers.set(job.transfer_id, job);
    }
    renderAll();
  }

  function renderAll() {
    renderNodeMeta();
    renderPeers();
    renderTransfers();
    renderHistory();
    syncOfferModal();
  }

  function renderNodeMeta() {
    if (!state.node) return;
    const n = state.node;
    const you = el('span', 'you');
    you.append('You are ', el('strong', '', n.name));
    const chip = (k, v) => {
      const c = el('span', 'kv');
      c.append(el('span', 'k', k), el('span', 'v', v));
      return c;
    };
    els.nodeMeta.replaceChildren(
      you,
      chip('TCP', `:${n.tcp_port}`),
      chip('UDP', `:${n.discovery_port}`),
      chip('PID', String(n.pid)),
      chip('PPID', String(n.ppid)),
    );
    els.nodeMeta.setAttribute('aria-label',
      `${n.name} | TCP :${n.tcp_port} | UDP :${n.discovery_port} | PID ${n.pid} (PPID ${n.ppid})`);
  }

  // peerAvatar draws the device circle plus a progress ring (r = 26, see .peer-ring in styles.css).
  function peerAvatar() {
    const avatar = el('div', 'peer-avatar');
    const ring = document.createElementNS(SVG_NS, 'svg');
    ring.setAttribute('class', 'peer-ring');
    ring.setAttribute('viewBox', '0 0 56 56');
    ring.setAttribute('aria-hidden', 'true');
    for (const cls of ['ring-track', 'ring-fill']) {
      const c = document.createElementNS(SVG_NS, 'circle');
      c.setAttribute('class', cls);
      c.setAttribute('cx', '28');
      c.setAttribute('cy', '28');
      c.setAttribute('r', '26');
      ring.appendChild(c);
    }
    avatar.append(ring, icon('laptop'));
    return avatar;
  }

  // updatePeerRings shows a progress ring on each peer tile with a live transfer,
  // without rebuilding the tiles (keeps drag-over state intact).
  function updatePeerRings() {
    const cards = els.peersGrid.querySelectorAll('.peer-card');
    for (const card of cards) {
      const peer = state.peers.find((p) => p.id === card.dataset.peerId);
      if (!peer) continue;
      const addr = `${peer.ip}:${peer.port}`;
      let total = 0;
      let done = 0;
      let count = 0;
      for (const job of state.transfers.values()) {
        if (!isActiveState(job.state)) continue;
        if (job.peer_id !== peer.id && job.peer_addr !== addr) continue;
        count++;
        total += job.file_size || 0;
        done += job.bytes_transferred || 0;
      }
      const frac = total > 0 ? Math.min(1, done / total) : 0;
      card.classList.toggle('is-busy', count > 0);
      const avatar = card.querySelector('.peer-avatar');
      if (avatar) avatar.style.setProperty('--p', frac.toFixed(3));
      const status = card.querySelector('.peer-status');
      if (status) {
        status.hidden = count === 0;
        status.textContent = count > 0
          ? `${count > 1 ? `${count} transfers` : 'Transferring'} · ${(frac * 100).toFixed(frac < 0.1 ? 1 : 0)}%`
          : '';
      }
    }
  }

  function renderPeers() {
    els.peersGrid.replaceChildren();
    if (!state.peers.length) {
      els.peersGrid.appendChild(emptyState('radio',
        'No peers discovered yet. Add one manually or wait for UDP broadcast.'));
      return;
    }

    for (const peer of state.peers) {
      const card = document.createElement('div');
      card.className = 'peer-card';
      card.dataset.peerId = peer.id;

      const head = el('div', 'peer-head');
      const info = el('div', 'peer-info');

      const title = document.createElement('div');
      title.className = 'peer-title';
      const nameSpan = el('span', 'peer-name', peer.name || peer.id);
      nameSpan.title = peer.name || peer.id;
      const badge = document.createElement('span');
      badge.className = peer.manual ? 'pill pill-warn' : 'pill pill-ok';
      badge.append(icon(peer.manual ? 'pin' : 'wifi'), el('span', '', peer.manual ? 'Manual' : 'LAN'));
      title.append(nameSpan, badge);

      const addr = el('div', 'peer-addr mono', `${peer.ip}:${peer.port}`);
      const status = el('div', 'peer-status');
      status.hidden = true;
      info.append(title, addr, status);
      head.append(peerAvatar(), info);

      const dropHint = el('div', 'drop-hint');
      dropHint.append(icon('file-up'), el('span', '', 'Drop file here to push'));

      const actions = document.createElement('div');
      actions.className = 'peer-actions';

      const browseBtn = iconButton('folder-open', 'Browse', 'btn btn-secondary btn-sm');
      browseBtn.setAttribute('aria-label', `Browse ${peer.name || peer.id}`);
      browseBtn.addEventListener('click', () => browsePeerFiles(peer));

      const sendBtn = iconButton('send', 'Send File', 'btn btn-primary btn-sm');
      sendBtn.setAttribute('aria-label', `Send file to ${peer.name || peer.id}`);
      sendBtn.addEventListener('click', () => {
        state.pendingUploadPeer = peer;
        els.hiddenFileInput.value = '';
        els.hiddenFileInput.click();
      });

      actions.append(browseBtn, sendBtn);
      card.append(head, dropHint, actions);

      // Drag-and-drop file push directly onto peer card.
      card.addEventListener('dragover', (e) => {
        e.preventDefault();
        card.classList.add('drag-over');
      });
      card.addEventListener('dragleave', () => card.classList.remove('drag-over'));
      card.addEventListener('drop', (e) => {
        e.preventDefault();
        card.classList.remove('drag-over');
        const files = e.dataTransfer && e.dataTransfer.files;
        if (files && files.length > 0) {
          pushFileToPeer(peer, files[0]);
        }
      });

      els.peersGrid.appendChild(card);
    }
    updatePeerRings();
  }

  async function browsePeerFiles(peer) {
    state.selectedPeer = peer;
    els.browserPeerLabel.textContent = `Browsing ${peer.name} (${peer.ip}:${peer.port})`;
    els.filesList.replaceChildren();
    els.filesList.setAttribute('aria-busy', 'true');
    for (let i = 0; i < 2; i++) {
      const row = el('div', 'loading-row');
      row.setAttribute('aria-hidden', 'true');
      const bar = el('span', 'skeleton');
      bar.style.width = i === 0 ? '46%' : '32%';
      row.appendChild(bar);
      els.filesList.appendChild(row);
    }
    const sr = el('span', 'sprite', 'Loading shared files...');
    els.filesList.appendChild(sr);

    try {
      const res = await fetch(`/api/peers/${encodeURIComponent(peer.id)}/files`);
      const data = await res.json().catch(() => ({}));
      if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
      renderFiles(peer, data.files || []);
    } catch (err) {
      els.filesList.replaceChildren(
        emptyState('alert', `Failed to list files: ${err.message}`, { error: true }));
    } finally {
      els.filesList.removeAttribute('aria-busy');
    }
  }

  function renderFiles(peer, files) {
    els.filesList.replaceChildren();
    if (!files.length) {
      els.filesList.appendChild(emptyState('folder', 'Peer shared/ directory is empty.'));
      return;
    }

    for (const f of files) {
      const row = document.createElement('div');
      row.className = 'file-row';

      const info = el('div', 'file-info');
      const nameEl = el('div', 'file-name', f.rel_path || f.name);
      const metaEl = el('div', 'file-size', formatBytes(f.size));
      info.append(nameEl, metaEl);

      const dlBtn = iconButton('download', 'Download', 'btn btn-secondary btn-sm');
      dlBtn.setAttribute('aria-label', `Download ${f.rel_path || f.name}`);
      dlBtn.addEventListener('click', async () => {
        try {
          await apiPostJSON('/api/transfers/pull', {
            peer_id: peer.id,
            peer_addr: `${peer.ip}:${peer.port}`,
            rel_path: f.rel_path || f.name,
          });
          showToast(`Started download: ${f.name}`);
          await refreshState();
        } catch (err) {
          showToast(`Pull failed: ${err.message}`);
        }
      });

      row.append(icon('file'), info, dlBtn);
      els.filesList.appendChild(row);
    }
  }

  async function pushFileToPeer(peer, file) {
    const form = new FormData();
    form.append('peer_id', peer.id);
    form.append('peer_addr', `${peer.ip}:${peer.port}`);
    form.append('file', file, file.name);

    try {
      showToast(`Offering ${file.name} to ${peer.name}...`);
      const res = await fetch('/api/transfers/push', {
        method: 'POST',
        headers: { ...CLIENT_HEADER },
        body: form,
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
      showToast(`Push offer sent: ${file.name}`);
      await refreshState();
    } catch (err) {
      showToast(`Push failed: ${err.message}`);
    }
  }

  function renderTransfers() {
    els.transfersList.replaceChildren();
    const list = Array.from(state.transfers.values());
    if (!list.length) {
      els.transfersList.appendChild(emptyState('arrows', 'No active transfers.',
        { sub: 'Drop a file on a peer or download from its shared files.' }));
      updatePeerRings();
      return;
    }

    for (const job of list) {
      const card = document.createElement('div');
      card.className = 'transfer-card';
      card.dataset.state = job.state || '';

      const pct = job.file_size > 0
        ? Math.min(100, Math.max(0, (job.bytes_transferred / job.file_size) * 100))
        : (job.state === 'completed' ? 100 : 0);

      const top = document.createElement('div');
      top.className = 'transfer-top';

      const left = el('div', 'transfer-title');
      const dir = el('span', 'dir-icon');
      dir.appendChild(icon(job.direction === 'send' ? 'arrow-up' : 'arrow-down'));
      const title = el('strong', '', job.file_name);
      const dirBadge = el('span', 'pill', `${job.kind || ''} / ${job.direction || ''}`);
      left.append(dir, title, dirBadge);

      const right = el('div', 'transfer-badges');

      const stBadge = document.createElement('span');
      stBadge.className = statePillClass(job.state);
      stBadge.append(icon(stateIcon(job.state)), el('span', '', job.state));
      right.appendChild(stBadge);

      const hashBadge = document.createElement('span');
      if (job.verified) {
        hashBadge.className = 'pill pill-ok mono';
        hashBadge.append(icon('shield-check'), el('span', '', `SHA-256 OK (${(job.sha256 || '').slice(0, 8)})`));
      } else if (job.state === 'failed') {
        hashBadge.className = 'pill pill-danger';
        hashBadge.append(icon('shield-x'), el('span', '', 'SHA-256 Failed'));
      } else {
        hashBadge.className = 'pill';
        hashBadge.append(icon('shield'), el('span', '', 'SHA-256 Pending'));
      }
      right.appendChild(hashBadge);

      if (isActiveState(job.state)) {
        const cancelBtn = iconButton('x', 'Cancel', 'btn btn-danger btn-sm');
        cancelBtn.setAttribute('aria-label', `Cancel ${job.file_name}`);
        cancelBtn.addEventListener('click', async () => {
          try {
            await apiPostJSON(`/api/transfers/${encodeURIComponent(job.transfer_id)}/cancel`);
            showToast(`Cancelled ${job.file_name}`);
          } catch (err) {
            showToast(`Cancel failed: ${err.message}`);
          }
        });
        right.appendChild(cancelBtn);
      }

      top.append(left, right);

      const track = document.createElement('div');
      track.className = 'progress-track';
      const fill = document.createElement('div');
      fill.className = 'progress-fill';
      fill.style.transform = `scaleX(${(pct / 100).toFixed(4)})`;
      track.setAttribute('role', 'progressbar');
      track.setAttribute('aria-valuemin', '0');
      track.setAttribute('aria-valuemax', '100');
      track.setAttribute('aria-valuenow', pct.toFixed(0));
      track.setAttribute('aria-label', `${job.file_name} progress`);
      track.appendChild(fill);

      const meta = document.createElement('div');
      meta.className = 'transfer-meta';
      const pair = (k, v, mono) => {
        const span = el('span');
        if (k) span.appendChild(el('span', 'k', k));
        span.appendChild(el('span', mono ? 'v mono' : 'v', v));
        return span;
      };
      meta.append(
        pair('', `${pct.toFixed(1)}% (${formatBytes(job.bytes_transferred)} / ${formatBytes(job.file_size)})`),
        pair('Speed', formatSpeed(job.speed_bps)),
        pair('ETA', formatETA(job.eta_seconds)),
        pair('Worker PID', job.worker_pid ? String(job.worker_pid) : '--', true),
        pair('Peer', job.peer_name || job.peer_addr || '--'),
      );
      if (job.error && job.error !== job.state) {
        const err = el('span', 'meta-error');
        err.append(icon('alert'), el('span', '', `Error: ${job.error}`));
        meta.appendChild(err);
      }

      card.append(top, track, meta);
      els.transfersList.appendChild(card);
    }
    updatePeerRings();
  }

  function renderHistory() {
    els.historyBody.replaceChildren();
    if (!state.history.length) {
      const tr = document.createElement('tr');
      const td = document.createElement('td');
      td.colSpan = 8;
      td.className = 'empty';
      td.append(icon('history', 'empty-icon'), 'No transfer history yet.');
      tr.appendChild(td);
      els.historyBody.appendChild(tr);
      return;
    }

    const sorted = state.history.slice().reverse();
    for (const rec of sorted) {
      const tr = document.createElement('tr');
      const cell = (label, text, cls) => {
        const td = el('td', cls || '', text);
        td.dataset.label = label;
        tr.appendChild(td);
        return td;
      };
      cell('File', rec.file_name);
      cell('Mode', `${rec.kind || ''}/${rec.direction || ''}`);
      cell('Peer', rec.peer_name || rec.peer_addr || '--');
      cell('Size', formatBytes(rec.file_size), 'num');

      const stTd = cell('State', '');
      const stPill = document.createElement('span');
      stPill.className = statePillClass(rec.state);
      stPill.append(icon(stateIcon(rec.state)), el('span', '', rec.state));
      stTd.appendChild(stPill);

      if (rec.verified) {
        const shaTd = cell('SHA-256', `OK ${(rec.sha256 || '').slice(0, 10)}`, 'mono sha-ok');
        shaTd.title = rec.sha256 || '';
      } else {
        cell('SHA-256', rec.error || '--', rec.state === 'failed' && rec.error ? 'sha-bad' : 'sha-none');
      }

      cell('Worker PID', rec.worker_pid ? String(rec.worker_pid) : '--', 'mono num');
      cell('Finished', rec.finished_at ? new Date(rec.finished_at).toLocaleTimeString() : '--', 'num');

      els.historyBody.appendChild(tr);
    }
  }

  function syncOfferModal() {
    clearInterval(state.offerCountdownTimer);
    const pending = state.offers.find((o) => o.status === 'pending');
    if (!pending) {
      state.activeOfferId = null;
      if (els.offerModal.open) {
        els.offerModal.close('');
      }
      return;
    }

    state.activeOfferId = pending.transfer_id;
    els.offerDetails.replaceChildren();
    const line = (k, ...vals) => {
      const div = el('div', 'offer-line');
      const v = el('div', 'v');
      v.append(...vals);
      div.append(el('div', 'k', k), v);
      return div;
    };
    const fromName = el('span', '', `${pending.sender_name || pending.sender_id} `);
    const fromAddr = el('span', 'mono', pending.sender_addr ? `(${pending.sender_addr})` : '');
    const fileLine = line('File', pending.file_name);
    fileLine.querySelector('.v').classList.add('file');
    els.offerDetails.append(
      line('From', fromName, fromAddr),
      fileLine,
      line('Size', formatBytes(pending.file_size)),
    );

    const startMs = new Date(pending.created_at).getTime();
    const endMs = new Date(pending.expires_at).getTime();
    const spanMs = Number.isFinite(startMs) && endMs > startMs ? endMs - startMs : 0;
    const setCountdown = (txt) => {
      els.offerCountdown.replaceChildren(icon('timer'), el('span', '', txt));
    };
    // The TTL bar drains in one CSS animation from the current fraction to zero.
    if (els.offerTtlFill) {
      const remNow = Math.max(0, endMs - Date.now());
      const frac = spanMs > 0 ? Math.min(1, remNow / spanMs) : 0;
      const fill = els.offerTtlFill;
      fill.style.animation = 'none';
      fill.style.setProperty('--ttl-from', frac.toFixed(4));
      void fill.offsetWidth; // restart the animation for a new offer
      fill.style.animation = `ttl-drain ${remNow}ms linear forwards`;
    }

    const updateCountdown = () => {
      const remMs = endMs - Date.now();
      if (remMs <= 0) {
        setCountdown('Offer expired.');
        clearInterval(state.offerCountdownTimer);
        if (els.offerModal.open) els.offerModal.close('');
        refreshState().catch(() => {});
        return;
      }
      setCountdown(`Expires in ${Math.ceil(remMs / 1000)}s`);
    };
    updateCountdown();
    state.offerCountdownTimer = setInterval(updateCountdown, 500);

    if (!els.offerModal.open) {
      els.offerModal.showModal();
    }
  }

  // Handle native <dialog> close event and reset returnValue to prevent stale leak.
  els.offerModal.addEventListener('close', async () => {
    const choice = els.offerModal.returnValue;
    els.offerModal.returnValue = '';
    const offerId = state.activeOfferId;
    if (!offerId || !choice) return;

    try {
      const endpoint = choice === 'accept'
        ? `/api/offers/${encodeURIComponent(offerId)}/accept`
        : `/api/offers/${encodeURIComponent(offerId)}/reject`;
      await apiPostJSON(endpoint);
      state.offers = state.offers.filter((o) => o.transfer_id !== offerId);
      state.activeOfferId = null;
      showToast(choice === 'accept' ? 'Offer accepted!' : 'Offer rejected.');
      await refreshState();
    } catch (err) {
      showToast(`Offer action failed: ${err.message}`);
    }
  });

  function connectSSE() {
    if (state.eventSource) {
      state.eventSource.close();
      state.eventSource = null;
    }
    const es = new EventSource('/api/events');
    state.eventSource = es;

    es.addEventListener('open', () => {
      state.reconnectDelayMs = 1000;
      els.sseStatus.className = 'pill pill-ok';
      els.sseStatus.textContent = 'Live (SSE)';
      els.sseStatus.title = 'Live updates over Server-Sent Events';
    });

    // One bad SSE message must not stop the stream; log it so it is visible in DevTools.
    const onEvent = (name, handle) => {
      es.addEventListener(name, (e) => {
        try {
          handle(JSON.parse(e.data));
        } catch (err) {
          console.warn(`lanshare: bad "${name}" event`, err);
        }
      });
    };
    const resync = () => refreshState().catch((err) => console.warn('lanshare: state refresh failed', err));

    onEvent('snapshot', applySnapshot);

    onEvent('peers', (payload) => {
      state.peers = payload.peers || [];
      renderPeers();
    });

    onEvent('offer', (offer) => {
      state.offers = state.offers.filter((o) => o.transfer_id !== offer.transfer_id);
      state.offers.push(offer);
      syncOfferModal();
    });

    onEvent('progress', (ev) => {
      const existing = state.transfers.get(ev.transfer_id);
      if (existing) {
        existing.bytes_transferred = ev.bytes_transferred;
        existing.file_size = ev.total_bytes || existing.file_size;
        existing.speed_bps = ev.speed_bps;
        existing.eta_seconds = ev.eta_seconds;
        if (ev.worker_pid) existing.worker_pid = ev.worker_pid;
        if (ev.state) existing.state = ev.state;
        renderTransfers();
      } else {
        resync();
      }
    });

    onEvent('transfer_done', (payload) => {
      if (payload.job) {
        state.transfers.set(payload.transfer_id, payload.job);
        renderTransfers();
      }
      resync();
    });

    onEvent('history', (payload) => {
      state.history = payload.records || [];
      renderHistory();
    });

    es.addEventListener('error', () => {
      es.close();
      state.eventSource = null;
      els.sseStatus.className = 'pill pill-warn';
      els.sseStatus.textContent = 'Reconnecting...';
      const delay = state.reconnectDelayMs;
      state.reconnectDelayMs = Math.min(4000, state.reconnectDelayMs * 2);
      setTimeout(() => {
        refreshState().catch(() => {});
        connectSSE();
      }, delay);
    });
  }

  els.manualPeerForm.addEventListener('submit', async (e) => {
    e.preventDefault();
    const addr = els.manualPeerAddr.value.trim();
    const name = els.manualPeerName.value.trim();
    if (!addr) return;
    try {
      await apiPostJSON('/api/peers', { addr, name });
      els.manualPeerAddr.value = '';
      els.manualPeerName.value = '';
      showToast(`Added manual peer ${addr}`);
      await refreshState();
    } catch (err) {
      showToast(`Failed to add peer: ${err.message}`);
    }
  });

  els.hiddenFileInput.addEventListener('change', () => {
    const file = els.hiddenFileInput.files && els.hiddenFileInput.files[0];
    if (file && state.pendingUploadPeer) {
      pushFileToPeer(state.pendingUploadPeer, file);
    }
    state.pendingUploadPeer = null;
  });

  els.refreshBtn.addEventListener('click', () => {
    refreshState().then(() => showToast('State refreshed')).catch((err) => showToast(err.message));
  });

  refreshState().catch(() => {});
  connectSSE();
})();
