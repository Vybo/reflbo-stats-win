// web/app.js against a fake app (spec §7). Node's own test runner, no packages: `node --test test/web/app.test.mjs`.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';

const APP_JS = fs.readFileSync(fileURLToPath(new URL('../../web/app.js', import.meta.url)), 'utf8');

/* ---- a DOM just big enough for app.js ---- */

class FakeElement {
  constructor(tag) {
    Object.assign(this, { tag, children: [], attrs: {}, listeners: {}, className: '', textContent: '', value: '',
                          hidden: false, disabled: false, checked: false, open: false, parent: null });
  }
  append(...kids) {
    for (const k of kids) {
      if (k instanceof FakeElement) k.parent = this;
      this.children.push(k);
    }
  }
  replaceChildren(...kids) { this.children = []; this.append(...kids); }
  replaceWith(el) {
    const p = this.parent;
    if (!p) return;
    p.children[p.children.indexOf(this)] = el;
    el.parent = p;
  }
  setAttribute(k, v) { this.attrs[k] = v; }
  getAttribute(k) { return this.attrs[k]; }
  addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn); }
  async fire(type, target = this) {
    await Promise.all((this.listeners[type] || []).map((fn) => fn({ target, preventDefault() {} })));
    await settle();
  }
  click() { return this.fire('click'); }
}

function below(el) {
  return [el, ...el.children.filter((k) => k instanceof FakeElement).flatMap(below)];
}

function text(el) {
  return typeof el === 'string' ? el : el.textContent + el.children.map(text).join('');
}

const settle = () => new Promise((r) => setTimeout(r, 0));

/* ---- the app ---- */

function baseState() {
  return {
    hwinfo: { status: 'ok', detail: '' },
    items: [
      { key: 'k:cpu', group: 'CPU [#0]: Demo', label: 'Total CPU Usage', unit: '%', type: 'usage', value: 12.4 },
      { key: 'k:temp', group: 'CPU [#0]: Demo', label: 'CPU (Tctl/Tdie)', unit: '°C', type: 'temperature', value: 54.26 },
      { key: 'k:ram', group: 'System: Demo', label: 'Physical Memory Used', unit: 'MB', type: 'other', value: 21811 },
    ],
    picked: [
      { key: 'k:cpu', id: 'cpu_load', label: 'CPU load', unit: '%', scale: 1, decimals: 0, min: 0, max: 100 },
      { key: 'k:ram', id: 'ram_used', label: 'RAM', unit: 'GB', scale: 1 / 1024, decimals: 1 },
    ],
    boards: [],
    connection: { addresses: ['192.168.1.20'], port: 47123, listening: 47123, ui_port: 47124, token: 'ABCDE-FGHIJ-KLMNO-PQRST-UVWXY-Z' },
    app: { version: '1.0.0', name: 'DESKTOP-TEST', autostart: false, config_path: 'C:\\Users\\x\\AppData\\Roaming\\reflbo-stats\\config.json' },
    home_assistant: { enabled: true, host: '192.168.1.10', port: 1883, username: 'reflbo-stats', prefix: 'homeassistant',
                      interval_s: 5, password_set: true, state: 'connected', error: '', last_sent: '2026-12-10T13:02:11Z',
                      device_id: '61c11b68' },
  };
}

function reply(status, body) {
  return { status, ok: status >= 200 && status < 300, json: async () => body };
}

async function open(state = baseState(), handlers = {}) {
  const els = { app: new FakeElement('main'), pill: new FakeElement('span') };
  const calls = [];
  let tick = null;
  const clipboard = [];
  const sandbox = {
    document: { createElement: (tag) => new FakeElement(tag), getElementById: (id) => els[id] },
    fetch: async (path, opts = {}) => {
      const method = opts.method || 'GET';
      const body = opts.body === undefined ? undefined : JSON.parse(opts.body);
      calls.push({ method, path, body, type: (opts.headers || {})['Content-Type'] });
      const handler = handlers[`${method} ${path}`];
      if (handler) return handler(body, state);
      if (method === 'GET' && path === '/api/state') return reply(200, state);
      return reply(404, { error: 'no such API' });
    },
    setInterval: (fn) => { tick = fn; },
    navigator: { clipboard: { writeText: async (t) => { clipboard.push(t); } } },
    console, JSON, Math, Number, String, Map, Promise, Date, Object, Error, RegExp,
  };
  vm.createContext(sandbox);
  vm.runInContext(APP_JS, sandbox);
  await settle();
  await settle();
  return { root: els.app, pill: els.pill, calls, clipboard, tick: async () => { await tick(); await settle(); },
           setState: (s) => { state = s; } };
}

const all = (root, tag) => below(root).filter((e) => e.tag === tag);
const button = (root, name) => {
  const b = all(root, 'button').find((e) => text(e) === name);
  assert.ok(b, `no button "${name}"`);
  return b;
};
const section = (root, title) => {
  const s = all(root, 'section').find((e) => e.children.some((k) => k.tag === 'h2' && text(k) === title));
  assert.ok(s, `no section "${title}"`);
  return s;
};
const input = (root, label) => {
  const i = all(root, 'input').find((e) => e.attrs['aria-label'] === label);
  assert.ok(i, `no input "${label}"`);
  return i;
};
const checkbox = (root, label) => {
  const l = all(root, 'label').find((e) => text(e).includes(label));
  assert.ok(l, `no reading "${label}"`);
  return l.children.find((k) => k.tag === 'input');
};

test('the page shows HWiNFO, the picked readings as the boards get them, and the sensors', async () => {
  const p = await open();
  const page = text(p.root);
  assert.match(page, /HWiNFO is running, and its readings come in\./);
  assert.equal(p.pill.textContent, 'HWiNFO ok');
  assert.match(page, /Readings the boards get \(2 of 32\)/);
  assert.match(page, /12 %/); // cpu_load at 0 decimals
  assert.match(page, /21\.3 GB/); // 21811 MB × 1/1024 at 1 decimal
  assert.match(page, /CPU \[#0\]: Demo \(2\)/);
  assert.match(page, /System: Demo \(1\)/);
  assert.equal(checkbox(p.root, 'Total CPU Usage').checked, true);
  assert.equal(checkbox(p.root, 'CPU (Tctl/Tdie)').checked, false);
  const scale = all(p.root, 'input').find((e) => e.attrs['aria-label'] === 'scale' && e.value === '1/1024');
  assert.ok(scale, 'the RAM scale shows as 1/1024');
  assert.equal(button(p.root, 'Save').disabled, true);
});

test('ticking a reading and saving sends it for the app to fill in', async () => {
  const saved = [];
  const p = await open(baseState(), {
    'PUT /api/readings': (body, state) => {
      saved.push(body);
      const next = { ...state, picked: [...body.slice(0, 2), { key: 'k:temp', id: 'cpu_tctl_tdie', label: 'CPU (Tctl/Tdie)', unit: '°C', scale: 1, decimals: 1 }] };
      return reply(200, next);
    },
  });
  const box = checkbox(p.root, 'CPU (Tctl/Tdie)');
  box.checked = true;
  await box.fire('change');
  assert.match(text(p.root), /\(on save\)/);
  assert.equal(button(p.root, 'Save').disabled, false);
  await button(p.root, 'Save').click();
  assert.deepEqual(saved[0][2], { key: 'k:temp' });
  assert.equal(p.calls.at(-1).type, 'application/json');
  assert.match(text(p.root), /Saved\. The boards have the new list\./);
  assert.match(text(p.root), /Readings the boards get \(3 of 32\)/);
  assert.equal(button(p.root, 'Save').disabled, true);
});

test('a refusal shows the app\'s reason and keeps the edits', async () => {
  const p = await open(baseState(), {
    'PUT /api/readings': () => reply(400, { error: 'id "Bad": 1-15 characters of a-z, 0-9 and _' }),
  });
  const id = all(p.root, 'input').find((e) => e.attrs['aria-label'] === 'id' && e.value === 'cpu_load');
  id.value = 'Bad';
  await id.fire('input');
  await button(p.root, 'Save').click();
  assert.match(text(p.root), /id "Bad": 1-15 characters of a-z, 0-9 and _/);
  assert.equal(button(p.root, 'Save').disabled, false);
  const still = all(p.root, 'input').find((e) => e.attrs['aria-label'] === 'id' && e.value === 'Bad');
  assert.ok(still, 'the edit stays');
});

test('an empty min goes as none, a fraction as its value, and Undo brings the saved list back', async () => {
  const sent = [];
  const p = await open(baseState(), { 'PUT /api/readings': (body, state) => { sent.push(body); return reply(200, state); } });
  const min = all(p.root, 'input').find((e) => e.attrs['aria-label'] === 'min' && e.value === '0');
  min.value = '';
  await min.fire('input');
  const scale = all(p.root, 'input').find((e) => e.attrs['aria-label'] === 'scale' && e.value === '1');
  scale.value = '1/1000';
  await scale.fire('input');
  await button(p.root, 'Save').click();
  assert.equal('min' in sent[0][0], false);
  assert.equal(sent[0][0].scale, 0.001);
  const label = all(p.root, 'input').find((e) => e.attrs['aria-label'] === 'label' && e.value === 'CPU load');
  label.value = 'Changed';
  await label.fire('input');
  await button(p.root, 'Undo changes').click();
  assert.ok(all(p.root, 'input').find((e) => e.attrs['aria-label'] === 'label' && e.value === 'CPU load'));
});

test('a new token needs a second click, and Cancel keeps the old one', async () => {
  let posts = 0;
  const p = await open(baseState(), {
    'POST /api/token': (body, state) => { posts++; return reply(200, { ...state, connection: { ...state.connection, token: 'ZZZZZ-ZZZZZ-ZZZZZ-ZZZZZ-ZZZZZ-Z' } }); },
  });
  await button(p.root, 'New token').click();
  assert.equal(posts, 0);
  await button(p.root, 'Cancel').click();
  assert.match(text(p.root), /New token/);
  await button(p.root, 'New token').click();
  await button(p.root, 'Confirm: every board needs the new token').click();
  assert.equal(posts, 1);
  assert.match(text(p.root), /ZZZZZ-ZZZZZ-ZZZZZ-ZZZZZ-ZZZZZ-Z/);
});

test('Copy puts the token on the clipboard', async () => {
  const p = await open();
  await button(p.root, 'Copy').click();
  assert.deepEqual(p.clipboard, ['ABCDE-FGHIJ-KLMNO-PQRST-UVWXY-Z']);
  assert.match(text(p.root), /Copied/);
});

test('Start with Windows and the port go to the app', async () => {
  const puts = [];
  const p = await open(baseState(), {
    'PUT /api/app': (body, state) => {
      puts.push(body);
      const next = clone(state);
      if (body.autostart !== undefined) next.app.autostart = body.autostart;
      if (body.port !== undefined) next.connection.port = body.port;
      return reply(200, next);
    },
  });
  const auto = checkbox(p.root, 'Start with Windows');
  auto.checked = true;
  await auto.fire('change');
  assert.deepEqual(puts[0], { autostart: true });
  const app = section(p.root, 'App');
  const port = all(app, 'input').find((e) => e.attrs['aria-label'] === 'port');
  port.value = '48000';
  await button(app, 'Apply').click();
  assert.deepEqual(puts[1], { port: 48000 });
  assert.doesNotMatch(text(p.root), /after a restart/);
});

function clone(x) { return JSON.parse(JSON.stringify(x)); }

test('the live refresh moves the values and keeps an edit in progress', async () => {
  const state = baseState();
  const p = await open(state);
  const label = all(p.root, 'input').find((e) => e.attrs['aria-label'] === 'label' && e.value === 'CPU load');
  label.value = 'Mine';
  await label.fire('input');
  const next = clone(state);
  next.items[0].value = 87.6;
  next.boards = [{ addr: '192.168.1.66:51000', interval_ms: 1000, since: '2026-10-19T12:00:00Z' }];
  p.setState(next);
  await p.tick();
  assert.match(text(p.root), /88 %/);
  assert.match(text(p.root), /87\.6 %/);
  assert.match(text(p.root), /192\.168\.1\.66:51000/);
  assert.ok(all(p.root, 'input').find((e) => e.attrs['aria-label'] === 'label' && e.value === 'Mine'), 'the edit stays');
  assert.equal(button(p.root, 'Save').disabled, false);
});

test('HWiNFO\'s other states say what to do', async () => {
  for (const [status, detail, words] of [['not running', '', /Start it \(Sensors-only is enough\)/],
    ['not running', 'HWiNFO\'s shared memory version 9 is unknown to this app', /version 9 is unknown to this app/],
    ['shm off', '', /Shared Memory Support is off/], ['stale', '', /stopped updating/]]) {
    const s = baseState();
    s.hwinfo = { status, detail };
    const p = await open(s);
    assert.match(text(p.root), words);
    assert.equal(p.pill.textContent, `HWiNFO ${status}`);
    assert.match(text(p.root), /—/); // the boards get no value
    if (detail) assert.doesNotMatch(text(p.root), /Start it/); // the reason says more than the advice
  }
});

test('32 picked readings leave the other boxes off', async () => {
  const s = baseState();
  s.picked = Array.from({ length: 32 }, (_, i) => ({ key: `x:${i}`, id: `r${i}`, label: `R${i}`, unit: '', scale: 1, decimals: 0 }));
  s.picked[0].key = 'k:cpu';
  const p = await open(s);
  assert.equal(checkbox(p.root, 'CPU (Tctl/Tdie)').disabled, true);
  assert.equal(checkbox(p.root, 'Total CPU Usage').disabled, false);
  assert.match(text(p.root), /32 readings at most\./);
});

test('the search narrows the sensors', async () => {
  const p = await open();
  const search = all(p.root, 'input').find((e) => e.attrs['aria-label'] === 'search');
  search.value = 'memory';
  await search.fire('input');
  assert.match(text(p.root), /Physical Memory Used/);
  assert.doesNotMatch(text(p.root), /Total CPU Usage/);
});

test('an edit keeps the field it is typed in and enables the same Save button', async () => {
  const sent = [];
  const p = await open(baseState(), { 'PUT /api/readings': (body, state) => { sent.push(body); return reply(200, state); } });
  const label = all(p.root, 'input').find((e) => e.attrs['aria-label'] === 'label' && e.value === 'CPU load');
  const save = button(p.root, 'Save');
  label.value = 'CPU busy';
  await label.fire('input');
  assert.ok(below(p.root).includes(label), 'the field being typed in is still the same one');
  assert.ok(below(p.root).includes(save), 'the Save button is still the same one');
  assert.equal(save.disabled, false);
  await save.click(); // the first click after the edit saves
  assert.equal(sent.length, 1);
  assert.equal(sent[0][0].label, 'CPU busy');
});

test('the search keeps its box, and a collapsed group stays collapsed', async () => {
  const p = await open();
  const system = all(p.root, 'details').find((d) => text(d).startsWith('System: Demo'));
  system.open = false;
  await system.fire('toggle');
  const search = all(p.root, 'input').find((e) => e.attrs['aria-label'] === 'search');
  search.value = 'cpu';
  await search.fire('input');
  assert.ok(below(p.root).includes(search), 'the search box is still the same one');
  search.value = '';
  await search.fire('input');
  const again = all(p.root, 'details').find((d) => text(d).startsWith('System: Demo'));
  assert.equal(again.open, false);
  assert.equal(all(p.root, 'details').find((d) => text(d).startsWith('CPU [#0]')).open, true);
});

test('a LAN port the app can\'t open says so', async () => {
  const s = baseState();
  s.connection = { ...s.connection, listening: 0, error: 'listen tcp :47123: bind: address already in use' };
  const p = await open(s);
  assert.match(text(p.root), /The boards can't reach this PC: listen tcp :47123: bind: address already in use\. Choose another LAN port under App, and Apply\./);
  assert.match(text(p.root), /port —/);
});

test('sensors that appear after the page opened show up, and the picked rows find their sensors', async () => {
  const early = baseState();
  early.hwinfo = { status: 'not running', detail: '' };
  early.items = [];
  const p = await open(early);
  assert.match(text(p.root), /Not in HWiNFO now/);
  p.setState(baseState());
  await p.tick();
  assert.equal(checkbox(p.root, 'Total CPU Usage').checked, true);
  assert.equal(checkbox(p.root, 'CPU (Tctl/Tdie)').checked, false);
  assert.doesNotMatch(text(p.root), /Not in HWiNFO now/);
  assert.match(text(p.root), /12 %/);
});

test('a scale may use a decimal comma, and one that is not a number blocks Save with a message', async () => {
  const saved = [];
  const p = await open(baseState(), { 'PUT /api/readings': (body, state) => { saved.push(body); return reply(200, { ...state, picked: body }); } });
  const scale = all(p.root, 'input').find((e) => e.attrs['aria-label'] === 'scale' && e.value === '1/1024');
  scale.value = '0,5';
  await scale.fire('input');
  assert.equal(button(p.root, 'Save').disabled, false);
  await button(p.root, 'Save').click();
  assert.equal(saved[0][1].scale, 0.5);
  const again = all(p.root, 'input').find((e) => e.attrs['aria-label'] === 'scale' && e.value === '1/2');
  again.value = '1:1024';
  await again.fire('input');
  assert.equal(button(p.root, 'Save').disabled, true);
  assert.match(text(p.root), /ram_used: the scale must be a number above 0/);
  again.value = '1/1024';
  await again.fire('input');
  assert.equal(button(p.root, 'Save').disabled, false);
  assert.doesNotMatch(text(p.root), /the scale must be a number above 0/);
});

test('a newly ticked reading shows the decimals the app will save, and a changed unit moves it', async () => {
  const saved = [];
  const p = await open(baseState(), { 'PUT /api/readings': (body, state) => { saved.push(body); return reply(200, state); } });
  const box = checkbox(p.root, 'CPU (Tctl/Tdie)');
  box.checked = true;
  await box.fire('change');
  const shownDecimals = () => {
    const sel = all(p.root, 'select').filter((e) => e.attrs['aria-label'] === 'decimals')[2];
    return text(sel.children.find((o) => o.selected === true));
  };
  assert.equal(shownDecimals(), '1'); // °C: the app saves 1
  const unit = all(p.root, 'input').filter((e) => e.attrs['aria-label'] === 'unit')[2];
  unit.value = 'V';
  await unit.fire('input');
  assert.equal(shownDecimals(), '3');
  await button(p.root, 'Save').click();
  assert.deepEqual(saved[0][2], { key: 'k:temp', unit: 'V' }); // nothing picked: the app's default stands
});

/* ---- Home Assistant ---- */

async function type(el, value) {
  el.value = value;
  await el.fire('input');
}

function haAnswer(puts) {
  return (body, state) => {
    puts.push(body);
    const next = clone(state);
    const { password, ...rest } = body;
    Object.assign(next.home_assistant, rest);
    if (password) next.home_assistant.password_set = true;
    return reply(200, next);
  };
}

test('the Home Assistant section sits between Connection and App and shows its settings and status', async () => {
  const p = await open();
  const heads = all(p.root, 'h2').map(text);
  const at = heads.indexOf('Home Assistant');
  assert.deepEqual(heads.slice(at - 1, at + 2), ['Connection', 'Home Assistant', 'App']);
  const ha = section(p.root, 'Home Assistant');
  assert.equal(input(ha, 'broker').value, '192.168.1.10');
  assert.equal(input(ha, 'broker port').value, '1883');
  assert.equal(input(ha, 'login').value, 'reflbo-stats');
  assert.equal(input(ha, 'every').value, '5');
  assert.equal(input(ha, 'discovery prefix').value, 'homeassistant');
  const pw = input(ha, 'password');
  assert.equal(pw.attrs.type, 'password');
  assert.equal(pw.value, '');
  assert.equal(pw.attrs.placeholder, 'saved');
  assert.equal(checkbox(ha, 'Publish the readings to Home Assistant over MQTT').checked, true);
  assert.match(text(ha), /\(HA's own must match\)/);
  assert.match(text(ha), /Connected · sent /);
  assert.match(text(ha), /In Home Assistant: device reflbo-stats-61c11b68\./);
});

test('a password not saved says so', async () => {
  const s = baseState();
  s.home_assistant.password_set = false;
  const p = await open(s);
  assert.equal(input(section(p.root, 'Home Assistant'), 'password').attrs.placeholder, 'none saved');
});

test('Apply sends the section, a typed password only once, and a refresh keeps the edits', async () => {
  const puts = [];
  const state = baseState();
  const p = await open(state, { 'PUT /api/home-assistant': haAnswer(puts) });
  let ha = section(p.root, 'Home Assistant');
  await type(input(ha, 'broker'), '192.168.1.11');
  await type(input(ha, 'password'), 'pw');
  const next = clone(state);
  next.home_assistant.last_sent = '2026-12-10T13:02:16Z';
  next.items[0].value = 50;
  p.setState(next);
  await p.tick();
  ha = section(p.root, 'Home Assistant');
  assert.equal(input(ha, 'broker').value, '192.168.1.11');
  await button(ha, 'Apply').click();
  assert.deepEqual(puts[0], { enabled: true, host: '192.168.1.11', port: 1883, username: 'reflbo-stats',
    prefix: 'homeassistant', interval_s: 5, password: 'pw' });
  assert.equal(p.calls.at(-1).type, 'application/json');
  ha = section(p.root, 'Home Assistant');
  assert.equal(input(ha, 'password').value, '');
  await button(ha, 'Apply').click();
  assert.equal('password' in puts[1], false);
  assert.equal(puts[1].host, '192.168.1.11');
});

test('unticking the box applies the section at once', async () => {
  const puts = [];
  const p = await open(baseState(), { 'PUT /api/home-assistant': haAnswer(puts) });
  const box = checkbox(section(p.root, 'Home Assistant'), 'Publish the readings to Home Assistant over MQTT');
  box.checked = false;
  await box.fire('change');
  assert.equal(puts.length, 1);
  assert.equal(puts[0].enabled, false);
  assert.equal(puts[0].host, '192.168.1.10');
  assert.equal(checkbox(section(p.root, 'Home Assistant'), 'Publish the readings').checked, false);
});

test('Remove needs a second click, and Cancel keeps the device', async () => {
  const posts = [];
  const p = await open(baseState(), {
    'POST /api/home-assistant/remove': (body, state) => {
      posts.push(body);
      const next = clone(state);
      Object.assign(next.home_assistant, { enabled: false, state: 'off', last_sent: null });
      return reply(200, next);
    },
  });
  await button(section(p.root, 'Home Assistant'), 'Remove from Home Assistant').click();
  assert.equal(posts.length, 0);
  await button(section(p.root, 'Home Assistant'), 'Cancel').click();
  assert.match(text(section(p.root, 'Home Assistant')), /Remove from Home Assistant/);
  await button(section(p.root, 'Home Assistant'), 'Remove from Home Assistant').click();
  await button(section(p.root, 'Home Assistant'), 'Confirm: remove the device and its entities from Home Assistant').click();
  assert.deepEqual(posts, [{}]);
  const ha = section(p.root, 'Home Assistant');
  assert.equal(checkbox(ha, 'Publish the readings').checked, false);
  assert.match(text(ha), /Off/);
});

test('a Home Assistant refusal shows the app\'s reason and keeps the edits', async () => {
  const p = await open(baseState(), {
    'PUT /api/home-assistant': () => reply(400, { error: 'the interval is 1-300 s' }),
  });
  let ha = section(p.root, 'Home Assistant');
  await type(input(ha, 'every'), '0');
  await button(ha, 'Apply').click();
  ha = section(p.root, 'Home Assistant');
  assert.match(text(ha), /the interval is 1-300 s/);
  assert.equal(input(ha, 'every').value, '0');
});

test('the status line follows the refresh, and a device deleted in HA is said so', async () => {
  const state = baseState();
  let p = await open(state);
  let next = clone(state);
  Object.assign(next.home_assistant, { state: 'error', error: 'can\'t reach 192.168.1.10:1883' });
  p.setState(next);
  await p.tick();
  assert.match(text(section(p.root, 'Home Assistant')), /Can't reach 192\.168\.1\.10:1883/);

  const deleted = clone(state);
  Object.assign(deleted.home_assistant, { enabled: false, state: 'off', error: 'deleted in Home Assistant', last_sent: null });
  p.setState(deleted);
  await p.tick();
  let ha = section(p.root, 'Home Assistant');
  assert.equal(checkbox(ha, 'Publish the readings').checked, false);
  assert.match(text(ha), /Deleted in Home Assistant: switch it on to add it again/);

  p = await open(baseState());
  ha = section(p.root, 'Home Assistant');
  const broker = input(ha, 'broker');
  await type(broker, 'mine.lan');
  p.setState(clone(deleted));
  await p.tick();
  assert.ok(below(p.root).includes(broker), 'the field being typed in is still the same one');
  assert.equal(broker.value, 'mine.lan');
  assert.match(text(section(p.root, 'Home Assistant')), /Deleted in Home Assistant/);
});

test('another section\'s redraw keeps the Home Assistant edits', async () => {
  const p = await open(baseState(), { 'POST /api/token': (body, state) => reply(200, state) });
  await type(input(section(p.root, 'Home Assistant'), 'broker'), 'mine.lan');
  await button(p.root, 'New token').click();
  assert.equal(input(section(p.root, 'Home Assistant'), 'broker').value, 'mine.lan');
});

/* ---- iCUE (spec §4a) ---- */

function withICUE() {
  const s = baseState();
  s.icue = { status: 'ok', detail: '' };
  s.items.push({ key: 'icue:0123456789abcdef', group: 'iCUE: LINK System Hub', label: 'iCUE LINK H150i RGB: Coolant Temp',
                 unit: '°C', type: 'temperature', value: 33 });
  s.picked.push({ key: 'icue:0123456789abcdef', id: 'coolant', label: 'Coolant', unit: '°C', scale: 1, decimals: 1 });
  return s;
}

const liveValues = (root) => all(root, 'td').filter((e) => e.className === 'value').map(text);

test('a page without iCUE doesn\'t mention it', async () => {
  const p = await open();
  assert.doesNotMatch(text(p.root), /iCUE/);
  assert.ok(section(p.root, 'HWiNFO\'s readings'));
});

test('iCUE\'s section and its readings, whose values follow iCUE rather than HWiNFO', async () => {
  const s = withICUE();
  s.hwinfo = { status: 'not running', detail: '' };
  const p = await open(s);
  assert.match(text(section(p.root, 'iCUE')), /iCUE is running, and its readings come in\./);
  assert.match(text(section(p.root, 'HWiNFO\'s and iCUE\'s readings')), /iCUE: LINK System Hub \(1\)/);
  assert.deepEqual(liveValues(p.root), ['—', '—', '33.0 °C']);
  assert.equal(checkbox(p.root, 'iCUE LINK H150i RGB: Coolant Temp').checked, true);
});

test('iCUE\'s other states say so, and its readings go blank while it doesn\'t deliver', async () => {
  const p = await open(withICUE());
  for (const [status, detail, said] of [
    ['stale', '', /iCUE has stopped answering\. The app connects to it again by itself\./],
    ['not running', '', /iCUE isn't running\. Its readings come in while it runs\./],
    ['unsupported', 'this iCUE\'s interface is unknown to this app: it has no GetSensors() returning QVector<AuSdkSensor>',
      /unknown to this app: it has no GetSensors\(\)/],
  ]) {
    const next = withICUE();
    next.icue = { status, detail };
    if (status !== 'stale') next.items = next.items.filter((it) => !it.key.startsWith('icue:'));
    p.setState(next);
    await p.tick();
    assert.match(text(section(p.root, 'iCUE')), said);
    assert.deepEqual(liveValues(p.root), ['12 %', '21.3 GB', '—'], status);
  }
  assert.match(text(p.root), /Not in iCUE now/);
  p.setState(withICUE());
  await p.tick();
  assert.deepEqual(liveValues(p.root), ['12 %', '21.3 GB', '33.0 °C']);
  assert.doesNotMatch(text(p.root), /Not in iCUE now/);
});

test('a picked reading without a value shows none, not 0, as the boards get none', async () => {
  const s = withICUE();
  s.items.at(-1).value = null; // iCUE's "-1": a game's FPS while no game runs
  const p = await open(s);
  assert.deepEqual(liveValues(p.root), ['12 %', '21.3 GB', '—']);
});

test('a sensor that goes while Home Assistant\'s Apply is answered leaves the list at the next refresh', async () => {
  const gone = withICUE();
  gone.icue = { status: 'not running', detail: '' };
  gone.items = gone.items.filter((it) => !it.key.startsWith('icue:'));
  const p = await open(withICUE(), { 'PUT /api/home-assistant': () => reply(200, gone) });
  await button(section(p.root, 'Home Assistant'), 'Apply').click();
  p.setState(gone);
  await p.tick();
  assert.match(text(p.root), /Not in iCUE now/);
  assert.ok(!all(p.root, 'label').some((e) => text(e).includes('iCUE LINK H150i RGB: Coolant Temp')));
});

test('a picked reading whose sensor goes away while the editor has changes goes blank', async () => {
  const p = await open(withICUE());
  await type(input(p.root, 'label'), 'CPU');
  const next = withICUE();
  next.icue = { status: 'not running', detail: '' };
  next.items = next.items.filter((it) => !it.key.startsWith('icue:'));
  p.setState(next);
  await p.tick();
  assert.equal(input(p.root, 'label').value, 'CPU');
  assert.deepEqual(liveValues(p.root), ['12 %', '21.3 GB', '—']);
});
