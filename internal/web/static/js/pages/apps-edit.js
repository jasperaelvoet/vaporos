// pages/apps-edit.js: System › Apps' program sheet, installer sheet and
// rename (docs/CONTRACTS.md "Apps", Scan and PUT /apps/{id}). The program is
// one of the last scan's candidates or a path typed in, which the box
// checks; its arguments are a line of words. Look again scans and lists
// what it found. The installer is one of the app's installers, the
// likeliest first; run again also puts the app back to install.

import { api, errorText } from '../core/api.js';
import { byId, h } from '../core/dom.js';
import { bindForm, busy, fieldError } from '../ui/form.js';
import { closeSheet, openSheet } from '../ui/sheet.js';
import * as W from '../apps-words.js';
import * as F from '../apps-files.js';

const TYPED = 'typed'; // the candidates' values are their indexes
let P = null; // {x, merge, argsTouched}
let R = null; // {x, merge}
let I = null; // {x, merge, again, done}
let pickForm = null;
let renameForm = null;
let instForm = null;
const enc = encodeURIComponent;

// --- the program

export function pick(x, { invoker, merge }) {
  P = { x, merge, argsTouched: false };
  const f = byId('apps-pick-form');
  pickForm = pickForm || wirePick(f);
  byId('apps-pick-title').textContent = `What ${x.name} starts`;
  options(x);
  byId('apps-args').value = W.formatArgs(x.args);
  byId('apps-typed').value = '';
  for (const id of ['apps-typed', 'apps-args']) fieldError(byId(id), '');
  byId('apps-pick-error').textContent = '';
  // Without a program yet, the likeliest is chosen and Save takes it as it is.
  f.dataset.saveWhenDirty = x.target ? 'true' : 'false';
  pickForm.setDirty(false);
  if (!x.target) byId('apps-pick-go').disabled = false;
  return openSheet(byId('apps-pick-sheet'), { invoker, initialFocus: byId('apps-progs').querySelector('input:checked') || byId('apps-progs').querySelector('input') });
}

// options lists the candidates, best first, and Another program; the one
// the tile starts now is chosen.
function options(x) {
  const cands = Array.isArray(x.candidates) ? x.candidates : [];
  const note = cands.length ? `VaporOS found ${cands.length === 1 ? 'one program' : `${cands.length} programs`} in ${x.name}. The first is the likeliest.` : `VaporOS found no program in ${x.name}. Look again, or type where it is.`;
  byId('apps-pick-note').textContent = note;
  const known = cands.some((c) => c.target === x.target);
  const row = (value, name, sub, checked) => h('label', { class: 'apps-option' },
    h('input', { class: 'apps-radio', type: 'radio', name: 'prog', value, checked }),
    h('span', { class: 'apps-dot', 'aria-hidden': 'true' }),
    h('span', { class: 'apps-option-text' }, h('span', { class: 'apps-option-name', text: name }), sub && h('span', { class: 'apps-option-sub' }, sub[0], ' · ', h('span', { class: 'mono', text: sub[1] }))));
  const rows = cands.map((c, i) => row(String(i), c.label || W.base(c.target), [W.FROM[c.from] || c.from, c.target], c.target === x.target || (!x.target && i === 0)));
  rows.push(row(TYPED, 'Another program', '', !cands.length || (!!x.target && !known)));
  byId('apps-progs').replaceChildren(...rows);
  if (x.target && !known) byId('apps-typed').value = x.target;
  typedShown();
}

const chosen = () => (byId('apps-pick-form').elements.prog || {}).value;

function typedShown() {
  byId('apps-typed-field').hidden = chosen() !== TYPED;
}

function wirePick(f) {
  f.addEventListener('change', (e) => {
    if (e.target.name !== 'prog') return;
    typedShown();
    // A shortcut's own arguments come with it, unless some were typed.
    const c = (P.x.candidates || [])[Number(e.target.value)];
    if (c && !P.argsTouched) byId('apps-args').value = W.formatArgs(c.args);
  });
  byId('apps-args').addEventListener('input', () => {
    P.argsTouched = true;
  });
  byId('apps-rescan').addEventListener('click', (e) => busy(e.currentTarget, async () => {
    byId('apps-pick-error').textContent = '';
    const x = await api('POST', `/apps/${enc(P.x.id)}/scan`, {});
    P.x = x;
    P.merge(x);
    options(x);
  }, async (err) => {
    byId('apps-pick-error').textContent = await errorText(err);
  }));
  return bindForm(f, {
    saved: '',
    validate: () => {
      const errs = {};
      const a = F.parseArgs(byId('apps-args').value);
      if (F.argsError(a)) errs['apps-args'] = F.argsError(a);
      if (chosen() === TYPED) {
        const t = byId('apps-typed').value.trim();
        if (!t) errs['apps-typed'] = 'Type where the program is in its folder.';
        else if (!/\.exe$/i.test(t) || !/^(pfx\/drive_c|files)\//.test(t) || F.pathError(t, F.LIMITS.target)) errs['apps-typed'] = 'Use an .exe under pfx/drive_c/ or files/, with / between folders.';
        else if (/^pfx\/drive_c\/windows\//i.test(t)) errs['apps-typed'] = F.WINE_PART;
      }
      return errs;
    },
    fieldFor: (err) => (err && err.status === 400 ? (/^arguments:/i.test(err.message) ? 'apps-args' : chosen() === TYPED ? 'apps-typed' : '') : ''),
    submit: async () => {
      const body = { args: F.parseArgs(byId('apps-args').value) };
      if (chosen() === TYPED) {
        body.target = byId('apps-typed').value.trim();
      } else {
        const c = (P.x.candidates || [])[Number(chosen())];
        if (c) {
          body.target = c.target;
          body.workdir = c.workdir;
        }
      }
      const x = await api('PUT', `/apps/${enc(P.x.id)}`, body);
      P.merge(x);
      closeSheet(byId('apps-pick-sheet'));
    },
  });
}

// --- rename

export function rename(x, { invoker, merge }) {
  R = { x, merge };
  const f = byId('apps-rename-form');
  renameForm = renameForm || bindForm(f, {
    saved: '',
    validate: () => {
      const e = F.nameError(byId('apps-rename-name').value);
      return e ? { 'apps-rename-name': e } : {};
    },
    fieldFor: (err) => (err && err.status === 400 ? 'apps-rename-name' : ''),
    submit: async () => {
      const name = byId('apps-rename-name').value.trim();
      if (name !== R.x.name) R.merge(await api('PUT', `/apps/${enc(R.x.id)}`, { name }));
      closeSheet(byId('apps-rename-sheet'));
    },
  });
  byId('apps-rename-title').textContent = `Rename ${x.name}`;
  byId('apps-rename-name').value = x.name;
  fieldError(byId('apps-rename-name'), '');
  byId('apps-rename-error').textContent = '';
  renameForm.setDirty(false);
  return openSheet(byId('apps-rename-sheet'), { invoker, initialFocus: byId('apps-rename-name') });
}

// --- the installer

export function installer(x, { invoker, merge, again = false, done = () => {} }) {
  I = { x, merge, again, done };
  const f = byId('apps-inst-form');
  instForm = instForm || bindForm(f, {
    saved: '',
    fieldFor: (err) => (err && err.status === 400 ? 'apps-inst' : ''),
    submit: async () => {
      const body = {};
      const v = byId('apps-inst').value;
      if (v !== I.x.installer) body.installer = v;
      if (I.again) body.phase = 'install';
      if (Object.keys(body).length) I.merge(await api('PUT', `/apps/${enc(I.x.id)}`, body));
      closeSheet(byId('apps-inst-sheet'));
      if (I.again) I.done();
    },
  });
  byId('apps-inst-title').textContent = again ? `Run the installer of ${x.name} again` : `Installer of ${x.name}`;
  byId('apps-inst-go').textContent = again ? 'Run again' : 'Save';
  const sel = byId('apps-inst');
  sel.replaceChildren(...(x.installers || []).map((p) => h('option', { value: p, text: p })));
  sel.value = x.installer;
  fieldError(sel, '');
  byId('apps-inst-form-error').textContent = '';
  // Run again needs no change; a change of installer does.
  f.dataset.saveWhenDirty = again ? 'false' : 'true';
  instForm.setDirty(false);
  if (again) byId('apps-inst-go').disabled = false;
  return openSheet(byId('apps-inst-sheet'), { invoker, initialFocus: sel });
}
