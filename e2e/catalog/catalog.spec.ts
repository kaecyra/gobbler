import { test, expect } from '@playwright/test';
import { execFileSync, spawn, type ChildProcess } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { OPERATOR, OTHER, asIdentity } from '../fixtures/identity';
import { portFromEnv } from '../fixtures/ports.mjs';
import { expectTapTargets } from '../fixtures/tap';

// The catalog page needs ingredients of the household's own and a recipe that uses one,
// which the shared server of the suite does not have. This spec seeds its own
// data directory through the real catalog and store (seed/main.go), starts its
// own gobbler on it in dev-auth mode, and drives the page through a browser.
// Loopback only, throwaway data.
const bin = process.env.GOBBLER_E2E_BIN;
if (!bin) throw new Error('GOBBLER_E2E_BIN is not set; run through `make e2e`');

const port = await portFromEnv(process.env, 'GOBBLER_E2E_CATALOG_PORT');
const origin = `http://127.0.0.1:${port}`;
const repoRoot = fileURLToPath(new URL('../..', import.meta.url));

let dataDir = '';
let server: ChildProcess | undefined;
let ids: { edit: number; source: number; target: number; recipe: number; tin: number };

test.use({ baseURL: origin });
// One server per file, and the tests build on each other's data.
test.describe.configure({ mode: 'serial' });

test.beforeAll(async () => {
  const stale = await fetch(`${origin}/healthz`).then(() => true, () => false);
  if (stale) throw new Error(`something already listens on ${origin}; set GOBBLER_E2E_CATALOG_PORT`);
  dataDir = mkdtempSync(join(tmpdir(), 'gobbler-e2e-catalog-'));
  ids = JSON.parse(execFileSync('go', ['run', './e2e/catalog/seed', dataDir], { cwd: repoRoot, encoding: 'utf8' }));
  server = spawn(bin, ['serve'], {
    env: {
      PATH: process.env.PATH ?? '',
      GOBBLER_LISTEN_ADDR: `127.0.0.1:${port}`,
      GOBBLER_DATA_DIR: dataDir,
      GOBBLER_LOG_LEVEL: 'warn',
      GOBBLER_DEV_AUTH_BYPASS: 'true',
      GOBBLER_OPERATOR_EMAILS: OPERATOR,
    },
    stdio: 'inherit',
  });
  const deadline = Date.now() + 20_000;
  for (;;) {
    try {
      if ((await fetch(`${origin}/healthz`)).ok) break;
    } catch {
      // not listening yet
    }
    if (Date.now() > deadline) throw new Error('the catalog server did not start');
    await new Promise((r) => setTimeout(r, 100));
  }
});

test.afterAll(async () => {
  if (server && server.exitCode === null) {
    const exited = new Promise((resolve) => server!.once('exit', resolve));
    server.kill('SIGTERM');
    await exited;
  }
  if (dataDir) rmSync(dataDir, { recursive: true, force: true });
});

test('lists every ingredient with nothing to review, and finds one', async ({ page }) => {
  const res = await page.goto('/catalog');
  expect(res?.status()).toBe(200);
  await expect(page.getByRole('heading', { name: 'Ingredients', level: 1 })).toBeVisible();
  const row = (name: string) => page.getByTestId('all-row').filter({ has: page.getByRole('link', { name, exact: true }) });
  // The recipe names dillweed on two lines: one recipe, counted once.
  await expect(row('e2e dillweed').getByTestId('used-in')).toHaveText('1 recipe');
  await expect(row('e2e fresh dill').getByTestId('used-in')).toHaveText('Unused');
  await expect(row('e2e dill')).toContainText('Produce');
  // A new ingredient sits among the rest: the page asks nothing (ADR-00064).
  await expect(page.locator('main')).not.toContainText(/review/i);
  await expect(page.locator('main').getByRole('button')).toHaveCount(0);

  await page.getByRole('searchbox', { name: 'Find an ingredient' }).fill('e2e fresh');
  await page.keyboard.press('Enter');
  await expect(page).toHaveURL(/q=e2e(\+|%20)fresh/);
  await expect(page.getByTestId('all-row')).toHaveCount(1);
});

test('rejects an invalid density inline, then edits', async ({ page }) => {
  await page.goto(`/catalog/${ids.edit}`);
  await page.getByLabel('Density (grams per millilitre)').fill('heavy');
  await page.getByRole('button', { name: 'Save' }).click();
  await expect(page.getByTestId('density-error')).toBeVisible();
  await expect(page.getByLabel('Density (grams per millilitre)')).toHaveValue('heavy');

  await page.getByLabel('Name').fill('');
  await page.getByLabel('Density (grams per millilitre)').fill('0.5');
  await page.getByLabel('Name').evaluate((el) => el.removeAttribute('required'));
  await page.getByRole('button', { name: 'Save' }).click();
  await expect(page.getByTestId('name-error')).toBeVisible();

  await page.getByLabel('Name').fill('e2e dill');
  await page.getByLabel('Aliases').fill('e2e dills\ne2e dill sprig');
  await page.getByRole('button', { name: 'Save' }).click();
  await expect(page).toHaveURL(/\/catalog$/);
  // Its new alias finds it.
  await page.goto('/catalog?q=e2e+dill+sprig');
  await expect(page.getByTestId('all-row')).toHaveCount(1);
});

test('an alias that belongs to another ingredient is refused inline', async ({ page }) => {
  await page.goto(`/catalog/${ids.edit}`);
  await page.getByLabel('Aliases').fill('e2e fresh dill');
  await page.getByRole('button', { name: 'Save' }).click();
  await expect(page.getByTestId('form-error')).toContainText('already used by');
});

// The overlay (ADR-00018): the ingredients above are the dev household's own;
// the seeded catalog is central, which a household reads and customises.

test('a central ingredient is read-only apart from the household\'s own aliases and aisle', async ({ page }) => {
  await page.goto('/catalog?q=onion');
  await page.getByRole('link', { name: 'onion', exact: true }).click();
  await expect(page.getByTestId('central-note')).toBeVisible();
  await expect(page.getByLabel('Name')).toHaveAttribute('readonly', '');

  const aliases = page.getByLabel('Aliases');
  await aliases.fill((await aliases.inputValue()) + '\ne2e bulb');
  await page.getByRole('button', { name: 'Save' }).click();
  await expect(page).toHaveURL(/\/catalog$/);
  await page.goto('/catalog?q=e2e+bulb');
  await expect(page.getByTestId('all-row')).toHaveCount(1);
  await expect(page.getByTestId('all-row')).toContainText('onion');
});

test('another household sees nothing of an ingredient it does not own', async ({ browser }) => {
  const other = await browser.newContext({ baseURL: origin, ...asIdentity(OTHER) });
  try {
    expect((await other.request.get(`/catalog/${ids.edit}`)).status()).toBe(404);
    expect((await other.request.post(`/catalog/${ids.edit}`, { form: { name: 'e2e hijack', aisle: 'x' } })).status()).toBe(404);
    const list = await other.request.get('/catalog');
    expect(await list.text()).not.toContain('e2e dill');
  } finally {
    await other.close();
  }
});

// The sized flag (ADR-00019): the operator sets it on catalog equipment, and a
// scaled recipe view then hints at a larger pan on that equipment only when scaled up.
test.describe('equipment sized flag', () => {
  const hint = 'may need a larger pan';

  test('a household member cannot reach the equipment review or set the flag', async ({ browser }) => {
    const ctx = await browser.newContext({ baseURL: origin, ...asIdentity(OTHER) });
    try {
      expect((await ctx.request.get('/operator/equipment')).status()).toBe(403);
      expect((await ctx.request.post(`/operator/equipment/${ids.tin}/sized`, { form: { sized: '1' } })).status()).toBe(403);
    } finally {
      await ctx.close();
    }
    const dev = await browser.newContext({ baseURL: origin });
    try {
      expect((await dev.request.get('/operator/equipment')).status()).toBe(403);
      // The refused attempts changed nothing: the scaled view still has no hint.
      const view = await dev.request.get(`/recipes/${ids.recipe}?scale=2`);
      expect(await view.text()).not.toContain(hint);
    } finally {
      await dev.close();
    }
  });

  test('the operator sets the flag and the scaled view hints, then clears it', async ({ browser }) => {
    const op = await browser.newContext({ baseURL: origin, ...asIdentity(OPERATOR) });
    const member = await browser.newContext({ baseURL: origin });
    try {
      const page = await op.newPage();
      await page.goto('/operator/equipment');
      await expect(page.getByRole('heading', { name: 'Equipment catalog', level: 1 })).toBeVisible();
      const row = page.getByTestId('equipment-row').filter({ hasText: 'e2e roasting tin' });
      await expect(row.getByTestId('sized-state')).toHaveText('Not sized');
      await row.getByRole('button', { name: 'Mark e2e roasting tin sized' }).click();
      await expect(page).toHaveURL(/\/operator\/equipment$/);
      await expect(page.getByTestId('equipment-row').filter({ hasText: 'e2e roasting tin' }).getByTestId('sized-state')).toHaveText('Sized');

      const memberPage = await member.newPage();
      await memberPage.goto(`/recipes/${ids.recipe}?scale=2`);
      await expect(memberPage.getByTestId('equipment-hint')).toHaveText(`(${hint})`);
      // Unscaled, the same sized equipment has no hint.
      await memberPage.goto(`/recipes/${ids.recipe}`);
      await expect(memberPage.getByTestId('equipment')).toContainText('e2e roasting tin');
      await expect(memberPage.getByTestId('equipment-hint')).toHaveCount(0);
      // Scaled down, there is no larger pan to hint at either.
      await memberPage.goto(`/recipes/${ids.recipe}?scale=1/2`);
      await expect(memberPage.getByTestId('equipment')).toContainText('e2e roasting tin');
      await expect(memberPage.getByTestId('equipment-hint')).toHaveCount(0);

      await page.getByTestId('equipment-row').filter({ hasText: 'e2e roasting tin' }).getByRole('button', { name: 'Clear sized on e2e roasting tin' }).click();
      await expect(page.getByTestId('equipment-row').filter({ hasText: 'e2e roasting tin' }).getByTestId('sized-state')).toHaveText('Not sized');
      await memberPage.goto(`/recipes/${ids.recipe}?scale=2`);
      await expect(memberPage.getByTestId('equipment')).toContainText('e2e roasting tin');
      await expect(memberPage.getByTestId('equipment-hint')).toHaveCount(0);
    } finally {
      await op.close();
      await member.close();
    }
  });
});

test('the catalog pages keep every control at least 44px tall', async ({ page }) => {
  for (const path of ['/catalog', `/catalog/${ids.edit}`]) {
    await page.goto(path);
    expect(await expectTapTargets(page), path).toBeGreaterThan(1);
  }
});

test('the equipment catalog keeps every control at least 44px tall', async ({ browser, baseURL }) => {
  const ctx = await browser.newContext({ baseURL, ...asIdentity(OPERATOR) });
  const page = await ctx.newPage();
  await page.goto('/operator/equipment');
  expect(await expectTapTargets(page)).toBeGreaterThan(0);
  await ctx.close();
});

// The aisle field's suggestions (issue #508). A native datalist offers only the
// entries matching the text already in the box, so an item in "produce" offered
// "produce" alone under a dropdown arrow. The page draws the editor's list
// instead (suggest.js): every aisle on open, narrowing as the person types.
test('the aisle field lists every aisle, narrows as typed, and still saves a new one', async ({ page }) => {
  await page.goto(`/catalog/${ids.edit}`);
  const aisle = page.locator('#aisle');
  await expect(aisle).toHaveValue('produce');
  await aisle.click();
  const list = page.getByRole('listbox', { name: 'Aisle' });
  await expect(list).toBeVisible();
  const options = list.getByRole('option');
  const all = (await options.allTextContents()).map((t) => t.trim());
  expect(all.length).toBeGreaterThan(1);
  expect(all).toContain('produce');
  expect(all.some((t) => !t.includes('produce'))).toBe(true);

  await aisle.fill('PROD');
  const narrowed = (await options.allTextContents()).map((t) => t.trim());
  expect(narrowed.length).toBeLessThan(all.length);
  expect(narrowed.every((t) => t.toLowerCase().includes('prod'))).toBe(true);

  // Escape closes the list and keeps what was typed; Enter on a highlighted
  // option picks it instead of submitting the form.
  await page.keyboard.press('Escape');
  await expect(list).toBeHidden();
  await expect(aisle).toHaveValue('PROD');
  await aisle.fill('');
  const posts: string[] = [];
  page.on('request', (r) => { if (r.method() === 'POST') posts.push(r.url()); });
  await page.keyboard.press('ArrowDown');
  await page.keyboard.press('Enter');
  await expect(aisle).toHaveValue(all[0]);
  // A submit would post the form and navigate away; give it the time to start.
  await page.waitForLoadState('load');
  await page.waitForTimeout(300);
  expect(posts).toEqual([]);
  await expect(page).toHaveURL(new RegExp(`/catalog/${ids.edit}$`));
  await expect(list).toBeHidden();

  // The field stays free text: an aisle that is not in the list saves.
  await aisle.fill('e2e new aisle');
  await page.getByRole('button', { name: 'Save' }).click();
  await expect(page).toHaveURL(/\/catalog$/);
  await page.goto(`/catalog/${ids.edit}`);
  await expect(page.locator('#aisle')).toHaveValue('e2e new aisle');
});
