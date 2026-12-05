// apps-files.js: the rules System › Apps' add and edit sheets check before
// they send (docs/CONTRACTS.md "Apps": names, files, the installer, archives,
// arguments, places): what was picked becomes POST /apps. Pure, so jstest
// runs it; loaded with the sheets, not with the page.

import { bytes } from './fmt.js';
import { base, MULTI_PART } from './apps-words.js';

const list = (v) => (Array.isArray(v) ? v : []);
const ext = (p) => (/\.([^./]+)$/.exec(String(p)) || [])[1]?.toLowerCase() || '';
const size = (s) => new TextEncoder().encode(String(s)).length;
const CONTROL = /\p{Cc}|\p{Cs}/u;

export const LIMITS = { name: 60, nameBytes: 128, files: 4096, total: 2 ** 40, depth: 16, target: 40, args: 16, argBytes: 256 };

export const isArchive = (p) => /\.(zip|7z|rar|iso)$/i.test(String(p));
const PARTS = [/\.part0*([2-9]|[1-9]\d+)\.rar$/i, /\.r\d\d$/i, /\.\d{3}$/i, /\.z\d\d$/i];
// isPart: the second or a later part of an archive in several files.
export const isPart = (p) => PARTS.some((re) => re.test(String(p)));
export const ARCHIVE_HINT = "Unpacking needs room for the archive and what's in it. Games on several discs, and games that check for their disc, don't work.";
export const FLAT = "Its subfolders weren't included. Add the folder from a computer.";
// FROM is where a scan found a program.
export const FROM = { 'start-menu': 'Start menu', desktop: 'Desktop', files: 'Its files', 'program-files': 'Program Files', 'drive-c': 'Drive C', typed: 'Typed in' };

// ---- rules the box checks too (Apps, Record and Files)

export function nameError(s) {
  const t = String(s ?? '').trim();
  if (!t) return 'Give it a name.';
  if (CONTROL.test(t)) return "A name can't have control characters.";
  if ([...t].length > LIMITS.name || size(t) > LIMITS.nameBytes) return `Use at most ${LIMITS.name} characters.`;
  return '';
}

const WINBAD = /[\\:*?"<>|]/;

// pathError: '' for a path the box takes, 'deep' or 'name' otherwise.
export function pathError(p, depth = LIMITS.depth) {
  const s = String(p || '');
  const parts = s.split('/');
  if (!s || size(s) > 4096 || parts.length > depth) return 'deep';
  for (const c of parts) {
    if (!c || c === '.' || c === '..' || c.startsWith('.') || /[ .]$/.test(c) || WINBAD.test(c) || CONTROL.test(c) || size(c) > 255) return 'name';
  }
  return /\.vos-part$/i.test(parts[parts.length - 1]) ? 'name' : '';
}

// hidden: a file the page leaves out (a component that starts with a dot).
export const hidden = (p) => String(p).split('/').some((c) => c.startsWith('.'));

// installerOK: cmd's command line takes the installer's path as it is.
export const installerOK = (p) => String(p).split('/').every((c) => /^[A-Za-z0-9 ._()+[\]~'-]{1,128}$/.test(c));
// WINE_PART: a typed program under pfx/drive_c/windows/, which is Wine's.
export const WINE_PART = "That's part of Wine, not the app. Choose the app's own .exe.";
export const INSTALLER_NAME = "The installer's name can only have letters, digits, spaces and . _ ( ) + [ ] ~ ' -. Rename it and choose it again.";

// rankInstallers is userapps.RankInstallers: the installers among files
// ({path, size}) whose every component cmd takes, shallowest first, then
// setup, install, any other, autorun and launcher last (case aside), then
// the most -N.bin parts beside it, then the largest, then the path's
// bytes; at most 50, and 16 KiB as JSON. An installer's archive keeps
// those in setup/, at most 8 deep.
export function rankInstallers(source, files) {
  const fs = list(files);
  const dir = (p) => (p.includes('/') ? p.slice(0, p.lastIndexOf('/')) : '.');
  const parts = new Map();
  for (const f of fs) {
    const m = /^(.+)-\d+\.bin$/.exec(base(f.path).toLowerCase());
    if (m) parts.set(`${dir(f.path)}\0${m[1]}`, (parts.get(`${dir(f.path)}\0${m[1]}`) || 0) + 1);
  }
  const rows = [];
  for (const f of fs) {
    const p = String(f.path);
    if (!/^(exe|msi)$/.test(ext(p)) || pathError(p) || !installerOK(p)) continue;
    const depth = p.split('/').length;
    if (source === 'installer-archive' && (!p.startsWith('setup/') || depth > 8)) continue;
    const b = base(p).toLowerCase();
    const cls = /^setup/.test(b) ? 0 : /^install/.test(b) ? 1 : /^(autorun|launcher)/.test(b) ? 3 : 2;
    rows.push({ p, depth, cls, parts: parts.get(`${dir(p)}\0${b.slice(0, b.lastIndexOf('.'))}`) || 0, size: Number(f.size) || 0 });
  }
  rows.sort((a, b) => a.depth - b.depth || a.cls - b.cls || b.parts - a.parts || b.size - a.size || (a.p < b.p ? -1 : a.p > b.p ? 1 : 0));
  let out = rows.slice(0, 50).map((r) => r.p);
  while (out.length && size(JSON.stringify(out)) > 16 << 10) out = out.slice(0, -1);
  return out;
}

// plan turns the files a person picked ({path, size}, hidden ones already
// left out) and what they said it is (installer or portable) into POST
// /apps's source and installer, the installers to choose from, the files
// to send ({path, size, i}: i is the picked file's index), the top folder
// left out of their paths, the total, and the first problem in words.
// An installer's files that all share one top folder are sent without it:
// the installer's path goes on cmd's command line, and a repack's folder
// name rarely passes there.
export function plan(picked, kind, limit = LIMITS.files) {
  const fs = list(picked);
  const total = fs.reduce((n, f) => n + (Number(f.size) || 0), 0);
  let strip = '';
  if (kind === 'installer' && fs.length) {
    const top = String(fs[0].path).split('/')[0];
    if (fs.every((f) => String(f.path).includes('/') && String(f.path).split('/')[0] === top)) strip = top;
  }
  const files = fs.map((f, i) => ({ path: strip ? String(f.path).slice(strip.length + 1) : String(f.path), size: Number(f.size) || 0, i }));
  const out = { source: '', installer: '', installers: [], files, strip, total, error: '' };
  const fail = (error) => ({ ...out, error });
  if (!fs.length) return fail(kind === 'installer' ? 'Choose the installer with its parts, its folder, or an archive with it inside.' : "Choose the game: an .exe, an archive or a folder.");
  if (fs.length > limit) return fail(`That's more than ${limit} files, which is the most VaporOS takes. Add it as an archive instead.`);
  if (total > LIMITS.total) return fail("That's more than 1 TB.");
  const seen = new Set();
  for (const f of files) {
    const why = pathError(f.path);
    if (why === 'deep') return fail(`${f.path} is too many folders deep. Add it as an archive instead.`);
    if (why) return fail(`Windows can't use the name ${f.path}. Rename it and choose again.`);
    const k = f.path.toLowerCase();
    if (seen.has(k)) return fail(`${f.path} is there twice in different letter case, which Windows sees as one file.`);
    seen.add(k);
  }
  const exes = files.filter((f) => /^(exe|msi)$/.test(ext(f.path)));
  if ((!exes.length && files.some((f) => isPart(f.path))) || (files.length === 1 && isPart(files[0].path))) return fail(MULTI_PART);
  const lone = files.length === 1 && !files[0].path.includes('/') && isArchive(files[0].path);
  if (kind === 'installer') {
    if (lone) return { ...out, source: 'installer-archive' };
    if (!exes.length) return fail("There's no .exe or .msi among these files. Choose the installer too.");
    const installers = rankInstallers('installer', files);
    if (!installers.length) return fail(INSTALLER_NAME);
    return { ...out, source: 'installer', installer: installers[0], installers };
  }
  if (lone) return { ...out, source: 'archive' };
  if (files.length === 1 && !files[0].path.includes('/') && ext(files[0].path) === 'exe') return { ...out, source: 'exe' };
  if (!files.some((f) => ext(f.path) === 'exe')) return fail("There's no .exe among these files. Choose the game's folder.");
  return { ...out, source: 'folder' };
}

// REPACKERS: groups whose name ends a release's name after a -.
const REPACKERS = /-(ElAmigos|DODI|FitGirl|KaOs)$/i;

// prettyName is a first guess at an app's name from its file or folder:
// setup_heroes_3_(12345).exe → Heroes 3, a repack's or a scene release's
// folder → the game's name, less its version, its extras and its group.
export function prettyName(p) {
  const raw = base(p).replace(/\.(exe|msi|zip|7z|rar|iso)$/i, '').replace(/\.part\d+$/i, '');
  let s = raw.replace(/_+/g, ' ').replace(/\[[^\]]*\]/g, ' ').trim();
  s = s.replace(/\s*(?:-\s*)?\b[\p{L}\d]+ Repack$/iu, '').trim();
  // A scene release's group: all caps after its dotted name.
  if (REPACKERS.test(s) || (/^[^\s]+\.[^\s]+$/.test(s) && /-(?=[A-Z\d]*[A-Z])[A-Z\d]{2,}$/.test(s))) s = s.replace(/-[^-]+$/, '');
  if (!/\s/.test(s)) s = s.replace(/\./g, ' ');
  s = s.replace(/^(setup|install(er)?)(?=[ .-])[ .-]*/i, '');
  s = s.replace(/\(v[^)]*\)/gi, ' ').replace(/\bBuild \d+.*$/i, '').replace(/,? v\d.*$/i, '').replace(/ \+ .*$/, '');
  s = s.replace(/\(\d+\)/g, ' ').replace(/\s+/g, ' ').replace(/[\s,.-]+$/, '').trim();
  if (!s) s = raw.trim();
  s = s.charAt(0).toUpperCase() + s.slice(1);
  return [...s].slice(0, LIMITS.name).join('').trim();
}

// ---- places

const PLACE_WHY = { 'drive-not-connected': "isn't connected", 'wrong-filesystem': "can't hold apps", 'unknown-drive': 'unknown drive' };

export const placeLabel = (p) => (p && p.label) || 'System drive';
export const placeText = (p) => `${placeLabel(p)} · ${p.ok ? `${bytes(p.free)} free` : PLACE_WHY[p.reason] || "can't be used"}`;

// pickPlace: the system drive when it fits, else the usable place with the
// most room.
export function pickPlace(places, need) {
  const ok = list(places).filter((p) => p && p.ok);
  return ok.find((p) => Number(p.free) >= need) || ok.sort((a, b) => b.free - a.free)[0] || null;
}

export function spaceError(p, need) {
  if (!p) return 'Choose a drive.';
  if (!p.ok) return `${placeLabel(p)} ${PLACE_WHY[p.reason] || "can't be used"}. Choose another drive.`;
  return Number(p.free) < need ? `Not enough space on ${placeLabel(p)}: it needs ${bytes(need)}, and ${bytes(p.free)} is free.` : '';
}

// ---- arguments: a line of words, "two words" kept as one

export function parseArgs(text) {
  const s = String(text || '');
  const re = /"([^"]*)"|(\S+)/g;
  const out = [];
  for (let m = re.exec(s); m; m = re.exec(s)) out.push(m[1] ?? m[2]);
  return out;
}

export function argsError(a) {
  if (a.length > LIMITS.args) return `Use at most ${LIMITS.args} arguments.`;
  for (const w of a) {
    if (w === '') return 'Leave out empty "" arguments.';
    if (/["%]/.test(w) || CONTROL.test(w)) return `Arguments can't have % or control characters, and " only in pairs around words.`;
    if (size(w) > LIMITS.argBytes) return `Keep each argument to ${LIMITS.argBytes} characters.`;
  }
  return '';
}
