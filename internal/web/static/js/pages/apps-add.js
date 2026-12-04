// pages/apps-add.js: System › Apps' add sheet (docs/CONTRACTS.md "Apps",
// Adding and Files): what it is, its files (chosen, or dropped as files or
// a folder), its name and its drive. It sends POST /apps and hands the new
// app and its File objects to the page, which uploads them.

import { api, errorText } from '../core/api.js';
import { byId, h } from '../core/dom.js';
import { bytes, plural } from '../fmt.js';
import { fieldError, markBusy } from '../ui/form.js';
import { closeSheet, openSheet } from '../ui/sheet.js';
import * as W from '../apps-words.js';

let S = null; // {doc, picked: [{file, path, size}], named, placed, added}
let wired = false;
const HINT = {
  installer: 'Choose the setup file and every part beside it, like setup-1.bin.',
  portable: "Choose the game's .exe, its zip, or the folder it's in.",
};

const form = () => byId('apps-add-form');
const kind = () => (form().elements.kind.value === 'portable' ? 'portable' : 'installer');
const limit = () => (S.doc.limits && S.doc.limits.files) || W.LIMITS.files;
const relPath = (f) => f.webkitRelativePath || f.name;
const dirty = () => (form().dataset.dirty = 'true');

// add opens the sheet; dropped are FileSystemEntry objects from a drop on
// the page, droppedFiles its plain files where the browser gave no entries.
// added(app, Map path → File) runs once the box made the app.
export function add(doc, { invoker, dropped = null, droppedFiles = null, added }) {
  S = { doc, picked: [], named: false, placed: false, added };
  if (!wired) wire();
  form().reset();
  form().dataset.dirty = 'false';
  for (const id of ['apps-name', 'apps-disk', 'apps-installer', 'apps-files']) fieldError(byId(id), '');
  byId('apps-add-error').textContent = '';
  markBusy(byId('apps-add-go'), false);
  places(0);
  show();
  const shown = openSheet(byId('apps-add-sheet'), { invoker, initialFocus: form().querySelector('.apps-radio:checked') });
  if (dropped && dropped.length) fromEntries(dropped).then((files) => take(files, true));
  else if (droppedFiles && droppedFiles.length) take(droppedFiles.map((file) => ({ file, path: file.name, size: file.size })), true);
  return shown;
}

function wire() {
  wired = true;
  const f = form();
  f.addEventListener('change', (e) => {
    if (e.target.name === 'kind') {
      byId('apps-installer').value = '';
      show();
    }
  });
  byId('apps-name').addEventListener('input', () => {
    S.named = true;
    dirty();
    fieldError(byId('apps-name'), '');
  });
  byId('apps-disk').addEventListener('change', () => {
    S.placed = true;
    fieldError(byId('apps-disk'), '');
  });
  byId('apps-installer').addEventListener('change', () => {
    fieldError(byId('apps-installer'), '');
    show();
  });
  byId('apps-pick-files').addEventListener('click', () => pick('apps-files'));
  byId('apps-pick-dir').addEventListener('click', () => pick('apps-dir'));
  for (const id of ['apps-files', 'apps-dir']) {
    byId(id).addEventListener('change', (e) => take(Array.from(e.currentTarget.files || []).map((file) => ({ file, path: relPath(file), size: file.size }))));
  }
  const zone = byId('apps-drop');
  zone.addEventListener('dragover', (e) => {
    e.preventDefault();
    zone.dataset.over = 'true';
  });
  zone.addEventListener('dragleave', (e) => {
    if (!zone.contains(e.relatedTarget)) delete zone.dataset.over;
  });
  zone.addEventListener('drop', (e) => {
    e.preventDefault();
    delete zone.dataset.over;
    const entries = Array.from((e.dataTransfer && e.dataTransfer.items) || []).filter((i) => i.kind === 'file').map((i) => (i.webkitGetAsEntry ? i.webkitGetAsEntry() : null)).filter(Boolean);
    if (entries.length) fromEntries(entries).then((files) => take(files, true));
    else take(Array.from((e.dataTransfer && e.dataTransfer.files) || []).map((file) => ({ file, path: file.name, size: file.size })), true);
  });
  f.addEventListener('submit', submit);
  // The folder picker is there only where the browser has one.
  byId('apps-pick-dir').dataset.can = 'webkitdirectory' in byId('apps-dir') ? '1' : '';
}

function pick(id) {
  const input = byId(id);
  input.value = '';
  input.click();
}

// fromEntries walks dropped files and folders, leaving out what starts with
// a dot, and stops one past the limit: that is enough for plan to refuse
// it, and a huge folder isn't walked to the end.
async function fromEntries(entries) {
  const out = [];
  const max = limit() + 1;
  const walk = async (e) => {
    if (!e || out.length >= max || e.name.startsWith('.')) return;
    if (e.isFile) {
      const file = await new Promise((ok, no) => e.file(ok, no));
      out.push({ file, path: e.fullPath.replace(/^\/+/, ''), size: file.size });
    } else if (e.isDirectory) {
      const r = e.createReader();
      for (let batch = await read(r); batch.length && out.length < max; batch = await read(r)) {
        for (const c of batch) await walk(c);
      }
    }
  };
  const read = (r) => new Promise((ok, no) => r.readEntries(ok, no));
  try {
    for (const e of entries) await walk(e);
  } catch {
    fieldError(byId('apps-files'), "The browser couldn't read those files. Choose them with the buttons instead.");
  }
  return out;
}

// take adds picked files (a path once), leaving out hidden ones. A drop
// that is clearly the other kind switches it: a zip or a folder without an
// installer is ready to run, an .msi is an installer.
function take(files, dropped = false) {
  if (!S || !files.length) return;
  const have = new Map(S.picked.map((f) => [f.path, f]));
  for (const f of files) if (!W.hidden(f.path)) have.set(f.path, f);
  S.picked = [...have.values()];
  if (dropped) {
    const k = kind();
    const other = k === 'installer' ? 'portable' : 'installer';
    const msi = S.picked.some((f) => /\.msi$/i.test(f.path));
    if ((W.plan(S.picked, k).error && !W.plan(S.picked, other).error && !(other === 'portable' && msi)) || (k === 'portable' && msi)) {
      form().elements.kind.value = other;
    }
  }
  dirty();
  fieldError(byId('apps-files'), '');
  show();
}

function clearFiles() {
  S.picked = [];
  if (!S.named) byId('apps-name').value = '';
  show();
  byId('apps-pick-files').focus();
}

// show draws the sheet from what is picked: the list, the installer to
// run, a first guess at the name and the drive with room for it.
function show() {
  const k = kind();
  const P = W.plan(S.picked, k, limit());
  byId('apps-drop-hint').textContent = HINT[k];
  byId('apps-pick-dir').hidden = k !== 'portable' || !byId('apps-pick-dir').dataset.can;
  byId('apps-pick-files').textContent = S.picked.length ? 'Add more files' : k === 'installer' ? 'Choose files' : 'Choose a file';
  const box = byId('apps-picked');
  box.hidden = !S.picked.length;
  if (S.picked.length) {
    const sum = byId('apps-picked-sum');
    sum.replaceChildren(h('span', { text: `${plural(S.picked.length, 'file')} · ${bytes(P.total)}` }),
      h('button', { class: 'btn small ghost', type: 'button', onclick: clearFiles }, 'Clear', h('span', { class: 'sr-only', text: ' the files' })));
    const top = S.picked.slice(0, 6);
    const items = top.map((f) => h('li', { class: 'apps-file' }, h('span', { class: 'apps-file-path', text: f.path }), h('span', { class: 'apps-file-size', text: bytes(f.size) })));
    if (S.picked.length > top.length) items.push(h('li', { class: 'apps-file apps-file-more', text: `and ${S.picked.length - top.length} more` }));
    byId('apps-picked-list').replaceChildren(...items);
  }
  const sel = byId('apps-installer');
  const many = P.installers.length > 1;
  byId('apps-installer-field').hidden = !many;
  if (many && sel.dataset.list !== P.installers.join('\n')) {
    const was = sel.value;
    sel.dataset.list = P.installers.join('\n');
    sel.replaceChildren(...P.installers.map((p) => h('option', { value: p, text: p })));
    sel.value = P.installers.includes(was) ? was : P.installer;
  }
  const inst = many ? sel.value : P.installer;
  if (!S.named) byId('apps-name').value = S.picked.length ? W.prettyName(guess(P, inst)) : '';
  places(P.total);
}

// guess is what names the app: the installer, the folder or the one file.
function guess(P, inst) {
  if (P.source === 'installer') return inst;
  const tops = new Set(S.picked.map((f) => f.path.split('/')[0]));
  return tops.size === 1 ? [...tops][0] : S.picked[0].path;
}

function places(need) {
  const sel = byId('apps-disk');
  const list = S.doc.places || [];
  const sig = JSON.stringify(list.map((p) => [p.disk, p.ok, p.free, p.reason, p.label]));
  if (sel.dataset.sig !== sig) {
    sel.dataset.sig = sig;
    sel.replaceChildren(...list.map((p) => h('option', { value: p.disk, text: W.placeText(p), disabled: !p.ok })));
    S.placed = S.placed && list.some((p) => p.ok && p.disk === sel.value);
  }
  if (!S.placed) {
    const p = W.pickPlace(list, need);
    sel.value = p ? p.disk : '';
  }
}

const place = () => (S.doc.places || []).find((p) => p.disk === byId('apps-disk').value) || null;

async function submit(e) {
  e.preventDefault();
  const go = byId('apps-add-go');
  if (go.getAttribute('aria-busy') === 'true') return;
  const k = kind();
  const P = W.plan(S.picked, k, limit());
  const many = P.installers.length > 1;
  const inst = many ? byId('apps-installer').value : P.installer;
  const name = byId('apps-name').value.trim();
  const errs = [];
  if (P.error) errs.push(['apps-files', P.error, 'apps-pick-files']);
  else if (P.source === 'installer' && !W.installerOK(inst)) errs.push(many ? ['apps-installer', W.INSTALLER_NAME] : ['apps-files', W.INSTALLER_NAME, 'apps-pick-files']);
  if (W.nameError(name)) errs.push(['apps-name', W.nameError(name)]);
  if (!P.error && W.spaceError(place(), P.total)) errs.push(['apps-disk', W.spaceError(place(), P.total)]);
  for (const id of ['apps-files', 'apps-installer', 'apps-name', 'apps-disk']) fieldError(byId(id), (errs.find((x) => x[0] === id) || [])[1] || '');
  byId('apps-add-error').textContent = '';
  if (errs.length) {
    byId(errs[0][2] || errs[0][0]).focus();
    return;
  }
  const body = { name, source: P.source, disk: byId('apps-disk').value, files: S.picked.map((f) => ({ path: f.path, size: f.size })) };
  if (P.source === 'installer') body.installer = inst;
  markBusy(go, true);
  try {
    const app = await api('POST', '/apps', body);
    markBusy(go, false);
    const files = new Map(S.picked.map((f) => [f.path, f.file]));
    form().dataset.dirty = 'false';
    closeSheet(byId('apps-add-sheet'));
    S.added(app, files);
  } catch (err) {
    markBusy(go, false);
    const b = err && err.body;
    if (err && err.status === 507 && b) {
      fieldError(byId('apps-disk'), W.spaceError({ ...(place() || { ok: true }), free: b.free }, b.need) || (await errorText(err)));
      byId('apps-disk').focus();
    } else if (err && err.status === 409 && b && b.reason === 'drive') {
      fieldError(byId('apps-disk'), await errorText(err));
      byId('apps-disk').focus();
    } else {
      byId('apps-add-error').textContent = await errorText(err);
    }
  }
}
