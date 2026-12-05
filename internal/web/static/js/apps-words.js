// apps-words.js: what System › Apps and its row on System say (docs/CONTRACTS.md
// "Apps"). Pure, so jstest runs it. The document is GET /apps; the words
// follow design/voice.md, and the only chip is the fault's. The rules the add
// and edit sheets check before they send are apps-files.js.

import { bytes, percent, plural } from './fmt.js';

const list = (v) => (Array.isArray(v) ? v : []);
export const base = (p) => String(p || '').split('/').pop();

export const SOURCES = { installer: 'Installer', 'installer-archive': 'Installer in an archive', exe: 'Program', archive: 'Archive', folder: 'Folder' };
export const PENDING = 'Shows in Steam once Steam restarts';
export const FAULT = { state: 'fault', label: 'Needs attention' };

// The sources (userapps' Installs, Unpacks and Portable): an installer,
// loose or in an archive, runs in the stream first; an archive is unpacked
// on the box. Each takes a source or an app.
const src = (x) => (typeof x === 'string' ? x : (x && x.source) || '');
export const installs = (x) => src(x) === 'installer' || src(x) === 'installer-archive';
export const unpacks = (x) => src(x) === 'archive' || src(x) === 'installer-archive';
export const portable = (x) => !installs(x);
// inFolder: its files came as a folder, so they are chosen again as one.
export const inFolder = (x) => x.source === 'folder' || list(x.files).some((f) => String(f.path).includes('/'));
// split: its installer is kept on another drive than the one it installs to.
export const split = (x) => !!(x && x.files_disk && x.files_disk !== x.disk);

// entry is the ready-made setup id of the document's list (GET /apps, ready).
const entry = (doc, id) => (id && list(doc && doc.ready).find((r) => r && r.id === id)) || null;
// adding is the setup being added to an installed app (Apps, Adding a
// setup) as an upload: its files' paths and its installer less their
// added-<n> folder, as they were chosen. A ready-made one (ready, its id)
// goes by its name in the document's list. null when none is.
export function adding(x, doc = null) {
  const ad = x && x.adding;
  if (!ad) return null;
  const cut = String(ad.folder || '').length + 1;
  const rel = (p) => String(p || '').slice(cut);
  return { files: list(ad.files).map((f) => ({ ...f, path: rel(f.path) })), bytes: Number(ad.bytes) || 0, received: Number(ad.received) || 0, installer: rel(ad.installer),
    name: (entry(doc, ad.ready) || { name: base(ad.installer) }).name, ready: String(ad.ready || ''), error: String(ad.error || '') };
}
// upload is what a card's upload is of: the app's own files while it
// receives them, else the setup being added from this browser (a
// ready-made one is downloaded by the box), else null.
export const upload = (x) => (x.state === 'receiving' ? { files: list(x.files), bytes: Number(x.bytes) || 0, received: Number(x.received) || 0, setup: false } : adding(x) && !adding(x).ready ? { ...adding(x), setup: true } : null);
// readyOf is the ready-made setup x's installer is (the app's ready),
// null for any other; its install run asks nothing.
export const readyOf = (x, doc) => entry(doc, (list(x.ready).find((r) => r && r.installer === x.installer) || {}).id);
// The words of a ready-made setup's download that failed (adding.error).
const FETCH = {
  mismatch: (n) => `${n} isn't the file VaporOS knows any more. Update VaporOS, or download it yourself and add it as your own setup.`,
  'no-space': (n, x) => `There's no room for ${n} on ${filesDrive(x)}. Free some space, then try again.`,
};
// addedSetup: the installer that runs next is a setup added later, which
// waits for no check of the app's own files.
export const addedSetup = (x) => /^added-[1-9]\d{0,2}\//.test(String((x && x.installer) || ''));

// The check of its files against MD5 lists (Apps, Checking the files). due:
// to be checked before its installer may run (no checked field: never);
// broken: damaged with the installer still to run, a fault.
const checking = (x) => !!(x && x.job && x.job.kind === 'verify');
const damaged = (x) => installs(x) && x.checked === 'damaged';
const due = (x) => installs(x) && x.phase === 'install' && x.checked === '' && !addedSetup(x);
const broken = (x) => damaged(x) && x.phase === 'install' && x.state === 'ready' && !addedSetup(x);
// recheckable: a check may find a list (HasChecksums; an archive's are unpacked).
const recheckable = (x) => src(x) === 'installer-archive' || list(x.files).some((f) => /^([^/]*\/){0,2}[^/]*\.md5$/i.test(f.path) && f.size <= 1 << 20);
const firsts = (ps) => (ps.length > 3 ? `${ps.slice(0, 3).join(', ')} and ${ps.length - 3} more` : ps.join(', '));

export function damagedLine(x) {
  const ps = list(x.damaged);
  const n = x.name || 'it';
  return `${!ps.length ? `Some of ${n}'s installer files don't match their checksums.` : ps.length === 1 ? `${ps[0]} doesn't match its checksum.` : `${ps[0]} and ${plural(ps.length - 1, 'other file')} don't match their checksums.`} Remove ${n} and add it again with a fresh copy.`;
}

// checkedText is Details' Checksums row: '' with nothing to say.
export function checkedText(x) {
  const ps = list(x.damaged);
  if (!installs(x) || checking(x)) return '';
  if (x.checked === 'ok') return 'Files check out';
  if (x.checked === 'unchecked') return recheckable(x) ? 'Not checked' : '';
  return damaged(x) ? `${ps.length ? firsts(ps) : 'Some'} ${ps.length === 1 ? "doesn't" : "don't"} match` : '';
}

// verifyAt is where Check files again shows, when the box would take it:
// the card while the installer waits on it, else Details after a check.
export function verifyAt(x) {
  const d = filesDriveOf(x);
  if (!installs(x) || x.state !== 'ready' || x.running || x.job || (d && d.connected === false) || (x.checked === 'unchecked' && !recheckable(x)) || x.checked === undefined) return '';
  return x.phase === 'install' && !addedSetup(x) && (damaged(x) || x.checked === '') ? 'card' : 'details';
}

export const MULTI_PART = 'VaporOS takes an archive in one file. Unpack it on your computer and add the folder instead.';
export const INSTALL_HINT = "If the installer offers DirectX or Visual C++, untick them: Proton has them. Keep its folder on C: or D:, which are both this app's drive, and leave a memory limit it offers unticked.";

// ERRORS: what a failed app, or one whose last step went wrong, says.
const ERRORS = {
  'no-space': 'The drive ran out of space. Free up space, then remove it and add it again.',
  'unpack-failed': "Unpacking didn't finish. Remove it and add it again.",
  'nothing-found': "VaporOS found no program in it. Choose one, or look again.",
  'scan-failed': "VaporOS couldn't look through its files. Look again.",
  'udf-disc': "This disc image is in a format VaporOS can't read. Copy the disc's files to a folder and add that.",
  'multi-part': MULTI_PART,
};

// errorLine is an error in words, by what was added.
export function errorLine(x) {
  if (x.error === 'bad-archive') {
    if (/\.iso$/i.test((list(x.files)[0] || {}).path || '')) return "VaporOS can't read this disc image. Copy the disc's files to a folder and add that.";
    return `This archive can't be unpacked. Unpack it on your computer and add ${x.source === 'installer-archive' ? "the installer's" : 'the'} folder instead.`;
  }
  if (x.error === 'no-installer') return `There's no installer in ${x.name || 'its'}'s archive. Remove it, then add it again as a game that's ready to play, or add the installer's folder.`;
  return ERRORS[x.error] || '';
}

// drive is <drive> of the contract's sentences; driveLabel a label's word.
// files… are the same for the drive that keeps its installer.
const filesDriveOf = (x) => (x && x.files_drive) || (x && x.drive);
export const drive = (x) => (x && x.drive && x.drive.label) || 'the system drive';
export const driveLabel = (x) => (x && x.drive && x.drive.label) || 'System drive';
export const filesDrive = (x) => (filesDriveOf(x) && filesDriveOf(x).label) || 'the system drive';
export const filesLabel = (x) => (filesDriveOf(x) && filesDriveOf(x).label) || 'System drive';
// driveText is the card's drive: both when its installer is kept apart.
export const driveText = (x) => (split(x) ? `Installer on ${filesLabel(x)} · Installs to ${driveLabel(x)}` : driveLabel(x));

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
  if (unpacks(x)) s.push({ key: 'unpack', label: 'Unpack', done: x.state === 'ready' });
  s.push({ key: 'steam', label: 'In Steam', done: added });
  if (installs(x)) s.push({ key: 'install', label: 'Install', done: x.phase === 'play' });
  s.push({ key: 'play', label: 'Play', done: added && x.state === 'ready' && x.phase === 'play' && !!x.target });
  const cur = s.findIndex((t) => !t.done);
  return s.map((t, i) => ({ key: t.key, label: t.label, state: t.done ? 'done' : i === cur ? 'current' : '' }));
}

// look is a card: its plain state word, the fault chip, the bar, the line
// that says what comes next, the Steam line and whether it can be played
// (the name takes the warm cut). up is this tab's upload of it, if any:
// {active, rate, error}.
export function look(x, up = null, doc = null) {
  const name = x.name || 'This app';
  const st = (x.steam && x.steam.status) || 'off';
  const out = { plain: '', fault: false, line: '', hint: '', bar: null, pending: st === 'pending', warm: false };
  const tile = {
    deleted: `Its tile was removed from Steam. Add it again to ${x.phase === 'install' ? 'install' : 'play'} it.`,
    off: 'Its tile shows in Steam once CachyOS Proton is back.',
  };
  if (x.state === 'failed') {
    out.fault = true;
    out.line = errorLine(x) || ERRORS['unpack-failed'];
    return out;
  }
  const away = needs(x).find((d) => d && d.connected === false);
  if (away) {
    out.plain = 'Drive not connected';
    out.line = away === x.drive || !split(x) ? `${drive(x)} isn't connected. Connect it to use ${name}.` : `${filesDrive(x)}, which holds ${name}'s installer, isn't connected. Connect it to use ${name}.`;
    return out;
  }
  if (x.state === 'receiving') {
    const done = Number(x.received) >= Number(x.bytes);
    out.plain = up && up.active ? 'Uploading' : done ? 'Uploaded' : 'Upload paused';
    out.bar = { value: share(x), text: of(x.received, x.bytes) + (up && up.active && up.rate > 0 ? ` · ${bytes(up.rate)}/s` : '') };
    if (up && up.error) out.line = up.error;
    else if (up && up.active) out.line = 'Keep this page open until the upload is done.';
    else if (done) out.line = 'VaporOS sets it up next.';
    else out.line = `Choose ${inFolder(x) ? 'the same folder' : x.files && x.files.length > 1 ? 'the same files' : 'the same file'} to go on.`;
    return out;
  }
  const ad = adding(x, doc);
  if (ad && ad.ready) {
    // A ready-made setup: the box downloads it.
    const n = ad.name;
    const failed = retry(x);
    out.plain = failed ? 'Download failed' : 'Downloading a setup';
    out.bar = { value: ad.bytes > 0 ? percent((ad.received / ad.bytes) * 100) : 100, text: of(ad.received, ad.bytes) };
    out.line = failed ? (FETCH[ad.error] || ((m) => `VaporOS couldn't download ${m}. Check that it's online, then try again.`))(n, x)
      : `VaporOS downloads ${n} and adds it to ${name}. You can close this page.`;
    return out;
  }
  if (ad) {
    const done = ad.received >= ad.bytes;
    out.plain = up && up.active ? 'Adding a setup' : done ? 'Setup uploaded' : 'Setup paused';
    out.bar = { value: ad.bytes > 0 ? percent((ad.received / ad.bytes) * 100) : 100, text: of(ad.received, ad.bytes) + (up && up.active && up.rate > 0 ? ` · ${bytes(up.rate)}/s` : '') };
    if (up && up.error) out.line = up.error;
    else if (up && up.active) out.line = `Uploading ${ad.name}. Keep this page open until it's done.`;
    else if (done) out.line = `VaporOS adds ${ad.name} next.`;
    else out.line = `Choose ${inFolder(ad) ? 'the same folder' : ad.files.length > 1 ? 'the same files' : 'the same file'} to go on with ${ad.name}, or cancel it.`;
    return out;
  }
  if (x.state === 'unpacking') {
    const j = x.job || {};
    out.plain = 'Unpacking';
    // A total of 0: only the bytes written so far are known.
    if (Number(j.total) > 0) out.bar = { value: percent((Number(j.bytes) / Number(j.total)) * 100), text: of(j.bytes, j.total) };
    else out.bar = { value: null, text: Number(j.bytes) > 0 ? `${bytes(j.bytes)} so far` : 'Getting ready' };
    out.line = 'This happens on VaporOS. You can close this page.';
    return out;
  }
  if (x.job && x.job.kind === 'scan') {
    out.plain = 'Looking for programs';
    return out;
  }
  if (checking(x)) {
    const j = x.job;
    out.plain = 'Checking files';
    out.bar = Number(j.total) > 0 ? { value: percent((Number(j.bytes) / Number(j.total)) * 100), text: of(j.bytes, j.total) } : { value: null, text: 'Getting ready' };
    out.line = `VaporOS checks ${name}'s files against their checksums. You can close this page.`;
    return out;
  }
  if (x.running) {
    out.plain = x.phase === 'install' ? 'Installing' : 'Running';
    out.line = x.phase === 'install' ? 'Installing in your stream. VaporOS looks at what it installed once it closes.' : `${name} is running in your stream.`;
    out.warm = x.phase === 'play';
    return out;
  }
  if (broken(x)) {
    out.fault = true;
    out.line = damagedLine(x);
    return out;
  }
  if (due(x) && x.state === 'ready') {
    out.plain = 'Ready to install';
    out.line = `VaporOS checks ${name}'s files before its installer runs.`;
    return out;
  }
  if (x.phase === 'install') {
    out.plain = 'Ready to install';
    const rd = addedSetup(x) && readyOf(x, doc);
    const what = rd ? `install ${rd.name}` : `run ${base(x.installer)}`;
    if (st === 'deleted' || st === 'off') out.line = tile[st];
    else if (x.error === 'nothing-found') out.line = `The installer left nothing to start. Start ${name} in Steam to run it again.`;
    else if (addedSetup(x)) out.line = st === 'added' ? `Start ${name} in Steam to ${what}${rd ? '' : ' in your stream'}.` : `Once its tile shows, start it in Steam to ${what}.`;
    else out.line = st === 'added' ? `Start ${name} in Steam to run its installer in your stream.` : `Once its tile shows, start it in Steam to run its installer.`;
    // A ready-made one asks nothing, and may show nothing either. Any
    // other added later may well be the DirectX or Visual C++ the hint says
    // to untick.
    out.hint = rd ? `It installs by itself into ${name}'s own Windows, and the screen can stay empty for a few minutes. When it's done, ${name} starts as before.`
      : addedSetup(x) ? `It installs into ${name}'s own Windows. When it closes, ${name} starts as before.` : INSTALL_HINT;
    return out;
  }
  if (!x.target) {
    out.plain = 'Choose a program';
    out.line = list(x.candidates).length && !x.error ? `Choose what ${name} starts.` : errorLine(x) || ERRORS['nothing-found'];
    return out;
  }
  out.plain = 'Ready to play';
  out.warm = true;
  out.line = st === 'deleted' || st === 'off' ? tile[st] : `Starts ${program(x)}${list(x.args).length ? ` ${formatArgs(x.args)}` : ''}.`;
  return out;
}

// needs: the drives the app's next step uses (the box's judgement,
// connected): its installer's while it uploads or unpacks, both while the
// installer is to run, else its own.
function needs(x) {
  if (x.state === 'receiving' || x.state === 'unpacking') return [filesDriveOf(x)];
  if (installs(x) && x.phase === 'install') return [x.drive, filesDriveOf(x)];
  return [x.drive];
}

// reachable: the drives its next step uses are connected.
export const reachable = (x) => !needs(x).some((d) => d && d.connected === false);

// canStart: the Start button, which starts the tile in the stream that runs
// (an installer not while the hook says damaged or verifying).
export const canStart = (x, doc) => !!(doc && doc.streaming) && reachable(x) && x.state === 'ready' && !x.running && !!x.steam && x.steam.status === 'added' && (x.phase === 'install' ? addedSetup(x) || (!damaged(x) && !due(x) && !checking(x)) : !!x.target);

// retry: a ready-made setup's download failed and can be tried again.
export const retry = (x) => !!(x.adding && x.adding.ready && x.adding.error && !x.job);

// canAddSetup: Add a setup, for an installed app with nothing else going
// on, from the home network, while the drive with its installers is there.
export const canAddSetup = (x, doc) => installs(x) && x.state === 'ready' && x.phase === 'play' && !x.adding && !x.job && !x.running && !!doc && doc.local !== false && !(filesDriveOf(x) && filesDriveOf(x).connected === false);

// canReinstall: Run installer again, by the install phase's drives. Not
// while a setup is being added, which runs next once it is.
export const canReinstall = (x) => installs(x) && x.state === 'ready' && x.phase === 'play' && !x.adding && !x.running && !x.job && !damaged(x) && reachable({ ...x, phase: 'install' });

// canPick: the program and its arguments can be chosen.
export const canPick = (x) => reachable(x) && x.state === 'ready' && x.phase === 'play' && !x.job;

// rowLine is the Apps row on System: [text, tone].
export function rowLine(doc) {
  if (!doc || !Array.isArray(doc.apps)) return ["Couldn't load", 'cold'];
  const xs = doc.apps;
  if (!xs.length) return ['Your own Windows games', ''];
  const head = plural(xs.length, 'app');
  const failed = xs.filter((x) => x.state === 'failed' || broken(x)).length;
  const up = xs.find((x) => x.state === 'receiving');
  const setup = xs.find((x) => x.adding);
  const unpack = xs.find((x) => x.state === 'unpacking');
  const check = xs.find(checking);
  const pending = xs.filter((x) => x.steam && x.steam.status === 'pending').length;
  if (failed) return [`${head} · ${failed} ${failed === 1 ? 'needs' : 'need'} attention`, 'cold'];
  if (up) return [`${head} · uploading ${up.name} · ${share(up)}%`, 'hot'];
  if (setup) return retry(setup) ? [`${head} · a setup for ${setup.name} didn't download`, 'cold'] : [`${head} · adding a setup to ${setup.name}`, 'hot'];
  if (unpack) return [`${head} · unpacking ${unpack.name}`, 'hot'];
  if (check) return [`${head} · checking ${check.name}'s files`, 'hot'];
  if (pending) return [`${head} · ${plural(pending, 'new tile')} ${pending === 1 ? 'waits' : 'wait'} for Steam`, 'warm'];
  return [head, ''];
}

// steamNote is the line under Restart Steam while new tiles wait for it.
export function steamNote(doc) {
  const n = list(doc && doc.apps).filter((x) => x.steam && x.steam.status === 'pending').length;
  if (!n) return '';
  return n === 1 ? '1 new tile shows once Steam restarts.' : `${n} new tiles show once Steam restarts.`;
}

// formatArgs is arguments as a line of words, "two words" kept as one.
export const formatArgs = (a) => list(a).map((w) => (w === '' || /\s/.test(w) ? `"${w}"` : w)).join(' ');

// removeId and removeVars are the remove confirm (confirms.js app-remove,
// and app-remove-split for an app whose installer is kept apart).
export const removeId = (x) => (split(x) ? 'app-remove-split' : 'app-remove');
export const removeVars = (x) => ({ name: x.name, drive: drive(x), files: filesDrive(x), size: bytes(Number(x.used) || Number(x.received) || 0) });
