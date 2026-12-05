// pages/apps-upload.js: System › Apps' uploads (docs/CONTRACTS.md "Apps",
// Adding and Adding a setup), loaded when one starts: 16 MiB slices PUT at
// the offset the box has, the finish once every file is there, the files
// chosen again after a drop or a reload, Cancel setup and a ready-made
// setup's Try again. The page
// (apps.js) keeps the uploads themselves and paints them; c is its side.

import { api, errorText } from '../core/api.js';
import { announce } from '../core/announce.js';
import { sleep } from '../core/dom.js';
import { busy } from '../ui/form.js';
import { notify } from '../ui/shell.js';
import * as W from '../apps-words.js';

const enc = encodeURIComponent;
const relPath = (f) => f.webkitRelativePath || f.name;

// readable says the browser can still read file at off.
async function readable(file, off) {
  try {
    await file.slice(off, Math.min(off + 1, file.size)).arrayBuffer();
    return true;
  } catch {
    return false;
  }
}

export function uploads(c) {
  const finishing = new Set();

  async function send(id) {
    const up = c.ups.get(id);
    if (!up || up.active) return;
    const chunk = c.limits().chunk || 16 << 20;
    up.active = true;
    up.error = '';
    up.ctrl = new AbortController();
    const signal = up.ctrl.signal;
    c.paint(id);
    try {
      // The upload this tab holds the files of; one that ended meanwhile ends this.
      const now = () => {
        const x = c.find(id);
        return x && c.what(x) === up.what ? W.upload(x) : null;
      };
      let U = now();
      const url = `/apps/${enc(id)}${U && U.setup ? '/setup' : ''}/files`;
      for (let n = 0; U && n < U.files.length; n++) {
        const file = up.files.get(n);
        const size = U.files[n].size;
        let off = Math.max(U.files[n].received, up.got.get(n) || 0);
        for (let tries = 0; file && off < size;) {
          const t = performance.now();
          let r;
          try {
            r = await api('PUT', `${url}/${n}?offset=${off}`, file.slice(off, Math.min(off + chunk, size)), { signal });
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
          c.paint(id);
        }
        U = now();
      }
    } catch (err) {
      if (!signal.aborted) up.error = await errorText(err);
      if (err && err.status === 410) c.ups.delete(id);
    } finally {
      up.active = false;
      up.rate = 0;
      up.ctrl = null;
      c.paint(id);
    }
    const x = c.find(id);
    if (x && !up.error && c.what(x) === up.what && W.upload(x) && c.complete(c.local(x))) finish(id);
  }

  // finish asks the box to set the app up, or to add the setup. Another
  // change of the app (busy), a dropped Wi-Fi or a restarting vosd is asked
  // again after a wait; any other failure forgets the mark, so the next
  // apps.state tries again.
  async function finish(id) {
    const x0 = c.find(id);
    const U0 = x0 && W.upload(x0);
    if (!U0 || finishing.has(id)) return;
    finishing.add(id);
    c.finished.set(id, c.mark(c.local(x0)));
    const of = c.what(x0);
    try {
      for (let tries = 0; ;) {
        try {
          c.merge(await api('POST', `/apps/${enc(id)}${U0.setup ? '/setup' : ''}/finish`, {}));
          c.ups.delete(id);
          if (U0.setup) notify(`${U0.name} is added. It runs the next time you start ${x0.name} in Steam.`, { kind: 'ok' });
          return;
        } catch (err) {
          const why = err && err.body && err.body.reason;
          // incomplete: the box counts otherwise; the card asks for the files.
          if (err && err.status === 409 && why === 'incomplete') return;
          if ((why === 'busy' || [0, 502, 503].includes(err && err.status)) && tries < 7) {
            await sleep(1000 * 2 ** tries++);
            const x = c.find(id);
            if (!x || c.what(x) !== of) return;
            continue;
          }
          c.finished.delete(id);
          c.fail(err);
          return;
        }
      }
    } finally {
      finishing.delete(id);
    }
  }

  // began starts the upload of an app the add sheet made, or of a setup
  // the setup sheet made; byPath is keyed by the paths as they were chosen.
  function began(x, byPath) {
    c.merge(x);
    const U = W.upload(x);
    if (!U) return;
    const files = new Map();
    U.files.forEach((f, n) => {
      const file = byPath.get(f.path);
      if (file) files.set(n, file);
    });
    c.ups.set(x.id, c.fresh(x, files));
    send(x.id);
    announce(`${U.setup ? `${U.name} is uploading for ${x.name}` : `${x.name} is uploading`}. Keep this page open until it's done.`);
  }

  // repicked takes the files chosen again and keeps those that match by
  // path and size: the path as picked, then less its top folder (an
  // installer's, left out when it was added), then by name and size.
  function repicked(id, picked) {
    const x = c.find(id);
    const U = x && W.upload(x);
    if (!U || !picked.length) return;
    const files = new Map();
    const used = new Set();
    U.files.forEach((f, n) => {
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
      notify(`Those aren't the files of ${U.setup ? `${x.name}'s setup` : x.name}. Choose the ones you added it with.`, { kind: 'error' });
      return;
    }
    const up = c.mine(x) || c.fresh(x);
    up.files = new Map([...(up.files || []), ...files]);
    c.ups.set(x.id, up);
    send(x.id);
  }

  // cancel is Cancel setup: what the box received of it is deleted.
  async function cancel(id, btn) {
    const x = c.find(id);
    const ad = x && W.adding(x, c.doc());
    if (!ad || !(await c.confirm('app-setup-cancel', { name: x.name, label: ad.name }))) return;
    await busy(btn, async () => {
      const up = c.ups.get(id);
      if (up && up.ctrl) up.ctrl.abort();
      const y = await api('DELETE', `/apps/${enc(id)}/setup`);
      c.ups.delete(id);
      c.merge(y);
      c.paint(id);
      notify(`${ad.name} isn't added to ${x.name}.`, { kind: 'ok' });
    }, c.fail);
  }

  // retry downloads a ready-made setup again, from what the box has of it.
  const retry = (id, btn) => busy(btn, async () => {
    c.merge(await api('POST', `/apps/${enc(id)}/setup/fetch`, {}));
    c.paint(id);
  }, c.fail);

  return { send, finish, began, repicked, cancel, retry };
}
