// The phone's side: join with the scanned code, then send files and take shared ones.
(() => {
  'use strict';
  const $ = (id) => document.getElementById(id);
  let computer = 'the computer';
  let sending = null; // { id, xhr, stopped }
  let wake = null;

  const view = (name, title, sub = '') => {
    document.body.dataset.view = name;
    if ($('title').textContent !== title) $('title').textContent = title;
    $('sub').textContent = sub;
    const mark = { done: '#i-check', over: '#i-x' }[name] || '#i-arrow';
    $('mark-icon').setAttribute('href', mark);
  };

  const size = (n) => {
    const units = ['B', 'KB', 'MB', 'GB'];
    let i = 0;
    while (n >= 1000 && i < 3) { n /= 1000; i++; }
    return `${i && n < 10 ? n.toFixed(1) : Math.round(n)} ${units[i]}`;
  };
  const count = (n) => (n === 1 ? '1 file' : `${n} files`);

  const call = async (method, url, body, signal) => {
    const res = await fetch(url, {
      method,
      signal,
      headers: { 'X-LANShare-Phone': '1', 'Content-Type': 'application/json' },
      body: body ? JSON.stringify(body) : undefined,
    });
    const data = res.status === 204 ? null : await res.json().catch(() => null);
    if (!res.ok) throw Object.assign(new Error((data && data.error) || 'something went wrong'), { status: res.status });
    return data;
  };

  const over = (title, sub) => {
    sending = null;
    view('over', title, sub);
  };

  function ready(data) {
    computer = data.computer;
    renderList(data.files);
    if (!sending && document.body.dataset.view !== 'done') view('ready', computer, 'Connected');
  }

  function renderList(files) {
    $('shared').hidden = !files.length;
    $('list').replaceChildren(...files.map((f) => {
      const a = document.createElement('a');
      a.href = `/shared/${(f.rel_path || f.name).split('/').map(encodeURIComponent).join('/')}`;
      a.setAttribute('download', '');
      const text = document.createElement('span');
      text.className = 'name';
      const b = document.createElement('b');
      b.textContent = f.name;
      const small = document.createElement('small');
      small.textContent = size(f.size);
      text.append(b, small);
      const icon = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
      icon.setAttribute('class', 'icon');
      icon.setAttribute('aria-hidden', 'true');
      const use = document.createElementNS('http://www.w3.org/2000/svg', 'use');
      use.setAttribute('href', '#i-down');
      icon.append(use);
      a.append(text, icon);
      const li = document.createElement('li');
      li.append(a);
      return li;
    }));
  }

  async function refresh() {
    if (['joining', 'over'].includes(document.body.dataset.view)) return;
    try {
      ready(await call('GET', '/session'));
    } catch (err) {
      if (err.status === 401) over('Disconnected', 'Scan a new code to connect again');
      else if (err.status === 403) over(`${computer} is hidden`, 'It is not taking anything right now');
      else if (!sending) over(`Lost ${computer}`, 'Check that both are on the same Wi-Fi, then reload');
    }
  }

  async function join() {
    const code = location.hash.slice(1);
    // The code works once; keep it out of the history and of anything the user shares.
    history.replaceState(null, '', '/');
    if (sending) return;
    if (!code) {
      try {
        ready(await call('GET', '/session'));
        view('ready', computer, 'Connected');
      } catch {
        over('Not connected', 'Scan the code on your computer');
      }
      return;
    }
    view('joining', 'Say yes on your computer', 'It is asking about this phone');
    try {
      ready(await call('POST', '/join', { code }));
      view('ready', computer, 'Connected');
    } catch (err) {
      // Reopening an old link is fine while this phone is still connected.
      const still = err.status === 410 && await call('GET', '/session').catch(() => null);
      if (still) {
        ready(still);
        view('ready', computer, 'Connected');
      } else if (err.status === 410) over('This code is used up', 'Scan the new one on your computer');
      else if (err.status === 409) over('Another phone is joining', 'Try again in a moment');
      else if (err.status === 403) over('Not allowed', 'Nobody said yes on the computer');
      else over("Couldn't connect", 'Check that both are on the same Wi-Fi');
    }
  }

  const put = (url, file, onProgress) => new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    sending.xhr = xhr;
    xhr.open('PUT', url);
    xhr.setRequestHeader('X-LANShare-Phone', '1');
    xhr.upload.onprogress = (e) => onProgress(e.loaded);
    xhr.onload = () => (xhr.status === 204 ? resolve() : reject(Object.assign(new Error('refused'), { status: xhr.status })));
    xhr.onerror = xhr.onabort = () => reject(new Error('lost'));
    xhr.send(file);
  });

  async function send(files) {
    if (!files.length || sending) return;
    const job = { stopped: false, ask: new AbortController() };
    sending = job;
    const total = files.reduce((n, f) => n + f.size, 0);
    view('asking', `Asking ${computer}`, `${count(files.length)}, ${size(total)}`);
    let before = 0;
    try {
      const { id } = await call('POST', '/send', { files: files.map((f) => ({ name: f.name, size: f.size })) }, job.ask.signal);
      $('fill').style.transform = 'scaleX(0)';
      view('sending', `Sending to ${computer}`, `0 of ${size(total)}`);
      try { wake = await navigator.wakeLock.request('screen'); } catch { /* plain HTTP has no wake lock on most phones */ }
      for (let i = 0; i < files.length; i++) {
        await put(`/send/${id}/${i}`, files[i], (n) => {
          const done = Math.min(before + n, total);
          const part = total ? done / total : 1;
          $('fill').style.transform = `scaleX(${part})`;
          $('bar').setAttribute('aria-valuenow', String(Math.round(part * 100)));
          $('sub').textContent = `${size(done)} of ${size(total)}`;
        });
        before += files[i].size;
      }
      sending = null;
      view('done', `${computer} has ${files.length === 1 ? 'it' : 'them'}`, `${count(files.length)}, ${size(total)}`);
    } catch (err) {
      sending = null;
      if (err.status === 401) over('Disconnected', 'Scan a new code to connect again');
      else if (job.stopped) view('ready', computer, 'Cancelled');
      else if (err.status === 403) view('ready', computer, 'Not accepted this time');
      else if (err.status === 409) view('ready', computer, 'Cancelled on the computer');
      else view('ready', computer, "Didn't arrive. Try again");
    } finally {
      if (!job.left) call('DELETE', '/send').catch(() => {});
      if (wake) wake.release().catch(() => {});
      wake = null;
    }
  }

  $('files').addEventListener('change', (e) => {
    const files = [...e.target.files];
    e.target.value = '';
    send(files);
  });
  $('stop').addEventListener('click', () => {
    if (!sending) return;
    sending.stopped = true;
    sending.ask.abort();
    if (sending.xhr) sending.xhr.abort();
  });
  $('leave').addEventListener('click', async () => {
    if (sending) {
      sending.left = true; // leaving ends the send on the computer too
      $('stop').click();
    }
    await call('POST', '/leave').catch(() => {});
    over('Disconnected', 'Scan a new code to connect again');
  });
  document.addEventListener('visibilitychange', () => { if (!document.hidden) refresh(); });
  setInterval(() => { if (!document.hidden) refresh(); }, 10000);
  addEventListener('hashchange', () => { if (location.hash.length > 1) join(); });
  join();
})();
