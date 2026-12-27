'use strict';

const $ = (sel) => document.querySelector(sel);

function el(tag, cls, text) {
  const node = document.createElement(tag);
  if (cls) node.className = cls;
  if (text !== undefined && text !== null) node.textContent = text;
  return node;
}

async function api(path, opts) {
  const options = Object.assign({ credentials: 'same-origin', headers: {} }, opts || {});
  if (options.body) options.headers['Content-Type'] = 'application/json';
  const res = await fetch(path, options);
  if (!res.ok) {
    let msg = res.status + ' ' + res.statusText;
    try {
      const data = await res.json();
      if (data && data.error) msg = data.error;
    } catch (_) { /* not JSON */ }
    throw new Error(msg);
  }
  return res.json();
}

function fmtUptime(sec) {
  sec = Math.max(0, Math.floor(sec || 0));
  const h = Math.floor(sec / 3600);
  const m = Math.floor((sec % 3600) / 60);
  const s = sec % 60;
  if (h > 0) return h + 'h ' + m + 'm';
  if (m > 0) return m + 'm ' + s + 's';
  return s + 's';
}

function copyButton(text) {
  const btn = el('button', 'ghost copy', 'Copy');
  btn.type = 'button';
  btn.addEventListener('click', async () => {
    try {
      await navigator.clipboard.writeText(text);
      btn.textContent = 'Copied';
    } catch (_) {
      btn.textContent = 'Select + copy';
    }
    setTimeout(() => { btn.textContent = 'Copy'; }, 1400);
  });
  return btn;
}

function urlRow(label, url) {
  const wrap = el('div', 'url-row');
  wrap.appendChild(el('div', 'url-label', label));
  const box = el('div', 'url-box');
  const code = el('code', null, url);
  code.title = url;
  box.appendChild(code);
  box.appendChild(copyButton(url));
  wrap.appendChild(box);
  return wrap;
}

function renderMounts(mounts) {
  const root = $('#mounts');
  root.replaceChildren();
  if (!mounts.length) {
    root.appendChild(el('div', 'card', 'No mount points yet. Add one in the configuration below.'));
    return;
  }
  for (const m of mounts) {
    const card = el('div', 'card');

    const head = el('div', 'card-head');
    const titleWrap = el('div');
    titleWrap.appendChild(el('div', 'card-title', m.name || m.path));
    titleWrap.appendChild(el('div', 'card-path', m.path));
    head.appendChild(titleWrap);
    head.appendChild(el('span', 'badge ' + (m.active ? 'live' : 'off'), m.active ? 'Live' : 'Offline'));
    card.appendChild(head);

    const stats = el('div', 'stats');
    const addStat = (label, value) => {
      const st = el('div', 'stat');
      st.appendChild(el('b', null, value));
      st.appendChild(el('span', null, label));
      stats.appendChild(st);
    };
    if (m.active) {
      const codecName = m.profile && m.profile.indexOf('HE') === 0
        ? m.profile
        : (m.codec || '?') + (m.profile ? ' ' + m.profile : '');
      addStat('Codec', codecName + (m.bitrate_kbps ? ' ' + m.bitrate_kbps + 'k' : ''));
      addStat('Listeners', String(m.listeners));
      addStat('Uptime', fmtUptime(m.uptime_sec));
    } else {
      addStat('Codec', '—');
      addStat('Listeners', String(m.listeners));
      addStat('Uptime', '—');
    }
    card.appendChild(stats);

    if (m.title) {
      const np = el('div', 'now-playing', '\u266a ' + m.title);
      np.title = m.title;
      card.appendChild(np);
    }
    if (m.station_name) {
      card.appendChild(el('div', 'station', m.station_name + (m.genre ? ' \u00b7 ' + m.genre : '')));
    }

    if (m.active) {
      const info = (m.sample_rate ? (m.sample_rate + ' Hz · ' + (m.channels || 1) + ' ch') : '') +
        (m.source ? ' · from ' + m.source : '');
      card.appendChild(el('div', 'hint', info));
    }
    if (m.description) card.appendChild(el('div', 'hint', m.description));

    card.appendChild(urlRow('HLS playlist', m.hls_url));
    card.appendChild(urlRow('Encoder URL (Icecast push)', m.encoder_url));

    if (m.active) {
      const playing = player.mount === m.path;
      const btn = el('button', 'ghost preview-btn', playing ? '\u25a0 Stop preview' : '\u25b6 Preview audio');
      btn.type = 'button';
      btn.addEventListener('click', () => {
        if (player.mount === m.path) stopPreview();
        else startPreview(m);
      });
      card.appendChild(btn);
    }
    root.appendChild(card);
  }
}

async function refreshStatus() {
  try {
    const st = await api('/api/status');
    $('#version').textContent = 'v' + st.version;
    const anyLive = st.mounts.some((m) => m.active);
    $('#liveDot').classList.toggle('on', anyLive);
    $('#banner').classList.add('hidden');
    renderMounts(st.mounts);
  } catch (err) {
    const banner = $('#banner');
    banner.textContent = 'Cannot load status: ' + err.message;
    banner.classList.remove('hidden');
  }
}

/* ---------- audio preview player ---------- */

const audioEl = $('#player');
const player = { hls: null, mount: '' };

function stopPreview() {
  if (player.hls) {
    player.hls.destroy();
    player.hls = null;
  }
  audioEl.pause();
  audioEl.removeAttribute('src');
  audioEl.load();
  player.mount = '';
  $('#playerBar').classList.add('hidden');
  refreshStatus();
}

// hls.js is embedded in the binary when web/hls.min.js exists. If it is not
// present, load the same version from the CDN.
const HLS_CDN = 'https://cdn.jsdelivr.net/npm/hls.js@1.5.20/dist/hls.min.js';
let hlsLoader = null;

function loadHlsLib() {
  if (window.Hls) return Promise.resolve(window.Hls);
  if (!hlsLoader) {
    hlsLoader = new Promise((resolve, reject) => {
      const s = document.createElement('script');
      s.src = HLS_CDN;
      s.onload = () => resolve(window.Hls);
      s.onerror = () => { hlsLoader = null; reject(new Error('cannot load hls.js')); };
      document.head.appendChild(s);
    });
  }
  return hlsLoader;
}

function attachHls(HlsLib, url) {
  const hls = new HlsLib({ liveSyncDurationCount: 3 });
  player.hls = hls;
  hls.on(HlsLib.Events.MANIFEST_PARSED, () => {
    audioEl.play().catch(() => {});
  });
  hls.on(HlsLib.Events.ERROR, (ev, data) => {
    if (!data.fatal) return;
    if (data.type === HlsLib.ErrorTypes.NETWORK_ERROR) {
      hls.startLoad();
    } else if (data.type === HlsLib.ErrorTypes.MEDIA_ERROR) {
      hls.recoverMediaError();
    } else {
      $('#playerTitle').textContent = 'Playback stopped (' + data.details + ')';
    }
  });
  hls.loadSource(url);
  hls.attachMedia(audioEl);
}

function startPreview(m) {
  stopPreview();
  player.mount = m.path;
  $('#playerTitle').textContent = (m.name || m.path) + (m.title ? ' \u2014 ' + m.title : '');
  $('#playerMount').textContent = m.hls_url;
  $('#playerBar').classList.remove('hidden');
  refreshStatus();

  const url = m.hls_url;
  const playNative = () => {
    if (audioEl.canPlayType('application/vnd.apple.mpegurl')) {
      audioEl.src = url;
      audioEl.play().catch(() => {});
    } else {
      $('#playerTitle').textContent = 'This browser cannot play HLS.';
    }
  };

  if (window.Hls && window.Hls.isSupported()) {
    attachHls(window.Hls, url);
    return;
  }
  loadHlsLib().then((HlsLib) => {
    if (player.mount !== m.path) return;
    if (HlsLib && HlsLib.isSupported()) attachHls(HlsLib, url);
    else playNative();
  }).catch(() => {
    if (player.mount === m.path) playNative();
  });
}

$('#playerClose').addEventListener('click', stopPreview);

/* ---------- configuration form ---------- */

let mountRowCount = 0;

function addMountRow(m) {
  m = m || { path: '/', name: '', description: '', password: '' };
  const row = el('div', 'mount-row');
  row.dataset.id = String(mountRowCount++);

  const fields = [
    ['path', 'Mount path', m.path, '/stream'],
    ['name', 'Display name', m.name, 'Main stream'],
    ['description', 'Description (optional)', m.description, ''],
    ['password', 'Password (optional)', m.password, 'uses source password'],
  ];
  for (const [key, labelText, value, placeholder] of fields) {
    const label = el('label', null, labelText);
    const input = el('input');
    input.name = key;
    input.value = value || '';
    input.placeholder = placeholder;
    label.appendChild(input);
    row.appendChild(label);
  }
  const remove = el('button', 'ghost remove', 'Remove');
  remove.type = 'button';
  remove.addEventListener('click', () => row.remove());
  row.appendChild(remove);
  $('#mountRows').appendChild(row);
}

function fillForm(cfg) {
  const form = $('#cfg');
  form.listen.value = cfg.listen || '';
  form.source_listen.value = cfg.source_listen || '';
  form.source_password.value = cfg.source_password || '';
  form.admin_password.value = cfg.admin_password || '';
  form.segment_duration.value = cfg.hls ? cfg.hls.segment_duration : 4;
  form.playlist_size.value = cfg.hls ? cfg.hls.playlist_size : 6;
  $('#mountRows').replaceChildren();
  for (const m of cfg.mounts || []) addMountRow(m);
}

async function loadConfig() {
  try {
    const cfg = await api('/api/config');
    fillForm(cfg);
  } catch (err) {
    showSaveMsg('Cannot load configuration: ' + err.message, 'err');
  }
}

function showSaveMsg(text, cls) {
  const node = $('#saveMsg');
  node.textContent = text;
  node.className = 'save-msg ' + (cls || '');
}

async function saveConfig(ev) {
  ev.preventDefault();
  const form = $('#cfg');
  const mounts = [];
  for (const row of document.querySelectorAll('#mountRows .mount-row')) {
    const val = (name) => row.querySelector('input[name="' + name + '"]').value.trim();
    mounts.push({
      path: val('path'),
      name: val('name'),
      description: val('description'),
      password: val('password'),
    });
  }
  const payload = {
    listen: form.listen.value.trim(),
    source_listen: form.source_listen.value.trim(),
    source_password: form.source_password.value,
    admin_password: form.admin_password.value,
    hls: {
      segment_duration: parseFloat(form.segment_duration.value),
      playlist_size: parseInt(form.playlist_size.value, 10),
    },
    mounts: mounts,
  };
  const btn = form.querySelector('button[type="submit"]');
  btn.disabled = true;
  showSaveMsg('Saving…', '');
  try {
    const res = await api('/api/config', { method: 'PUT', body: JSON.stringify(payload) });
    showSaveMsg(res.message || 'Saved.', 'ok');
    await loadConfig();
    await refreshStatus();
  } catch (err) {
    showSaveMsg(err.message, 'err');
  } finally {
    btn.disabled = false;
  }
}

$('#cfg').addEventListener('submit', saveConfig);
$('#addMount').addEventListener('click', () => addMountRow());
$('#refresh').addEventListener('click', refreshStatus);

(async function init() {
  await loadConfig();
  await refreshStatus();
  setInterval(refreshStatus, 3000);
})();
