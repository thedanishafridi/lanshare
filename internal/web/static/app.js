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
    hiddenFileInput: document.getElementById('hidden-file-input'),
  };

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
    els.nodeMeta.textContent =
      `${state.node.name} | TCP :${state.node.tcp_port} | UDP :${state.node.discovery_port} | PID ${state.node.pid} (PPID ${state.node.ppid})`;
  }

  function renderPeers() {
    els.peersGrid.replaceChildren();
    if (!state.peers.length) {
      const p = document.createElement('p');
      p.className = 'empty';
      p.textContent = 'No peers discovered yet. Add one manually or wait for UDP broadcast.';
      els.peersGrid.appendChild(p);
      return;
    }

    for (const peer of state.peers) {
      const card = document.createElement('div');
      card.className = 'peer-card';
      card.dataset.peerId = peer.id;

      const title = document.createElement('div');
      title.className = 'peer-title';
      const nameSpan = document.createElement('span');
      nameSpan.textContent = peer.name || peer.id;
      const badge = document.createElement('span');
      badge.className = peer.manual ? 'pill pill-warn' : 'pill pill-ok';
      badge.textContent = peer.manual ? 'Manual' : 'LAN';
      title.append(nameSpan, badge);

      const addr = document.createElement('div');
      addr.className = 'muted mono';
      addr.textContent = `${peer.ip}:${peer.port}`;

      const dropHint = document.createElement('div');
      dropHint.className = 'muted';
      dropHint.textContent = 'Drop file here to push';

      const actions = document.createElement('div');
      actions.className = 'peer-actions';

      const browseBtn = document.createElement('button');
      browseBtn.type = 'button';
      browseBtn.className = 'btn btn-secondary btn-sm';
      browseBtn.textContent = 'Browse';
      browseBtn.addEventListener('click', () => browsePeerFiles(peer));

      const sendBtn = document.createElement('button');
      sendBtn.type = 'button';
      sendBtn.className = 'btn btn-primary btn-sm';
      sendBtn.textContent = 'Send File';
      sendBtn.addEventListener('click', () => {
        state.pendingUploadPeer = peer;
        els.hiddenFileInput.value = '';
        els.hiddenFileInput.click();
      });

      actions.append(browseBtn, sendBtn);
      card.append(title, addr, dropHint, actions);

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
  }

  async function browsePeerFiles(peer) {
    state.selectedPeer = peer;
    els.browserPeerLabel.textContent = `Browsing ${peer.name} (${peer.ip}:${peer.port})`;
    els.filesList.replaceChildren();
    const loading = document.createElement('p');
    loading.className = 'muted';
    loading.textContent = 'Loading shared files...';
    els.filesList.appendChild(loading);

    try {
      const res = await fetch(`/api/peers/${encodeURIComponent(peer.id)}/files`);
      const data = await res.json().catch(() => ({}));
      if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
      renderFiles(peer, data.files || []);
    } catch (err) {
      els.filesList.replaceChildren();
      const p = document.createElement('p');
      p.className = 'empty';
      p.textContent = `Failed to list files: ${err.message}`;
      els.filesList.appendChild(p);
    }
  }

  function renderFiles(peer, files) {
    els.filesList.replaceChildren();
    if (!files.length) {
      const p = document.createElement('p');
      p.className = 'empty';
      p.textContent = 'Peer shared/ directory is empty.';
      els.filesList.appendChild(p);
      return;
    }

    for (const f of files) {
      const row = document.createElement('div');
      row.className = 'file-row';

      const info = document.createElement('div');
      const nameEl = document.createElement('div');
      nameEl.className = 'mono';
      nameEl.textContent = f.rel_path || f.name;
      const metaEl = document.createElement('div');
      metaEl.className = 'muted';
      metaEl.textContent = formatBytes(f.size);
      info.append(nameEl, metaEl);

      const dlBtn = document.createElement('button');
      dlBtn.type = 'button';
      dlBtn.className = 'btn btn-primary btn-sm';
      dlBtn.textContent = 'Download';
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

      row.append(info, dlBtn);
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
      const p = document.createElement('p');
      p.className = 'empty';
      p.textContent = 'No active transfers.';
      els.transfersList.appendChild(p);
      return;
    }

    for (const job of list) {
      const card = document.createElement('div');
      card.className = 'transfer-card';

      const pct = job.file_size > 0
        ? Math.min(100, Math.max(0, (job.bytes_transferred / job.file_size) * 100))
        : (job.state === 'completed' ? 100 : 0);

      const top = document.createElement('div');
      top.className = 'transfer-top';

      const left = document.createElement('div');
      const title = document.createElement('strong');
      title.textContent = `${job.file_name} `;
      const dirBadge = document.createElement('span');
      dirBadge.className = 'pill';
      dirBadge.textContent = `${job.kind || ''} / ${job.direction || ''}`;
      left.append(title, dirBadge);

      const right = document.createElement('div');
      right.style.display = 'flex';
      right.style.gap = '0.45rem';
      right.style.alignItems = 'center';

      const stBadge = document.createElement('span');
      stBadge.className = statePillClass(job.state);
      stBadge.textContent = job.state;
      right.appendChild(stBadge);

      const hashBadge = document.createElement('span');
      if (job.verified) {
        hashBadge.className = 'pill pill-ok mono';
        hashBadge.textContent = `SHA-256 OK (${(job.sha256 || '').slice(0, 8)})`;
      } else if (job.state === 'failed') {
        hashBadge.className = 'pill pill-danger';
        hashBadge.textContent = 'SHA-256 Failed';
      } else {
        hashBadge.className = 'pill';
        hashBadge.textContent = 'SHA-256 Pending';
      }
      right.appendChild(hashBadge);

      if (!['completed', 'failed', 'cancelled'].includes(job.state)) {
        const cancelBtn = document.createElement('button');
        cancelBtn.type = 'button';
        cancelBtn.className = 'btn btn-danger btn-sm';
        cancelBtn.textContent = 'Cancel';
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
      fill.style.width = `${pct.toFixed(1)}%`;
      track.appendChild(fill);

      const meta = document.createElement('div');
      meta.className = 'transfer-meta';
      const items = [
        `${pct.toFixed(1)}% (${formatBytes(job.bytes_transferred)} / ${formatBytes(job.file_size)})`,
        `Speed: ${formatSpeed(job.speed_bps)}`,
        `ETA: ${formatETA(job.eta_seconds)}`,
        `Worker PID: ${job.worker_pid || '--'}`,
        `Peer: ${job.peer_name || job.peer_addr || '--'}`,
      ];
      if (job.error) items.push(`Error: ${job.error}`);
      for (const txt of items) {
        const span = document.createElement('span');
        span.textContent = txt;
        meta.appendChild(span);
      }

      card.append(top, track, meta);
      els.transfersList.appendChild(card);
    }
  }

  function renderHistory() {
    els.historyBody.replaceChildren();
    if (!state.history.length) {
      const tr = document.createElement('tr');
      const td = document.createElement('td');
      td.colSpan = 8;
      td.className = 'empty';
      td.textContent = 'No transfer history yet.';
      tr.appendChild(td);
      els.historyBody.appendChild(tr);
      return;
    }

    const sorted = [...state.history].reverse();
    for (const rec of sorted) {
      const tr = document.createElement('tr');
      const cells = [
        rec.file_name,
        `${rec.kind || ''}/${rec.direction || ''}`,
        rec.peer_name || rec.peer_addr || '--',
        formatBytes(rec.file_size),
      ];
      for (const c of cells) {
        const td = document.createElement('td');
        td.textContent = c;
        tr.appendChild(td);
      }

      const stTd = document.createElement('td');
      const stPill = document.createElement('span');
      stPill.className = statePillClass(rec.state);
      stPill.textContent = rec.state;
      stTd.appendChild(stPill);
      tr.appendChild(stTd);

      const shaTd = document.createElement('td');
      shaTd.className = 'mono';
      shaTd.textContent = rec.verified ? `OK ${(rec.sha256 || '').slice(0, 10)}` : (rec.error || '--');
      tr.appendChild(shaTd);

      const pidTd = document.createElement('td');
      pidTd.className = 'mono';
      pidTd.textContent = rec.worker_pid ? String(rec.worker_pid) : '--';
      tr.appendChild(pidTd);

      const finTd = document.createElement('td');
      finTd.textContent = rec.finished_at ? new Date(rec.finished_at).toLocaleTimeString() : '--';
      tr.appendChild(finTd);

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
    const lines = [
      `From: ${pending.sender_name || pending.sender_id} (${pending.sender_addr || ''})`,
      `File: ${pending.file_name}`,
      `Size: ${formatBytes(pending.file_size)}`,
    ];
    for (const line of lines) {
      const div = document.createElement('div');
      div.textContent = line;
      els.offerDetails.appendChild(div);
    }

    const updateCountdown = () => {
      const remMs = new Date(pending.expires_at).getTime() - Date.now();
      if (remMs <= 0) {
        els.offerCountdown.textContent = 'Offer expired.';
        clearInterval(state.offerCountdownTimer);
        if (els.offerModal.open) els.offerModal.close('');
        refreshState().catch(() => {});
        return;
      }
      els.offerCountdown.textContent = `Expires in ${Math.ceil(remMs / 1000)}s`;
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
    });

    es.addEventListener('snapshot', (e) => {
      try { applySnapshot(JSON.parse(e.data)); } catch (_) {}
    });

    es.addEventListener('peers', (e) => {
      try {
        const payload = JSON.parse(e.data);
        state.peers = payload.peers || [];
        renderPeers();
      } catch (_) {}
    });

    es.addEventListener('offer', (e) => {
      try {
        const offer = JSON.parse(e.data);
        state.offers = state.offers.filter((o) => o.transfer_id !== offer.transfer_id);
        state.offers.push(offer);
        syncOfferModal();
      } catch (_) {}
    });

    es.addEventListener('progress', (e) => {
      try {
        const ev = JSON.parse(e.data);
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
          refreshState().catch(() => {});
        }
      } catch (_) {}
    });

    es.addEventListener('transfer_done', (e) => {
      try {
        const payload = JSON.parse(e.data);
        if (payload.job) {
          state.transfers.set(payload.transfer_id, payload.job);
          renderTransfers();
        }
        refreshState().catch(() => {});
      } catch (_) {}
    });

    es.addEventListener('history', (e) => {
      try {
        const payload = JSON.parse(e.data);
        state.history = payload.records || [];
        renderHistory();
      } catch (_) {}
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
