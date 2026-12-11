'use strict';
/* The settings page (spec §7): plain JS, no build step. Its API, on 127.0.0.1 only: GET /api/state,
 * PUT /api/readings, POST /api/token, PUT /api/app, PUT /api/home-assistant, POST /api/home-assistant/remove.
 * Live values refresh every second without touching the fields being edited. */

const MAX_READINGS = 32;

const HWINFO = {
  ok: ['ok', 'HWiNFO is running, and its readings come in.'],
  'not running': ['bad', 'HWiNFO isn\'t running. Start it (Sensors-only is enough), with Settings ▸ Shared Memory Support on.'],
  'shm off': ['bad', 'HWiNFO runs, but its Shared Memory Support is off: turn it on in HWiNFO\'s Settings.'],
  stale: ['warn', 'HWiNFO has stopped updating its readings.'],
};

/* iCUE's (spec §4a): its readings come in beside HWiNFO's while it runs. No status: the app doesn't read iCUE. */
const ICUE = {
  ok: ['ok', 'iCUE is running, and its readings come in.'],
  'not running': ['muted', 'iCUE isn\'t running. Its readings come in while it runs. If it is running, its SDK setting (iCUE ▸ Settings ▸ SDK) may be off.'],
  stale: ['warn', 'iCUE has stopped answering. The app connects to it again by itself.'],
  unsupported: ['bad', 'This iCUE\'s interface is unknown to this app.'],
};

let state = null;      // the last /api/state
let picked = [];       // the editor's copy of the picked readings
let dirty = false;     // picked differs from the saved list
let filter = '';
let confirming = false; // New token waits for its second click
let message = null;    // { text, error } after a save
let appMessage = null; // the same for the App section
let haEdit = null;     // the Home Assistant section's copy: its settings and a typed password (spec §6a.6)
let haDirty = false;   // haEdit has edits the app hasn't had
let haRemoving = false; // Remove waits for its second click
let haMessage = null;  // the app's refusal, beside Apply
const closedGroups = new Set(); // the sensor groups the owner collapsed
const shown = new Map(); // a reading's key -> the elements showing its live value
const parts = {};      // the sections and controls updated in place

function h(tag, attrs = {}, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (v === null || v === undefined || v === false) continue;
    if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else if (k === 'text') el.textContent = v;
    else if (k === 'class') el.className = v;
    else if (k === 'value' || k === 'selected' || k === 'checked' || k === 'disabled' || k === 'open') el[k] = v;
    else el.setAttribute(k, v === true ? '' : String(v));
  }
  el.append(...kids.flat(Infinity).filter((k) => k !== null && k !== undefined && k !== false));
  return el;
}

/* replaceChildren without the null and false a condition leaves (a browser would print them). */
function fill(el, ...kids) {
  el.replaceChildren(...kids.flat(Infinity).filter((k) => k !== null && k !== undefined && k !== false));
}

async function api(method, path, body) {
  const opts = { method, headers: {} };
  if (body !== undefined) {
    opts.headers['Content-Type'] = 'application/json';
    opts.body = JSON.stringify(body);
  }
  const res = await fetch(path, opts);
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || `The app answered ${res.status}.`);
  return data;
}

function clone(x) { return JSON.parse(JSON.stringify(x)); }

function number(v, decimals) {
  if (v === null || v === undefined || !Number.isFinite(v)) return '—';
  return decimals === undefined ? String(Math.round(v * 100) / 100) : v.toFixed(decimals);
}

/* A scale as typed, a number (a comma works as the point) or a fraction ("1/1024"); NaN for anything else. */
function parseScale(text) {
  const m = /^\s*([0-9]*\.?[0-9]+)\s*(?:\/\s*([0-9]*\.?[0-9]+))?\s*$/.exec(text.replace(/,/g, '.'));
  if (!m) return NaN;
  return m[2] === undefined ? Number(m[1]) : Number(m[1]) / Number(m[2]);
}

/* And shown back: a whole fraction as one ("1/1024"), else the number. */
function showScale(scale) {
  if (scale === undefined || scale === null) return '';
  const inverse = 1 / scale;
  return scale < 1 && Math.abs(inverse - Math.round(inverse)) < 1e-9 ? `1/${Math.round(inverse)}` : String(scale);
}

function itemByKey(key) { return state.items.find((it) => it.key === key); }

function fromICUE(key) { return key.startsWith('icue:'); }

function readsICUE() { return Boolean(state.icue && state.icue.status); }

/* The source a reading comes from delivers: HWiNFO for its own, iCUE for its. */
function delivers(key) {
  return (fromICUE(key) ? (state.icue || {}).status : state.hwinfo.status) === 'ok';
}

/* What a board gets for a picked reading: its source's value scaled, at its decimals. */
function boardValue(r) {
  const it = itemByKey(r.key);
  if (!it || !delivers(r.key) || it.value === null || it.value === undefined) return '—'; // null * 1 would be 0
  return `${number(it.value * (r.scale || 1), r.decimals)} ${r.unit || it.unit}`.trim();
}

/* The first scale the app would refuse: typed, but not a finite number above 0. A scale left out is 1. */
function badScale() {
  return picked.find((r) => r.scale !== undefined && !(Number.isFinite(r.scale) && r.scale > 0));
}

/* What the app saves for a reading's decimals when the page sends none (internal/server/ui.go). */
function defaultDecimals(unit) {
  if (['%', 'MHz', 'MB', 'RPM', 'KB/s', 'MB/s'].includes(unit)) return 0;
  return unit === 'V' ? 3 : 1;
}

function applyScaleCheck() {
  const bad = badScale();
  if (!bad || !parts.save) return;
  parts.save.disabled = true;
  parts.msg.className = 'error';
  parts.msg.textContent = `${bad.id || bad.label || bad.key}: the scale must be a number above 0`;
}

/* An edit only updates Save, Undo and the message in place: redrawing the table would take the focus from the
 * field being typed in, and the Save button from under the click that ends the edit. */
function setDirty(on) {
  dirty = on;
  message = null;
  if (parts.save) {
    parts.save.disabled = !dirty;
    parts.undo.disabled = !dirty;
    parts.msg.className = 'muted';
    parts.msg.textContent = '';
    applyScaleCheck();
  }
}

/* A change to the list itself (a reading added, moved or removed) redraws it. */
function restructure() {
  setDirty(true);
  renderPicked();
}

/* ---- sections ---- */

function hwinfoSection() {
  const [, text] = HWINFO[state.hwinfo.status] || ['bad', state.hwinfo.status];
  return h('section', {}, h('h2', { text: 'HWiNFO' }), // the reason first when there is one: it says more
    state.hwinfo.detail ? h('p', { class: 'error', text: state.hwinfo.detail }) : h('p', { text }));
}

function icueSection() {
  if (!readsICUE()) return h('section', { hidden: true });
  const [cls, text] = ICUE[state.icue.status] || ['bad', state.icue.status];
  return h('section', {}, h('h2', { text: 'iCUE' }),
    state.icue.detail ? h('p', { class: 'error', text: state.icue.detail })
      : h('p', { class: cls === 'muted' ? 'muted' : null, text }));
}

function field(r, name, kind, attrs = {}, after = null) {
  const value = r[name] === undefined || r[name] === null ? '' : name === 'scale' ? showScale(r[name]) : r[name];
  return h('input', { type: kind, value: String(value), 'aria-label': name, ...attrs, oninput: (ev) => {
    const raw = ev.target.value.trim();
    if (name === 'scale') {
      r.scale = raw === '' ? 1 : parseScale(raw);
    } else if (kind === 'number') {
      if (raw === '') delete r[name];
      else r[name] = Number(raw);
    } else {
      r[name] = raw;
    }
    setDirty(true);
    if (after) after();
  } });
}

function move(i, by) {
  const j = i + by;
  if (j < 0 || j >= picked.length) return;
  [picked[i], picked[j]] = [picked[j], picked[i]];
  restructure();
}

function pickedRows() {
  shown.forEach((list, key) => shown.set(key, list.filter((el) => !el.picked)));
  return picked.map((r, i) => {
    const it = itemByKey(r.key);
    const live = h('td', { class: 'value', text: boardValue(r) });
    live.picked = true;
    shown.set(r.key, [...(shown.get(r.key) || []), live]);
    // a reading the page sends without decimals gets the unit's default from the app: show that one
    const wanted = () => (r.decimals !== undefined ? r.decimals : defaultDecimals(r.unit || (it ? it.unit : '')));
    const decimals = h('select', { 'aria-label': 'decimals', onchange: (ev) => { r.decimals = Number(ev.target.value); setDirty(true); } },
      [0, 1, 2, 3].map((d) => h('option', { value: String(d), selected: wanted() === d, text: String(d) })));
    const syncDecimals = () => decimals.children.forEach((o) => { o.selected = Number(o.value) === wanted(); });
    return h('tr', {},
      h('td', {}, r.id ? field(r, 'id', 'text', { maxlength: 15 }) : h('span', { class: 'muted', text: '(on save)' })),
      h('td', {}, field(r, 'label', 'text', { maxlength: 23, placeholder: it ? it.label : '' }),
        it ? null : h('div', { class: 'error', text: `Not in ${fromICUE(r.key) ? 'iCUE' : 'HWiNFO'} now` })),
      h('td', {}, field(r, 'unit', 'text', { maxlength: 7, placeholder: it ? it.unit : '' }, syncDecimals)),
      h('td', {}, field(r, 'scale', 'text', { placeholder: '1' })),
      h('td', {}, decimals),
      h('td', {}, field(r, 'min', 'number', { step: 'any' })),
      h('td', {}, field(r, 'max', 'number', { step: 'any' })),
      live,
      h('td', {}, h('button', { text: '↑', 'aria-label': 'up', disabled: i === 0, onclick: () => move(i, -1) }),
        h('button', { text: '↓', 'aria-label': 'down', disabled: i === picked.length - 1, onclick: () => move(i, 1) }),
        h('button', { text: '✕', 'aria-label': 'remove', onclick: () => { picked.splice(i, 1); restructure(); renderSensorList(); } })));
  });
}

async function save() {
  if (badScale()) return;
  try {
    state = await api('PUT', '/api/readings', picked);
    picked = clone(state.picked);
    dirty = false;
    message = { text: 'Saved. The boards have the new list.' };
  } catch (e) {
    message = { text: e.message, error: true };
  }
  render();
}

function undo() {
  picked = clone(state.picked);
  dirty = false;
  message = null;
  render();
}

function renderPicked() {
  const body = picked.length
    ? h('div', { class: 'scroll' }, h('table', {},
      h('tr', {}, ['Id', 'Label', 'Unit', 'Scale', 'Decimals', 'Min', 'Max', 'Value', ''].map((t) => h('th', { text: t }))),
      pickedRows()))
    : h('p', { class: 'muted', text: 'Tick readings below to send them to the boards.' });
  parts.save = h('button', { class: 'primary', text: 'Save', disabled: !dirty, onclick: save });
  parts.undo = h('button', { text: 'Undo changes', disabled: !dirty, onclick: undo });
  parts.msg = h('span', { class: message && message.error ? 'error' : 'muted', text: message ? message.text : '' });
  fill(parts.picked,
    h('h2', { text: `Readings the boards get (${picked.length} of ${MAX_READINGS})` }),
    h('p', { class: 'muted', text: 'The boards name each one pc.<id>. Scale multiplies HWiNFO\'s value: 1/1024 turns MB into GB.' }),
    body,
    h('div', { class: 'row' }, parts.save, parts.undo, parts.msg));
  applyScaleCheck();
}

function toggle(item, on) {
  if (on) picked.push({ key: item.key });
  else picked = picked.filter((r) => r.key !== item.key);
  restructure();
  renderSensorList();
}

/* The sensors' list redraws as the search narrows it; the search box itself stays, with its focus. */
function renderSensorList() {
  const groups = new Map();
  const f = filter.toLowerCase();
  for (const it of state.items) {
    if (f && !`${it.group} ${it.label}`.toLowerCase().includes(f)) continue;
    if (!groups.has(it.group)) groups.set(it.group, []);
    groups.get(it.group).push(it);
  }
  shown.forEach((list, key) => shown.set(key, list.filter((el) => el.picked)));
  const full = picked.length >= MAX_READINGS;
  const list = [...groups].map(([group, its]) => h('details', { open: !closedGroups.has(group), ontoggle: (ev) => {
    if (ev.target.open) closedGroups.delete(group);
    else closedGroups.add(group);
  } },
    h('summary', { text: `${group} (${its.length})` }),
    its.map((it) => {
      const on = picked.some((r) => r.key === it.key);
      const value = h('span', { class: 'value', text: `${number(it.value)} ${it.unit}`.trim() });
      shown.set(it.key, [...(shown.get(it.key) || []), value]);
      return h('label', { class: 'item' },
        h('input', { type: 'checkbox', checked: on, disabled: full && !on, onchange: (ev) => toggle(it, ev.target.checked) }),
        h('span', { text: it.label }), value);
    })));
  fill(parts.sensorList,
    full ? h('p', { class: 'muted', text: `${MAX_READINGS} readings at most.` }) : null,
    list.length ? list : h('p', { class: 'muted', text: state.items.length ? 'Nothing matches.' : 'No readings yet.' }));
}

function renderSensors() {
  parts.sensorList = h('div', {});
  fill(parts.sensors,
    h('h2', { text: readsICUE() ? 'HWiNFO\'s and iCUE\'s readings' : 'HWiNFO\'s readings' }),
    h('input', { type: 'text', placeholder: 'Search', value: filter, 'aria-label': 'search', oninput: (ev) => {
      filter = ev.target.value;
      renderSensorList();
    } }),
    parts.sensorList);
  renderSensorList();
}

function boardsSection() {
  const boards = state.boards || [];
  return h('section', {}, h('h2', { text: 'Boards' }),
    boards.length
      ? h('table', {}, h('tr', {}, ['Address', 'Interval', 'Since'].map((t) => h('th', { text: t }))),
        boards.map((b) => h('tr', {}, h('td', { text: b.addr }), h('td', { text: `${b.interval_ms} ms` }),
          h('td', { text: new Date(b.since).toLocaleTimeString() }))))
      : h('p', { class: 'muted', text: 'No board is connected. If one should be, allow reflbo-stats through Windows\' firewall for private networks.' }));
}

async function newToken() {
  if (!confirming) {
    confirming = true;
    render();
    return;
  }
  confirming = false;
  try {
    state = await api('POST', '/api/token', {});
    message = null;
  } catch (e) {
    message = { text: e.message, error: true };
  }
  render();
}

async function copyToken() {
  try {
    await navigator.clipboard.writeText(state.connection.token);
    parts.copied.textContent = 'Copied';
  } catch (e) {
    parts.copied.textContent = 'Select the token and copy it';
  }
}

function connectionSection() {
  const c = state.connection;
  parts.copied = h('span', { class: 'muted' });
  return h('section', {}, h('h2', { text: 'Connection' }),
    c.error ? h('p', { class: 'error', text: `The boards can't reach this PC: ${c.error}. Choose another LAN port under App, and Apply.` }) : null,
    h('p', { text: 'Enter these on reflbo\'s PC page:' }),
    h('p', {}, 'Address: ', (c.addresses || []).length ? c.addresses.map((a, i) => [i ? ' or ' : '', h('code', { text: a })]) : h('span', { class: 'muted', text: 'no network' }),
      ', port ', h('code', { text: c.listening ? String(c.listening) : '—' })),
    h('p', { class: 'row' }, 'Token: ', h('code', { text: c.token }),
      h('button', { text: 'Copy', onclick: copyToken }), parts.copied,
      h('button', { text: confirming ? 'Confirm: every board needs the new token' : 'New token', onclick: newToken }),
      confirming ? h('button', { text: 'Cancel', onclick: () => { confirming = false; render(); } }) : null));
}

async function putApp(body) {
  try {
    state = await api('PUT', '/api/app', body);
    appMessage = null;
  } catch (e) {
    appMessage = { text: e.message, error: true };
  }
  render();
}

function appSection() {
  const a = state.app;
  const c = state.connection;
  const port = h('input', { type: 'number', value: String(c.port), min: 1024, max: 65535, 'aria-label': 'port' });
  return h('section', {}, h('h2', { text: 'App' }),
    h('label', { class: 'row' }, h('input', { type: 'checkbox', checked: a.autostart, onchange: (ev) => putApp({ autostart: ev.target.checked }) }),
      'Start with Windows'),
    h('p', { class: 'row' }, 'LAN port ', port, h('button', { text: 'Apply', onclick: () => putApp({ port: Number(port.value) }) }),
      appMessage ? h('span', { class: 'error', text: appMessage.text }) : null),
    h('p', { class: 'muted', text: `Version ${a.version} on ${a.name}. Settings in ${a.config_path}.` }));
}

/* ---- Home Assistant (spec §6a) ---- */

const HA_SAVED = ['enabled', 'host', 'port', 'username', 'prefix', 'interval_s', 'password_set'];

function haCopy() {
  const s = state.home_assistant;
  haEdit = { enabled: s.enabled, host: s.host, port: String(s.port), username: s.username, prefix: s.prefix,
             interval_s: String(s.interval_s), password: '' };
  haDirty = false;
}

function haSaved(s) { return JSON.stringify(HA_SAVED.map((k) => s[k])); }

function capital(t) { return t.charAt(0).toUpperCase() + t.slice(1); }

function haStatus() {
  const s = state.home_assistant;
  if (s.error === 'deleted in Home Assistant') return ['muted', 'Deleted in Home Assistant: switch it on to add it again'];
  if (s.state === 'connecting') return ['muted', 'Connecting…'];
  if (s.state === 'connected') {
    return ['muted', s.last_sent ? `Connected · sent ${new Date(s.last_sent).toLocaleTimeString()}` : 'Connected'];
  }
  if (s.error) return ['error', capital(s.error)];
  return ['muted', s.state === 'off' ? 'Off' : capital(s.state)];
}

function showHAStatus() {
  const [cls, words] = haStatus();
  parts.haStatus.className = cls;
  parts.haStatus.textContent = words;
}

function swapHA() {
  const el = haSection();
  parts.ha.replaceWith(el);
  parts.ha = el;
}

/* What Apply sends: the whole section, numbers as numbers, and a password only when one is typed. */
function haBody() {
  const body = { enabled: haEdit.enabled, host: haEdit.host, port: Number(haEdit.port), username: haEdit.username,
                 prefix: haEdit.prefix, interval_s: Number(haEdit.interval_s) };
  if (haEdit.password !== '') body.password = haEdit.password;
  return body;
}

async function haSend(method, path, body) {
  try {
    // only HA's part: the rest stays as drawn, so the next refresh sees what changed since and redraws it
    state.home_assistant = (await api(method, path, body)).home_assistant;
    haCopy();
    haMessage = null;
  } catch (e) {
    haMessage = e.message;
  }
  swapHA();
}

function applyHA() { return haSend('PUT', '/api/home-assistant', haBody()); }

async function removeHA() {
  if (!haRemoving) {
    haRemoving = true;
    swapHA();
    return;
  }
  haRemoving = false;
  await haSend('POST', '/api/home-assistant/remove', {});
}

function haField(name, label, type, attrs = {}) {
  return h('input', { type, value: haEdit[name], 'aria-label': label, ...attrs, oninput: (ev) => {
    haEdit[name] = ev.target.value;
    haDirty = true;
  } });
}

function haSection() {
  const s = state.home_assistant;
  parts.haStatus = h('span', {});
  showHAStatus();
  return h('section', {}, h('h2', { text: 'Home Assistant' }),
    h('label', { class: 'row' }, h('input', { type: 'checkbox', checked: haEdit.enabled, onchange: (ev) => {
      haEdit.enabled = ev.target.checked;
      return applyHA();
    } }), 'Publish the readings to Home Assistant over MQTT'),
    h('p', { class: 'row ha' }, h('span', {}, 'Broker ', haField('host', 'broker', 'text', { maxlength: 253 })),
      h('span', {}, 'Port ', haField('port', 'broker port', 'number', { min: 1, max: 65535 }))),
    h('p', { class: 'row ha' }, h('span', {}, 'Login ', haField('username', 'login', 'text', { maxlength: 127, autocomplete: 'off' })),
      h('span', {}, 'Password ', haField('password', 'password', 'password', { maxlength: 127, autocomplete: 'new-password',
        placeholder: s.password_set ? 'saved' : 'none saved' }))),
    h('p', { class: 'row ha' }, h('span', {}, 'Every ', haField('interval_s', 'every', 'number', { min: 1, max: 300 }), ' s'),
      h('span', {}, 'Discovery prefix ', haField('prefix', 'discovery prefix', 'text')),
      h('span', { class: 'muted', text: '(HA\'s own must match)' })),
    h('p', { class: 'row' }, h('button', { class: 'primary', text: 'Apply', onclick: applyHA }), parts.haStatus,
      haMessage ? h('span', { class: 'error', text: haMessage }) : null),
    h('p', { class: 'row' },
      h('button', { text: haRemoving ? 'Confirm: remove the device and its entities from Home Assistant' : 'Remove from Home Assistant', onclick: removeHA }),
      haRemoving ? h('button', { text: 'Cancel', onclick: () => { haRemoving = false; swapHA(); } }) : null),
    s.device_id ? h('p', { class: 'muted', text: `In Home Assistant: device reflbo-stats-${s.device_id}.` }) : null);
}

function renderPill() {
  const pill = document.getElementById('pill');
  const [cls] = HWINFO[state.hwinfo.status] || ['bad'];
  pill.className = `pill ${cls}`;
  pill.textContent = `HWiNFO ${state.hwinfo.status}`;
}

function render() {
  renderPill();
  shown.clear();
  parts.hwinfo = hwinfoSection();
  parts.icue = icueSection();
  parts.picked = h('section', {});
  parts.sensors = h('section', {});
  parts.boards = boardsSection();
  parts.ha = haSection();
  renderPicked();
  renderSensors();
  fill(document.getElementById('app'), parts.hwinfo, parts.icue, parts.picked, parts.sensors, parts.boards,
    connectionSection(), parts.ha, appSection());
}

/* The live refresh: the values, HWiNFO's and iCUE's states and the boards; the editor and the search stay as they
 * are. */
async function refresh() {
  let next;
  try {
    next = await api('GET', '/api/state');
  } catch (e) {
    document.getElementById('pill').textContent = 'The app isn\'t answering';
    return;
  }
  const savedChanged = JSON.stringify(next.picked) !== JSON.stringify(state.picked);
  const sensorsChanged = next.hwinfo.status !== state.hwinfo.status
    || (next.icue || {}).status !== (state.icue || {}).status
    || JSON.stringify(next.items.map((it) => it.key)) !== JSON.stringify(state.items.map((it) => it.key));
  const haChanged = haSaved(next.home_assistant) !== haSaved(state.home_assistant);
  state = next;
  if (haChanged && !haDirty) { // switched off from elsewhere (a device deleted in HA): the box follows
    haCopy();
    swapHA();
  } else {
    showHAStatus(); // the fields keep their edits and their focus
  }
  if (savedChanged && !dirty) {
    picked = clone(state.picked);
    renderPicked();
  } else if (sensorsChanged && !dirty) {
    renderPicked(); // the rows find their sensors, or lose them
  }
  if (sensorsChanged) renderSensorList(); // keeps the search and the collapsed groups
  renderPill();
  const hw = hwinfoSection();
  parts.hwinfo.replaceWith(hw);
  parts.hwinfo = hw;
  const ic = icueSection();
  parts.icue.replaceWith(ic);
  parts.icue = ic;
  const boards = boardsSection();
  parts.boards.replaceWith(boards);
  parts.boards = boards;
  // every value shown, including a picked reading's whose sensor has gone while the editor kept its rows
  const byKey = new Map(state.items.map((it) => [it.key, it]));
  shown.forEach((els, key) => {
    const it = byKey.get(key);
    for (const el of els) {
      el.textContent = el.picked ? boardValue(picked.find((r) => r.key === key) || { key })
        : it ? `${number(it.value)} ${it.unit}`.trim() : '—';
    }
  });
}

async function start() {
  try {
    state = await api('GET', '/api/state');
  } catch (e) {
    document.getElementById('app').replaceChildren(h('p', { class: 'error', text: `The app isn't answering: ${e.message}` }));
    return;
  }
  picked = clone(state.picked);
  haCopy();
  render();
  setInterval(refresh, 1000);
}

start();
