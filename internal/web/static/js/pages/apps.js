// pages/apps.js: System › Apps (docs/CONTRACTS.md "Apps"). A card per app
// from GET /apps, kept current by the apps.state event alone (no polling);
// every change answers the app or the document. Cards are filled in place,
// so a live update never moves focus; a row of buttons rebuilt while focus
// is in it keeps focus on the same action (Pause on its next step), else on
// the card's name. Uploads run from this tab: 16 MiB
// slices PUT at the offset the box has, resumed after a drop or a reload by
// choosing the same files again. The words are apps-words.js's; the add
// sheet is apps-add.js, the program sheet, the installer sheet and rename
// apps-edit.js.

import { api, errorText, signedInBefore } from '../core/api.js';
import { announce } from '../core/announce.js';
import { byId, cloneTpl, h, icon, part, setVar, sleep } from '../core/dom.js';
import { on, onReconnect } from '../core/live.js';
import { busy } from '../ui/form.js';
import { region } from '../ui/region.js';
import { notify, shell } from '../ui/shell.js';
import { bytes } from '../fmt.js';
import * as W from '../apps-words.js';

const read = (opts) => api('GET', '/apps', undefined, opts);
const early = signedInBefore() ? read() : null;
early?.catch(() => {});
const adder = () => import('./apps-add.js');
const editor = () => import('./apps-edit.js');
const confirm = (id, vars) => import('../ui/dialog.js').then((m) => m.confirmDialog({ id, vars }));

let doc = null;
const cards = new Map(); // id → its <li>
const sigs = new WeakMap(); // <li> → {part: what it was built from}
const shown = new Map(); // id → the state word its card last showed
const ups = new Map(); // id → this tab's upload: {files: Map n → File, got: Map n → bytes, active, error, rate, ctrl}
const finishing = new Set();
const finished = new Map(); // id → the bytes it had when this tab last asked to finish it
let repickFor = '';

const enc = encodeURIComponent;
const find = (id) => (doc ? doc.apps.find((x) => x.id === id) : null);
const fail = async (err) => notify(await errorText(err), { kind: 'error' });
const put = (el, text) => {
  if (el.textContent !== text) el.textContent = text;
};

function changed(li, key, v) {
  const s = sigs.get(li) || {};
  const json = JSON.stringify(v);
  if (s[key] === json) return false;
  s[key] = json;
  sigs.set(li, s);
  return true;
}

// take shows a document, from a GET or the event.
function take(d) {
  if (!d || !Array.isArray(d.apps)) return;
  // local is GET's alone: apps.state keeps what the last GET said.
  if (d.local === undefined && doc && doc.local !== undefined) d.local = doc.local;
  doc = d;
  for (const [id, up] of ups) if (!find(id) && up.ctrl) up.ctrl.abort();
  render();
}

// merge shows one app an answer brought.
function merge(x) {
  if (!doc || !x || !x.id) return;
  const i = doc.apps.findIndex((y) => y.id === x.id);
  if (i < 0) doc.apps.push(x);
  else doc.apps[i] = x;
  render();
}

// local is an app with what this tab sent and the box may not have told yet.
function local(x) {
  const up = ups.get(x.id);
  if (!up || x.state !== 'receiving') return x;
  const files = x.files.map((f, n) => ({ ...f, received: Math.max(f.received, Math.min(f.size, up.got.get(n) || 0)) }));
  return { ...x, files, received: files.reduce((s, f) => s + f.received, 0) };
}

const complete = (x) => x.files.every((f) => f.received >= f.size);

function render() {
  const list = byId('apps-list');
  const apps = doc.apps.map(local);
  const want = apps.map(card);
  for (const id of [...cards.keys()]) if (!find(id)) cards.delete(id);
  if (list.children.length !== want.length || want.some((li, i) => list.children[i] !== li)) list.replaceChildren(...want);
  const none = !apps.length;
  list.hidden = none;
  byId('apps-empty').hidden = !none;
  byId('apps-tools').hidden = none;
  const remote = doc.local === false;
  const can = !!doc.proton && !remote && (doc.places || []).some((p) => p && p.ok);
  byId('apps-add').disabled = !can;
  byId('apps-add-first').disabled = !can;
  byId('apps-off').hidden = !!doc.proton;
  byId('apps-remote').hidden = !remote;
  const note = W.steamNote(doc);
  const n = byId('apps-steam-note');
  put(n, note);
  n.hidden = !note;
  byId('apps-steam').toggleAttribute('data-pending', !!note);
  byId('apps-error').hidden = true;
  if (list.hasAttribute('aria-busy')) region(list).ready();
  // A tab that lost its place calls finish for it.
  for (const x of apps) {
    if (x.state === 'receiving' && complete(x) && !(ups.get(x.id) || {}).active && finished.get(x.id) !== x.received) finish(x.id);
  }
}

function card(x) {
  let li = cards.get(x.id);
  if (!li) {
    li = cloneTpl('tpl-app');
    li.dataset.id = x.id;
    cards.set(x.id, li);
  }
  const up = ups.get(x.id);
  const L = W.look(x, up);
  li.dataset.state = L.fault ? 'fault' : '';
  li.toggleAttribute('data-warm', L.warm);
  li.toggleAttribute('data-running', !!x.running);
  put(part(li, 'name'), x.name);
  part(li, 'chip').hidden = !L.fault;
  put(part(li, 'meta'), [W.SOURCES[x.source] || '', L.plain, W.driveText(x)].filter(Boolean).join(' · '));
  rail(li, x);
  bar(li, x, L);
  put(part(li, 'line'), L.line);
  part(li, 'line').hidden = !L.line;
  put(part(li, 'hint'), L.hint);
  part(li, 'hint').hidden = !L.hint;
  part(li, 'pending').hidden = !L.pending;
  actions(li, x, up);
  facts(li, x);
  const was = shown.get(x.id);
  // An upload's failure is said with its state, so a paused upload that
  // failed is not heard as one paused on purpose.
  const now = L.fault ? W.FAULT.label : up && up.error && x.state === 'receiving' ? `${L.plain}. ${up.error}` : L.plain;
  shown.set(x.id, now);
  if (was && was !== now && now) announce(`${x.name}: ${now}`);
  return li;
}

function rail(li, x) {
  const st = W.stages(x);
  if (!changed(li, 'rail', st)) return;
  const word = { done: ', done', current: ', next' };
  part(li, 'rail').replaceChildren(...st.map((s) => h('li', { class: 'apps-step', dataset: { step: s.state } }, h('span', { class: 'apps-step-bar', 'aria-hidden': 'true' }), s.label, word[s.state] && h('span', { class: 'sr-only', text: word[s.state] }))));
}

function bar(li, x, L) {
  const box = part(li, 'progress');
  box.hidden = !L.bar;
  if (!L.bar) return;
  const b = part(li, 'bar');
  setVar(b, '--progress', (L.bar.value ?? 0) / 100);
  b.setAttribute('aria-label', `${L.plain} ${x.name}`);
  if (L.bar.value === null) {
    b.removeAttribute('aria-valuenow');
    b.setAttribute('aria-valuetext', L.bar.text);
  } else {
    b.setAttribute('aria-valuenow', String(L.bar.value));
    b.setAttribute('aria-valuetext', `${L.bar.value} percent`);
  }
  put(part(li, 'bar-text'), L.bar.text);
}

// --- actions

const KIND = { primary: 'btn small primary', ghost: 'btn small ghost' };

function actions(li, x, up) {
  const st = (x.steam && x.steam.status) || '';
  const receiving = x.state === 'receiving';
  const uploading = receiving && !!up && up.active;
  const resend = receiving && !uploading && !!up && !!up.files && up.files.size > 0 && !complete(x);
  const again = W.canReinstall(x);
  // While a job or its tile runs, the box refuses a change (busy, running).
  const still = !!x.job || !!x.running;
  const many = (x.installers || []).length > 1;
  const change = many && W.installs(x) && x.state === 'ready' && x.phase === 'install' && !still;
  const check = W.verifyAt(x) === 'card';
  // A removal stops a check of its files.
  const removable = !still || (!x.running && x.job.kind === 'verify');
  const sig = [removable, W.canStart(x, doc), uploading, resend, receiving && !complete(x), x.source, W.canPick(x), !!x.target, again, change, many, st === 'deleted', x.state, x.name, still, check];
  const box = part(li, 'actions');
  if (changed(li, 'actions', sig)) {
    const had = box.contains(document.activeElement) ? document.activeElement.dataset.act : '';
    const kids = [];
    // Its words, and for whom to a screen reader; key names the action
    // across rebuilds.
    const button = (key, kind, words, whom, fn, ic) => h('button', { class: KIND[kind], type: 'button', dataset: { act: key }, onclick: (e) => fn(e.currentTarget) },
      ic && icon(ic), h('span', {}, words, h('span', { class: 'sr-only', text: whom })));
    const of = ` of ${x.name}`;
    if (W.canStart(x, doc)) kids.push(button('start', 'primary', 'Start', ` ${x.name}`, (b) => start(x.id, b), 'gamepad'));
    if (uploading) kids.push(button('pause', 'ghost', 'Pause', ` the upload${of}`, () => pause(x.id)));
    if (resend) kids.push(button('go-on', 'primary', 'Go on', ` with the upload${of}`, () => send(x.id)));
    if (receiving && !uploading && !complete(x)) {
      kids.push(button('choose', resend ? 'ghost' : 'primary', W.inFolder(x) ? 'Choose the folder' : x.files.length > 1 ? 'Choose the files' : 'Choose the file', of, () => repick(x.id)));
    }
    if (W.canPick(x)) kids.push(button('pick', x.target ? 'ghost' : 'primary', x.target ? 'Change program' : 'Choose program', ` for ${x.name}`, (b) => pick(x.id, b)));
    if (check) kids.push(button('verify', 'ghost', 'Check files again', ` of ${x.name}`, (b) => verify(x.id, b)));
    if (st === 'deleted') kids.push(button('readd', 'ghost', 'Add to Steam again', ` for ${x.name}`, (b) => readd(x.id, b)));
    if (change) kids.push(button('installer', 'ghost', 'Change installer', ` for ${x.name}`, (b) => chooseInstaller(x.id, b, false)));
    if (again) kids.push(button('again', 'ghost', 'Run installer again', ` for ${x.name}`, (b) => (many ? chooseInstaller(x.id, b, true) : reinstall(x.id, b))));
    if (x.state !== 'failed' && !still) kids.push(button('rename', 'ghost', 'Rename', ` ${x.name}`, (b) => rename(x.id, b)));
    if (removable) kids.push(button('remove', 'ghost', 'Remove', ` ${x.name}`, (b) => remove(x.id, b)));
    box.replaceChildren(...kids);
    if (had) {
      const same = box.querySelector(`[data-act="${had}"]`);
      // Pause becomes Go on, and Go on Pause: the same upload's next step.
      const next = box.querySelector(had === 'pause' ? '[data-act="go-on"], [data-act="choose"]' : had === 'go-on' || had === 'choose' ? '[data-act="pause"]' : ':not(*)');
      (same || next || part(li, 'name')).focus({ preventScroll: true });
    }
  }
  box.hidden = !box.children.length;
}

// refocus puts focus back on the card's action key (else its name) when
// the button pressed is gone and focus with it.
function refocus(id, btn, key) {
  const li = cards.get(id);
  if (!li || !btn || btn.isConnected || (document.activeElement && document.activeElement !== document.body)) return;
  (part(li, 'actions').querySelector(`[data-act="${key}"]`) || part(li, 'name')).focus({ preventScroll: true });
}

async function start(id, btn) {
  const x = find(id);
  if (!x) return;
  await busy(btn, async () => {
    await api('POST', `/apps/${enc(id)}/start`, {});
    notify(`Starting ${x.name} in your stream.`, { kind: 'ok' });
  }, fail);
}

async function readd(id, btn) {
  await busy(btn, async () => {
    merge(await api('POST', `/apps/${enc(id)}/readd`, {}));
    notify(`${find(id)?.name || 'It'} ${W.PENDING.charAt(0).toLowerCase()}${W.PENDING.slice(1)}.`, { kind: 'ok' });
  }, fail);
  refocus(id, btn, 'readd');
}

// verify is Check files again; the card shows the check.
async function verify(id, btn) {
  await busy(btn, async () => {
    const x = await api('POST', `/apps/${enc(id)}/verify`, {});
    merge(x);
    if (x.checked === 'unchecked') notify(`${x.name} has no checksums to check its files against.`, { kind: 'ok' });
  }, fail);
  refocus(id, btn, 'verify');
}

const reinstalled = (id) => notify(`The installer runs the next time you start ${find(id)?.name || 'it'} in Steam.`, { kind: 'ok' });

async function reinstall(id, btn) {
  await busy(btn, async () => {
    merge(await api('PUT', `/apps/${enc(id)}`, { phase: 'install' }));
    reinstalled(id);
  }, fail);
  refocus(id, btn, 'again');
}

// chooseInstaller opens the installer sheet: to change it, or (again) to
// choose which one runs again.
async function chooseInstaller(id, btn, again) {
  const x = find(id);
  if (!x) return;
  await (await editor()).installer(x, { invoker: btn, merge, again, done: () => reinstalled(id) });
  refocus(id, btn, 'installer');
}

async function remove(id, btn) {
  const x = find(id);
  if (!x || !(await confirm(W.removeId(x), W.removeVars(x)))) return;
  await busy(btn, async () => {
    const up = ups.get(id);
    if (up && up.ctrl) up.ctrl.abort();
    await api('DELETE', `/apps/${enc(id)}`);
    ups.delete(id);
    if (doc) doc.apps = doc.apps.filter((y) => y.id !== id);
    render();
    notify(`${x.name} is removed.`, { kind: 'ok' });
    if (!btn.isConnected) (byId('apps-list').querySelector('.apps-name') || byId('apps-empty-title')).focus();
  }, fail);
}

// The sheets' Save re-renders the card before they close, so the button
// that opened them may be gone: focus goes to its successor.
async function pick(id, btn) {
  const x = find(id);
  if (!x) return;
  await (await editor()).pick(x, { invoker: btn, merge });
  refocus(id, btn, 'pick');
}

async function rename(id, btn) {
  const x = find(id);
  if (!x) return;
  await (await editor()).rename(x, { invoker: btn, merge });
  refocus(id, btn, 'rename');
}

async function restartSteam(btn) {
  if (!(await confirm('restart-steam'))) return;
  await busy(btn, async () => {
    const r = await api('POST', '/apps/restart-steam', {});
    notify(r && r.restarting ? "Steam is restarting. New tiles show once it's back." : "Steam isn't running. New tiles show when it starts.", { kind: 'ok' });
  }, fail);
}

// --- adding

async function add(btn, dropped, droppedFiles) {
  if (!doc || btn.disabled) return;
  (await adder()).add(doc, { invoker: btn, dropped, droppedFiles, added });
}

// added starts the upload of an app the add sheet made.
function added(x, byPath) {
  merge(x);
  const files = new Map();
  x.files.forEach((f, n) => {
    const file = byPath.get(f.path);
    if (file) files.set(n, file);
  });
  ups.set(x.id, { files, got: new Map(), active: false, error: '', rate: 0, ctrl: null });
  send(x.id);
  announce(`${x.name} is uploading. Keep this page open until it's done.`);
}

// --- uploads

const relPath = (f) => f.webkitRelativePath || f.name;

// repick asks for the files again (their folder when they were in one) and
// keeps those that match by path and size: the path as picked, then less
// its top folder (an installer's, left out when it was added), then by
// name and size.
function repick(id) {
  const x = find(id);
  if (!x) return;
  repickFor = id;
  const input = byId(W.inFolder(x) && 'webkitdirectory' in byId('apps-repick-dir') ? 'apps-repick-dir' : 'apps-repick');
  input.value = '';
  input.click();
}

function repicked(e) {
  const x = find(repickFor);
  const picked = Array.from(e.currentTarget.files || []);
  if (!x || !picked.length) return;
  const files = new Map();
  const used = new Set();
  x.files.forEach((f, n) => {
    if (f.received >= f.size) return;
    const free = (q) => !used.has(q) && q.size === f.size;
    let p = picked.find((q) => free(q) && relPath(q) === f.path);
    if (!p) p = picked.find((q) => free(q) && relPath(q).split('/').slice(1).join('/') === f.path);
    if (!p) p = picked.find((q) => free(q) && q.name === W.base(f.path));
    if (p) {
      used.add(p);
      files.set(n, p);
    }
  });
  if (!files.size) {
    notify(`Those aren't the files of ${x.name}. Choose the ones you added it with.`, { kind: 'error' });
    return;
  }
  const up = ups.get(x.id) || { got: new Map(), active: false, error: '', rate: 0, ctrl: null };
  up.files = new Map([...(up.files || []), ...files]);
  ups.set(x.id, up);
  send(x.id);
}

function pause(id) {
  const up = ups.get(id);
  if (up && up.ctrl) up.ctrl.abort();
}

const guard = (e) => {
  e.preventDefault();
  e.returnValue = '';
};
const sending = () => [...ups.values()].some((u) => u.active);

function paint(id) {
  const x = find(id);
  if (x) card(local(x));
  // Leaving the page stops an upload: the browser asks first, only then.
  if (sending()) addEventListener('beforeunload', guard);
  else removeEventListener('beforeunload', guard);
}

async function send(id) {
  const up = ups.get(id);
  if (!up || up.active) return;
  const chunk = (doc && doc.limits && doc.limits.chunk) || 16 << 20;
  up.active = true;
  up.error = '';
  up.ctrl = new AbortController();
  const signal = up.ctrl.signal;
  paint(id);
  try {
    let x = find(id);
    for (let n = 0; x && n < x.files.length; n++) {
      const file = up.files.get(n);
      const size = x.files[n].size;
      let off = Math.max(x.files[n].received, up.got.get(n) || 0);
      for (let tries = 0; file && off < size;) {
        const t = performance.now();
        let r;
        try {
          r = await api('PUT', `/apps/${enc(id)}/files/${n}?offset=${off}`, file.slice(off, Math.min(off + chunk, size)), { signal });
        } catch (err) {
          if (signal.aborted) throw err;
          if (err.status === 409 && err.body && Number.isFinite(err.body.received)) {
            off = err.body.received;
            continue;
          }
          // A file the browser can't read any more (moved, changed, or on
          // a stick that was pulled) fails like a dropped network: ask.
          if (err.status === 0 && !(await readable(file, off))) {
            up.files.delete(n);
            throw new Error(`This browser can't read ${file.name} any more. Choose it again.`);
          }
          // A dropped Wi-Fi, a restarting vosd or a slow chunk: wait, then
          // go on; Pause ends the wait at once.
          if ([0, 408, 502, 503].includes(err.status) && tries < 7) {
            await sleep(1000 * 2 ** tries++, signal);
            if (signal.aborted) throw new DOMException('', 'AbortError');
            continue;
          }
          throw err;
        }
        tries = 0;
        const next = Number(r && r.received) || off;
        if (next <= off) throw new Error("VaporOS didn't take this part of the upload. Try again.");
        const rate = ((next - off) * 1000) / Math.max(1, performance.now() - t);
        up.rate = up.rate ? up.rate * 0.7 + rate * 0.3 : rate;
        off = next;
        up.got.set(n, off);
        paint(id);
      }
      x = find(id);
    }
  } catch (err) {
    if (!signal.aborted) up.error = await errorText(err);
    if (err && err.status === 410) ups.delete(id);
  } finally {
    up.active = false;
    up.rate = 0;
    up.ctrl = null;
    paint(id);
  }
  const x = find(id);
  if (x && !up.error && complete(local(x))) finish(id);
}

// readable says the browser can still read file at off.
async function readable(file, off) {
  try {
    await file.slice(off, Math.min(off + 1, file.size)).arrayBuffer();
    return true;
  } catch {
    return false;
  }
}

// finish asks the box to set the app up. Another change of the app (busy),
// a dropped Wi-Fi or a restarting vosd is asked again after a wait; any
// other failure forgets the mark, so the next apps.state tries again.
async function finish(id) {
  if (finishing.has(id)) return;
  finishing.add(id);
  finished.set(id, local(find(id) || { files: [], received: 0 }).received);
  try {
    for (let tries = 0; ;) {
      try {
        merge(await api('POST', `/apps/${enc(id)}/finish`, {}));
        ups.delete(id);
        return;
      } catch (err) {
        const why = err && err.body && err.body.reason;
        // incomplete: the box counts otherwise; the card asks for the files.
        if (err && err.status === 409 && why === 'incomplete') return;
        if ((why === 'busy' || [0, 502, 503].includes(err && err.status)) && tries < 7) {
          await sleep(1000 * 2 ** tries++);
          const x = find(id);
          if (!x || x.state !== 'receiving') return;
          continue;
        }
        finished.delete(id);
        fail(err);
        return;
      }
    }
  } finally {
    finishing.delete(id);
  }
}

// --- details

function facts(li, x) {
  const rows = [
    ['Kind', W.SOURCES[x.source] || x.source],
    ['Drive', W.driveLabel(x) + (x.drive && !x.drive.connected ? ' (not connected)' : '')],
    ['Installer on', W.split(x) ? W.filesLabel(x) + (x.files_drive && !x.files_drive.connected ? ' (not connected)' : '') : ''],
    ['On the drive', bytes(Number(x.used) || Number(x.received) || 0)],
    ['Program', x.target, true],
    ['Arguments', W.formatArgs(x.args), true],
    ['Installer', W.installs(x) ? x.installer : '', true],
    ['Checksums', W.checkedText(x)],
  ].filter((r) => r[1]);
  const files = (x.files || []).slice(0, 12).map((f) => [f.path, f.received < f.size ? W.of(f.received, f.size) : bytes(f.size)]);
  const more = Math.max(0, (x.files || []).length - files.length);
  const check = W.verifyAt(x) === 'details';
  if (!changed(li, 'facts', [rows, files, more, check, x.name])) return;
  part(li, 'facts').replaceChildren(...rows.map(([k, v, mono]) => h('div', { class: 'apps-fact' }, h('dt', { text: k }), h('dd', { class: mono ? 'mono' : null, text: v }))));
  const items = files.map(([p, s]) => h('li', { class: 'apps-file' }, h('span', { class: 'apps-file-path', text: p }), h('span', { class: 'apps-file-size', text: s })));
  if (more) items.push(h('li', { class: 'apps-file apps-file-more', text: `and ${more} more` }));
  part(li, 'files').replaceChildren(...items);
  const keys = part(li, 'more-keys');
  const had = keys.contains(document.activeElement);
  keys.replaceChildren(...(check ? [h('button', { class: KIND.ghost, type: 'button', onclick: (e) => verify(x.id, e.currentTarget) }, h('span', {}, 'Check files again', h('span', { class: 'sr-only', text: ` of ${x.name}` })))] : []));
  keys.hidden = !check;
  if (had && !check) part(li, 'name').focus({ preventScroll: true });
}

// --- start

async function failed(err) {
  if (doc) return;
  const text = `Couldn't load the apps. ${await errorText(err)}`;
  if (doc) return;
  byId('apps-error-text').textContent = text;
  byId('apps-error').hidden = false;
  const list = byId('apps-list');
  list.hidden = true;
  if (list.hasAttribute('aria-busy')) region(list).ready();
}

// A file dropped anywhere on the page opens the add sheet with it; never
// does the browser open it in place of the page (and its uploads).
function dropAnywhere() {
  addEventListener('dragover', (e) => e.preventDefault());
  addEventListener('drop', (e) => {
    e.preventDefault();
    if (e.target.closest && e.target.closest('dialog')) return;
    // Read now: the browser empties dataTransfer once the event returns.
    const entries = Array.from((e.dataTransfer && e.dataTransfer.items) || []).filter((i) => i.kind === 'file').map((i) => (i.webkitGetAsEntry ? i.webkitGetAsEntry() : null)).filter(Boolean);
    const files = entries.length ? [] : Array.from((e.dataTransfer && e.dataTransfer.files) || []);
    const btn = byId('apps-tools').hidden ? byId('apps-add-first') : byId('apps-add');
    if ((entries.length || files.length) && !btn.disabled) add(btn, entries, files);
  });
}

function listen() {
  // A replay is older than the GET: once that answered, only live news counts.
  on('apps.state', (d, live) => {
    if (live || !doc) take(d);
  });
  onReconnect(() => read({ passive: true }).then(take, () => {}));
}

async function main() {
  listen();
  await shell('apps');
  byId('apps-retry').addEventListener('click', () => {
    byId('apps-error').hidden = true;
    byId('apps-list').hidden = false;
    read().then(take, failed);
  });
  for (const id of ['apps-add', 'apps-add-first']) byId(id).addEventListener('click', (e) => add(e.currentTarget));
  byId('apps-steam').addEventListener('click', (e) => restartSteam(e.currentTarget));
  for (const id of ['apps-repick', 'apps-repick-dir']) byId(id).addEventListener('change', repicked);
  dropAnywhere();
  (early || read()).then(take, failed);
}

main();
