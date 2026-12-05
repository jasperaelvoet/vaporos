// Flows over System › Apps (docs/CONTRACTS.md "Apps"): adding an app from
// files this browser picks, its upload in chunks and what the box does with
// it next (unpack, scan), an upload cut short and resumed from what the box
// has, choosing what an app starts, renaming, removing with its folder, Add
// to Steam again, and Restart Steam with Start in the stream; installers
// from a folder (its top folder left out) or inside an archive, choosing
// which installer runs, an installer kept on another drive, an
// installer's files checked against their MD5 lists, and a setup added to
// an installed app (uploaded like an app, or cancelled). The words
// a card shows come from the fixtures through apps-words.js and
// apps-files.js, the page's own pure modules. The IDs have no parity row
// (BEYOND_PARITY in e2e/parity.mjs): the eight-page UI never had apps. See
// legacy.spec.mjs for the flow format.

import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

import { assertAxe } from '../lib/checks.mjs';
import { closed, request, write } from '../lib/dev.mjs';
import { mergePatch } from '../../../../internal/web/jstest/lib/fixtures.mjs';
import * as Words from '../../../../internal/web/static/js/apps-words.js';
import * as Files from '../../../../internal/web/static/js/apps-files.js';
import { bytes } from '../../../../internal/web/static/js/fmt.js';

const FIXTURES = join(dirname(fileURLToPath(import.meta.url)), '..', '..', '..', '..', 'internal', 'web', 'fixtures');
const json = (p) => JSON.parse(readFileSync(join(FIXTURES, p), 'utf8'));
const W = { ...Words, ...Files };

// doc is GET /apps as the dev server starts preset name.
function doc(name = 'idle') {
  const patch = json(`presets/${name}.json`).patch?.apps;
  return patch ? mergePatch(json('base/apps.json'), patch) : json('base/apps.json');
}

function need(v, what) {
  assert.ok(v, `the fixtures lack what this flow needs: ${what}`);
  return v;
}

const text = async (loc) => ((await loc.textContent()) ?? '').trim();
const texts = async (loc) => (await loc.allTextContents()).map((s) => s.trim());
const until = (page, fn, arg, timeout = 5000) => page.waitForFunction(fn, arg, { timeout });
const esc = (s) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
const card = (page, name) => page.locator('.apps-card', { has: page.locator('.apps-name', { hasText: new RegExp(`^${esc(name)}$`) }) });
const notice = (page, words) => page.locator('#notices .notice', { hasText: words }).first().waitFor();
// lineOf waits until the card named n says words on its line.
const lineOf = (page, n, words, timeout = 10000) =>
  until(page, ([name, w]) => [...document.querySelectorAll('.apps-card')].some((li) => li.querySelector('.apps-name').textContent === name && li.querySelector('.apps-line').textContent === w), [n, words], timeout);
const MiB = 1 << 20;
const file = (name, size, mimeType = 'application/octet-stream') => ({ name, mimeType, buffer: Buffer.alloc(size, 7) });

async function open(t, path = '/system/apps') {
  await t.page.goto(t.url(path));
  await t.ready();
}

// live waits until the page takes events as news (core/live.js).
async function live(page) {
  await page.locator('#link[data-link="live"]').waitFor({ state: 'attached' });
  await page.waitForTimeout(500);
}

// folder makes a folder of files on disk ({path: size}) for a folder
// picker, under a temporary one; gone() removes it.
function folder(name, files) {
  const tmp = mkdtempSync(join(tmpdir(), 'vos-apps-'));
  for (const [p, n] of Object.entries(files)) {
    mkdirSync(dirname(join(tmp, name, p)), { recursive: true });
    writeFileSync(join(tmp, name, p), Buffer.alloc(n, 7));
  }
  return { dir: join(tmp, name), gone: () => rmSync(tmp, { recursive: true, force: true }) };
}

const REFUSED = (code, method = 'POST') => [new RegExp(`status of ${code}`), new RegExp(`${code} ${method} .*\\/api\\/v1\\/apps`)];

export default [
  {
    id: 'SYS-apps-add',
    ui: ['next'],
    preset: 'apps-empty',
    async run(t) {
      const { page, step } = t;
      await step('the System row says there are none yet', async () => {
        await open(t, '/system');
        await until(page, (w) => document.getElementById('sum-apps').textContent.trim() === w, W.rowLine(doc('apps-empty'))[0]);
      });
      await step('with no apps, the page says what it takes, and Add an app opens the sheet', async () => {
        await open(t);
        assert.equal(await text(page.locator('#apps-empty-title')), 'Bring your own games.');
        assert.equal(await page.isVisible('#apps-tools'), false);
        assert.equal(await page.isVisible('#apps-list'), false);
        await page.click('#apps-add-first');
        await page.locator('#apps-add-sheet[open]').waitFor();
        assert.equal(await page.evaluate(() => document.activeElement.value), 'installer', 'focus starts on what it is');
        await assertAxe(page, 'the add sheet open');
      });
      await step('the sheet says what is missing before anything is sent', async () => {
        await page.click('#apps-add-go');
        assert.equal(await text(page.locator('#apps-files-error')), W.plan([], 'installer').error);
        assert.equal(await page.evaluate(() => document.activeElement.id), 'apps-pick-files');
      });
      await step('a zip dropped in as Ready to run is named after it and goes on the system drive', async () => {
        await page.check('input[name="kind"][value="portable"]');
        await page.setInputFiles('#apps-files', [file('setup_Celeste_(1234).zip', 4096, 'application/zip')]);
        assert.equal(await page.inputValue('#apps-name'), W.prettyName('setup_Celeste_(1234).zip'));
        assert.match(await text(page.locator('#apps-picked-sum')), /^1 file · 4\.1 kB/);
        assert.equal(await page.inputValue('#apps-disk'), '/var');
        await page.fill('#apps-name', 'Celeste');
      });
      await step('Add and upload makes the app, uploads it, and the box unpacks and scans it, by events alone', async () => {
        const body = write(page, 'POST', '/apps');
        const finish = request(page, 'POST', '/apps/anewaaaaaab/finish');
        await page.click('#apps-add-go');
        assert.deepEqual(await body, { name: 'Celeste', source: 'archive', disk: '/var', files: [{ path: 'setup_Celeste_(1234).zip', size: 4096 }] });
        await closed(page, 'apps-add-sheet');
        await card(page, 'Celeste').waitFor();
        await finish;
        await lineOf(page, 'Celeste', 'Starts setup_Celeste_(1234).');
        const c = card(page, 'Celeste');
        assert.equal(await c.getAttribute('data-warm'), '', 'it plays: the warm cut');
        assert.deepEqual(await texts(c.locator('.apps-step')), ['Upload, done', 'Unpack, done', 'In Steam, next', 'Play']);
        assert.equal(await c.locator('.apps-pending').isVisible(), true);
        assert.equal(await text(page.locator('#apps-steam-note')), '1 new tile shows once Steam restarts.');
        assert.equal(await page.locator('#apps-steam').getAttribute('data-pending'), '');
      });
    },
  },
  {
    id: 'SYS-apps-resume',
    ui: ['next'],
    preset: 'apps-empty',
    // The second chunk is held, then the reload cuts it off.
    allow: [/net::ERR_ABORTED/, /\/api\/v1\/apps\/anewaaaaaab\/files\/0/, /Failed to load resource/],
    async run(t) {
      const { page, step } = t;
      const big = file('Game.exe', 20 * MiB);
      const second = (u) => new URL(u).pathname.endsWith('/apps/anewaaaaaab/files/0') && new URL(u).searchParams.get('offset') !== '0';
      await step('an upload whose second chunk hangs keeps the first, and leaving asks first', async () => {
        await open(t);
        await page.route(second, () => {});
        await page.click('#apps-add-first');
        await page.check('input[name="kind"][value="portable"]');
        await page.setInputFiles('#apps-files', [big]);
        const first = page.waitForResponse((r) => r.url().includes('/files/0?offset=0') && r.status() === 200);
        await page.click('#apps-add-go');
        await first;
        await until(page, () => [...document.querySelectorAll('.apps-card .apps-meta')].some((m) => m.textContent.includes('Uploading')));
        assert.equal(await text(card(page, 'Game').locator('.apps-line')), 'Keep this page open until the upload is done.');
        let asked = false;
        page.once('dialog', (d) => {
          asked = d.type() === 'beforeunload';
          d.accept();
        });
        await page.reload();
        await t.ready();
        assert.ok(asked, 'the browser asked before leaving a running upload');
        await page.unroute(second);
      });
      await step('after the reload the card asks for the file again, with what the box has', async () => {
        const c = card(page, 'Game');
        await c.waitFor();
        assert.match(await text(c.locator('.apps-meta')), /Upload paused/);
        assert.equal(await text(c.locator('.apps-line')), 'Choose the same file to go on.');
        assert.equal(await text(c.locator('.apps-bar-text')), W.of(16 * MiB, 20 * MiB));
      });
      await step('a file that is not the same is refused; the same one goes on from 16 MiB', async () => {
        const c = card(page, 'Game');
        let chooser = page.waitForEvent('filechooser');
        await c.getByRole('button', { name: 'Choose the file of Game' }).click();
        await (await chooser).setFiles([file('Other.exe', 10)]);
        await notice(page, "Those aren't the files of Game. Choose the ones you added it with.");
        const put = request(page, 'PUT', '/apps/anewaaaaaab/files/0');
        chooser = page.waitForEvent('filechooser');
        await c.getByRole('button', { name: 'Choose the file of Game' }).click();
        await (await chooser).setFiles([big]);
        assert.equal(new URL((await put).url()).searchParams.get('offset'), String(16 * MiB));
        await lineOf(page, 'Game', 'Starts Game.');
      });
    },
  },
  {
    id: 'SYS-apps-folder-installer',
    ui: ['next'],
    preset: 'apps-empty',
    // Linux Chromium never finishes a folder upload in a narrow emulated
    // viewport (setInputFiles times out at 390 px, works at 1280), so this
    // flow runs at desktop width.
    runs: (matrix) => (matrix === 'full' ? [{ viewport: 'desktop', scheme: 'dark' }, { viewport: 'desktop', scheme: 'light' }] : [{ viewport: 'desktop', scheme: 'dark' }]),
    // The last file's upload is held, then the reload cuts it off.
    allow: [/net::ERR_ABORTED/, /\/api\/v1\/apps\/anewaaaaaab\/files\/4/, /Failed to load resource/],
    async run(t) {
      const { page, step } = t;
      const top = 'Cyberpunk 2077 - Ultimate Edition, v2.21 + All DLCs [FitGirl Repack]';
      const sizes = { 'MD5/QuickSFV.EXE': 1000, 'MD5/fitgirl-bins.md5': 90, 'fg-01.bin': 4000, 'fg-02.bin': 3000, 'setup.exe': 500 };
      const repack = folder(top, sizes);
      const name = W.prettyName(top);
      const held = (u) => new URL(u).pathname.endsWith('/apps/anewaaaaaab/files/4');
      try {
        await step("an installer's folder: its top folder is left out, setup.exe runs, and the name is the game's", async () => {
          await open(t);
          await page.click('#apps-add-first');
          await page.locator('#apps-add-sheet[open]').waitFor();
          assert.equal(await page.isVisible('#apps-pick-dir'), true, 'Choose a folder is there for installers too');
          await page.setInputFiles('#apps-dir', repack.dir);
          const shown = await texts(page.locator('#apps-picked-list .apps-file-path'));
          assert.deepEqual([...shown].sort(), Object.keys(sizes).sort());
          assert.equal(await page.inputValue('#apps-name'), name);
          assert.equal(name, 'Cyberpunk 2077 - Ultimate Edition');
          assert.equal(await page.isVisible('#apps-installer-field'), true);
          assert.equal(await page.inputValue('#apps-installer'), 'setup.exe');
          assert.deepEqual(await page.locator('#apps-installer option').evaluateAll((os) => os.map((o) => o.value)), ['setup.exe', 'MD5/QuickSFV.EXE']);
          // Away to Ready to run and back keeps the installer and the name.
          await page.check('input[name="kind"][value="portable"]');
          await page.check('input[name="kind"][value="installer"]');
          assert.equal(await page.inputValue('#apps-installer'), 'setup.exe');
          assert.equal(await page.inputValue('#apps-name'), name);
          await assertAxe(page, 'the add sheet with a folder');
        });
        await step('Add and upload sends the paths inside it; the last file hangs and a reload cuts it off', async () => {
          await page.route(held, () => {});
          const body = write(page, 'POST', '/apps');
          await page.click('#apps-add-go');
          const b = await body;
          assert.deepEqual([b.name, b.source, b.disk, b.installer, b.files_disk], [name, 'installer', '/var', 'setup.exe', undefined]);
          assert.deepEqual(Object.fromEntries(b.files.map((f) => [f.path, f.size])), sizes);
          await page.waitForRequest((r) => held(r.url()));
          page.once('dialog', (d) => d.accept());
          await page.reload();
          await t.ready();
          await page.unroute(held);
        });
        await step('the card asks for the folder again, and the same folder goes on from where it was', async () => {
          const c = card(page, name);
          await c.waitFor();
          assert.equal(await text(c.locator('.apps-line')), 'Choose the same folder to go on.');
          const put = request(page, 'PUT', '/apps/anewaaaaaab/files/4');
          const chooser = page.waitForEvent('filechooser');
          await c.getByRole('button', { name: `Choose the folder of ${name}` }).click();
          await (await chooser).setFiles(repack.dir);
          assert.equal(new URL((await put).url()).searchParams.get('offset'), '0');
          await lineOf(page, name, 'Once its tile shows, start it in Steam to run its installer.');
          assert.equal(await text(c.locator('.apps-hint')), W.INSTALL_HINT);
          assert.match(await text(c.locator('.apps-meta')), /^Installer · Ready to install · System drive$/);
          // Its MD5 list was checked before the installer could run.
          assert.equal(await c.locator('.apps-fact', { hasText: /^Checksums/ }).first().evaluate((el) => el.querySelector('dd').textContent), 'Files check out');
        });
      } finally {
        repack.gone();
      }
    },
  },
  {
    id: 'SYS-apps-archive-installer',
    ui: ['next'],
    preset: 'apps-archive',
    allow: REFUSED(400, 'PUT'),
    async run(t) {
      const { page, step } = t;
      const d = doc('apps-archive');
      const unpacking = need(d.apps.find((a) => a.source === 'installer-archive' && a.state === 'unpacking' && !a.job.total), "an installer's archive unpacking with only its bytes so far");
      const ready = need(d.apps.find((a) => a.source === 'installer-archive' && a.state === 'ready' && a.installers.length > 2), "an installer's archive unpacked, with installers to choose from");
      await step('an archive that unpacks with no total says how much so far, and its steps include the unpack', async () => {
        await open(t);
        const c = card(page, unpacking.name);
        // The fake goes on unpacking, so only the form of the words is fixed.
        assert.match(W.look(unpacking).bar.text, / so far$/);
        assert.match(await text(c.locator('.apps-bar-text')), /^\d+(\.\d)? [KMGT]?B so far$/);
        assert.equal(await text(c.locator('.apps-meta')), `${W.SOURCES['installer-archive']} · Unpacking · System drive`);
        assert.deepEqual(await texts(c.locator('.apps-step')), ['Upload, done', 'Unpack, next', 'In Steam', 'Install', 'Play']);
      });
      await step('Change installer lists its installers, the likeliest first, and saves the one chosen', async () => {
        const c = card(page, ready.name);
        assert.equal(await text(c.locator('.apps-hint')), W.INSTALL_HINT);
        await c.getByRole('button', { name: `Change installer for ${ready.name}` }).click();
        await page.locator('#apps-inst-sheet[open]').waitFor();
        assert.equal(await text(page.locator('#apps-inst-title')), `Installer of ${ready.name}`);
        assert.deepEqual(await page.locator('#apps-inst option').evaluateAll((os) => os.map((o) => o.value)), ready.installers);
        assert.equal(await page.inputValue('#apps-inst'), ready.installer);
        await assertAxe(page, 'the installer sheet open');
        await page.selectOption('#apps-inst', ready.installers[2]);
        const body = write(page, 'PUT', `/apps/${ready.id}`);
        await page.click('#apps-inst-go');
        assert.deepEqual(await body, { installer: ready.installers[2] });
        await closed(page, 'apps-inst-sheet');
        await until(page, ([n, i]) => [...document.querySelectorAll('.apps-card')].some((li) => li.querySelector('.apps-name').textContent === n && [...li.querySelectorAll('.apps-fact')].some((f) => f.textContent === `Installer${i}`)), [ready.name, ready.installers[2]]);
      });
      await step('the add sheet refuses a part of an archive, before anything is sent', async () => {
        await page.click('#apps-add');
        await page.locator('#apps-add-sheet[open]').waitFor();
        await page.setInputFiles('#apps-files', [file('Witcher 3.part2.rar', 64)]);
        await page.click('#apps-add-go');
        assert.equal(await text(page.locator('#apps-files-error')), W.MULTI_PART);
        await page.click('#apps-picked-sum .btn');
      });
      await step('one archive as an installer: the sheet says which kind is which, and the box finds the installer inside', async () => {
        await page.setInputFiles('#apps-files', [file('Witcher 3 [GOG].7z', 4096)]);
        assert.equal(await page.isVisible('#apps-kind-hint'), true);
        assert.match(await text(page.locator('#apps-kind-hint')), /The installer is inside the archive/);
        assert.match(await text(page.locator('#apps-picked-note')), new RegExp(`^${esc(W.ARCHIVE_HINT)}`));
        assert.equal(await page.inputValue('#apps-name'), 'Witcher 3');
        assert.equal(await page.isVisible('#apps-installer-field'), false);
        const body = write(page, 'POST', '/apps');
        await page.click('#apps-add-go');
        assert.deepEqual(await body, { name: 'Witcher 3', source: 'installer-archive', disk: '/var', files: [{ path: 'Witcher 3 [GOG].7z', size: 4096 }] });
        await closed(page, 'apps-add-sheet');
        await lineOf(page, 'Witcher 3', 'Once its tile shows, start it in Steam to run its installer.');
        const c = card(page, 'Witcher 3');
        assert.deepEqual(await texts(c.locator('.apps-step')), ['Upload, done', 'Unpack, done', 'In Steam, next', 'Install', 'Play']);
        assert.equal(await c.locator('.apps-fact', { hasText: /^Installer/ }).first().evaluate((el) => el.querySelector('dd').textContent), 'setup/setup.exe');
      });
    },
  },
  {
    id: 'SYS-apps-two-drives',
    ui: ['next'],
    preset: 'apps-split',
    async run(t) {
      const { page, step } = t;
      const d = doc('apps-split');
      const install = need(d.apps.find((a) => a.files_disk !== a.disk && a.phase === 'install' && !a.files_drive.connected), "an installer kept on a drive that isn't connected");
      const played = need(d.apps.find((a) => a.files_disk !== a.disk && a.phase === 'play' && !a.files_drive.connected), 'an installed game whose installer drive is away');
      await step("a card names both drives; the installer's drive away stops the install, not the game", async () => {
        await open(t);
        const c = card(page, install.name);
        assert.equal(await text(c.locator('.apps-meta')), `Installer · Drive not connected · Installer on ${install.files_drive.label} · Installs to System drive`);
        assert.equal(await text(c.locator('.apps-line')), `${install.files_drive.label}, which holds ${install.name}'s installer, isn't connected. Connect it to use ${install.name}.`);
        const p = card(page, played.name);
        assert.match(await text(p.locator('.apps-meta')), /· Ready to play ·/);
        assert.equal(await p.getByRole('button', { name: `Run installer again for ${played.name}` }).count(), 0, 'running it again would need the drive that is away');
        assert.equal(await p.locator('.apps-fact', { hasText: /^Installer on/ }).first().evaluate((el) => el.querySelector('dd').textContent), `${played.files_drive.label} (not connected)`);
      });
      await step('Remove names both folders', async () => {
        await card(page, played.name).getByRole('button', { name: `Remove ${played.name}` }).click();
        await page.locator('#confirm[open]').waitFor();
        assert.match(await text(page.locator('#confirm-body')), new RegExp(`^Its folders on the system drive and ${esc(played.files_drive.label)} are deleted, saves included`));
        await page.click('#confirm-cancel');
        await closed(page, 'confirm');
      });
      await step("an installer can be kept on another drive; a ready-to-run game can't", async () => {
        await page.click('#apps-add');
        await page.locator('#apps-add-sheet[open]').waitFor();
        assert.equal(await text(page.locator('#apps-disk-label')), 'Install to');
        assert.equal(await page.isVisible('#apps-files-disk-field'), true);
        assert.equal(await page.inputValue('#apps-files-disk'), '', 'Same drive at first');
        assert.equal(await page.locator('#apps-files-disk option[value="/var/mnt/USB"]').isDisabled(), true);
        await page.check('input[name="kind"][value="portable"]');
        assert.equal(await page.isVisible('#apps-files-disk-field'), false);
        assert.equal(await text(page.locator('#apps-disk-label')), 'Drive');
        await page.check('input[name="kind"][value="installer"]');
        await page.setInputFiles('#apps-files', [file('setup_hades_(77).exe', 2048), file('setup_hades_(77)-1.bin', 8192)]);
        await page.selectOption('#apps-files-disk', '/var/mnt/Games');
        await assertAxe(page, 'the add sheet with two drives');
        const body = write(page, 'POST', '/apps');
        await page.click('#apps-add-go');
        assert.deepEqual(await body, {
          name: 'Hades', source: 'installer', disk: '/var', files_disk: '/var/mnt/Games',
          files: [{ path: 'setup_hades_(77).exe', size: 2048 }, { path: 'setup_hades_(77)-1.bin', size: 8192 }], installer: 'setup_hades_(77).exe',
        });
        await closed(page, 'apps-add-sheet');
        await lineOf(page, 'Hades', 'Once its tile shows, start it in Steam to run its installer.');
        assert.equal(await text(card(page, 'Hades').locator('.apps-meta')), 'Installer · Ready to install · Installer on Games · Installs to System drive');
      });
    },
  },
  {
    id: 'SYS-apps-verify',
    ui: ['next'],
    preset: 'apps-verify',
    async run(t) {
      const { page, step } = t;
      const d = doc('apps-verify');
      const checking = need(d.apps.find((a) => a.job && a.job.kind === 'verify' && a.phase === 'install'), "an installer whose files are being checked");
      const bad = need(d.apps.find((a) => a.checked === 'damaged' && a.damaged.length === 1 && a.phase === 'install'), 'an installer with one damaged file');
      await step('the System row counts the damaged installer as needing attention', async () => {
        await open(t, '/system');
        await until(page, (w) => document.getElementById('sum-apps').textContent.trim() === w, W.rowLine(d)[0]);
        assert.match(W.rowLine(d)[0], /1 needs attention$/);
      });
      await step('a check shows its bytes and says why, with nothing to start or change', async () => {
        await open(t);
        const c = card(page, checking.name);
        assert.equal(await text(c.locator('.apps-meta')), `Installer · Checking files · ${checking.drive.label}`);
        // The fake goes on checking, so only the form of the bar's words is fixed.
        assert.match(await text(c.locator('.apps-bar-text')), new RegExp(`^\\d+(\\.\\d)? of ${esc(W.of(checking.job.total, checking.job.total).split(' of ')[1])}$`));
        assert.equal(await text(c.locator('.apps-line')), W.look(checking).line);
        assert.equal(await c.getByRole('button', { name: `Check files again of ${checking.name}` }).count(), 0);
        assert.equal(await c.getByRole('button', { name: `Rename ${checking.name}` }).count(), 0, 'no change while a job runs');
        assert.equal(await c.getByRole('button', { name: `Remove ${checking.name}` }).count(), 1, 'a removal stops the check');
      });
      await step('a damaged file is named, the card needs attention, and its installer is held back', async () => {
        const c = card(page, bad.name);
        assert.equal(await c.getAttribute('data-state'), 'fault');
        assert.equal(await c.locator('.apps-chip').isVisible(), true);
        assert.equal(await text(c.locator('.apps-line')), `${bad.damaged[0]} doesn't match its checksum. Remove ${bad.name} and add it again with a fresh copy.`);
        assert.equal(await c.locator('.apps-hint').isVisible(), false, 'no installer tips while it cannot run');
        await c.locator('.apps-more-summary').click();
        assert.equal(await c.locator('.apps-fact', { hasText: /^Checksums/ }).first().evaluate((el) => el.querySelector('dd').textContent), `${bad.damaged[0]} doesn't match`);
        await assertAxe(page, 'a damaged installer with its details open');
      });
      await step('Check files again checks them, and once they check out the installer can run', async () => {
        const c = card(page, bad.name);
        const post = request(page, 'POST', `/apps/${bad.id}/verify`);
        await c.getByRole('button', { name: `Check files again of ${bad.name}` }).click();
        await post;
        await lineOf(page, bad.name, `Start ${bad.name} in Steam to run its installer in your stream.`);
        assert.equal(await c.getAttribute('data-state'), '');
        assert.equal(await c.locator('.apps-chip').isVisible(), false);
        assert.equal(await c.locator('.apps-fact', { hasText: /^Checksums/ }).first().evaluate((el) => el.querySelector('dd').textContent), 'Files check out');
        // Checked again from Details now: the card's own actions are back to the install.
        await c.locator('.apps-more-keys').getByRole('button', { name: `Check files again of ${bad.name}` }).waitFor();
        assert.equal(await c.locator('.apps-actions').getByRole('button', { name: `Check files again of ${bad.name}` }).count(), 0);
      });
      await step('the other check ends the same way', async () => {
        await lineOf(page, checking.name, `Start ${checking.name} in Steam to run its installer in your stream.`, 20000);
        assert.equal(await card(page, checking.name).locator('.apps-progress').isVisible(), false);
      });
    },
  },
  {
    id: 'SYS-apps-setup',
    ui: ['next'],
    async run(t) {
      const { page, step } = t;
      const d = doc();
      const x = need(d.apps.find((a) => W.canAddSetup(a, d)), 'an installed app that takes a setup');
      const other = need(d.apps.find((a) => !W.installs(a)), 'an app that has no installer');
      const add = `Add a setup to ${x.name}`;
      await step('only an app that installs takes a setup, and Add a setup opens the sheet', async () => {
        await open(t);
        assert.equal(await card(page, other.name).getByRole('button', { name: `Add a setup to ${other.name}` }).count(), 0);
        await card(page, x.name).getByRole('button', { name: add }).click();
        await page.locator('#apps-setup-sheet[open]').waitFor();
        assert.equal(await text(page.locator('#apps-setup-title')), add);
        assert.match(await text(page.locator('#apps-setup-note')), /^An installer the app still needs/);
        assert.equal(await page.evaluate(() => document.activeElement.id), 'apps-setup-title', 'the ready-made list comes first');
        assert.deepEqual(await texts(page.locator('#apps-setup-ready-list .apps-option-name')), d.ready.map((r) => r.name));
        await assertAxe(page, 'the setup sheet open');
      });
      await step('the sheet says what is missing, and that an archive is no setup', async () => {
        await page.click('#apps-setup-go');
        assert.equal(await text(page.locator('#apps-setup-files-error')), W.plan([], 'installer').error);
        await page.setInputFiles('#apps-setup-files', [file('runtime.zip', 4096, 'application/zip')]);
        await page.click('#apps-setup-go');
        assert.match(await text(page.locator('#apps-setup-files-error')), /^A setup is an installer with its files, not an archive\./);
        await page.getByRole('button', { name: 'Clear the files' }).click();
        assert.equal(await page.isVisible('#apps-setup-picked'), false);
      });
      await step('two installers are listed, and the one chosen is the one that runs', async () => {
        await page.setInputFiles('#apps-setup-files', [file('windowsdesktop-runtime-8.0.11-win-x64.exe', 3000), file('vc_redist.x64.exe', 2000)]);
        assert.match(await text(page.locator('#apps-setup-picked-sum')), /^2 files · /);
        assert.deepEqual((await texts(page.locator('#apps-setup-installer option'))).sort(), ['vc_redist.x64.exe', 'windowsdesktop-runtime-8.0.11-win-x64.exe']);
        await page.selectOption('#apps-setup-installer', 'vc_redist.x64.exe');
      });
      await step('Add and upload sends it, uploads it and adds it; the tile runs it next', async () => {
        const body = write(page, 'POST', `/apps/${x.id}/setup`);
        const finish = request(page, 'POST', `/apps/${x.id}/setup/finish`);
        await page.click('#apps-setup-go');
        const sent = await body;
        assert.equal(sent.installer, 'vc_redist.x64.exe');
        assert.deepEqual(sent.files.slice().sort((p, q) => p.path.localeCompare(q.path)),
          [{ path: 'vc_redist.x64.exe', size: 2000 }, { path: 'windowsdesktop-runtime-8.0.11-win-x64.exe', size: 3000 }]);
        await closed(page, 'apps-setup-sheet');
        await finish;
        await notice(page, `vc_redist.x64.exe is added. It runs the next time you start ${x.name} in Steam.`);
        await lineOf(page, x.name, `Start ${x.name} in Steam to run vc_redist.x64.exe in your stream.`);
        const c = card(page, x.name);
        assert.match(await text(c.locator('.apps-meta')), /Ready to install/);
        assert.equal(await text(c.locator('.apps-hint')), `It installs into ${x.name}'s own Windows. When it closes, ${x.name} starts as before.`);
        assert.equal(await c.locator('.apps-progress').isVisible(), false);
        assert.equal(await c.getByRole('button', { name: add }).count(), 0, 'one setup at a time: it runs first');
      });
    },
  },
  {
    id: 'SYS-apps-ready',
    ui: ['next'],
    async run(t) {
      const { page, step } = t;
      const d = doc();
      const x = need(d.apps.find((a) => W.canAddSetup(a, d)), 'an installed app that takes a setup');
      const r = need(d.ready.find((e) => e.id === 'vcredist-x64'), 'the ready-made Visual C++');
      const c = card(page, x.name);
      await step('a ready-made setup is added with one press: VaporOS downloads it', async () => {
        await open(t);
        await c.getByRole('button', { name: `Add a setup to ${x.name}` }).click();
        await page.locator('#apps-setup-sheet[open]').waitFor();
        const row = page.locator('.apps-ready-row', { hasText: r.name });
        assert.equal(await text(row.locator('.apps-option-sub')), `${bytes(r.size)} · ${r.about}`);
        const body = write(page, 'POST', `/apps/${x.id}/setup`);
        await row.getByRole('button', { name: `Add ${r.name}` }).click();
        assert.deepEqual(await body, { ready: r.id });
        await closed(page, 'apps-setup-sheet');
        await lineOf(page, x.name, `VaporOS downloads ${r.name} and adds it to ${x.name}. You can close this page.`);
        assert.match(await text(c.locator('.apps-meta')), /Downloading a setup/);
        assert.equal(await c.getByRole('button', { name: /^Choose the file/ }).count(), 0, 'nothing for this browser to send');
        await c.getByRole('button', { name: `Cancel setup for ${x.name}` }).waitFor();
      });
      await step('once downloaded it is added by itself, and the tile installs it next', async () => {
        await lineOf(page, x.name, `Start ${x.name} in Steam to install ${r.name}.`);
        assert.match(await text(c.locator('.apps-meta')), /Ready to install/);
        assert.match(await text(c.locator('.apps-hint')), /^It installs by itself into /);
        assert.equal(await c.locator('.apps-progress').isVisible(), false);
        assert.equal(await c.getByRole('button', { name: `Cancel setup for ${x.name}` }).count(), 0);
      });
    },
  },
  {
    id: 'SYS-apps-ready-retry',
    ui: ['next'],
    preset: 'apps-fetch',
    async run(t) {
      const { page, step } = t;
      const d = doc('apps-fetch');
      const x = need(d.apps.find((a) => W.retry(a)), "an app with a ready-made setup whose download failed");
      const ad = W.adding(x, d);
      const c = card(page, x.name);
      const again = `Try again to download ${x.name}'s setup`;
      await step('a download that failed says so, on System and on the card, with what the box has', async () => {
        await open(t, '/system');
        await until(page, (w) => document.getElementById('sum-apps').textContent.trim() === w, W.rowLine(d)[0]);
        await open(t);
        assert.match(await text(c.locator('.apps-meta')), /Download failed/);
        assert.equal(await text(c.locator('.apps-line')), W.look(x, null, d).line);
        assert.equal(await text(c.locator('.apps-bar-text')), W.of(ad.received, ad.bytes));
        await assertAxe(page, 'a ready-made setup that failed to download');
      });
      await step('Try again downloads the rest and adds it', async () => {
        const fetched = request(page, 'POST', `/apps/${x.id}/setup/fetch`);
        await c.getByRole('button', { name: again }).click();
        await fetched;
        await lineOf(page, x.name, `VaporOS downloads ${ad.name} and adds it to ${x.name}. You can close this page.`);
        assert.equal(await c.getByRole('button', { name: again }).count(), 0);
        await lineOf(page, x.name, `Start ${x.name} in Steam to install ${ad.name}.`);
      });
    },
  },
  {
    id: 'SYS-apps-ready-cancel',
    ui: ['next'],
    preset: 'apps-fetch',
    async run(t) {
      const { page, step } = t;
      const d = doc('apps-fetch');
      const x = need(d.apps.find((a) => W.retry(a)), "an app with a ready-made setup whose download failed");
      const ad = W.adding(x, d);
      const c = card(page, x.name);
      await step('Cancel setup deletes what was downloaded and leaves the app as it was', async () => {
        await open(t);
        await c.getByRole('button', { name: `Cancel setup for ${x.name}` }).click();
        await page.locator('#confirm[open]').waitFor();
        assert.equal(await text(page.locator('#confirm-body')), `What VaporOS received of ${ad.name} is deleted. ${x.name} stays as it is.`);
        const del = request(page, 'DELETE', `/apps/${x.id}/setup`);
        await page.click('#confirm-ok');
        await del;
        await notice(page, `${ad.name} isn't added to ${x.name}.`);
        await lineOf(page, x.name, W.look({ ...x, adding: null }, null, d).line);
        await c.getByRole('button', { name: `Add a setup to ${x.name}` }).waitFor();
      });
    },
  },
  {
    id: 'SYS-apps-setup-cancel',
    ui: ['next'],
    preset: 'apps-setup',
    async run(t) {
      const { page, step } = t;
      const d = doc('apps-setup');
      const x = need(d.apps.find((a) => a.adding && a.adding.received < a.adding.bytes), 'an app with a setup half received');
      const ad = W.adding(x);
      const choose = `Choose the files of ${x.name}'s setup`;
      await step('the System row and the card say a setup is being added, with what the box has', async () => {
        await open(t, '/system');
        await until(page, (w) => document.getElementById('sum-apps').textContent.trim() === w, W.rowLine(d)[0]);
        await open(t);
        const c = card(page, x.name);
        assert.match(await text(c.locator('.apps-meta')), /Setup paused/);
        assert.equal(await text(c.locator('.apps-line')), W.look(x).line);
        assert.equal(await text(c.locator('.apps-bar-text')), W.of(ad.received, ad.bytes));
        assert.equal(await c.getByRole('button', { name: `Add a setup to ${x.name}` }).count(), 0);
        await assertAxe(page, 'a setup half received');
      });
      await step('files that are not the setup are refused', async () => {
        const chooser = page.waitForEvent('filechooser');
        await card(page, x.name).getByRole('button', { name: choose }).click();
        await (await chooser).setFiles([file('other.exe', 10)]);
        await notice(page, `Those aren't the files of ${x.name}'s setup. Choose the ones you added it with.`);
      });
      await step('Cancel setup asks first, deletes what was received and leaves the app as it was', async () => {
        const c = card(page, x.name);
        const cancel = `Cancel setup for ${x.name}`;
        await c.getByRole('button', { name: cancel }).click();
        await page.locator('#confirm[open]').waitFor();
        assert.equal(await text(page.locator('#confirm-title')), 'Cancel this setup?');
        assert.equal(await text(page.locator('#confirm-body')), `What VaporOS received of ${ad.name} is deleted. ${x.name} stays as it is.`);
        await page.click('#confirm-cancel');
        await closed(page, 'confirm');
        assert.match(await text(c.locator('.apps-meta')), /Setup paused/);
        await c.getByRole('button', { name: cancel }).click();
        const del = request(page, 'DELETE', `/apps/${x.id}/setup`);
        await page.click('#confirm-ok');
        await del;
        await notice(page, `${ad.name} isn't added to ${x.name}.`);
        await lineOf(page, x.name, W.look({ ...x, adding: null }).line);
        assert.equal(await c.locator('.apps-progress').isVisible(), false);
        await c.getByRole('button', { name: `Add a setup to ${x.name}` }).waitFor();
        assert.equal(await page.evaluate(() => document.activeElement.dataset.act), 'setup', 'focus goes to Add a setup');
      });
    },
  },
  {
    id: 'SYS-apps-pick',
    ui: ['next'],
    preset: 'apps-pick',
    allow: REFUSED(400, 'PUT'),
    async run(t) {
      const { page, step } = t;
      const d = doc('apps-pick');
      const x = need(d.apps.find((a) => a.state === 'ready' && a.phase === 'play' && !a.target && a.candidates.length > 1), 'an app with programs to choose from and none chosen');
      const c = card(page, x.name);
      await step('the card asks, and the sheet lists what the scan found, the likeliest first', async () => {
        await open(t);
        assert.equal(await text(c.locator('.apps-line')), `Choose what ${x.name} starts.`);
        await c.getByRole('button', { name: `Choose program for ${x.name}` }).click();
        await page.locator('#apps-pick-sheet[open]').waitFor();
        assert.equal(await text(page.locator('#apps-pick-title')), `What ${x.name} starts`);
        assert.deepEqual(await texts(page.locator('#apps-progs .apps-option-name')), [...x.candidates.map((k) => k.label), 'Another program']);
        assert.equal(await page.isChecked('#apps-progs input[value="0"]'), true);
        await assertAxe(page, 'the program sheet open');
      });
      await step("a shortcut's own arguments come with it, and Save sets it", async () => {
        const i = need(x.candidates.findIndex((k) => k.args.length), 'a candidate with arguments');
        const k = x.candidates[i];
        await page.check(`#apps-progs input[value="${i}"]`);
        assert.equal(await page.inputValue('#apps-args'), W.formatArgs(k.args));
        const body = write(page, 'PUT', `/apps/${x.id}`);
        await page.click('#apps-pick-go');
        assert.deepEqual(await body, { args: k.args, target: k.target, workdir: k.workdir });
        await closed(page, 'apps-pick-sheet');
        await lineOf(page, x.name, `Starts ${k.label} ${W.formatArgs(k.args)}.`);
      });
      await step('another program is checked here and by the box; "two words" stay one argument', async () => {
        await c.getByRole('button', { name: `Change program for ${x.name}` }).click();
        await page.locator('#apps-pick-sheet[open]').waitFor();
        await page.check('#apps-progs input[value="typed"]');
        await page.fill('#apps-typed', 'C:\\Games\\Other.exe');
        await page.click('#apps-pick-go');
        assert.equal(await text(page.locator('#apps-typed-error')), 'Use an .exe under pfx/drive_c/ or files/, with / between folders.');
        await page.fill('#apps-typed', 'pfx/drive_c/windows/notepad.exe');
        await page.fill('#apps-args', '');
        await page.click('#apps-pick-go');
        await until(page, () => !document.getElementById('apps-typed-error').hidden && /part of Wine/.test(document.getElementById('apps-typed-error').textContent));
        await page.fill('#apps-typed', 'pfx/drive_c/Games/Other.exe');
        await page.fill('#apps-args', '-w "two words"');
        const body = write(page, 'PUT', `/apps/${x.id}`);
        await page.click('#apps-pick-go');
        assert.deepEqual(await body, { args: ['-w', 'two words'], target: 'pfx/drive_c/Games/Other.exe' });
        await closed(page, 'apps-pick-sheet');
        await lineOf(page, x.name, 'Starts Other -w "two words".');
      });
      await step('Look again on an app where nothing was found says so in the sheet', async () => {
        const y = need(d.apps.find((a) => a.error === 'nothing-found'), 'an app whose scan found nothing');
        await card(page, y.name).getByRole('button', { name: `Choose program for ${y.name}` }).click();
        await page.locator('#apps-pick-sheet[open]').waitFor();
        assert.equal(await text(page.locator('#apps-pick-note')), `VaporOS found no program in ${y.name}. Look again, or type where it is.`);
        const scan = request(page, 'POST', `/apps/${y.id}/scan`);
        await page.click('#apps-rescan');
        await scan;
        assert.equal(await page.isVisible('#apps-typed-field'), true);
        await page.click('#apps-pick-sheet [data-close].btn');
        await closed(page, 'apps-pick-sheet');
      });
    },
  },
  {
    id: 'SYS-apps-rename',
    ui: ['next'],
    async run(t) {
      const { page, step } = t;
      const x = need(doc().apps.find((a) => a.state === 'ready'), 'a ready app');
      await step('Rename opens with the name, refuses an empty one, and saves a new one', async () => {
        await open(t);
        const b = card(page, x.name).getByRole('button', { name: `Rename ${x.name}` });
        await b.click();
        await page.locator('#apps-rename-sheet[open]').waitFor();
        assert.equal(await text(page.locator('#apps-rename-title')), `Rename ${x.name}`);
        assert.equal(await page.inputValue('#apps-rename-name'), x.name);
        await assertAxe(page, 'the rename sheet open');
        await page.fill('#apps-rename-name', '   ');
        await page.click('#apps-rename-go');
        assert.equal(await text(page.locator('#apps-rename-name-error')), 'Give it a name.');
        await page.fill('#apps-rename-name', `${x.name}: Remastered`);
        const body = write(page, 'PUT', `/apps/${x.id}`);
        await page.click('#apps-rename-go');
        assert.deepEqual(await body, { name: `${x.name}: Remastered` });
        await closed(page, 'apps-rename-sheet');
        await card(page, `${x.name}: Remastered`).waitFor();
      });
    },
  },
  {
    id: 'SYS-apps-remove',
    ui: ['next'],
    async run(t) {
      const { page, step } = t;
      const d = doc();
      const x = need(d.apps.find((a) => a.drive.label), 'an app on a game drive');
      await step('Remove asks first, naming the drive and the size, saves included', async () => {
        await open(t);
        await card(page, x.name).getByRole('button', { name: `Remove ${x.name}` }).click();
        await page.locator('#confirm[open]').waitFor();
        assert.equal(await text(page.locator('#confirm-title')), `Remove ${x.name}?`);
        const v = W.removeVars(x);
        assert.match(await text(page.locator('#confirm-body')), new RegExp(`^Its folder on ${esc(v.drive)} is deleted, saves included \\(${esc(v.size)}\\)\\.`));
        await page.click('#confirm-cancel');
        await closed(page, 'confirm');
        assert.equal(await card(page, x.name).count(), 1);
      });
      await step('Remove removes it, says so, and keeps focus on the list', async () => {
        await card(page, x.name).getByRole('button', { name: `Remove ${x.name}` }).click();
        const del = request(page, 'DELETE', `/apps/${x.id}`);
        await page.click('#confirm-ok');
        await del;
        await notice(page, `${x.name} is removed.`);
        await until(page, (n) => document.querySelectorAll('#apps-list > .apps-card').length === n, d.apps.length - 1);
        assert.equal(await card(page, x.name).count(), 0);
        assert.equal(await page.locator('#apps-list > .apps-card').count(), d.apps.length - 1);
        assert.equal(await page.evaluate(() => document.activeElement.classList.contains('apps-name')), true);
      });
    },
  },
  {
    id: 'SYS-apps-readd',
    ui: ['next'],
    preset: 'apps-pick',
    async run(t) {
      const { page, step } = t;
      const x = need(doc('apps-pick').apps.find((a) => a.steam.status === 'deleted'), 'an app whose tile was removed in Steam');
      await step('a tile removed in Steam is said, and Add to Steam again gives it a new one', async () => {
        await open(t);
        const c = card(page, x.name);
        assert.equal(await text(c.locator('.apps-line')), 'Its tile was removed from Steam. Add it again to play it.');
        const post = request(page, 'POST', `/apps/${x.id}/readd`);
        await c.getByRole('button', { name: `Add to Steam again for ${x.name}` }).click();
        await post;
        await notice(page, `${x.name} shows in Steam once Steam restarts.`);
        await until(page, (n) => [...document.querySelectorAll('.apps-card')].some((li) => li.querySelector('.apps-name').textContent === n && !li.querySelector('.apps-pending').hidden), x.name);
        assert.equal(await c.getByRole('button', { name: `Add to Steam again for ${x.name}` }).count(), 0);
        assert.equal(await text(page.locator('#apps-steam-note')), '1 new tile shows once Steam restarts.');
      });
    },
  },
  {
    id: 'SYS-apps-restart',
    ui: ['next'],
    preset: 'streaming',
    allow: REFUSED(409),
    async run(t) {
      const { page, step } = t;
      const x = need(doc('streaming').apps.find((a) => a.steam.status === 'pending' && a.target), 'an app ready to play whose tile waits for Steam');
      const c = card(page, x.name);
      await step('a session starts Steam, which adds the waiting tile: no note, and Start shows', async () => {
        await open(t);
        assert.equal(await page.isVisible('#apps-steam-note'), false);
        await c.getByRole('button', { name: `Start ${x.name}` }).waitFor();
      });
      await step('Restart Steam asks first, says the picture goes dark, and restarts it', async () => {
        await live(page);
        await page.click('#apps-steam');
        await page.locator('#confirm[open]').waitFor();
        assert.equal(await text(page.locator('#confirm-title')), 'Restart Steam?');
        assert.match(await text(page.locator('#confirm-body')), /the picture goes dark for a moment.*Steam's power menu has Restart Steam too\./);
        const post = request(page, 'POST', '/apps/restart-steam');
        await page.click('#confirm-ok');
        await post;
        await notice(page, "Steam is restarting. New tiles show once it's back.");
      });
      await step('Start starts the tile in the stream; while it runs, Restart Steam is refused', async () => {
        const post = request(page, 'POST', `/apps/${x.id}/start`);
        await c.getByRole('button', { name: `Start ${x.name}` }).click();
        await post;
        await notice(page, `Starting ${x.name} in your stream.`);
        await until(page, (n) => [...document.querySelectorAll('.apps-card')].some((li) => li.querySelector('.apps-name').textContent === n && li.hasAttribute('data-running')), x.name);
        assert.equal(await c.getByRole('button', { name: `Remove ${x.name}` }).count(), 0, 'no Remove while it runs');
        await page.click('#apps-steam');
        await page.click('#confirm-ok');
        await notice(page, 'A game is running. Quit it first.');
      });
    },
  },
];
