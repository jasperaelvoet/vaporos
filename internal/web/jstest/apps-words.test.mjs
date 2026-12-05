// Unit tests for static/js/apps-words.js and apps-files.js: what System ›
// Apps and its row on System say from GET /apps documents (docs/CONTRACTS.md
// "Apps"), and the rules the sheets check before they send.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import * as Words from '../static/js/apps-words.js';
import * as Files from '../static/js/apps-files.js';
import { confirmCopy } from '../static/js/confirms.js';

const W = { ...Words, ...Files };

const GB = 1e9;
const app = (over = {}) => ({
  id: 'aq3x7kd2mwp', key: 'aq3x7kd2mwp', name: 'Heroes 3', kind: 'windows', source: 'installer', disk: '/var',
  drive: { label: '', connected: true }, state: 'ready', phase: 'install', error: '',
  files: [{ path: 'setup.exe', size: 2 * GB, received: 2 * GB }], bytes: 2 * GB, received: 2 * GB,
  installer: 'setup.exe', target: '', workdir: '', args: [], candidates: [], used: 2 * GB,
  steam: { status: 'added', gameid: '123' }, running: false, job: null, ...over,
});

test('sizes read as drives measure them', () => {
  assert.equal(W.of(1.2 * GB, 4.3 * GB), '1.2 of 4.3 GB');
  assert.equal(W.of(0, 512e6), '0 of 512 MB');
  assert.equal(W.of(9e9, 4.3 * GB), '4.3 of 4.3 GB', 'never more than the total');
  assert.equal(W.share(app({ bytes: 4 * GB, received: GB })), 25);
  assert.equal(W.share(app({ bytes: 0, received: 0 })), 100, 'no bytes to send is all of them');
});

test('the steps an app goes through, the first not done current', () => {
  const st = (x) => W.stages(x).map((s) => `${s.key}:${s.state}`).join(' ');
  assert.equal(st(app({ state: 'receiving', steam: { status: 'pending' } })), 'upload:current steam: install: play:');
  assert.equal(st(app()), 'upload:done steam:done install:current play:');
  assert.equal(st(app({ phase: 'play', target: 'pfx/drive_c/G/g.exe' })), 'upload:done steam:done install:done play:done');
  assert.equal(st(app({ source: 'archive', state: 'unpacking', phase: 'play' })), 'upload:done unpack:current steam:done play:');
  assert.equal(st(app({ source: 'installer-archive', state: 'unpacking', installer: '', installers: [] })), 'upload:done unpack:current steam:done install: play:');
  assert.equal(st(app({ source: 'exe', phase: 'play', target: 'files/g.exe', steam: { status: 'pending' } })), 'upload:done steam:current play:');
});

test('a card: its state word, line, bar and the Steam line', () => {
  let L = W.look(app({ state: 'failed', error: 'bad-archive', source: 'archive', files: [{ path: 'G.7z', size: 1, received: 1 }] }));
  assert.equal(L.fault, true);
  assert.equal(L.line, "This archive can't be unpacked. Unpack it on your computer and add the folder instead.");
  assert.equal(W.look(app({ state: 'failed', error: 'odd' })).line, "Unpacking didn't finish. Remove it and add it again.");

  const rx = app({ state: 'receiving', bytes: 4.3 * GB, received: 1.2 * GB, files: [{ path: 'a.exe', size: 4.3 * GB, received: 1.2 * GB }] });
  L = W.look(rx, { active: true, rate: 21e6 });
  assert.deepEqual([L.plain, L.bar.value, L.bar.text, L.line], ['Uploading', 28, '1.2 of 4.3 GB · 21 MB/s', 'Keep this page open until the upload is done.']);
  L = W.look(rx);
  assert.deepEqual([L.plain, L.line], ['Upload paused', 'Choose the same file to go on.']);
  assert.equal(W.look({ ...rx, source: 'folder' }).line, 'Choose the same folder to go on.');
  assert.equal(W.look(rx, { active: false, error: 'The drive is out of space.' }).line, 'The drive is out of space.');
  assert.equal(W.look({ ...rx, received: rx.bytes }).plain, 'Uploaded');

  L = W.look(app({ state: 'unpacking', source: 'zip', job: { kind: 'unpack', bytes: 5e8, total: 2e9 } }));
  assert.deepEqual([L.plain, L.bar.value, L.bar.text], ['Unpacking', 25, '0.5 of 2.0 GB']);
  assert.equal(W.look(app({ state: 'unpacking', job: { kind: 'unpack' } })).bar.value, null);
  assert.equal(W.look(app({ state: 'unpacking', job: { kind: 'unpack', bytes: 0, total: 0 } })).bar.text, 'Getting ready');
  L = W.look(app({ state: 'unpacking', job: { kind: 'unpack', bytes: 1.5e9, total: 0 } }));
  assert.deepEqual([L.bar.value, L.bar.text], [null, '1.5 GB so far'], 'bsdtar without its read position: only what was written');

  assert.equal(W.look(app({ running: true })).plain, 'Installing');
  assert.equal(W.look(app()).line, 'Start Heroes 3 in Steam to run its installer in your stream.');
  assert.equal(W.look(app()).hint, W.INSTALL_HINT);
  assert.match(W.INSTALL_HINT, /DirectX or Visual C\+\+.*C: or D:.*memory limit.*unticked/);
  assert.equal(W.look(app({ phase: 'play', target: 'files/g.exe' })).hint, '');
  L = W.look(app({ steam: { status: 'pending' } }));
  assert.equal(L.pending, true);
  assert.equal(W.PENDING, 'Shows in Steam once Steam restarts');
  assert.match(W.look(app({ steam: { status: 'deleted' } })).line, /Add it again to install it/);
  assert.match(W.look(app({ steam: { status: 'off' } })).line, /CachyOS Proton/);
  assert.match(W.look(app({ error: 'nothing-found' })).line, /left nothing to start/);

  const cands = [{ target: 'pfx/drive_c/GOG/H3/HEROES3.exe', workdir: 'pfx/drive_c/GOG/H3', args: [], label: 'Heroes of Might and Magic 3', from: 'start-menu' }];
  assert.equal(W.look(app({ phase: 'play', candidates: cands })).line, 'Choose what Heroes 3 starts.');
  assert.match(W.look(app({ phase: 'play', error: 'nothing-found' })).line, /found no program/);
  L = W.look(app({ phase: 'play', target: cands[0].target, candidates: cands, args: ['-windowed', 'two words'] }));
  assert.deepEqual([L.plain, L.warm, L.line], ['Ready to play', true, 'Starts Heroes of Might and Magic 3 -windowed "two words".']);
  assert.equal(W.program(app({ target: 'files/Game/GAME.EXE' })), 'GAME');
  L = W.look(app({ drive: { label: 'SATA1TB', connected: false } }));
  assert.equal(L.line, "SATA1TB isn't connected. Connect it to use Heroes 3.");
});

test('Start only in a stream, with the tile in Steam', () => {
  const play = app({ phase: 'play', target: 'files/g.exe' });
  assert.equal(W.canStart(play, { streaming: true }), true);
  assert.equal(W.canStart(play, { streaming: false }), false);
  assert.equal(W.canStart({ ...play, steam: { status: 'pending' } }, { streaming: true }), false);
  assert.equal(W.canStart({ ...play, running: true }, { streaming: true }), false);
  assert.equal(W.canStart({ ...play, target: '' }, { streaming: true }), false);
  assert.equal(W.canStart(app(), { streaming: true }), true, 'an install run');
  // Its drive away: the tile would only refuse, so nothing offers it.
  const away = { ...play, drive: { label: 'SATA1TB', connected: false } };
  assert.equal(W.canStart(away, { streaming: true }), false);
  assert.equal(W.canPick(away), false);
  assert.equal(W.canPick(play), true);
  assert.equal(W.reachable(play), true);
});

test('the System row and the note under Restart Steam', () => {
  assert.deepEqual(W.rowLine(null), ["Couldn't load", 'cold']);
  assert.deepEqual(W.rowLine({ apps: [] }), ['Your own Windows games', '']);
  assert.deepEqual(W.rowLine({ apps: [app(), app({ state: 'failed' })] }), ['2 apps · 1 needs attention', 'cold']);
  assert.deepEqual(W.rowLine({ apps: [app({ state: 'receiving', bytes: 4, received: 1 })] }), ['1 app · uploading Heroes 3 · 25%', 'hot']);
  assert.deepEqual(W.rowLine({ apps: [app({ steam: { status: 'pending' } })] }), ['1 app · 1 new tile waits for Steam', 'warm']);
  assert.deepEqual(W.rowLine({ apps: [app()] }), ['1 app', '']);
  assert.equal(W.steamNote({ apps: [app()] }), '');
  assert.equal(W.steamNote({ apps: [app({ steam: { status: 'pending' } }), app({ steam: { status: 'pending' } })] }), '2 new tiles show once Steam restarts.');
});

test('names: trimmed, 1-60 characters and 128 bytes, no control characters', () => {
  assert.equal(W.nameError('  '), 'Give it a name.');
  assert.equal(W.nameError('Heroes 3'), '');
  assert.equal(W.nameError('x'.repeat(60)), '');
  assert.match(W.nameError('x'.repeat(61)), /60/);
  assert.match(W.nameError('漢'.repeat(43)), /60/, '129 bytes');
  assert.match(W.nameError('a\tb'), /control/);
  assert.match(W.nameError('a\ud800b'), /control/, 'a lone surrogate is no UTF-8');
});

test('paths follow Files: Windows-safe, no dot names, 16 deep', () => {
  for (const ok of ['setup_heroes_3_(12345).exe', 'Game/Bin/Game.exe', 'Spiel – Über/data.pak', "Tom's/a,b;c.txt"]) assert.equal(W.pathError(ok), '', ok);
  for (const bad of ['a:b.exe', 'a/../b', '.hidden/x', 'a /b', 'a./b', 'x.exe.vos-part', 'a//b', 'a\\b', 'q?.txt', '']) assert.notEqual(W.pathError(bad), '', bad);
  assert.equal(W.pathError(Array(17).fill('d').join('/')), 'deep');
  assert.equal(W.pathError(Array(17).fill('d').join('/'), 32), '');
  assert.equal(W.hidden('Game/.DS_Store'), true);
  assert.equal(W.installerOK("setup_heroes_3_(12345) [GOG] ~1+2-'x'.exe"), true);
  for (const bad of ['a,b.exe', 'a%b.exe', 'a&b.exe', 'Über.exe']) assert.equal(W.installerOK(bad), false, bad);
});

test('what was picked becomes POST /apps', () => {
  const f = (path, size = 10) => ({ path, size });
  let P = W.plan([f('setup_h3_(1).exe'), f('setup_h3_(1)-1.bin', 1e9)], 'installer');
  assert.deepEqual([P.source, P.installer, P.installers, P.total, P.error], ['installer', 'setup_h3_(1).exe', ['setup_h3_(1).exe'], 1e9 + 10, '']);
  P = W.plan([f('D/redist/vcredist.exe'), f('D/Setup.exe'), f('D/tool.msi'), f('D/data.bin')], 'installer');
  assert.deepEqual(P.installers, ['Setup.exe', 'tool.msi', 'redist/vcredist.exe'], 'shallowest, setup first, D/ left out');
  assert.match(W.plan([f('a.bin')], 'installer').error, /no \.exe or \.msi/);
  assert.equal(W.plan([f('game.exe')], 'portable').source, 'exe');
  assert.equal(W.plan([f('G/game.exe'), f('G/data.pak')], 'portable').source, 'folder');
  assert.match(W.plan([f('G/readme.txt')], 'portable').error, /no \.exe/);
  assert.match(W.plan([], 'portable').error, /Choose the game/);
  assert.match(W.plan([f('G/a.exe'), f('g/A.EXE')], 'portable').error, /twice/);
  assert.match(W.plan([f('G/a:b.exe')], 'portable').error, /Windows can't use/);
  // A drop stops one past the limit, so the words never name a count.
  assert.match(W.plan([f('a.exe'), f('b.exe'), f('c.exe'), f('d.exe')], 'portable', 3).error, /more than 3 files/);
});

test('a first guess at the name', () => {
  assert.equal(W.prettyName('setup_heroes_of_might_and_magic_3_complete_4.0_(28740).exe'), 'Heroes of might and magic 3 complete 4.0');
  assert.equal(W.prettyName('Celeste'), 'Celeste');
  assert.equal(W.prettyName('Downloads/install-thing.msi'), 'Thing');
  assert.equal(W.prettyName('setup.exe'), 'Setup');
  // Repacks and scene releases: the game's name, less version, extras and group.
  for (const [p, want] of [
    ['Cyberpunk 2077 - Ultimate Edition, v2.21 + All DLCs [FitGirl Repack]', 'Cyberpunk 2077 - Ultimate Edition'],
    ['Elden Ring - Deluxe Edition [DODI Repack]', 'Elden Ring - Deluxe Edition'],
    ['Hollow Knight - DODI Repack', 'Hollow Knight'],
    ['Gothic.II.Gold.Edition-ElAmigos', 'Gothic II Gold Edition'],
    ['The.Witcher.3.Wild.Hunt.v1.32-GOG', 'The Witcher 3 Wild Hunt'],
    ['setup_cyberpunk_2077_2.1_(12345).exe', 'Cyberpunk 2077 2.1'],
    ['Stardew Valley (v1.6.8).7z', 'Stardew Valley'],
    ['Factorio Build 12345.zip', 'Factorio'],
    ['Diablo.part1.rar', 'Diablo'],
    ['X-COM', 'X-COM'],
    ['Spider-Man Remastered', 'Spider-Man Remastered'],
  ]) assert.equal(W.prettyName(p), want, p);
});

test('arguments: a line of words, quotes keep two together', () => {
  assert.deepEqual(W.parseArgs(' -windowed  "two words" -x=1 '), ['-windowed', 'two words', '-x=1']);
  assert.equal(W.formatArgs(['-windowed', 'two words', '']), '-windowed "two words" ""');
  assert.equal(W.argsError(W.parseArgs('-a "b c"')), '');
  assert.match(W.argsError(W.parseArgs('100%')), /%/);
  assert.match(W.argsError(W.parseArgs('"unbalanced')), /"/);
  assert.match(W.argsError(Array(17).fill('a')), /16/);
  assert.match(W.argsError(['x'.repeat(257)]), /256/);
  assert.match(W.argsError(W.parseArgs('-x ""')), /empty/);
  // A typed program may be as deep as the box takes (40), deeper than an upload.
  const deep = 'pfx/drive_c/' + Array(33).fill('d').join('/') + '/g.exe';
  assert.equal(W.pathError(deep, W.LIMITS.target), '');
  assert.notEqual(W.pathError(deep), '');
});

test('places: the drive that fits, in words', () => {
  const places = [
    { disk: '/var', label: '', free: 5 * GB, ok: true },
    { disk: '/var/mnt/SATA1TB', label: 'SATA1TB', free: 900 * GB, ok: true },
    { disk: '/var/mnt/USB', label: 'USB', free: 0, ok: false, reason: 'wrong-filesystem' },
  ];
  assert.equal(W.pickPlace(places, GB).disk, '/var');
  assert.equal(W.pickPlace(places, 50 * GB).disk, '/var/mnt/SATA1TB');
  assert.equal(W.pickPlace(places, 5000 * GB).disk, '/var/mnt/SATA1TB', 'none fits: the roomiest');
  assert.equal(W.pickPlace([places[2]], GB), null);
  assert.equal(W.placeText(places[0]), 'System drive · 5.0 GB free');
  assert.equal(W.placeText(places[2]), "USB · can't hold apps");
  assert.equal(W.spaceError(places[0], 6 * GB), 'Not enough space on System drive: it needs 6.0 GB, and 5.0 GB is free.');
  assert.equal(W.spaceError(places[1], 6 * GB), '');
  assert.match(W.spaceError(places[2], 1), /Choose another drive/);
});

test('the remove confirm names the drive and what goes', () => {
  const c = confirmCopy('app-remove', W.removeVars(app({ drive: { label: 'SATA1TB', connected: true }, used: 12.4 * GB })));
  assert.equal(c.title, 'Remove Heroes 3?');
  assert.equal(c.body, 'Its folder on SATA1TB is deleted, saves included (12 GB). Its tile leaves Steam once Steam restarts.');
  assert.equal(c.tone, 'danger');
  assert.match(confirmCopy('restart-steam').body, /power menu has Restart Steam/);
});

test('errors in words, by error, archive and source', () => {
  const f = (path) => [{ path, size: 1, received: 1 }];
  const line = (over) => W.look(app({ state: 'failed', name: 'Doom', ...over })).line;
  assert.equal(line({ source: 'archive', error: 'bad-archive', files: f('Doom.rar') }), "This archive can't be unpacked. Unpack it on your computer and add the folder instead.");
  assert.equal(line({ source: 'installer-archive', error: 'bad-archive', files: f('Doom.zip') }), "This archive can't be unpacked. Unpack it on your computer and add the installer's folder instead.");
  assert.equal(line({ source: 'archive', error: 'bad-archive', files: f('Doom.ISO') }), "VaporOS can't read this disc image. Copy the disc's files to a folder and add that.");
  assert.equal(line({ source: 'archive', error: 'udf-disc', files: f('Doom.iso') }), "This disc image is in a format VaporOS can't read. Copy the disc's files to a folder and add that.");
  assert.equal(line({ source: 'archive', error: 'multi-part', files: f('Doom.rar') }), W.MULTI_PART);
  assert.equal(line({ source: 'installer-archive', error: 'no-installer', files: f('Doom.7z') }),
    "There's no installer in Doom's archive. Remove it, then add it again as a game that's ready to play, or add the installer's folder.");
  assert.deepEqual([W.SOURCES.archive, W.SOURCES['installer-archive'], W.FROM['drive-c']], ['Archive', 'Installer in an archive', 'Drive C']);
  assert.equal(W.SOURCES.zip, undefined);
});

test('the sources: which install, which unpack', () => {
  assert.deepEqual(['installer', 'installer-archive', 'exe', 'archive', 'folder'].map((s) => [W.installs(s), W.unpacks(s), W.portable(s)]),
    [[true, false, false], [true, true, false], [false, false, true], [false, true, true], [false, false, true]]);
  assert.equal(W.installs(app()), true);
});

test("an installer kept on another drive: both drives, each where it's needed", () => {
  const games = { label: 'Games', connected: true };
  const away = { label: 'USB', connected: false };
  const x = app({ disk: '/var', files_disk: '/var/mnt/USB', files_drive: { label: 'USB', connected: true } });
  assert.equal(W.split(x), true);
  assert.equal(W.split(app({ files_disk: '/var' })), false);
  assert.equal(W.driveText(x), 'Installer on USB · Installs to System drive');
  assert.equal(W.driveText(app({ drive: games, files_disk: '/var', files_drive: games })), 'Games');
  // Its installer's drive away: it can't install, but it can still play.
  const gone = { ...x, files_drive: away };
  assert.equal(W.reachable(gone), false);
  assert.equal(W.canStart(gone, { streaming: true }), false);
  let L = W.look(gone);
  assert.deepEqual([L.plain, L.line], ['Drive not connected', "USB, which holds Heroes 3's installer, isn't connected. Connect it to use Heroes 3."]);
  const played = { ...gone, phase: 'play', target: 'pfx/drive_c/G/g.exe' };
  assert.equal(W.reachable(played), true);
  assert.equal(W.canStart(played, { streaming: true }), true);
  assert.equal(W.look(played).plain, 'Ready to play');
  // Running the installer again would need the drive that is away.
  assert.equal(W.canReinstall(played), false);
  assert.equal(W.canReinstall({ ...played, files_drive: { label: 'USB', connected: true } }), true);
  assert.equal(W.canReinstall({ ...played, files_drive: { label: 'USB', connected: true }, running: true }), false);
  assert.equal(W.canReinstall({ ...played, phase: 'install' }), false);
  assert.equal(W.canReinstall({ ...played, files_drive: { label: 'USB', connected: true }, adding: { folder: 'added-1', files: [], bytes: 0, received: 0, installer: 'added-1/a.exe' } }), false);
  // Uploads go to the installer's drive alone.
  const rx = { ...x, state: 'receiving', drive: { label: '', connected: false } };
  assert.equal(W.reachable(rx), true);
  assert.equal(W.reachable({ ...rx, files_drive: away }), false);
  // The drive it installs to away: the old words.
  L = W.look({ ...x, drive: { label: 'SATA1TB', connected: false } });
  assert.equal(L.line, "SATA1TB isn't connected. Connect it to use Heroes 3.");
  const c = confirmCopy(W.removeId(x), W.removeVars({ ...x, used: 12.4 * GB }));
  assert.equal(c.body, 'Its folders on the system drive and USB are deleted, saves included (12 GB). Its tile leaves Steam once Steam restarts.');
  assert.equal(W.removeId(app()), 'app-remove');
});

// The vectors RankInstallers (internal/userapps) runs too.
const RANK = JSON.parse(readFileSync(new URL('../../userapps/testdata/rank-installers.json', import.meta.url), 'utf8'));

test('installers are ranked as the box ranks them', () => {
  assert.ok(RANK.cases.length >= 6);
  for (const c of RANK.cases) assert.deepEqual(W.rankInstallers(c.source, c.files), c.want, c.name);
});

test('the installer kind: a folder loses its top folder, an archive is one, parts are refused', () => {
  const f = (path, size = 10) => ({ path, size });
  const top = 'Cyberpunk 2077 - Ultimate Edition, v2.21 + All DLCs [FitGirl Repack]';
  const picked = [f(`${top}/MD5/QuickSFV.EXE`), f(`${top}/MD5/fitgirl-bins.md5`), f(`${top}/fg-01.bin`, 4e9), f(`${top}/fg-02.bin`, 3e9), f(`${top}/setup.exe`, 5e6)];
  let P = W.plan(picked, 'installer');
  assert.equal(P.error, '');
  assert.deepEqual([P.source, P.installer, P.installers, P.strip], ['installer', 'setup.exe', ['setup.exe', 'MD5/QuickSFV.EXE'], top]);
  assert.deepEqual(P.files.map((x) => [x.path, x.i]), [['MD5/QuickSFV.EXE', 0], ['MD5/fitgirl-bins.md5', 1], ['fg-01.bin', 2], ['fg-02.bin', 3], ['setup.exe', 4]]);
  assert.equal(W.prettyName(P.strip), 'Cyberpunk 2077 - Ultimate Edition');
  // Ready to run keeps the folder: it is the game's.
  P = W.plan([f('Game/game.exe'), f('Game/data.pak')], 'portable');
  assert.deepEqual([P.source, P.strip, P.files[0].path], ['folder', '', 'Game/game.exe']);
  // Two top folders: nothing is left out.
  P = W.plan([f('A/setup.exe'), f('B/data.bin')], 'installer');
  assert.deepEqual([P.strip, P.installer], ['', 'A/setup.exe']);
  P = W.plan([f('setup.exe'), f('Data/x.cab')], 'installer');
  assert.equal(P.strip, '', 'a file at the top: no common folder');

  for (const [name, source] of [['Witcher 3.7z', 'installer-archive'], ['disc.ISO', 'installer-archive'], ['game.zip', 'installer-archive'], ['G.part1.rar', 'installer-archive']]) {
    P = W.plan([f(name)], 'installer');
    assert.deepEqual([P.source, P.installer, P.installers, P.error], [source, '', [], ''], name);
  }
  assert.equal(W.plan([f('Folder/game.rar')], 'installer').source, 'installer-archive', 'its folder left out');
  assert.equal(W.plan([f('game.7z')], 'portable').source, 'archive');
  assert.equal(W.plan([f('game.zip')], 'portable').source, 'archive');
  for (const parts of [[f('g.part2.rar')], [f('g.7z.001')], [f('g.part1.rar'), f('g.part2.rar')], [f('g.zip'), f('g.z01')], [f('g.rar'), f('g.r00')]]) {
    for (const k of ['installer', 'portable']) assert.equal(W.plan(parts, k).error, W.MULTI_PART, `${k} ${parts.map((x) => x.path)}`);
  }
  // Beside an installer, numbered files are its own.
  assert.equal(W.plan([f('setup.exe'), f('data.001')], 'installer').error, '');
  assert.equal(W.isPart('g.part1.rar'), false);
  assert.equal(W.isPart('g.part02.rar'), true);
  assert.equal(W.plan([f('a,b.exe')], 'installer').error, W.INSTALLER_NAME);
});

test("an installer's files checked against their MD5 lists: progress, damaged, Check files again", () => {
  const md5 = [{ path: 'setup.exe', size: 1, received: 1 }, { path: 'fg-01.bin', size: 2 * GB, received: 2 * GB }, { path: 'MD5/fitgirl-bins.md5', size: 300, received: 300 }];
  const x = app({ name: 'Hades II', files: md5, installers: ['setup.exe', 'MD5/QuickSFV.EXE'], checked: 'ok', damaged: [] });
  // A check running: its bytes, and no install run until it ends.
  const run = { ...x, checked: '', job: { kind: 'verify', bytes: 5e8, total: 2e9 } };
  let L = W.look(run);
  assert.deepEqual([L.plain, L.bar.value, L.bar.text, L.fault], ['Checking files', 25, '0.5 of 2.0 GB', false]);
  assert.equal(L.line, "VaporOS checks Hades II's files against their checksums. You can close this page.");
  assert.equal(W.look({ ...run, job: { kind: 'verify' } }).bar.text, 'Getting ready');
  assert.equal(W.canStart(run, { streaming: true }), false, 'the hook says verifying');
  assert.equal(W.verifyAt(run), '', 'busy while it runs');
  assert.equal(W.checkedText(run), '');
  assert.deepEqual(W.rowLine({ apps: [run] }), ["1 app · checking Hades II's files", 'hot']);
  // Damaged: the first file named, a fault, no install run, Check files again on the card.
  const bad = { ...x, checked: 'damaged', damaged: ['fg-02.bin'] };
  L = W.look(bad);
  assert.deepEqual([L.fault, L.plain, L.hint], [true, '', '']);
  assert.equal(L.line, "fg-02.bin doesn't match its checksum. Remove Hades II and add it again with a fresh copy.");
  assert.equal(W.look({ ...bad, damaged: ['fg-02.bin', 'fg-03.bin', 'fg-04.bin'] }).line, "fg-02.bin and 2 other files don't match their checksums. Remove Hades II and add it again with a fresh copy.");
  assert.equal(W.look({ ...bad, damaged: ['fg-02.bin', 'fg-03.bin'] }).line, "fg-02.bin and 1 other file don't match their checksums. Remove Hades II and add it again with a fresh copy.");
  assert.equal(W.look({ ...bad, damaged: [] }).line, "Some of Hades II's installer files don't match their checksums. Remove Hades II and add it again with a fresh copy.");
  assert.equal(W.canStart(bad, { streaming: true }), false, 'the hook says damaged');
  assert.equal(W.verifyAt(bad), 'card');
  assert.equal(W.checkedText(bad), "fg-02.bin doesn't match");
  assert.equal(W.checkedText({ ...bad, damaged: ['a', 'b'] }), "a, b don't match");
  assert.equal(W.checkedText({ ...bad, damaged: ['a', 'b', 'c', 'd', 'e'] }), "a, b, c and 2 more don't match");
  assert.equal(W.checkedText({ ...bad, damaged: [] }), "Some don't match");
  assert.deepEqual(W.rowLine({ apps: [bad] }), ['1 app · 1 needs attention', 'cold']);
  // Installed already: the game plays; damaged files only keep the installer from running again.
  const played = { ...bad, phase: 'play', target: 'pfx/drive_c/Games/Hades II/Hades2.exe' };
  assert.deepEqual([W.look(played).fault, W.look(played).plain], [false, 'Ready to play']);
  assert.equal(W.canStart(played, { streaming: true }), true);
  assert.equal(W.canReinstall(played), false);
  assert.equal(W.canReinstall({ ...played, checked: 'ok' }), true);
  assert.equal(W.verifyAt(played), 'details');
  // Checks out: said in Details, where it can be checked again.
  assert.equal(W.checkedText(x), 'Files check out');
  assert.equal(W.verifyAt(x), 'details');
  assert.equal(W.canStart(x, { streaming: true }), true);
  assert.equal(W.look(x).line, 'Start Hades II in Steam to run its installer in your stream.');
  // Due (cut short, or from before checks): no install run, Check files again on the card.
  const due = { ...x, checked: '' };
  assert.deepEqual([W.look(due).plain, W.look(due).line], ['Ready to install', "VaporOS checks Hades II's files before its installer runs."]);
  assert.equal(W.canStart(due, { streaming: true }), false);
  assert.equal(W.verifyAt(due), 'card');
  // Unchecked with a list among its files (a check that failed), or an installer in an archive
  // (its lists sit in files/setup/): Check files again in Details. No list: nothing to say or
  // check again; a document from before checks neither.
  const failed = { ...x, checked: 'unchecked' };
  assert.deepEqual([W.checkedText(failed), W.verifyAt(failed)], ['Not checked', 'details']);
  assert.equal(W.verifyAt({ ...failed, phase: 'play' }), 'details');
  const arch = app({ source: 'installer-archive', files: [{ path: 'game.zip', size: GB, received: GB }], checked: 'unchecked' });
  assert.deepEqual([W.checkedText(arch), W.verifyAt(arch)], ['Not checked', 'details']);
  const plain = { ...x, checked: 'unchecked', files: [{ path: 'setup.exe', size: 1, received: 1 }] };
  assert.deepEqual([W.checkedText(plain), W.verifyAt(plain)], ['', '']);
  assert.equal(W.verifyAt({ ...plain, files: [{ path: 'a/b/c/list.md5', size: 1, received: 1 }] }), '', 'too deep');
  assert.equal(W.verifyAt({ ...plain, files: [{ path: 'MD5/LIST.MD5', size: 2 << 20, received: 2 << 20 }] }), '', 'too large');
  assert.equal(W.verifyAt({ ...plain, files: [{ path: 'a/b/LIST.MD5', size: 300, received: 300 }] }), 'details');
  assert.equal(W.canStart(app(), { streaming: true }), true, 'no checked field: never due');
  assert.equal(W.verifyAt(app()), '');
  // The box refuses the check of a portable app, one that runs, or whose installer's drive is away.
  assert.equal(W.verifyAt(app({ source: 'exe', phase: 'play', checked: '' })), '');
  assert.equal(W.verifyAt({ ...x, running: true }), '');
  assert.equal(W.verifyAt({ ...x, files_disk: '/var/mnt/USB', files_drive: { label: 'USB', connected: false } }), '');
  assert.equal(W.verifyAt({ ...x, state: 'receiving' }), '');
  // Away beats damaged: the drive comes first.
  assert.equal(W.look({ ...bad, drive: { label: 'SATA1TB', connected: false } }).plain, 'Drive not connected');
});

test('a setup added to an installed app: its upload, then its installer runs next', () => {
  const played = app({ phase: 'play', target: 'pfx/drive_c/G/g.exe', installers: ['setup.exe'] });
  const doc = { streaming: true, local: true };
  assert.equal(W.canAddSetup(played, doc), true);
  assert.equal(W.canAddSetup(played, { ...doc, local: false }), false, 'only from the home network');
  assert.equal(W.canAddSetup(app(), doc), false, 'its own installer runs first');
  assert.equal(W.canAddSetup(app({ source: 'folder', phase: 'play' }), doc), false, 'a portable app installs nothing');
  assert.equal(W.canAddSetup({ ...played, running: true }, doc), false);
  assert.equal(W.canAddSetup({ ...played, job: { kind: 'scan' } }, doc), false);
  assert.equal(W.canAddSetup({ ...played, files_disk: '/var/mnt/G', files_drive: { label: 'G', connected: false } }, doc), false, "its installers' drive is away");

  const adding = { folder: 'added-2', bytes: 60e6, received: 15e6, installer: 'added-2/Runtime/setup.exe',
    files: [{ path: 'added-2/Runtime/setup.exe', size: 58e6, received: 15e6 }, { path: 'added-2/Runtime/data.bin', size: 2e6, received: 0 }] };
  const x = { ...played, adding };
  assert.equal(W.canAddSetup(x, doc), false, 'one at a time');
  assert.equal(W.adding(played), null);
  const ad = W.adding(x);
  assert.deepEqual([ad.name, ad.installer, ad.files.map((f) => f.path)], ['setup.exe', 'Runtime/setup.exe', ['Runtime/setup.exe', 'Runtime/data.bin']], 'as they were chosen, less the folder');
  assert.equal(W.upload(x).setup, true);
  assert.equal(W.upload(played), null);
  assert.equal(W.upload(app({ state: 'receiving' })).setup, false);

  let L = W.look(x, { active: true, rate: 4e6 });
  assert.deepEqual([L.plain, L.bar.value, L.bar.text, L.line], ['Adding a setup', 25, '15 of 60 MB · 4.0 MB/s', "Uploading setup.exe. Keep this page open until it's done."]);
  L = W.look(x);
  assert.deepEqual([L.plain, L.line, L.warm], ['Setup paused', 'Choose the same folder to go on with setup.exe, or cancel it.', false]);
  const one = { ...played, adding: { folder: 'added-1', bytes: 5, received: 5, installer: 'added-1/vc.exe', files: [{ path: 'added-1/vc.exe', size: 5, received: 5 }] } };
  assert.deepEqual([W.look(one).plain, W.look(one).line], ['Setup uploaded', 'VaporOS adds vc.exe next.']);
  assert.equal(W.look({ ...one, adding: { ...one.adding, received: 0, files: [{ path: 'added-1/vc.exe', size: 5, received: 0 }] } }).line, 'Choose the same file to go on with vc.exe, or cancel it.');
  assert.equal(W.look(x, { active: false, error: 'The drive is out of space.' }).line, 'The drive is out of space.');
  assert.deepEqual(W.rowLine({ apps: [x] }), ['1 app · adding a setup to Heroes 3', 'hot']);

  // Once added, its installer is the one the tile runs: no check of the
  // app's own files holds it back.
  const next = { ...played, phase: 'install', installer: 'added-1/vc_redist.x64.exe', installers: ['setup.exe', 'added-1/vc_redist.x64.exe'], checked: 'damaged', damaged: ['a.bin'] };
  assert.equal(W.addedSetup(next), true);
  assert.equal(W.addedSetup(played), false);
  assert.equal(W.addedSetup({ installer: 'added-0/x.exe' }), false);
  L = W.look(next);
  assert.deepEqual([L.fault, L.plain, L.line], [false, 'Ready to install', 'Start Heroes 3 in Steam to run vc_redist.x64.exe in your stream.']);
  assert.equal(L.hint, "It installs into Heroes 3's own Windows. When it closes, Heroes 3 starts as before.");
  assert.equal(W.canStart(next, doc), true);
  assert.equal(W.canStart({ ...next, checked: '' }, doc), true);
  assert.equal(W.verifyAt({ ...next, files: [{ path: 'a.md5', size: 10, received: 10 }] }), 'details');
  assert.equal(W.look({ ...next, installer: 'setup.exe' }).fault, true, "the app's own installer still waits for its files");
  assert.match(confirmCopy('app-setup-cancel', { name: 'Heroes 3', label: 'vc.exe' }).body, /received of vc\.exe is deleted\. Heroes 3 stays/);
});

test('a ready-made setup: the box downloads it, a failure is tried again, and it installs by itself', () => {
  const played = app({ phase: 'play', target: 'pfx/drive_c/G/g.exe', installers: ['setup.exe'] });
  const doc = { apps: [played], local: true, ready: [{ id: 'dotnet-desktop-8', name: '.NET Desktop Runtime 8', about: 'For .NET 8.', file: 'dn8.exe', size: 58e6 }] };
  const adding = { folder: 'added-1', bytes: 58e6, received: 29e6, installer: 'added-1/dn8.exe', ready: 'dotnet-desktop-8', error: '', files: [{ path: 'added-1/dn8.exe', size: 58e6, received: 29e6 }] };
  const x = { ...played, adding, job: { kind: 'fetch', bytes: 29e6, total: 58e6 } };
  assert.equal(W.upload(x), null, 'nothing for this browser to send');
  assert.deepEqual([W.adding(x, doc).name, W.adding(x).name], ['.NET Desktop Runtime 8', 'dn8.exe']);
  assert.equal(W.retry(x), false);
  let L = W.look(x, null, doc);
  assert.deepEqual([L.plain, L.bar.value, L.bar.text, L.line], ['Downloading a setup', 50, '29 of 58 MB', 'VaporOS downloads .NET Desktop Runtime 8 and adds it to Heroes 3. You can close this page.']);
  assert.deepEqual(W.rowLine({ apps: [x] }), ['1 app · adding a setup to Heroes 3', 'hot']);

  const failed = { ...x, job: null, adding: { ...adding, error: 'fetch-failed' } };
  assert.equal(W.retry(failed), true);
  assert.equal(W.retry({ ...failed, job: { kind: 'fetch' } }), false, 'it is downloading again');
  L = W.look(failed, null, doc);
  assert.deepEqual([L.plain, L.bar.value, L.line], ['Download failed', 50, "VaporOS couldn't download .NET Desktop Runtime 8. Check that it's online, then try again."]);
  assert.match(W.look({ ...failed, adding: { ...adding, error: 'mismatch' } }, null, doc).line, /isn't the file VaporOS knows any more\. Update VaporOS/);
  assert.equal(W.look({ ...failed, adding: { ...adding, error: 'no-space' } }, null, doc).line, "There's no room for .NET Desktop Runtime 8 on the system drive. Free some space, then try again.");
  assert.deepEqual(W.rowLine({ apps: [failed] }), ["1 app · a setup for Heroes 3 didn't download", 'cold']);

  // Added: only what the app's ready names installs by itself, not a file
  // of the same name the person uploaded.
  const next = { ...played, phase: 'install', installer: 'added-1/dn8.exe', installers: ['setup.exe', 'added-1/dn8.exe'], ready: [{ installer: 'added-1/dn8.exe', id: 'dotnet-desktop-8' }] };
  L = W.look(next, null, doc);
  assert.deepEqual([L.plain, L.line], ['Ready to install', 'Start Heroes 3 in Steam to install .NET Desktop Runtime 8.']);
  assert.equal(L.hint, "It installs by itself into Heroes 3's own Windows, and the screen can stay empty for a few minutes. When it's done, Heroes 3 starts as before.");
  L = W.look({ ...next, ready: [] }, null, doc);
  assert.deepEqual([L.line, L.hint], ['Start Heroes 3 in Steam to run dn8.exe in your stream.', "It installs into Heroes 3's own Windows. When it closes, Heroes 3 starts as before."]);
  assert.equal(W.look({ ...next, ready: [{ installer: 'added-1/dn8.exe', id: 'gone' }] }, null, doc).line, 'Start Heroes 3 in Steam to run dn8.exe in your stream.', 'an id this VaporOS has no arguments for');
});
