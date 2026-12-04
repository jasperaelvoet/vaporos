// apps-words.js: what System › Apps and its row on System say, and the rules
// the page checks before it sends (docs/CONTRACTS.md "Apps": names, files,
// the installer, arguments). Pure, so jstest runs it. The document is GET
// /apps; the words follow design/voice.md, and the only chip is the fault's.

import { bytes, percent, plural } from './fmt.js';

const list = (v) => (Array.isArray(v) ? v : []);
const ext = (p) => (/\.([^./]+)$/.exec(String(p)) || [])[1]?.toLowerCase() || '';
export const base = (p) => String(p || '').split('/').pop();
const size = (s) => new TextEncoder().encode(String(s)).length;
const CONTROL = /\p{Cc}|\p{Cs}/u;

export const LIMITS = { name: 60, nameBytes: 128, files: 4096, total: 2 ** 40, depth: 16, target: 40, args: 16, argBytes: 256 };

export const SOURCES = { installer: 'Installer', exe: 'Program', zip: 'Zip', folder: 'Folder' };
export const FROM = { 'start-menu': 'Start menu', desktop: 'Desktop', files: 'Its files', 'program-files': 'Program Files', typed: 'Typed in' };
export const PENDING = 'Shows in Steam once Steam restarts';
export const FAULT = { state: 'fault', label: 'Needs attention' };

// ERRORS: what a failed app, or one whose last step went wrong, says.
const ERRORS = {
  'bad-archive': "This zip can't be unpacked. Add the game as a folder instead.",
  'no-space': 'The drive ran out of space. Free up space, then remove it and add it again.',
  'unpack-failed': "Unpacking didn't finish. Remove it and add it again.",
  'nothing-found': "VaporOS found no program in it. Choose one, or look again.",
  'scan-failed': "VaporOS couldn't look through its files. Look again.",
};

// drive is <drive> of the contract's sentences; driveLabel a label's word.
export const drive = (x) => (x && x.drive && x.drive.label) || 'the system drive';
export const driveLabel = (x) => (x && x.drive && x.drive.label) || 'System drive';

const UNITS = ['B', 'kB', 'MB', 'GB', 'TB', 'PB'];
const unit = (n) => {
  let i = 0;
  for (n = Number(n) || 0; n >= 1000 && i < UNITS.length - 1; i++) n /= 1000;
  return i;
};
const num = (n, i) => {
  const v = (Number(n) || 0) / 1000 ** i;
  return v.toFixed(i > 0 && v > 0 && v < 10 ? 1 : 0);
};

// of is "1.2 of 4.3 GB": both in the total's unit.
export function of(a, b) {
  const i = unit(b);
  return `${num(Math.min(Number(a) || 0, Number(b) || 0), i)} of ${num(b, i)} ${UNITS[i]}`;
}

// share is how much of an app's bytes arrived, 0-100.
export const share = (x) => (Number(x.bytes) > 0 ? percent((Number(x.received) / Number(x.bytes)) * 100) : 100);

// program is what the tile starts, in words: its candidate's label, else
// the program's name less .exe.
export function program(x) {
  if (!x || !x.target) return '';
  const c = list(x.candidates).find((y) => y && y.target === x.target);
  return (c && c.label) || base(x.target).replace(/\.exe$/i, '');
}

// stages are the steps an app goes through; the first not done is current.
export function stages(x) {
  const added = x.steam && x.steam.status === 'added';
  const s = [{ key: 'upload', label: 'Upload', done: x.state !== 'receiving' }];
  if (x.source === 'zip') s.push({ key: 'unpack', label: 'Unpack', done: x.state === 'ready' });
  s.push({ key: 'steam', label: 'In Steam', done: added });
  if (x.source === 'installer') s.push({ key: 'install', label: 'Install', done: x.phase === 'play' });
  s.push({ key: 'play', label: 'Play', done: added && x.state === 'ready' && x.phase === 'play' && !!x.target });
  const cur = s.findIndex((t) => !t.done);
  return s.map((t, i) => ({ key: t.key, label: t.label, state: t.done ? 'done' : i === cur ? 'current' : '' }));
}

// look is a card: its plain state word, the fault chip, the bar, the line
// that says what comes next, the Steam line and whether it can be played
// (the name takes the warm cut). up is this tab's upload of it, if any:
// {active, rate, error}.
export function look(x, up = null) {
  const name = x.name || 'This app';
  const st = (x.steam && x.steam.status) || 'off';
  const out = { plain: '', fault: false, line: '', bar: null, pending: st === 'pending', warm: false };
  const tile = {
    deleted: `Its tile was removed from Steam. Add it again to ${x.phase === 'install' ? 'install' : 'play'} it.`,
    off: 'Its tile shows in Steam once CachyOS Proton is back.',
  };
  if (x.state === 'failed') {
    out.fault = true;
    out.line = ERRORS[x.error] || ERRORS['unpack-failed'];
    return out;
  }
  if (x.drive && x.drive.connected === false) {
    out.plain = 'Drive not connected';
    out.line = `${drive(x)} isn't connected. Connect it to use ${name}.`;
    return out;
  }
  if (x.state === 'receiving') {
    const done = Number(x.received) >= Number(x.bytes);
    out.plain = up && up.active ? 'Uploading' : done ? 'Uploaded' : 'Upload paused';
    out.bar = { value: share(x), text: of(x.received, x.bytes) + (up && up.active && up.rate > 0 ? ` · ${bytes(up.rate)}/s` : '') };
    if (up && up.error) out.line = up.error;
    else if (up && up.active) out.line = 'Keep this page open until the upload is done.';
    else if (done) out.line = 'VaporOS sets it up next.';
    else out.line = `Choose ${x.source === 'folder' ? 'the same folder' : x.files && x.files.length > 1 ? 'the same files' : 'the same file'} to go on.`;
    return out;
  }
  if (x.state === 'unpacking') {
    const j = x.job || {};
    out.plain = 'Unpacking';
    out.bar = Number(j.total) > 0 ? { value: percent((Number(j.bytes) / Number(j.total)) * 100), text: of(j.bytes, j.total) } : { value: null, text: 'Getting ready' };
    out.line = 'This happens on VaporOS. You can close this page.';
    return out;
  }
  if (x.job && x.job.kind === 'scan') {
    out.plain = 'Looking for programs';
    return out;
  }
  if (x.running) {
    out.plain = x.phase === 'install' ? 'Installing' : 'Running';
    out.line = x.phase === 'install' ? 'Installing in your stream. VaporOS looks at what it installed once it closes.' : `${name} is running in your stream.`;
    out.warm = x.phase === 'play';
    return out;
  }
  if (x.phase === 'install') {
    out.plain = 'Ready to install';
    if (st === 'deleted' || st === 'off') out.line = tile[st];
    else if (x.error === 'nothing-found') out.line = `The installer left nothing to start. Start ${name} in Steam to run it again.`;
    else out.line = st === 'added' ? `Start ${name} in Steam to run its installer in your stream.` : `Once its tile shows, start it in Steam to run its installer.`;
    return out;
  }
  if (!x.target) {
    out.plain = 'Choose a program';
    out.line = list(x.candidates).length && !x.error ? `Choose what ${name} starts.` : ERRORS[x.error] || ERRORS['nothing-found'];
    return out;
  }
  out.plain = 'Ready to play';
  out.warm = true;
  out.line = st === 'deleted' || st === 'off' ? tile[st] : `Starts ${program(x)}${list(x.args).length ? ` ${formatArgs(x.args)}` : ''}.`;
  return out;
}

// reachable: the app's drive is connected (the box's judgement, drive.connected).
export const reachable = (x) => !(x.drive && x.drive.connected === false);

// canStart: the Start button, which starts the tile in the stream that runs.
export const canStart = (x, doc) => !!(doc && doc.streaming) && reachable(x) && x.state === 'ready' && !x.running && !!x.steam && x.steam.status === 'added' && (x.phase === 'install' || !!x.target);

// canPick: the program and its arguments can be chosen.
export const canPick = (x) => reachable(x) && x.state === 'ready' && x.phase === 'play' && !x.job;

// rowLine is the Apps row on System: [text, tone].
export function rowLine(doc) {
  if (!doc || !Array.isArray(doc.apps)) return ["Couldn't load", 'cold'];
  const xs = doc.apps;
  if (!xs.length) return ['Your own Windows games', ''];
  const head = plural(xs.length, 'app');
  const failed = xs.filter((x) => x.state === 'failed').length;
  const up = xs.find((x) => x.state === 'receiving');
  const unpack = xs.find((x) => x.state === 'unpacking');
  const pending = xs.filter((x) => x.steam && x.steam.status === 'pending').length;
  if (failed) return [`${head} · ${failed} ${failed === 1 ? 'needs' : 'need'} attention`, 'cold'];
  if (up) return [`${head} · uploading ${up.name} · ${share(up)}%`, 'hot'];
  if (unpack) return [`${head} · unpacking ${unpack.name}`, 'hot'];
  if (pending) return [`${head} · ${plural(pending, 'new tile')} ${pending === 1 ? 'waits' : 'wait'} for Steam`, 'warm'];
  return [head, ''];
}

// steamNote is the line under Restart Steam while new tiles wait for it.
export function steamNote(doc) {
  const n = list(doc && doc.apps).filter((x) => x.steam && x.steam.status === 'pending').length;
  if (!n) return '';
  return n === 1 ? '1 new tile shows once Steam restarts.' : `${n} new tiles show once Steam restarts.`;
}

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

// plan turns the files a person picked ({path, size}, hidden ones already
// left out) and what they said it is (installer or portable) into POST
// /apps's source and installer, the installers to choose from, the total,
// and the first problem in words.
export function plan(files, kind, limit = LIMITS.files) {
  const fs = list(files);
  const total = fs.reduce((n, f) => n + (Number(f.size) || 0), 0);
  const out = { source: '', installer: '', installers: [], total, error: '' };
  const fail = (error) => ({ ...out, error });
  if (!fs.length) return fail(kind === 'installer' ? 'Choose the installer, with its parts.' : "Choose the game: an .exe, a zip or a folder.");
  if (fs.length > limit) return fail(`That's more than ${limit} files, which is the most VaporOS takes. Add it as a zip instead.`);
  if (total > LIMITS.total) return fail("That's more than 1 TB.");
  const seen = new Set();
  for (const f of fs) {
    const why = pathError(f.path);
    if (why === 'deep') return fail(`${f.path} is too many folders deep. Add it as a zip instead.`);
    if (why) return fail(`Windows can't use the name ${f.path}. Rename it and choose again.`);
    const k = f.path.toLowerCase();
    if (seen.has(k)) return fail(`${f.path} is there twice in different letter case, which Windows sees as one file.`);
    seen.add(k);
  }
  if (kind === 'installer') {
    const depth = (p) => p.split('/').length;
    const setup = (p) => /^setup/i.test(base(p));
    const cands = fs.map((f) => f.path).filter((p) => /^(exe|msi)$/.test(ext(p)));
    if (!cands.length) return fail("There's no .exe or .msi among these files. Choose the installer too.");
    cands.sort((a, b) => depth(a) - depth(b) || setup(b) - setup(a) || (a < b ? -1 : 1));
    return { ...out, source: 'installer', installer: cands[0], installers: cands };
  }
  const one = fs.length === 1 && !fs[0].path.includes('/') ? ext(fs[0].path) : '';
  if (one === 'exe' || one === 'zip') return { ...out, source: one };
  if (!fs.some((f) => ext(f.path) === 'exe')) return fail("There's no .exe among these files. Choose the game's folder.");
  return { ...out, source: 'folder' };
}

// prettyName is a first guess at an app's name from its file or folder:
// setup_heroes_3_(12345).exe → Heroes 3.
export function prettyName(p) {
  const raw = base(p).replace(/\.(exe|msi|zip)$/i, '');
  let s = raw.replace(/^(setup|install(er)?)(?=[_ .-])[_ .-]*/i, '').replace(/\(\d+\)/g, ' ').replace(/[_]+/g, ' ').replace(/\s+/g, ' ').trim();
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

export const formatArgs = (a) => list(a).map((w) => (w === '' || /\s/.test(w) ? `"${w}"` : w)).join(' ');

export function argsError(a) {
  if (a.length > LIMITS.args) return `Use at most ${LIMITS.args} arguments.`;
  for (const w of a) {
    if (w === '') return 'Leave out empty "" arguments.';
    if (/["%]/.test(w) || CONTROL.test(w)) return `Arguments can't have % or control characters, and " only in pairs around words.`;
    if (size(w) > LIMITS.argBytes) return `Keep each argument to ${LIMITS.argBytes} characters.`;
  }
  return '';
}

// removeVars fills the remove confirm (confirms.js app-remove).
export const removeVars = (x) => ({ name: x.name, drive: drive(x), size: bytes(Number(x.used) || Number(x.received) || 0) });
