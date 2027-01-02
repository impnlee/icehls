'use strict';

const $ = (sel) => document.querySelector(sel);

function el(tag, cls, text) {
  const node = document.createElement(tag);
  if (cls) node.className = cls;
  if (text !== undefined && text !== null) node.textContent = text;
  return node;
}

async function api(path, opts) {
  const options = Object.assign({ credentials: 'same-origin', cache: 'no-store', headers: {} }, opts || {});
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

function urlRow(label, url, hint) {
  const wrap = el('div', 'url-row');
  wrap.appendChild(el('div', 'url-label', label));
  const box = el('div', 'url-box');
  const code = el('code', null, url);
  code.title = url;
  box.appendChild(code);
  box.appendChild(copyButton(url));
  wrap.appendChild(box);
  if (hint) wrap.appendChild(el('div', 'hint url-hint', hint));
  return wrap;
}

let regionNames = null;
try {
  if (typeof Intl !== 'undefined' && Intl.DisplayNames) {
    regionNames = new Intl.DisplayNames(['en'], { type: 'region' });
  }
} catch (_) { /* older browser */ }

function fmtCountry(code) {
  if (!code) return '—';
  if (regionNames) {
    try {
      const name = regionNames.of(code);
      if (name && name !== code) return name + ' (' + code + ')';
    } catch (_) { /* unknown region code */ }
  }
  return code;
}

function renderListenersTable(list) {
  if (!list || !list.length) {
    return el('div', 'hint', 'No active listeners.');
  }
  const scroll = el('div', 'listener-scroll');
  const table = el('table', 'listener-table');
  const thead = el('thead');
  const hr = el('tr');
  for (const h of ['IP address', 'Location', 'ISP', 'User agent', 'Listening', 'Via']) {
    const th = el('th', null, h);
    th.scope = 'col';
    hr.appendChild(th);
  }
  thead.appendChild(hr);
  table.appendChild(thead);
  const tbody = el('tbody');
  const cell = (label, cls, text) => {
    const td = el('td', cls, text);
    td.dataset.label = label;
    return td;
  };
  for (const l of list) {
    const tr = el('tr');
    tr.appendChild(cell('IP address', 'mono', l.ip || '—'));
    const area = [l.city, l.region].filter(Boolean).join(', ');
    const country = fmtCountry(l.country);
    const locText = area ? (country !== '—' ? country + ' · ' + area : area) : country;
    const loc = cell('Location', 'loc', locText);
    if (l.country || area) loc.title = [l.country, l.region, l.city].filter(Boolean).join(' · ');
    tr.appendChild(loc);
    const isp = cell('ISP', 'isp', l.isp || '—');
    if (l.isp) isp.title = l.isp;
    tr.appendChild(isp);
    const ua = cell('User agent', 'ua', l.user_agent || '—');
    if (l.user_agent) ua.title = l.user_agent;
    tr.appendChild(ua);
    tr.appendChild(cell('Listening', null, fmtUptime(l.duration_sec)));
    tr.appendChild(cell('Via', null, l.via || '—'));
    tbody.appendChild(tr);
  }
  table.appendChild(tbody);
  scroll.appendChild(table);
  return scroll;
}

let openListenersPath = null;

function renderListenersDialog(m) {
  const count = m.listeners || 0;
  $('#listenersSub').textContent = (m.name || m.path) + ' · ' + count + (count === 1 ? ' listener' : ' listeners');
  $('#listenersBody').replaceChildren(renderListenersTable(m.listener_details || []));
}

function listenersDialogOpen() {
  const dlg = $('#listenersDialog');
  return !!dlg.open || dlg.classList.contains('fallback');
}

function showListenersDialog() {
  const dlg = $('#listenersDialog');
  if (listenersDialogOpen()) return;
  document.body.classList.add('modal-open');
  if (typeof dlg.showModal === 'function') {
    try {
      dlg.showModal();
      return;
    } catch (_) { /* use the fixed overlay below */ }
  }
  dlg.classList.add('fallback');
  dlg.setAttribute('open', '');
  $('#listenersBackdrop').classList.remove('hidden');
}

function afterListenersClose() {
  const dlg = $('#listenersDialog');
  dlg.classList.remove('fallback');
  document.body.classList.remove('modal-open');
  $('#listenersBackdrop').classList.add('hidden');
  const path = openListenersPath;
  openListenersPath = null;
  if (!path) return;
  const btn = [...document.querySelectorAll('.stat.clickable')].find((b) => b.dataset.mount === path);
  if (btn) btn.focus();
}

function closeListenersDialog() {
  const dlg = $('#listenersDialog');
  if (!listenersDialogOpen()) return;
  if (dlg.classList.contains('fallback')) {
    dlg.removeAttribute('open');
    afterListenersClose();
    return;
  }
  if (typeof dlg.close === 'function' && dlg.open) {
    dlg.close();
    return;
  }
  dlg.removeAttribute('open');
  afterListenersClose();
}

function openListeners(m) {
  openListenersPath = m.path;
  renderListenersDialog(m);
  showListenersDialog();
}

function refreshOpenListeners(mounts) {
  if (!listenersDialogOpen() || !openListenersPath) return;
  const m = mounts.find((x) => x.path === openListenersPath);
  if (!m || !m.active) {
    closeListenersDialog();
    return;
  }
  renderListenersDialog(m);
}

let lastMountsSignature = '';
let uptimeNodes = new Map();

function mountsKey(mounts) {
  return JSON.stringify(mounts.map((m) => [
    m.path, m.name || '', m.description || '', !!m.active, m.codec || '', m.profile || '',
    m.bitrate_kbps || 0, m.sample_rate || 0, m.channels || 0, m.source || '',
    m.listeners || 0, m.title || '', m.station_name || '', m.genre || '',
    m.stream_url || '', m.raw_url || '', m.hls_url || '', m.encoder_url || '', player.mount === m.path,
  ]));
}

function updateMountUptimes(mounts) {
  for (const m of mounts) {
    const node = uptimeNodes.get(m.path);
    if (node) node.textContent = fmtUptime(m.uptime_sec);
  }
}

function renderMounts(mounts) {
  const root = $('#mounts');
  root.replaceChildren();
  uptimeNodes = new Map();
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
    const addStat = (label, value, onClick, ariaLabel) => {
      const st = el(onClick ? 'button' : 'div', 'stat' + (onClick ? ' clickable' : ''));
      if (onClick) {
        st.type = 'button';
        st.title = 'Show listener details';
        st.dataset.mount = m.path;
        st.setAttribute('aria-haspopup', 'dialog');
        if (ariaLabel) st.setAttribute('aria-label', ariaLabel);
        st.addEventListener('click', onClick);
      }
      const valueEl = el('b', null, value);
      if (label === 'Uptime' && m.active) uptimeNodes.set(m.path, valueEl);
      st.appendChild(valueEl);
      st.appendChild(el('span', null, label));
      stats.appendChild(st);
    };
    if (m.active) {
      const codecName = m.profile && m.profile.indexOf('HE') === 0
        ? m.profile
        : (m.codec || '?') + (m.profile ? ' ' + m.profile : '');
      addStat('Codec', codecName + (m.bitrate_kbps ? ' ' + m.bitrate_kbps + 'k' : ''));
      addStat('Listeners', String(m.listeners), () => openListeners(m),
        'Show listener details for ' + (m.name || m.path) + ', ' + m.listeners + (m.listeners === 1 ? ' listener' : ' listeners'));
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

    const rawUrl = m.raw_url || m.stream_url;
    if (rawUrl) card.appendChild(urlRow('Raw audio stream (Icecast)', rawUrl,
      'Use in <audio> tags and old Icecast players. Opened in a browser, this URL shows the player page.'));
    if (m.hls_url) card.appendChild(urlRow('HLS playlist', m.hls_url,
      'Use in HLS players such as Safari, VLC and TiviMate.'));
    card.appendChild(urlRow('Encoder URL (Icecast push)', m.encoder_url,
      'Direct source address. The public proxy does not forward the source port. It works on the server PC or the local network; 127.0.0.1 also works on the server PC.'));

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

let statusLoading = false;

async function refreshStatus() {
  if (statusLoading || document.visibilityState === 'hidden') return;
  statusLoading = true;
  try {
    const st = await api('/api/status');
    $('#version').textContent = 'v' + st.version;
    const anyLive = st.mounts.some((m) => m.active);
    $('#liveDot').classList.toggle('on', anyLive);
    $('#banner').classList.add('hidden');
    const key = mountsKey(st.mounts);
    if (key !== lastMountsSignature) {
      renderMounts(st.mounts);
      lastMountsSignature = key;
    } else {
      updateMountUptimes(st.mounts);
    }
    refreshOpenListeners(st.mounts);
  } catch (err) {
    const banner = $('#banner');
    banner.textContent = 'Cannot load status: ' + err.message;
    banner.classList.remove('hidden');
  } finally {
    statusLoading = false;
  }
}

/* ---------- updates ---------- */

let updateInstalling = false;

function renderUpdate(st) {
  const bar = $('#updateBar');
  const title = $('#updateTitle');
  const detail = $('#updateDetail');
  const install = $('#updateInstall');
  bar.classList.remove('hidden');
  install.classList.toggle('hidden', !st.update_available || st.installing);
  install.disabled = !!st.installing;
  if (st.installing || updateInstalling) {
    title.textContent = 'Updating impnlee Streaming Server…';
    detail.textContent = 'The server downloads the new version and restarts.';
    return;
  }
  if (st.error) {
    title.textContent = 'Update check failed';
    detail.textContent = st.error;
    return;
  }
  if (st.update_available) {
    title.textContent = 'New version ' + st.latest_version + ' is available';
    detail.textContent = 'You run ' + st.current_version + '. The server restarts after the update.';
    return;
  }
  if (st.latest_version) {
    title.textContent = 'impnlee Streaming Server ' + st.current_version + ' is up to date';
    detail.textContent = 'Latest release: ' + st.latest_version + '.';
    return;
  }
  title.textContent = 'impnlee Streaming Server ' + st.current_version;
  detail.textContent = st.check_enabled
    ? 'No update check has run yet.'
    : 'Automatic update check is off.';
}

async function refreshUpdate(force) {
  if (updateInstalling || document.visibilityState === 'hidden') return;
  try {
    const st = force
      ? await api('/api/update', { method: 'POST', body: JSON.stringify({ action: 'check' }) })
      : await api('/api/update');
    renderUpdate(st);
  } catch (err) {
    renderUpdate({ current_version: '?', error: err.message });
  }
}

async function checkUpdates() {
  const btn = $('#updateCheck');
  btn.disabled = true;
  btn.textContent = 'Checking…';
  try {
    await refreshUpdate(true);
  } finally {
    btn.disabled = false;
    btn.textContent = 'Check for updates';
  }
}

async function installUpdate() {
  const btn = $('#updateInstall');
  const st = await api('/api/update').catch(() => null);
  const ver = st && st.latest_version ? ' ' + st.latest_version : '';
  if (!window.confirm('Install impnlee Streaming Server' + ver + ' now? The server restarts.')) return;
  updateInstalling = true;
  btn.disabled = true;
  renderUpdate({ current_version: '?', installing: true });
  const before = await serverStartId();
  try {
    const res = await api('/api/update', { method: 'POST', body: JSON.stringify({ action: 'install' }) });
    $('#updateTitle').textContent = res.message || 'Update installed.';
    $('#updateDetail').textContent = res.restarting
      ? 'The page reloads when the server is back.'
      : 'Restart the service to use the new version.';
    if (res.restarting) {
      waitForRestart(before);
    } else {
      updateInstalling = false;
    }
  } catch (err) {
    updateInstalling = false;
    $('#updateTitle').textContent = 'Update failed';
    $('#updateDetail').textContent = err.message;
  } finally {
    btn.disabled = false;
  }
}

// serverStartId returns a value that is unique for each server start, or
// null when the server does not answer.
async function serverStartId() {
  try {
    const res = await fetch('/healthz', { cache: 'no-store' });
    if (!res.ok) return null;
    return res.headers.get('X-Impnlee-Start') || '';
  } catch (_) {
    return null;
  }
}

// waitForRestart reloads the page when a new server process answers. before
// is the start time of the old server, or null if it was not known.
function waitForRestart(before) {
  let tries = 0;
  let sawDown = false;
  const timer = setInterval(async () => {
    tries++;
    const start = await serverStartId();
    if (start === null) {
      sawDown = true;
    } else if (before !== null ? start !== before : sawDown) {
      clearInterval(timer);
      location.reload();
      return;
    }
    if (tries > 60) clearInterval(timer);
  }, 1000);
}

async function restartServer() {
  const btn = $('#restartServer');
  if (!window.confirm('Restart the server now? Listeners disconnect for a few seconds.')) return;
  btn.disabled = true;
  btn.textContent = 'Restarting…';
  const before = await serverStartId();
  try {
    const res = await api('/api/restart', { method: 'POST' });
    $('#updateTitle').textContent = res.message || 'Restarting the server.';
    $('#updateDetail').textContent = res.restarting
      ? 'The page reloads when the server is back.'
      : 'Restart the service by hand.';
    if (res.restarting) waitForRestart(before);
  } catch (err) {
    $('#updateTitle').textContent = 'Restart failed';
    $('#updateDetail').textContent = err.message;
  } finally {
    btn.disabled = false;
    btn.textContent = 'Restart server';
  }
}

$('#updateCheck').addEventListener('click', checkUpdates);
$('#updateInstall').addEventListener('click', installUpdate);
$('#restartServer').addEventListener('click', restartServer);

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
  const hls = new HlsLib({ liveSyncDurationCount: 2, backBufferLength: 30 });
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
  form.trusted_proxies.value = (cfg.trusted_proxies || []).join(', ');
  form.segment_duration.value = cfg.hls ? cfg.hls.segment_duration : 2;
  form.playlist_size.value = cfg.hls ? cfg.hls.playlist_size : 10;
  form.update_check.checked = cfg.update_check !== false;
  form.auto_update.checked = !!cfg.auto_update;
  form.listener_lookup.checked = cfg.listener_lookup !== false;
  const tunein = cfg.tunein || {};
  form.tunein_enabled.checked = !!tunein.enabled;
  form.tunein_station_id.value = tunein.station_id || '';
  form.tunein_partner_id.value = tunein.partner_id || '';
  form.tunein_partner_key.value = tunein.partner_key || '';
  form.tunein_mount.value = tunein.mount || '';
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
    trusted_proxies: form.trusted_proxies.value.split(/[\s,]+/).map((s) => s.trim()).filter(Boolean),
    hls: {
      segment_duration: parseFloat(form.segment_duration.value),
      playlist_size: parseInt(form.playlist_size.value, 10),
    },
    mounts: mounts,
    update_check: form.update_check.checked,
    auto_update: form.auto_update.checked,
    listener_lookup: form.listener_lookup.checked,
    tunein: {
      enabled: form.tunein_enabled.checked,
      station_id: form.tunein_station_id.value.trim(),
      partner_id: form.tunein_partner_id.value.trim(),
      partner_key: form.tunein_partner_key.value,
      mount: form.tunein_mount.value.trim(),
    },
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

$('#listenersClose').addEventListener('click', closeListenersDialog);
$('#listenersBackdrop').addEventListener('click', closeListenersDialog);
$('#listenersDialog').addEventListener('click', (ev) => {
  const dlg = ev.currentTarget;
  const r = dlg.getBoundingClientRect();
  if (ev.clientX < r.left || ev.clientX > r.right || ev.clientY < r.top || ev.clientY > r.bottom) closeListenersDialog();
});
$('#listenersDialog').addEventListener('close', () => {
  if (!listenersDialogOpen()) afterListenersClose();
});
document.addEventListener('keydown', (ev) => {
  if (ev.key === 'Escape' && $('#listenersDialog').classList.contains('fallback')) closeListenersDialog();
});

/* ---------- tabs ---------- */

const tabs = [...document.querySelectorAll('.tabs [data-tab]')];
const tabPanels = [...document.querySelectorAll('.tab-panel')];
const saveBar = $('#saveBar');

function showTab(name, updateHash) {
  if (!tabs.some((a) => a.dataset.tab === name)) name = 'streams';
  for (const a of tabs) {
    if (a.dataset.tab === name) a.setAttribute('aria-current', 'page');
    else a.removeAttribute('aria-current');
  }
  for (const p of tabPanels) {
    p.classList.toggle('hidden', p.dataset.panel !== name);
  }
  saveBar.classList.toggle('hidden', name === 'streams');
  if (updateHash && location.hash !== '#' + name) {
    history.replaceState(null, '', '#' + name);
  }
}

for (const a of document.querySelectorAll('[data-tab], [data-tab-link]')) {
  a.addEventListener('click', (ev) => {
    ev.preventDefault();
    showTab(a.dataset.tab || a.dataset.tabLink, true);
  });
}
window.addEventListener('hashchange', () => showTab(location.hash.slice(1), false));
showTab(location.hash.slice(1), false);

document.addEventListener('visibilitychange', () => {
  if (document.visibilityState === 'visible') {
    refreshStatus();
    refreshUpdate(false);
  }
});

(async function init() {
  await loadConfig();
  await refreshStatus();
  refreshUpdate(false);
  setInterval(refreshStatus, 3000);
  setInterval(() => refreshUpdate(false), 60000);
})();
