import { test, expect, type Page } from '@playwright/test';
import { execFileSync, spawn, type ChildProcess } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { OPERATOR, OTHER, STRANGER, asIdentity } from '../fixtures/identity';
import { portFromEnv } from '../fixtures/ports.mjs';
import { expectTapTargets } from '../fixtures/tap';

// New ingredients (ADR-00064): the operator decides about the ones the app was
// not sure of, and sees and undoes what it settled by itself. The shared server
// has none, and no LLM to judge them, so this spec seeds its own data directory
// with ingredients already judged (new-ingredients/seed/main.go) and starts its
// own gobbler on it, as the catalog spec does. Loopback only, throwaway data.
const bin = process.env.GOBBLER_E2E_BIN;
if (!bin) throw new Error('GOBBLER_E2E_BIN is not set; run through `make e2e`');

const port = await portFromEnv(process.env, 'GOBBLER_E2E_NEW_INGREDIENTS_PORT');
const origin = `http://127.0.0.1:${port}`;
const repoRoot = fileURLToPath(new URL('../..', import.meta.url));

let dataDir = '';
let server: ChildProcess | undefined;
let ids: Record<string, number>;

test.use({ baseURL: origin });
test.describe.configure({ mode: 'serial' });

test.beforeAll(async () => {
  const stale = await fetch(`${origin}/healthz`).then(() => true, () => false);
  if (stale) throw new Error(`something already listens on ${origin}; set GOBBLER_E2E_NEW_INGREDIENTS_PORT`);
  dataDir = mkdtempSync(join(tmpdir(), 'gobbler-e2e-new-ingredients-'));
  ids = JSON.parse(execFileSync('go', ['run', './e2e/operator/new-ingredients/seed', dataDir], { cwd: repoRoot, encoding: 'utf8' }));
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
    if (Date.now() > deadline) throw new Error('the new ingredients server did not start');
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

test.describe('nobody but the operator', () => {
  for (const who of [STRANGER, OTHER]) {
    test(`${who} is refused`, async ({ browser }) => {
      const ctx = await browser.newContext({ baseURL: origin, ...asIdentity(who) });
      try {
        const res = await ctx.request.get('/operator/new-ingredients');
        expect(res.status()).toBe(403);
        expect(await res.text()).not.toContain('roma tomato');
        expect((await ctx.request.post(`/operator/new-ingredients/${ids['roma tomato']}/separate`)).status()).toBe(403);
      } finally {
        await ctx.close();
      }
    });
  }
});

test.describe('the operator', () => {
  test.use(asIdentity(OPERATOR));
  const card = (page: Page, name: string) => page.getByTestId('waiting-ingredient').filter({ has: page.getByRole('heading', { name, exact: true }) });
  const settled = (page: Page, name: string) => page.getByTestId('automatic-row').filter({ hasText: name });

  test('sees on the menu how many wait, and each with its question', async ({ page }) => {
    await page.goto('/operator');
    const menu = page.getByRole('button', { name: 'More sections, 3 waiting' });
    await expect(menu.getByTestId('menu-waiting')).toHaveText('3');
    await menu.click();
    await expect(page.getByRole('link', { name: 'Operator, 3 ingredients waiting for a decision' })).toBeVisible();

    await page.goto('/operator/new-ingredients');
    await expect(page.getByTestId('waiting-count')).toHaveText('3');
    await expect(card(page, 'roma tomato')).toContainText('Is this the same as tomato?');
    await expect(card(page, 'roma tomato')).toContainText('in 1 recipe');
    const paprika = card(page, 'hot smoked paprika');
    await expect(paprika.getByLabel('Aisle')).toHaveValue('spices & seasonings');
    await expect(paprika.getByLabel('USDA food').locator('option:checked')).toHaveText('Spices, paprika?');
    await expect(paprika.getByTestId('cup-weight')).toHaveText('109 g');
    // The weight follows the food.
    await paprika.getByLabel('USDA food').selectOption({ label: 'Not in USDA' });
    await expect(paprika.getByTestId('cup-weight')).toHaveText('');
    await expect(page.locator('main')).not.toContainText('Dev household');
  });

  test('sees what was settled without a person', async ({ page }) => {
    await page.goto('/operator/new-ingredients');
    await expect(settled(page, 'golden mountain sauce')).toContainText('288 g');
    await expect(settled(page, 'gochujang')).toContainText('Not in USDA');
    await expect(settled(page, 'freshly cracked black pepper')).toContainText('Same as black pepper');
  });

  test('on a phone Edit and Undo sit beside the name, with no sideways scrolling', async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto('/operator/new-ingredients');
    for (const [name, action] of [['golden mountain sauce', /^Edit/], ['freshly cracked black pepper', /^Undo/]] as const) {
      const control = settled(page, name).locator('.act').locator('a, button');
      await expect(control).toHaveAccessibleName(action);
      const box = (await control.boundingBox())!;
      expect(box.x, name).toBeGreaterThanOrEqual(0);
      expect(box.x + box.width, name).toBeLessThanOrEqual(390);
      expect(box.height, name).toBeGreaterThanOrEqual(44);
    }
    const panel = page.getByTestId('automatic').locator('.panel');
    expect(await panel.evaluate((el) => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(0);
    expect(await expectTapTargets(page)).toBeGreaterThan(5);
  });

  test('keeps one private: it leaves the list and only its household has it', async ({ page, browser }) => {
    await page.goto('/operator/new-ingredients');
    await card(page, "rosa's red sauce").getByRole('button', { name: 'Keep private' }).click();
    await expect(card(page, "rosa's red sauce")).toHaveCount(0);
    await expect(page.getByTestId('waiting-count')).toHaveText('2');
    for (const [who, rows] of [['dev@localhost', 1], [OTHER, 0]] as const) {
      const ctx = await browser.newContext({ baseURL: origin, ...asIdentity(who) });
      try {
        const p = await ctx.newPage();
        await p.goto('/catalog?q=red+sauce');
        await expect(p.getByTestId('all-row').filter({ hasText: "rosa's red sauce" }), who).toHaveCount(rows);
      } finally {
        await ctx.close();
      }
    }
  });

  test('every control is at least 44px tall', async ({ page }) => {
    await page.goto('/operator/new-ingredients');
    await card(page, 'hot smoked paprika').getByText('Same as another ingredient').click();
    expect(await expectTapTargets(page)).toBeGreaterThan(5);
  });

  test('undoes a merge, which then asks', async ({ page }) => {
    await page.goto('/operator/new-ingredients');
    await settled(page, 'freshly cracked black pepper').getByRole('button', { name: /^Undo/ }).click();
    await expect(page.getByTestId('waiting-count')).toHaveText('3');
    await expect(settled(page, 'freshly cracked black pepper')).toHaveCount(0);
    const pepper = card(page, 'freshly cracked black pepper');
    await expect(pepper).toContainText('Is this the same as black pepper?');
    await expect(pepper).toContainText('in 1 recipe');
    await pepper.getByRole('button', { name: 'Same as black pepper' }).click();
    await expect(page.getByTestId('waiting-count')).toHaveText('2');
  });

  test('decides each one in place, and nothing is left on the menu', async ({ page }) => {
    await page.goto('/operator/new-ingredients');
    await card(page, 'roma tomato').getByRole('button', { name: 'Keep it separate' }).click();
    await expect(card(page, 'roma tomato')).toHaveCount(1);
    await expect(card(page, 'roma tomato').getByLabel('Aisle')).toHaveValue('produce');

    const other = card(page, 'roma tomato');
    await other.getByText('Same as another ingredient').click();
    await other.getByLabel('Ingredient').fill('nothing we have');
    await other.getByRole('button', { name: 'Merge' }).click();
    await expect(card(page, 'roma tomato').getByTestId('problem')).toBeVisible();
    await card(page, 'roma tomato').getByRole('button', { name: 'Add to catalog' }).click();
    await expect(page.getByTestId('waiting-count')).toHaveText('1');

    await card(page, 'hot smoked paprika').getByRole('button', { name: 'Add to catalog' }).click();
    await expect(page.getByTestId('none-waiting')).toBeVisible();
    await expect(page.getByRole('button', { name: 'More sections', exact: true })).toBeVisible();
  });
});

test('a household reads them all, with nothing to review', async ({ browser }) => {
  const other = await browser.newContext({ baseURL: origin, ...asIdentity(OTHER) });
  try {
    const page = await other.newPage();
    for (const name of ['roma tomato', 'hot smoked paprika', 'golden mountain sauce', 'gochujang']) {
      await page.goto(`/catalog?q=${encodeURIComponent(name)}`);
      await expect(page.getByTestId('all-row').filter({ hasText: name })).toHaveCount(1);
    }
    await expect(page.locator('main').getByRole('button')).toHaveCount(0);
    await expect(page.getByTestId('menu-waiting')).toHaveCount(0);
  } finally {
    await other.close();
  }
});
