// pages/apps-setup.js: System › Apps' setup sheet (docs/CONTRACTS.md "Apps",
// Adding a setup and Ready-made setups): an installer an installed app
// still needs, one of the ready-made list (the box downloads it) or the
// person's own with the files beside it, chosen or dropped. It sends POST
// /apps/{id}/setup and hands the app and its File objects to the page,
// which uploads them.

import { api, errorText } from '../core/api.js';
import { byId, h } from '../core/dom.js';
import { bytes, plural } from '../fmt.js';
import { fieldError, markBusy } from '../ui/form.js';
import { closeSheet, openSheet } from '../ui/sheet.js';
import * as W from '../apps-words.js';
import * as F from '../apps-files.js';
import { UNREADABLE, walkEntries } from './apps-add.js';

let S = null; // {x, doc, picked: [{file, path, size}], added}
let wired = false;
const NOTE = "An installer the app still needs, like a runtime, a patch or a mod's setup, with the files beside it. It runs in the app's own Windows the next time you start it in Steam.";
const ARCHIVE = "A setup is an installer with its files, not an archive. Unpack it on your computer and choose what's inside.";
// One folder less than an app's files: a setup goes into a folder of its own.
const DEPTH = F.LIMITS.depth - 1;

const form = () => byId('apps-setup-form');
const limit = () => (S.doc.limits && S.doc.limits.files) || F.LIMITS.files;
const relPath = (f) => f.webkitRelativePath || f.name;
const enc = encodeURIComponent;

// setup opens the sheet for app x. added(app, Map path → File) runs once
// the box took the setup; the paths are the request's.
export function setup(x, doc, { invoker, added }) {
  S = { x, doc, picked: [], added };
  if (!wired) wire();
  form().reset();
  form().dataset.dirty = 'false';
  const sel = byId('apps-setup-installer');
  delete sel.dataset.list;
  sel.replaceChildren();
  for (const id of ['apps-setup-files', 'apps-setup-installer']) fieldError(byId(id), '');
  byId('apps-setup-error').textContent = '';
  byId('apps-setup-title').textContent = `Add a setup to ${x.name}`;
  markBusy(byId('apps-setup-go'), false);
  ready();
  show();
  // With a ready-made list the title takes focus: the list comes first.
  return openSheet(byId('apps-setup-sheet'), { invoker, initialFocus: byId((doc.ready || []).length ? 'apps-setup-title' : 'apps-setup-pick-files') });
}

function wire() {
  wired = true;
  byId('apps-setup-note').textContent = NOTE;
  byId('apps-setup-pick-files').addEventListener('click', () => pick('apps-setup-files'));
  byId('apps-setup-pick-dir').addEventListener('click', () => pick('apps-setup-dir'));
  for (const id of ['apps-setup-files', 'apps-setup-dir']) {
    byId(id).addEventListener('change', (e) => take(Array.from(e.currentTarget.files || []).map((file) => ({ file, path: relPath(file), size: file.size }))));
  }
  byId('apps-setup-installer').addEventListener('change', () => fieldError(byId('apps-setup-installer'), ''));
  const zone = byId('apps-setup-drop');
  zone.addEventListener('dragover', (e) => {
    e.preventDefault();
    zone.dataset.over = 'true';
  });
  zone.addEventListener('dragleave', (e) => {
    if (!zone.contains(e.relatedTarget)) delete zone.dataset.over;
  });
  zone.addEventListener('drop', async (e) => {
    e.preventDefault();
    delete zone.dataset.over;
    // Read now: the browser empties dataTransfer once the event returns.
    const entries = Array.from((e.dataTransfer && e.dataTransfer.items) || []).filter((i) => i.kind === 'file').map((i) => (i.webkitGetAsEntry ? i.webkitGetAsEntry() : null)).filter(Boolean);
    const plain = Array.from((e.dataTransfer && e.dataTransfer.files) || []).map((file) => ({ file, path: file.name, size: file.size }));
    if (!entries.length) return take(plain);
    const r = await walkEntries(entries, limit() + 1);
    take(r.files);
    if (r.failed) fieldError(byId('apps-setup-files'), UNREADABLE);
  });
  form().addEventListener('submit', submit);
  // The folder picker is there only where the browser has one.
  byId('apps-setup-pick-dir').hidden = !('webkitdirectory' in byId('apps-setup-dir'));
}

// ready draws the ready-made list: a press adds that one at once.
function ready() {
  const rows = (S.doc.ready || []).map((r) => h('li', { class: 'apps-ready-row' },
    h('span', { class: 'apps-option-text' }, h('span', { class: 'apps-option-name', text: r.name }), h('span', { class: 'apps-option-sub', text: `${bytes(r.size)} · ${r.about}` })),
    h('button', { class: 'btn small ghost', type: 'button', onclick: (e) => addReady(r, e.currentTarget) }, 'Add', h('span', { class: 'sr-only', text: ` ${r.name}` }))));
  byId('apps-setup-ready').hidden = !rows.length;
  byId('apps-setup-ready-list').replaceChildren(...rows);
  byId('apps-setup-ready-error').textContent = '';
}

async function addReady(r, btn) {
  if (form().querySelector('[aria-busy="true"]')) return;
  const out = byId('apps-setup-ready-error');
  out.textContent = (place() && F.spaceError(place(), r.size)) || '';
  if (out.textContent) return;
  markBusy(btn, true);
  try {
    const app = await api('POST', `/apps/${enc(S.x.id)}/setup`, { ready: r.id });
    form().dataset.dirty = 'false';
    closeSheet(byId('apps-setup-sheet'));
    S.added(app, new Map());
  } catch (err) {
    out.textContent = await refused(err);
  } finally {
    markBusy(btn, false);
  }
}

// refused is why the box took no setup; a full drive in the page's words.
async function refused(err) {
  const b = err && err.body;
  return (err && err.status === 507 && b && F.spaceError({ ...(place() || { ok: true }), free: b.free }, b.need)) || errorText(err);
}

function pick(id) {
  const input = byId(id);
  input.value = '';
  input.click();
}

// take adds picked files (a path once), leaving out hidden ones.
function take(files) {
  if (!S || !files.length) return;
  const have = new Map(S.picked.map((f) => [f.path, f]));
  for (const f of files) if (!F.hidden(f.path)) have.set(f.path, f);
  S.picked = [...have.values()];
  form().dataset.dirty = 'true';
  fieldError(byId('apps-setup-files'), '');
  show();
}

function clearFiles() {
  S.picked = [];
  show();
  byId('apps-setup-pick-files').focus();
}

// plan is F.plan for a setup: an installer source, never an archive, its
// paths one folder less deep.
function plan() {
  const P = F.plan(S.picked, 'installer', limit());
  if (P.error) return P;
  if (P.source !== 'installer') return { ...P, error: ARCHIVE };
  const deep = P.files.find((f) => F.pathError(f.path, DEPTH) === 'deep');
  return deep ? { ...P, error: `${deep.path} is too many folders deep.` } : P;
}

// show draws the sheet from what is picked: the list and the installer
// that runs.
function show() {
  const P = plan();
  byId('apps-setup-pick-files').textContent = S.picked.length ? 'Add more files' : 'Choose files';
  const box = byId('apps-setup-picked');
  box.hidden = !S.picked.length;
  if (S.picked.length) {
    byId('apps-setup-picked-sum').replaceChildren(h('span', { text: `${plural(S.picked.length, 'file')} · ${bytes(P.total)}` }),
      h('button', { class: 'btn small ghost', type: 'button', onclick: clearFiles }, 'Clear', h('span', { class: 'sr-only', text: ' the files' })));
    const top = P.files.slice(0, 6);
    const items = top.map((f) => h('li', { class: 'apps-file' }, h('span', { class: 'apps-file-path', text: f.path }), h('span', { class: 'apps-file-size', text: bytes(f.size) })));
    if (S.picked.length > top.length) items.push(h('li', { class: 'apps-file apps-file-more', text: `and ${S.picked.length - top.length} more` }));
    byId('apps-setup-picked-list').replaceChildren(...items);
  }
  const sel = byId('apps-setup-installer');
  const many = P.installers.length > 1;
  byId('apps-setup-installer-field').hidden = !many;
  if (many && sel.dataset.list !== P.installers.join('\n')) {
    const was = sel.value;
    sel.dataset.list = P.installers.join('\n');
    sel.replaceChildren(...P.installers.map((p) => h('option', { value: p, text: p })));
    sel.value = P.installers.includes(was) ? was : P.installer;
  }
}

// place is the drive the app keeps its installers on.
const place = () => (S.doc.places || []).find((p) => p.disk === (S.x.files_disk || S.x.disk)) || null;

async function submit(e) {
  e.preventDefault();
  const go = byId('apps-setup-go');
  if (form().querySelector('[aria-busy="true"]')) return;
  const P = plan();
  const many = P.installers.length > 1;
  const inst = many ? byId('apps-setup-installer').value : P.installer;
  let bad = P.error;
  let at = 'apps-setup-files';
  if (!bad && !F.installerOK(inst)) {
    bad = F.INSTALLER_NAME;
    if (many) at = 'apps-setup-installer';
  }
  if (!bad && place()) bad = F.spaceError(place(), P.total);
  for (const id of ['apps-setup-files', 'apps-setup-installer']) fieldError(byId(id), id === at ? bad : '');
  byId('apps-setup-error').textContent = '';
  if (bad) {
    byId(at === 'apps-setup-files' ? 'apps-setup-pick-files' : at).focus();
    return;
  }
  markBusy(go, true);
  try {
    const app = await api('POST', `/apps/${enc(S.x.id)}/setup`, { files: P.files.map((f) => ({ path: f.path, size: f.size })), installer: inst });
    markBusy(go, false);
    const files = new Map(P.files.map((f) => [f.path, S.picked[f.i].file]));
    form().dataset.dirty = 'false';
    closeSheet(byId('apps-setup-sheet'));
    S.added(app, files);
  } catch (err) {
    markBusy(go, false);
    byId('apps-setup-error').textContent = await refused(err);
  }
}
