// Flows over System › Apps (docs/CONTRACTS.md "Apps"): adding an app from
// files this browser picks, its upload in chunks and what the box does with
// it next (unpack, scan), an upload cut short and resumed from what the box
// has, choosing what an app starts, renaming, removing with its folder, Add
// to Steam again, and Restart Steam with Start in the stream. The words a
// card shows come from the fixtures through apps-words.js, the page's own
// pure module. The IDs have no parity row (BEYOND_PARITY in e2e/parity.mjs):
// the eight-page UI never had apps. See legacy.spec.mjs for the flow format.

import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

import { assertAxe } from '../lib/checks.mjs';
import { closed, request, write } from '../lib/dev.mjs';
import { mergePatch } from '../../../../internal/web/jstest/lib/fixtures.mjs';
import * as W from '../../../../internal/web/static/js/apps-words.js';

const FIXTURES = join(dirname(fileURLToPath(import.meta.url)), '..', '..', '..', '..', 'internal', 'web', 'fixtures');
const json = (p) => JSON.parse(readFileSync(join(FIXTURES, p), 'utf8'));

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
        assert.deepEqual(await body, { name: 'Celeste', source: 'zip', disk: '/var', files: [{ path: 'setup_Celeste_(1234).zip', size: 4096 }] });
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
