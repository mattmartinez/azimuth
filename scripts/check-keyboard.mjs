#!/usr/bin/env node
// Keyboard and refresh check for the Azimuth page, in headless Chromium against examples/.
// Needs Node 22 or newer and Chromium or Chrome. Installs nothing.
//
// Usage: node scripts/check-keyboard.mjs [--binary /tmp/azimuth]
import { execFileSync, spawn } from 'node:child_process';
import fs from 'node:fs';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';

const ROOT = path.resolve(import.meta.dirname, '..');
const WEB = path.join(ROOT, 'web');
const TYPES = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.png': 'image/png' };
const KEYS = { Enter: 13, Tab: 9, Escape: 27, ArrowDown: 40, '/': 191 };
const SHIFT = 8;
const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'azimuth-keyboard-'));
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// Polls instead of guessing how long a slow CI machine needs.
async function until(fn, ms = 5000) {
  for (const end = Date.now() + ms; Date.now() < end; await sleep(50)) {
    const value = await fn();
    if (value) return value;
  }
  return fn();
}

function findBrowser() {
  for (const name of ['chromium', 'chromium-browser', 'google-chrome', 'google-chrome-stable']) {
    for (const dir of (process.env.PATH || '').split(path.delimiter)) {
      if (fs.existsSync(path.join(dir, name))) return path.join(dir, name);
    }
  }
  console.error('check-keyboard.mjs: ERROR: chromium or google-chrome is required');
  process.exit(2);
}

// Compiles examples/, then adds an Inbox with 40 pull requests.
function buildData() {
  const at = process.argv.indexOf('--binary');
  const [cmd, ...pre] = at > 0 ? [path.resolve(process.argv[at + 1])] : ['go', 'run', './cmd/azimuth'];
  const examples = path.join(ROOT, 'examples');
  execFileSync(cmd, [...pre, 'compile', '--config-dir', examples, '--repo-root', examples, '--state', path.join(tmp, 'state.json'),
    '--out-dir', path.join(tmp, 'api'), '--auto-seed', '--skip-network'], { cwd: ROOT, stdio: 'ignore' });
  const read = (name) => JSON.parse(fs.readFileSync(path.join(tmp, 'api', name), 'utf8'));
  const api = Object.fromEntries(['tree.json', 'status.json', 'intake.json', 'health.json'].map((n) => [n, read(n)]));
  for (const s of api['status.json'].sources) s.state = 'ok';
  api['intake.json'].items = Array.from({ length: 40 }, (_, i) => ({
    id: `pr${i}`, source_id: 'prs', kind: 'github_pr', title: `acme/engine #${7000 + i} [open]: change ${i}`,
    url: `https://github.com/acme/engine/pull/${7000 + i}`, published_at: '2026-12-20T00:00:00Z', first_seen: '2026-12-20T00:00:00Z',
    priority: false, priority_hits: [], state: 'open', summary: 'What changes.',
  }));
  api['intake.json'].count = api['status.json'].pending_intake_count = 40;
  return api;
}

function serve(api, hits) {
  const srv = http.createServer((req, res) => {
    const p = new URL(req.url, 'http://localhost').pathname;
    if (p.startsWith('/api/')) {
      hits[p] = (hits[p] || 0) + 1;
      const body = api[p.slice(5)];
      return body ? res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify(body)) : res.writeHead(404).end();
    }
    const file = path.join(WEB, path.normalize(p === '/' ? '/index.html' : p));
    if (!file.startsWith(WEB) || !fs.existsSync(file)) return res.writeHead(404).end();
    return res.writeHead(200, { 'content-type': TYPES[path.extname(file)] || 'application/octet-stream' }).end(fs.readFileSync(file));
  });
  return new Promise((ok) => srv.listen(0, '127.0.0.1', () => ok(`http://127.0.0.1:${srv.address().port}`)));
}

async function openPage(url) {
  const profile = path.join(tmp, 'profile');
  const chrome = spawn(findBrowser(), ['--headless=new', '--disable-gpu', '--no-sandbox', '--no-first-run', '--window-size=1440,900',
    '--remote-debugging-port=0', `--user-data-dir=${profile}`, 'about:blank'], { stdio: 'ignore' });
  const portFile = path.join(profile, 'DevToolsActivePort');
  const port = await until(() => fs.existsSync(portFile) && fs.readFileSync(portFile, 'utf8').split('\n')[0], 30000);
  const [tab] = (await (await fetch(`http://127.0.0.1:${port}/json/list`)).json()).filter((t) => t.type === 'page');
  const ws = new WebSocket(tab.webSocketDebuggerUrl);
  await new Promise((ok) => ws.addEventListener('open', ok));
  const waiting = new Map();
  const errors = [];
  let id = 0;
  ws.addEventListener('message', ({ data }) => {
    const m = JSON.parse(data);
    waiting.get(m.id)?.(m);
    waiting.delete(m.id);
    if (m.method === 'Runtime.exceptionThrown') errors.push(m.params.exceptionDetails.exception?.description || m.params.exceptionDetails.text);
  });
  const send = (method, params = {}) => new Promise((ok) => {
    waiting.set(++id, ok);
    ws.send(JSON.stringify({ id, method, params }));
  });
  const js = async (expression) => {
    const { result } = await send('Runtime.evaluate', { expression, awaitPromise: true, returnByValue: true });
    if (result.exceptionDetails) throw new Error(`${expression}\n${result.exceptionDetails.exception?.description}`);
    return result.result.value;
  };
  const key = async (k, modifiers = 0) => {
    const text = k === 'Enter' ? '\r' : k.length === 1 ? k : undefined;
    const ev = { key: k, windowsVirtualKeyCode: KEYS[k] || k.toUpperCase().charCodeAt(0), modifiers };
    await send('Input.dispatchKeyEvent', { type: text ? 'keyDown' : 'rawKeyDown', text, ...ev });
    await send('Input.dispatchKeyEvent', { type: 'keyUp', ...ev });
    await sleep(60);
  };
  await send('Runtime.enable');
  await send('Page.enable');
  await send('Emulation.setFocusEmulationEnabled', { enabled: true });
  await send('Page.navigate', { url });
  await until(() => js('Boolean(document.querySelector(".rail"))'), 15000);
  await sleep(300);
  return { js, key, errors, close: () => { ws.close(); chrome.kill(); } };
}

let failed = 0;
function check(name, ok, detail) {
  console.log(`${ok ? 'OK  ' : 'FAIL'} ${name}${ok ? '' : `: ${JSON.stringify(detail)}`}`);
  if (!ok) failed++;
}

const api = buildData();
const hits = {};
const fam = api['tree.json'].families.find((f) => f.steps.length > 2);
const step = fam.steps[1].id;
const base = await serve(api, hits);
const page = await openPage(`${base}/#${fam.id}/${step}`);
const { js, key } = page;
const hash = () => js('location.hash');
const pane = () => js(`Math.round(document.querySelector('#inspector-pane').scrollTop)`);
const searchOpen = () => js('Boolean(document.querySelector("[data-search-input]"))');
const newBuild = async (minute) => {
  for (const file of Object.values(api)) if (file.generated_at) file.generated_at = `2026-12-27T00:0${minute}:00Z`;
  const reads = hits['/api/intake.json'];
  await js('document.dispatchEvent(new Event("visibilitychange"))');
  await until(() => hits['/api/intake.json'] > reads);
  await sleep(300);
};

try {
  await key('/');
  await key('Tab', SHIFT);
  await key('Enter');
  await sleep(200);
  check('Enter on Close closes the search and opens nothing', !(await searchOpen()) && (await hash()) === `#${fam.id}/${step}`, await hash());

  await key('/');
  const row = await js(`(() => { const r = document.querySelectorAll('.search-row')[2]; r.focus(); return r.innerText; })()`);
  await key('Enter');
  await until(async () => !(await searchOpen()));
  const opened = await js(`document.querySelector('#inspector-pane h2, #inspector-pane .insp-title')?.innerText || ''`);
  check('Enter on a focused search row opens that row', opened && row.includes(opened), { row, opened });

  await key('/');
  for (const c of '7033') await key(c);
  await key('Enter');
  await until(() => js(`Boolean(document.querySelector('.inbox-item.found'))`));
  const found = await js(`(() => { const e = document.querySelector('.inbox-item.found'); if (!e) return null;
    const r = e.getBoundingClientRect(); return { text: e.innerText, seen: r.top >= 0 && r.bottom <= innerHeight, focused: e.contains(document.activeElement) }; })()`);
  check('a search hit in the Inbox is visible and focused', found?.text.includes('#7033') && found.seen && found.focused, found);

  const list = `[...document.querySelectorAll('#overlay *')].find((e) => e.scrollHeight > e.clientHeight + 200 && getComputedStyle(e).overflowY !== 'visible')`;
  const inbox = () => js(`[Math.round(${list}.scrollTop), document.querySelectorAll('#overlay details[open]').length]`);
  const before = await inbox();
  await newBuild(1);
  const after = await inbox();
  check('new data keeps the Inbox scroll position and open sections', before[0] > 0 && String(before) === String(after), { before, after });
  await key('Escape');

  await js(`location.hash = '#${fam.id}/${step}'`);
  await sleep(200);
  await js(`document.querySelector('#inspector-pane [data-action="inspect-section"]').focus()`);
  await key('ArrowDown');
  await until(async () => (await pane()) > 0, 2000);
  check('arrows scroll the inspector while you read it', (await hash()) === `#${fam.id}/${step}` && (await pane()) > 0, [await hash(), await pane()]);

  await js(`document.querySelector('.tnode[data-id="${step}"]').focus()`);
  await key('ArrowDown');
  await until(async () => (await hash()) !== `#${fam.id}/${step}`, 2000);
  const moved = await js(`[location.hash, document.activeElement.dataset.id]`);
  check('arrows move through the tree when it has focus', moved[0] === `#${fam.id}/${moved[1]}` && moved[1] !== step, moved);

  const selected = () => js(`getSelection().toString().length`);
  await js(`(() => { const r = document.createRange(); r.selectNodeContents(document.querySelector('#why')); getSelection().removeAllRanges(); getSelection().addRange(r); })()`);
  const chars = await selected();
  await newBuild(2);
  check('new data keeps the selected text', chars > 0 && chars === (await selected()), [chars, await selected()]);

  const tree = api['tree.json'];
  delete api['tree.json'];
  await js(`location.hash = '#${fam.id}/${step}'`);
  await js('location.reload()');
  await sleep(500);
  await until(() => js(`document.body.innerText.includes('tree.json fetch failed')`).catch(() => false));
  api['tree.json'] = tree;
  await js('document.dispatchEvent(new Event("visibilitychange"))');
  await until(() => js(`Boolean(document.querySelector('.tnode'))`));
  const landed = await js(`document.querySelector('.tnode[aria-pressed="true"]')?.dataset.id || ''`);
  check('a link opens its step after a failed first load', landed === step, landed);

  for (const k of Object.keys(hits)) delete hits[k];
  await sleep(16000);
  check('an idle page downloads only status.json', String(Object.keys(hits)) === '/api/status.json', hits);
  check('no script errors', page.errors.length === 0, page.errors);
} finally {
  page.close();
  await sleep(300);
  fs.rmSync(tmp, { recursive: true, force: true });
}
process.exit(failed ? 1 : 0);
