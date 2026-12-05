// pages/apps-add.js: System › Apps' add sheet (docs/CONTRACTS.md "Apps",
// Adding and Files): what it is, its files (chosen, or dropped as files or
// a folder), its name and its drive (an installer's files may be kept on
// another one). It sends POST /apps and hands the new app and its File
// objects to the page, which uploads them.

import { api, errorText } from '../core/api.js';
import { byId, h } from '../core/dom.js';
import { bytes, plural } from '../fmt.js';
import { fieldError, markBusy } from '../ui/form.js';
import { closeSheet, openSheet } from '../ui/sheet.js';
import * as W from '../apps-words.js';
import * as F from '../apps-files.js';

let S = null; // {doc, picked: [{file, path, size}], flat, named, placed, added}
let wired = false;
const HINT = {
  installer: 'Choose the setup file and every part beside it, like setup-1.bin, its folder, or an archive (.zip, .7z, .rar, .iso) with it inside.',
  portable: "Choose the game's .exe, its archive (.zip, .7z, .rar, .iso), or the folder it's in.",
};
// KIND_HINT: a lone archive may be either kind, so the sheet says which is which.
const KIND_HINT = {
  installer: 'The installer is inside the archive. If the game in it is ready to run, choose Ready to run.',
  portable: 'The game is inside the archive, ready to run. If it holds an installer, choose An installer.',
};
const DISK_HINT = {
  installer: 'The game, its saves and its Windows folder go here. Installing needs room here too.',
  portable: 'Its files, its saves and its Windows folder go here.',
};
const SAME = ''; // "Keep the installer on": the drive it installs to

const form = () => byId('apps-add-form');
const kind = () => (form().elements.kind.value === 'portable' ? 'portable' : 'installer');
const limit = () => (S.doc.limits && S.doc.limits.files) || F.LIMITS.files;
const relPath = (f) => f.webkitRelativePath || f.name;
const dirty = () => (form().dataset.dirty = 'true');

// add opens the sheet; dropped are FileSystemEntry objects from a drop on
// the page, droppedFiles its plain files where the browser gave no entries.
// added(app, Map path → File) runs once the box made the app.
export function add(doc, { invoker, dropped = null, droppedFiles = null, added }) {
  S = { doc, picked: [], flat: false, named: false, placed: false, added };
  if (!wired) wire();
  form().reset();
  form().dataset.dirty = 'false';
  const sel = byId('apps-installer');
  delete sel.dataset.list; // none from an earlier sheet
  sel.replaceChildren();
  for (const id of ['apps-name', 'apps-disk', 'apps-files-disk', 'apps-installer', 'apps-files']) fieldError(byId(id), '');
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
      delete byId('apps-installer').dataset.list; // show() builds it afresh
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
  byId('apps-files-disk').addEventListener('change', () => fieldError(byId('apps-files-disk'), ''));
  byId('apps-installer').addEventListener('change', () => {
    fieldError(byId('apps-installer'), '');
    show();
  });
  byId('apps-pick-files').addEventListener('click', () => pick('apps-files'));
  byId('apps-pick-dir').addEventListener('click', () => pick('apps-dir'));
  for (const id of ['apps-files', 'apps-dir']) {
    byId(id).addEventListener('change', (e) => {
      const files = Array.from(e.currentTarget.files || []);
      // A folder picked without its paths (Safari on iOS before 18.4) is
      // its files alone: their subfolders are missing.
      if (id === 'apps-dir' && files.length && files.every((f) => !f.webkitRelativePath)) S.flat = true;
      take(files.map((file) => ({ file, path: relPath(file), size: file.size })));
    });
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

// walkEntries walks dropped files and folders (FileSystemEntry objects),
// leaving out what starts with a dot, and stops at max files: one past a
// limit is enough for plan to refuse it, and a huge folder isn't walked
// to the end. failed: the browser couldn't read them all.
export async function walkEntries(entries, max) {
  const files = [];
  const walk = async (e) => {
    if (!e || files.length >= max || e.name.startsWith('.')) return;
    if (e.isFile) {
      const file = await new Promise((ok, no) => e.file(ok, no));
      files.push({ file, path: e.fullPath.replace(/^\/+/, ''), size: file.size });
    } else if (e.isDirectory) {
      const r = e.createReader();
      for (let batch = await read(r); batch.length && files.length < max; batch = await read(r)) {
        for (const c of batch) await walk(c);
      }
    }
  };
  const read = (r) => new Promise((ok, no) => r.readEntries(ok, no));
  try {
    for (const e of entries) await walk(e);
  } catch {
    return { files, failed: true };
  }
  return { files, failed: false };
}

export const UNREADABLE = "The browser couldn't read those files. Choose them with the buttons instead.";

async function fromEntries(entries) {
  const r = await walkEntries(entries, limit() + 1);
  if (r.failed) fieldError(byId('apps-files'), UNREADABLE);
  return r.files;
}

// take adds picked files (a path once), leaving out hidden ones. A drop
// that is clearly the other kind switches it: a zip or a folder without an
// installer is ready to run, an .msi is an installer.
function take(files, dropped = false) {
  if (!S || !files.length) return;
  const have = new Map(S.picked.map((f) => [f.path, f]));
  for (const f of files) if (!F.hidden(f.path)) have.set(f.path, f);
  S.picked = [...have.values()];
  if (dropped) {
    const k = kind();
    const other = k === 'installer' ? 'portable' : 'installer';
    const msi = S.picked.some((f) => /\.msi$/i.test(f.path));
    if ((F.plan(S.picked, k).error && !F.plan(S.picked, other).error && !(other === 'portable' && msi)) || (k === 'portable' && msi)) {
      form().elements.kind.value = other;
    }
  }
  dirty();
  fieldError(byId('apps-files'), '');
  show();
}

function clearFiles() {
  S.picked = [];
  S.flat = false;
  if (!S.named) byId('apps-name').value = '';
  show();
  byId('apps-pick-files').focus();
}

// show draws the sheet from what is picked: the list, the installer to
// run, a first guess at the name and the drive with room for it.
function show() {
  const k = kind();
  const P = F.plan(S.picked, k, limit());
  byId('apps-drop-hint').textContent = HINT[k];
  byId('apps-pick-dir').hidden = !byId('apps-pick-dir').dataset.can;
  const lone = P.source === 'archive' || P.source === 'installer-archive';
  const kh = byId('apps-kind-hint');
  kh.textContent = lone ? KIND_HINT[k] : '';
  kh.hidden = !lone;
  const note = [lone ? F.ARCHIVE_HINT : '', S.flat && k === 'installer' ? F.FLAT : ''].filter(Boolean).join(' ');
  byId('apps-picked-note').textContent = note;
  byId('apps-picked-note').hidden = !note;
  byId('apps-pick-files').textContent = S.picked.length ? 'Add more files' : k === 'installer' ? 'Choose files' : 'Choose a file';
  const box = byId('apps-picked');
  box.hidden = !S.picked.length;
  if (S.picked.length) {
    const sum = byId('apps-picked-sum');
    sum.replaceChildren(h('span', { text: `${plural(S.picked.length, 'file')} · ${bytes(P.total)}` }),
      h('button', { class: 'btn small ghost', type: 'button', onclick: clearFiles }, 'Clear', h('span', { class: 'sr-only', text: ' the files' })));
    const top = P.files.slice(0, 6);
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
  if (many && !P.installers.includes(sel.value)) sel.value = P.installer;
  const inst = many ? sel.value : P.installer;
  if (!S.named) byId('apps-name').value = S.picked.length ? F.prettyName(guess(P, inst)) : '';
  byId('apps-disk-label').textContent = k === 'installer' ? 'Install to' : 'Drive';
  byId('apps-disk-hint').textContent = DISK_HINT[k];
  byId('apps-files-disk-field').hidden = k !== 'installer';
  places(need(P));
}

// need is the room its files take where they are kept: an archive's twice,
// for what is in it.
const need = (P) => (W.unpacks(P.source) ? 2 * P.total : P.total);

// guess is what names the app: the installer's folder or the installer,
// the folder or the one file.
function guess(P, inst) {
  if (P.strip) return P.strip;
  if (P.source === 'installer') return inst;
  const tops = new Set(P.files.map((f) => f.path.split('/')[0]));
  return tops.size === 1 ? [...tops][0] : P.files[0].path;
}

function places(n) {
  const sel = byId('apps-disk');
  const fsel = byId('apps-files-disk');
  const list = S.doc.places || [];
  const sig = JSON.stringify(list.map((p) => [p.disk, p.ok, p.free, p.reason, p.label]));
  if (sel.dataset.sig !== sig) {
    sel.dataset.sig = sig;
    const was = fsel.value;
    const opts = () => list.map((p) => h('option', { value: p.disk, text: F.placeText(p), disabled: !p.ok }));
    sel.replaceChildren(...opts());
    fsel.replaceChildren(h('option', { value: SAME, text: 'Same drive' }), ...opts());
    fsel.value = list.some((p) => p.ok && p.disk === was) ? was : SAME;
    S.placed = S.placed && list.some((p) => p.ok && p.disk === sel.value);
  }
  if (!S.placed) {
    const p = F.pickPlace(list, n);
    sel.value = p ? p.disk : '';
  }
}

const placeOf = (disk) => (S.doc.places || []).find((p) => p.disk === disk) || null;
const place = () => placeOf(byId('apps-disk').value);
// filesDisk is where its files are kept: '' for the drive it installs to.
const filesDisk = () => (kind() === 'installer' && byId('apps-files-disk').value !== byId('apps-disk').value ? byId('apps-files-disk').value : SAME);

async function submit(e) {
  e.preventDefault();
  const go = byId('apps-add-go');
  if (go.getAttribute('aria-busy') === 'true') return;
  const k = kind();
  const P = F.plan(S.picked, k, limit());
  const many = P.installers.length > 1;
  const inst = many ? byId('apps-installer').value : P.installer;
  const name = byId('apps-name').value.trim();
  const errs = [];
  if (P.error) errs.push(['apps-files', P.error, 'apps-pick-files']);
  else if (P.source === 'installer' && !F.installerOK(inst)) errs.push(many ? ['apps-installer', F.INSTALLER_NAME] : ['apps-files', F.INSTALLER_NAME, 'apps-pick-files']);
  if (F.nameError(name)) errs.push(['apps-name', F.nameError(name)]);
  const fd = filesDisk();
  // Its files need the room; the drive it installs to only has to take apps.
  if (!P.error && fd) {
    if (F.spaceError(place(), 0)) errs.push(['apps-disk', F.spaceError(place(), 0)]);
    if (F.spaceError(placeOf(fd), need(P))) errs.push(['apps-files-disk', F.spaceError(placeOf(fd), need(P))]);
  } else if (!P.error && F.spaceError(place(), need(P))) {
    errs.push(['apps-disk', F.spaceError(place(), need(P))]);
  }
  for (const id of ['apps-files', 'apps-installer', 'apps-name', 'apps-disk', 'apps-files-disk']) fieldError(byId(id), (errs.find((x) => x[0] === id) || [])[1] || '');
  byId('apps-add-error').textContent = '';
  if (errs.length) {
    byId(errs[0][2] || errs[0][0]).focus();
    return;
  }
  const body = { name, source: P.source, disk: byId('apps-disk').value };
  if (fd) body.files_disk = fd;
  body.files = P.files.map((f) => ({ path: f.path, size: f.size }));
  if (P.source === 'installer') body.installer = inst;
  markBusy(go, true);
  try {
    const app = await api('POST', '/apps', body);
    markBusy(go, false);
    const files = new Map(P.files.map((f) => [f.path, S.picked[f.i].file]));
    form().dataset.dirty = 'false';
    closeSheet(byId('apps-add-sheet'));
    S.added(app, files);
  } catch (err) {
    markBusy(go, false);
    const b = err && err.body;
    // The refusal names the drive it is about.
    const sel = byId(b && fd && b.disk === fd ? 'apps-files-disk' : 'apps-disk');
    if (err && err.status === 507 && b) {
      fieldError(sel, F.spaceError({ ...(placeOf(b.disk || sel.value) || { ok: true }), free: b.free }, b.need) || (await errorText(err)));
      sel.focus();
    } else if (err && err.status === 409 && b && b.reason === 'drive') {
      fieldError(sel, await errorText(err));
      sel.focus();
    } else {
      byId('apps-add-error').textContent = await errorText(err);
    }
  }
}
