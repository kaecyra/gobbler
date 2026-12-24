import { test, expect, request as pwRequest, type Page } from '@playwright/test';
import { execFileSync, spawn, type ChildProcess } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { asIdentity, OTHER } from '../fixtures/identity';
import { portFromEnv } from '../fixtures/ports.mjs';

// The shopping pages need recipes that share an ingredient, which the shared
// server of the suite does not have. This spec seeds its own data directory
// through the real catalog and store (seed/main.go), starts its own gobbler on
// it in dev-auth mode, and drives the pages through browsers. Loopback only,
// throwaway data.
const bin = process.env.GOBBLER_E2E_BIN;
if (!bin) throw new Error('GOBBLER_E2E_BIN is not set; run through `make e2e`');

const port = await portFromEnv(process.env, 'GOBBLER_E2E_SHOPPING_PORT');
const origin = `http://127.0.0.1:${port}`;
const repoRoot = fileURLToPath(new URL('../..', import.meta.url));

let dataDir = '';
let server: ChildProcess | undefined;
let ids: { flour: number; milk: number; salt: number; pancakes: number; waffles: number; garnish: number; basil: number };
let listID = 0;

test.use({ baseURL: origin });
// One server per file, and the tests build on each other's data.
test.describe.configure({ mode: 'serial' });

test.beforeAll(async () => {
  const stale = await fetch(`${origin}/healthz`).then(() => true, () => false);
  if (stale) throw new Error(`something already listens on ${origin}; set GOBBLER_E2E_SHOPPING_PORT`);
  dataDir = mkdtempSync(join(tmpdir(), 'gobbler-e2e-shopping-'));
  ids = JSON.parse(execFileSync('go', ['run', './e2e/shopping/seed', dataDir], { cwd: repoRoot, encoding: 'utf8' }));
  server = spawn(bin, ['serve'], {
    env: {
      PATH: process.env.PATH ?? '',
      GOBBLER_LISTEN_ADDR: `127.0.0.1:${port}`,
      GOBBLER_DATA_DIR: dataDir,
      GOBBLER_LOG_LEVEL: 'warn',
      GOBBLER_DEV_AUTH_BYPASS: 'true',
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
    if (Date.now() > deadline) throw new Error('the shopping server did not start');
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

const item = (page: Page, name: string) => page.getByTestId('item').filter({ hasText: name });

async function addRecipe(page: Page, name: string, multiplier = '1') {
  const form = page.getByTestId('add-recipe');
  await form.getByLabel('Recipe').selectOption({ label: name });
  await form.getByLabel('Multiplier').fill(multiplier);
  await form.getByRole('button', { name: 'Add recipe' }).click();
}

test('creates a list and shows it empty', async ({ page }) => {
  const res = await page.goto('/shopping');
  expect(res?.status()).toBe(200);
  await expect(page.getByTestId('lists-empty')).toBeVisible();
  await page.getByLabel('New list').fill('E2E Week');
  await page.getByRole('button', { name: 'Create' }).click();
  await expect(page).toHaveURL(/\/shopping\/\d+$/);
  listID = Number(page.url().split('/').pop());
  await expect(page.getByRole('heading', { name: 'E2E Week', level: 1 })).toBeVisible();
  await expect(page.getByTestId('list-empty')).toBeVisible();
  await expect(page.getByTestId('entries-empty')).toBeVisible();
});

test('serves its script and stylesheet from the binary', async ({ request }) => {
  const js = await request.get('/shopping/shopping.js');
  expect(js.status()).toBe(200);
  expect(js.headers()['content-type']).toContain('javascript');
  expect((await request.get('/shopping/phone-view.js')).status()).toBe(200);
  expect((await request.get('/shopping/shopping.css')).status()).toBe(200);
});

test('builds a list from two recipes and merges the shared ingredient', async ({ page }) => {
  await page.goto(`/shopping/${listID}`);
  // A multiplier that is not a positive number is explained next to the form.
  await addRecipe(page, 'E2E Pancakes', 'lots');
  await expect(page.getByTestId('problem')).toContainText('multiplier');
  await expect(page.getByTestId('entries-empty')).toBeVisible();

  await addRecipe(page, 'E2E Pancakes');
  await addRecipe(page, 'E2E Waffles');
  await expect(page.getByTestId('entry')).toHaveCount(2);

  const flour = item(page, 'e2e flour');
  await expect(flour).toHaveCount(1);
  await expect(flour.getByTestId('item-amount')).toHaveText(/^3\s*cup/);
  await expect(flour.getByTestId('item-sources')).toHaveText('E2E Pancakes, E2E Waffles');
  await expect(item(page, 'e2e milk').getByTestId('item-amount')).toHaveText(/^2\s*cup/);
  // Items sit under their aisle.
  await expect(page.getByTestId('aisle-name')).toContainText(['baking', 'dairy', 'spices']);

  // Adding the same recipe again is explained, not an error page.
  await addRecipe(page, 'E2E Pancakes');
  await expect(page.getByTestId('problem')).toContainText('already on the list');
});

test('adjusts a multiplier and removes a recipe', async ({ page }) => {
  await page.goto(`/shopping/${listID}`);
  const pancakes = page.getByTestId('entry').filter({ hasText: 'E2E Pancakes' });
  await pancakes.getByLabel('Multiplier').fill('0');
  await pancakes.getByRole('button', { name: 'Update' }).click();
  await expect(page.getByTestId('problem')).toContainText('above zero');

  await pancakes.getByLabel('Multiplier').fill('2');
  await pancakes.getByRole('button', { name: 'Update' }).click();
  await expect(item(page, 'e2e flour').getByTestId('item-amount')).toHaveText(/^4\s*cup/);

  const waffles = page.getByTestId('entry').filter({ hasText: 'E2E Waffles' });
  await waffles.getByRole('button', { name: 'Remove E2E Waffles' }).click();
  await expect(page.getByTestId('entry')).toHaveCount(1);
  await expect(item(page, 'e2e flour').getByTestId('item-amount')).toHaveText(/^2\s*cup/);
  await addRecipe(page, 'E2E Waffles');
  await expect(item(page, 'e2e flour').getByTestId('item-amount')).toHaveText(/^4\s*cup/);
});

test('adds manual items, free text and from the catalog', async ({ page }) => {
  await page.goto(`/shopping/${listID}`);
  const form = page.getByTestId('add-manual');
  await form.getByRole('button', { name: 'Add item' }).click();
  await expect(page.getByTestId('problem')).toContainText('needs a name');

  await form.getByLabel('Item', { exact: true }).fill('E2E paper towels');
  await form.getByRole('button', { name: 'Add item' }).click();
  await expect(item(page, 'E2E paper towels')).toHaveCount(1);
  await expect(item(page, 'E2E paper towels').getByTestId('item-sources')).toHaveText('added by hand');

  await page.getByTestId('add-manual').getByLabel('or catalog ingredient').selectOption({ label: 'e2e milk' });
  await page.getByTestId('add-manual').getByLabel('Quantity').fill('1');
  await page.getByTestId('add-manual').getByLabel('Unit').selectOption('cup');
  await page.getByTestId('add-manual').getByRole('button', { name: 'Add item' }).click();
  await expect(item(page, 'e2e milk').getByTestId('item-amount')).toHaveText(/^4\s*cup/);

  // Remove the milk again.
  await page.getByTestId('manual-item').filter({ hasText: 'e2e milk' }).getByRole('button').click();
  await expect(item(page, 'e2e milk').getByTestId('item-amount')).toHaveText(/^3\s*cup/);
});

test('leaves pantry items off the list and adds one back', async ({ page, request }) => {
  await page.goto(`/shopping/${listID}`);
  await expect(item(page, 'e2e salt')).toHaveCount(1);

  await page.goto('/shopping/pantry');
  await expect(page.getByTestId('pantry-empty')).toBeVisible();
  await page.getByLabel('Find an ingredient').fill('SALT');
  await page.getByRole('button', { name: 'Search' }).click();
  await page.getByTestId('match').getByRole('button', { name: 'Add e2e salt to the pantry' }).click();
  await expect(page.getByTestId('pantry-item')).toHaveText(/e2e salt/);
  // Adding what is already there is not an error.
  const again = await request.post('/shopping/pantry/add', { form: { ingredient: String(ids.salt) } });
  expect(again.ok()).toBe(true);
  await expect(page.getByTestId('pantry-item')).toHaveCount(1);

  await page.goto(`/shopping/${listID}`);
  await expect(item(page, 'e2e salt')).toHaveCount(0);
  const dropped = page.getByTestId('dropped');
  await expect(dropped.getByTestId('dropped-item')).toContainText('e2e salt');
  await expect(dropped.getByTestId('dropped-item')).toContainText('E2E Pancakes');

  await dropped.getByRole('button', { name: 'Add e2e salt back' }).click();
  await expect(item(page, 'e2e salt')).toHaveCount(1);
  await expect(page.getByTestId('dropped')).toHaveCount(0);

  // Taking the added-back item off the list sets salt aside again.
  await page.getByTestId('manual-item').filter({ hasText: 'e2e salt' }).getByRole('button').click();
  await expect(item(page, 'e2e salt')).toHaveCount(0);
  await expect(page.getByTestId('dropped')).toBeVisible();
});

test('a check in one browser appears in another without reload', async ({ browser }) => {
  const phone = { viewport: { width: 390, height: 844 } };
  const a = await browser.newContext(phone);
  const b = await browser.newContext(phone);
  try {
    const pa = await a.newPage();
    const pb = await b.newPage();
    await pa.goto(`/shopping/${listID}/live`);
    await pb.goto(`/shopping/${listID}/live`);
    await expect(pa.getByTestId('live-status')).toHaveText('Live');
    await expect(pb.getByTestId('live-status')).toHaveText('Live');

    const flourA = pa.getByRole('checkbox', { name: /e2e flour/ });
    const flourB = pb.getByRole('checkbox', { name: /e2e flour/ });
    await expect(flourB).toHaveAttribute('aria-checked', 'false');
    await flourA.click();
    await expect(flourA).toHaveAttribute('aria-checked', 'true');
    await expect(flourB).toHaveAttribute('aria-checked', 'true');

    // And back, from the other side. B never reloaded.
    await flourB.click();
    await expect(flourA).toHaveAttribute('aria-checked', 'false');
    await expect(flourB).toHaveAttribute('aria-checked', 'false');
    expect(pb.url()).toBe(`${origin}/shopping/${listID}/live`);

    // A view opened later starts from the current state.
    await flourA.click();
    const c = await browser.newContext(phone);
    try {
      const pc = await c.newPage();
      await pc.goto(`/shopping/${listID}/live`);
      await expect(pc.getByRole('checkbox', { name: /e2e flour/ })).toHaveAttribute('aria-checked', 'true');
    } finally {
      await c.close();
    }
  } finally {
    await a.close();
    await b.close();
  }
});

test('the index and the pantry mark their own tab as the current page', async ({ page }) => {
  const tabs = page.getByRole('navigation', { name: 'Shopping' });
  await page.goto('/shopping');
  await expect(tabs.getByRole('link', { name: 'All lists' })).toHaveAttribute('aria-current', 'page');
  await expect(tabs.getByRole('link', { name: 'Pantry' })).not.toHaveAttribute('aria-current');
  await page.goto('/shopping/pantry');
  await expect(tabs.getByRole('link', { name: 'Pantry' })).toHaveAttribute('aria-current', 'page');
  await expect(tabs.getByRole('link', { name: 'All lists' })).not.toHaveAttribute('aria-current');
});

test('controls on the build page are at least 44px tall', async ({ page }) => {
  await page.goto(`/shopping/${listID}`);
  const targets = [
    page.getByTestId('optional-form').locator('label.check'),
    page.getByTestId('entry').first().getByRole('link').first(),
    page.getByTestId('export-link'),
  ];
  for (const t of targets) {
    const box = await t.boundingBox();
    expect(box, 'control is on the page').not.toBeNull();
    expect(box!.height).toBeGreaterThanOrEqual(44);
  }
});

test('the basket counts what is checked and says so when everything is', async ({ browser }) => {
  const phone = await browser.newContext({ viewport: { width: 390, height: 844 } });
  try {
    const live = await phone.newPage();
    await live.goto(`/shopping/${listID}/live`);
    await expect(live.getByTestId('live-status')).toHaveText('Live');
    const boxes = live.getByRole('checkbox');
    const total = await boxes.count();
    const flour = live.getByRole('checkbox', { name: /e2e flour/ });
    await expect(flour).toHaveAttribute('aria-checked', 'true');
    await expect(live.getByTestId('basket-count')).toHaveText(new RegExp(`^[0-9]+ of ${total} in the basket$`));
    await expect(live.getByTestId('basket-full')).toHaveCount(0);

    for (let i = 0; i < total; i++) {
      const box = boxes.nth(i);
      if ((await box.getAttribute('aria-checked')) === 'false') await box.click();
      await expect(box).toHaveAttribute('aria-checked', 'true');
    }
    await expect(live.getByTestId('basket-count')).toHaveText(`${total} of ${total} in the basket`);
    await expect(live.getByTestId('basket-full')).toBeVisible();
    await expect(live.getByRole('heading', { name: 'Basket full' })).toBeVisible();

    // Put the list back as the next test expects it: only the flour checked.
    for (let i = 0; i < total; i++) {
      const box = boxes.nth(i);
      if ((await box.textContent())?.includes('e2e flour')) continue;
      await box.click();
      await expect(box).toHaveAttribute('aria-checked', 'false');
    }
    await expect(live.getByTestId('basket-count')).toHaveText(`1 of ${total} in the basket`);
    await expect(live.getByTestId('basket-full')).toHaveCount(0);
    // The page shows the unticks before they are saved: wait for the server's own count.
    await expect.poll(async () => (await live.request.get(live.url())).text()).toContain(`1 of ${total} in the basket`);
  } finally {
    await phone.close();
  }
});

test('an open phone view follows edits made on the build page, and checks survive them', async ({ browser }) => {
  const phone = await browser.newContext({ viewport: { width: 390, height: 844 } });
  const desk = await browser.newContext();
  try {
    const live = await phone.newPage();
    await live.goto(`/shopping/${listID}/live`);
    await expect(live.getByTestId('live-status')).toHaveText('Live');
    await expect(live.getByRole('checkbox', { name: /e2e flour/ })).toHaveAttribute('aria-checked', 'true');

    const build = await desk.newPage();
    await build.goto(`/shopping/${listID}`);
    const waffles = build.getByTestId('entry').filter({ hasText: 'E2E Waffles' });
    await waffles.getByLabel('Multiplier').fill('3');
    await waffles.getByRole('button', { name: 'Update' }).click();

    // 2 + 3 x 2 cups, and the check made before the edit is still there.
    const flour = live.getByRole('checkbox', { name: /e2e flour/ });
    await expect(flour).toContainText(/8\s*cup/);
    await expect(flour).toHaveAttribute('aria-checked', 'true');

    await build.getByRole('button', { name: 'Refresh', exact: true }).click();
    await expect(item(build, 'e2e flour').getByTestId('item-amount')).toHaveText(/^8\s*cup/);
    await build.goto(`/shopping/${listID}/live`);
    await expect(build.getByRole('checkbox', { name: /e2e flour/ })).toHaveAttribute('aria-checked', 'true');
  } finally {
    await phone.close();
    await desk.close();
  }
});

test('exports the list as plain text grouped by aisle, with a copy action', async ({ browser, request }) => {
  const res = await request.get(`/shopping/${listID}/export.txt`);
  expect(res.status()).toBe(200);
  expect(res.headers()['content-type']).toContain('text/plain');
  const text = await res.text();
  expect(text).toMatch(/Baking\n- e2e flour: 8\s*cup\n/);
  expect(text).toMatch(/Dairy\n- e2e milk: 5\s*cup\n/);
  expect(text).toContain('Uncategorised\n- E2E paper towels\n');
  expect(text).not.toContain('e2e salt');

  const ctx = await browser.newContext();
  await ctx.grantPermissions(['clipboard-read', 'clipboard-write'], { origin });
  try {
    const page = await ctx.newPage();
    await page.goto(`/shopping/${listID}`);
    await expect(page.getByTestId('export-text')).toHaveValue(text);
    await page.getByTestId('copy').click();
    await expect(page.getByTestId('copy')).toHaveText('Copied');
    expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(text);
    await page.getByTestId('export-link').click();
    await expect(page).toHaveURL(`${origin}/shopping/${listID}/export.txt`);
  } finally {
    await ctx.close();
  }
});

test('answers an unknown list with 404 on every route, and an event stream with headers', async ({ page, request }) => {
  for (const path of ['/shopping/999999', '/shopping/999999/live', '/shopping/999999/events', '/shopping/999999/export.txt', '/shopping/999999/delete']) {
    const res = await request.get(path);
    expect(res.status(), path).toBe(404);
  }
  const bad = await request.post('/shopping/999999/check', { form: { key: 'i:1', checked: '1' } });
  expect(bad.status()).toBe(404);
  const res = await page.goto('/shopping/999999');
  expect(res?.status()).toBe(404);
  await expect(page.getByRole('heading', { name: "We couldn't find that page" })).toBeVisible();

  // The stream of a real list is an event stream that opens with the list.
  const stream = await page.evaluate(async (url) => {
    const ctl = new AbortController();
    const r = await fetch(url, { signal: ctl.signal });
    const reader = r.body!.getReader();
    const { value } = await reader.read();
    ctl.abort();
    return { type: r.headers.get('content-type'), first: new TextDecoder().decode(value) };
  }, `/shopping/${listID}/events`);
  expect(stream.type).toContain('text/event-stream');
  expect(stream.first).toMatch(/^event: list\n/);
});

test('every form route works as a plain HTTP request, without script', async ({ request }) => {
  const created = await request.post('/shopping', { form: { name: 'E2E Plain' } });
  expect(created.ok()).toBe(true);
  const id = Number(created.url().split('/').pop());
  const page = async () => (await request.get(`/shopping/${id}`)).text();

  expect((await request.post(`/shopping/${id}/recipes`, { form: { recipe: String(ids.waffles), multiplier: '1' } })).ok()).toBe(true);
  const entry = (await page()).match(new RegExp(`/shopping/${id}/recipes/(\\d+)"`))?.[1];
  expect(entry).toBeTruthy();
  expect((await request.post(`/shopping/${id}/recipes/${entry}`, { form: { multiplier: '2' } })).ok()).toBe(true);
  expect(await page()).toMatch(/4\s*cup/);

  expect((await request.post(`/shopping/${id}/manual`, { form: { text: 'E2E plain item' } })).ok()).toBe(true);
  const manual = (await page()).match(new RegExp(`/shopping/${id}/manual/(\\d+)/remove`))?.[1];
  expect(manual).toBeTruthy();
  expect((await request.post(`/shopping/${id}/manual/${manual}/remove`)).ok()).toBe(true);
  expect(await page()).not.toContain('E2E plain item');

  expect((await request.post(`/shopping/${id}/addback`, { form: { ingredient: String(ids.salt) } })).ok()).toBe(true);
  expect(await page()).toContain('e2e salt');
  expect((await request.post(`/shopping/${id}/regenerate`)).ok()).toBe(true);
  expect((await request.post(`/shopping/${id}/recipes/${entry}/remove`)).ok()).toBe(true);
  expect(await page()).toContain('No recipes on this list.');

  expect((await request.post(`/shopping/${id}/untick`)).ok()).toBe(true);
  expect((await request.post(`/shopping/${id}/rename`, { form: { name: 'E2E Plainer' } })).ok()).toBe(true);
  expect(await page()).toContain('E2E Plainer');
  expect((await request.post(`/shopping/${id}/delete`)).ok()).toBe(true);
  expect((await request.get(`/shopping/${id}`)).status()).toBe(404);
});

test('removes a manual item and a pantry ingredient by their own routes', async ({ page, request }) => {
  await page.goto(`/shopping/${listID}`);
  await page.getByTestId('manual-item').filter({ hasText: 'E2E paper towels' }).getByRole('button').click();
  await expect(item(page, 'E2E paper towels')).toHaveCount(0);

  const gone = await request.post('/shopping/pantry/remove', { form: { ingredient: String(ids.salt) } });
  expect(gone.ok()).toBe(true);
  await page.goto('/shopping/pantry');
  await expect(page.getByTestId('pantry-empty')).toBeVisible();
  await page.goto(`/shopping/${listID}`);
  await expect(item(page, 'e2e salt')).toHaveCount(1);
});

test('optional lines are left off until the list includes them, on the build page and the phone view', async ({ browser }) => {
  const desk = await browser.newContext();
  const phone = await browser.newContext({ viewport: { width: 390, height: 844 } });
  try {
    const build = await desk.newPage();
    await build.goto('/shopping');
    await build.getByLabel('New list').fill('E2E Optional');
    await build.getByRole('button', { name: 'Create' }).click();
    const id = Number(build.url().split('/').pop());
    await addRecipe(build, 'E2E Garnish');
    await expect(item(build, 'e2e flour')).toHaveCount(1);
    await expect(item(build, 'e2e basil')).toHaveCount(0);
    await expect(build.getByLabel('Include optional ingredients')).not.toBeChecked();

    const live = await phone.newPage();
    await live.goto(`/shopping/${id}/live`);
    await expect(live.getByTestId('live-status')).toHaveText('Live');
    await expect(live.getByRole('checkbox', { name: /e2e basil/ })).toHaveCount(0);

    // Including them adds basil to the build page and, without a reload, the phone.
    await build.getByLabel('Include optional ingredients').check();
    await build.getByTestId('optional-form').getByRole('button', { name: 'Save' }).click();
    await expect(build.getByLabel('Include optional ingredients')).toBeChecked();
    await expect(item(build, 'e2e basil')).toHaveCount(1);
    const basil = live.getByRole('checkbox', { name: /e2e basil/ });
    await expect(basil).toHaveCount(1);
    // The tick shows before it is saved, and excluding basil needs it saved.
    const saved = live.waitForResponse('**/check');
    await basil.click();
    await expect(basil).toHaveAttribute('aria-checked', 'true');
    await saved;

    // Excluding takes it off both, and including again brings its check back.
    await build.getByLabel('Include optional ingredients').uncheck();
    await build.getByTestId('optional-form').getByRole('button', { name: 'Save' }).click();
    await expect(item(build, 'e2e basil')).toHaveCount(0);
    await expect(live.getByRole('checkbox', { name: /e2e basil/ })).toHaveCount(0);
    await expect(live.getByRole('checkbox', { name: /e2e flour/ })).toHaveCount(1);
    await build.getByLabel('Include optional ingredients').check();
    await build.getByTestId('optional-form').getByRole('button', { name: 'Save' }).click();
    await expect(live.getByRole('checkbox', { name: /e2e basil/ })).toHaveAttribute('aria-checked', 'true');

    // The route also answers a plain request, and an unknown list is a 404.
    const ok = await desk.request.post(`/shopping/${id}/optional`, { form: { optional: '1' } });
    expect(ok.ok()).toBe(true);
    expect((await desk.request.post('/shopping/999999/optional', { form: { optional: '1' } })).status()).toBe(404);
  } finally {
    await desk.close();
    await phone.close();
  }
});

test('the phone view reconnects when the stream endpoint fails, instead of staying stuck', async ({ browser }) => {
  const phone = await browser.newContext({ viewport: { width: 390, height: 844 } });
  const desk = await browser.newContext();
  try {
    const live = await phone.newPage();
    // A proxy answering 502 during a redeploy closes an EventSource for good:
    // the browser does not retry a failed response. The page must.
    let hits = 0;
    await live.route(`**/shopping/${listID}/events`, (route) => {
      hits += 1;
      return hits === 1 ? route.fulfill({ status: 502, body: 'bad gateway' }) : route.continue();
    });
    await live.goto(`/shopping/${listID}/live`);
    const status = live.getByTestId('live-status');
    await expect(status).toContainText('Reconnecting');
    await expect(live.getByTestId('live-reload')).toBeVisible();
    await expect(status).toHaveText('Live', { timeout: 10_000 });
    await expect(live.getByTestId('live-reload')).toBeHidden();
    expect(hits).toBeGreaterThanOrEqual(2);

    // The new stream is a working one: a change made elsewhere arrives on it.
    const flour = live.getByRole('checkbox', { name: /e2e flour/ });
    const before = await flour.getAttribute('aria-checked');
    const other = await desk.newPage();
    await other.goto(`/shopping/${listID}/live`);
    await other.getByRole('checkbox', { name: /e2e flour/ }).click();
    await expect(flour).not.toHaveAttribute('aria-checked', before ?? '');
  } finally {
    await phone.close();
    await desk.close();
  }
});

const recipeGroup = (page: Page, name: string) =>
  page.getByTestId('recipe-group').filter({ has: page.getByTestId('group-name').getByText(name, { exact: true }) });

test('the list can be grouped by recipe, each recipe showing its own share', async ({ page }) => {
  await page.goto(`/shopping/${listID}`);
  // By aisle is the default.
  await expect(page.getByTestId('aisle').first()).toBeVisible();
  await expect(page.getByTestId('recipe-group')).toHaveCount(0);
  await expect(page.getByTestId('group-aisle')).toHaveAttribute('aria-current', 'true');

  await page.getByTestId('group-recipe').click();
  await expect(page).toHaveURL(`${origin}/shopping/${listID}?group=recipe`);
  await expect(page.getByTestId('group-recipe')).toHaveAttribute('aria-current', 'true');
  await expect(page.getByTestId('aisle')).toHaveCount(0);
  await expect(page.getByTestId('group-name')).toHaveText(['E2E Pancakes', 'E2E Waffles']);

  // Flour sits under both recipes with each one's own amount (2 + 6 = the
  // merged 8 cup of the by-aisle list); milk only under the recipe that uses it.
  await expect(recipeGroup(page, 'E2E Pancakes').getByTestId('item').filter({ hasText: 'e2e flour' }).getByTestId('item-amount')).toHaveText(/^2\s*cup/);
  await expect(recipeGroup(page, 'E2E Waffles').getByTestId('item').filter({ hasText: 'e2e flour' }).getByTestId('item-amount')).toHaveText(/^6\s*cup/);
  await expect(recipeGroup(page, 'E2E Waffles').getByTestId('item').filter({ hasText: 'e2e salt' })).toHaveCount(0);
  // The basket counts the list's items, not their appearances under recipes.
  const aisleCount = await (async () => {
    await page.goto(`/shopping/${listID}`);
    return page.getByTestId('item').count();
  })();
  await page.goto(`/shopping/${listID}?group=recipe`);
  await expect(page.getByTestId('basket-count')).toHaveText(new RegExp(`of ${aisleCount} in the basket$`));

  // An edit made from this view lands back on it.
  await page.getByRole('button', { name: 'Refresh', exact: true }).click();
  await expect(page).toHaveURL(`${origin}/shopping/${listID}?group=recipe`);
  await expect(page.getByTestId('recipe-group').first()).toBeVisible();
  await page.getByTestId('group-aisle').click();
  await expect(page).toHaveURL(`${origin}/shopping/${listID}`);
  await expect(page.getByTestId('aisle').first()).toBeVisible();

  expect((await page.request.get(`/shopping/${listID}?group=nope`)).status()).toBe(400);
});

test('the by-recipe phone view follows checks and multiplier edits live', async ({ browser }) => {
  const phone = { viewport: { width: 390, height: 844 } };
  const a = await browser.newContext(phone);
  const b = await browser.newContext(phone);
  const desk = await browser.newContext();
  try {
    const pa = await a.newPage();
    const pb = await b.newPage();
    await pa.goto(`/shopping/${listID}/live?group=recipe`);
    await pb.goto(`/shopping/${listID}/live?group=recipe`);
    await expect(pa.getByTestId('live-status')).toHaveText('Live');
    await expect(pb.getByTestId('live-status')).toHaveText('Live');

    // A check under one recipe is a check of the item, under every recipe, in every view.
    const flourA = recipeGroup(pa, 'E2E Pancakes').getByRole('checkbox', { name: /e2e flour/ });
    const flourB = recipeGroup(pb, 'E2E Waffles').getByRole('checkbox', { name: /e2e flour/ });
    const before = await flourB.getAttribute('aria-checked');
    await flourA.click();
    await expect(flourB).not.toHaveAttribute('aria-checked', before ?? '');
    await expect(flourA).toHaveAttribute('aria-checked', await flourB.getAttribute('aria-checked') ?? '');
    expect(pb.url()).toBe(`${origin}/shopping/${listID}/live?group=recipe`);

    // A multiplier edit on the build page changes that recipe's share, without a reload.
    const build = await desk.newPage();
    await build.goto(`/shopping/${listID}?group=recipe`);
    const waffles = build.getByTestId('entry').filter({ hasText: 'E2E Waffles' });
    await waffles.getByLabel('Multiplier').fill('4');
    await waffles.getByRole('button', { name: 'Update' }).click();
    await expect(build).toHaveURL(`${origin}/shopping/${listID}?group=recipe`);
    await expect(flourB).toContainText(/8\s*cup/);
    await expect(recipeGroup(pa, 'E2E Pancakes').getByRole('checkbox', { name: /e2e flour/ })).toContainText(/2\s*cup/);
    await waffles.getByLabel('Multiplier').fill('3');
    await waffles.getByRole('button', { name: 'Update' }).click();
    await expect(flourB).toContainText(/6\s*cup/);
  } finally {
    await a.close();
    await b.close();
    await desk.close();
  }
});

test('on a phone a list opens in the phone view, and the toggle leaves it and comes back', async ({ browser }) => {
  const phone = await browser.newContext({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true });
  try {
    const page = await phone.newPage();
    const toggle = page.getByTestId('phone-toggle');
    await page.goto(`/shopping/${listID}?group=recipe`);
    await expect(page).toHaveURL(`${origin}/shopping/${listID}/live?group=recipe`);
    await expect(toggle).toHaveAttribute('aria-current', 'true');

    await toggle.click();
    await expect(page).toHaveURL(`${origin}/shopping/${listID}?group=recipe`);
    await expect(toggle).not.toHaveAttribute('aria-current', 'true');
    // A form that lands back on the list does not bounce into the phone view.
    await page.getByRole('button', { name: 'Refresh', exact: true }).click();
    await expect(page.getByTestId('print')).toBeVisible();
    await expect(page).toHaveURL(`${origin}/shopping/${listID}?group=recipe`);

    await toggle.click();
    await expect(page).toHaveURL(`${origin}/shopping/${listID}/live?group=recipe`);
    await page.getByRole('link', { name: 'Edit', exact: true }).click();
    await expect(page).toHaveURL(`${origin}/shopping/${listID}?group=recipe`);
    await expect(page.getByTestId('print')).toBeVisible();
  } finally {
    await phone.close();
  }
});

test('on a phone a new list opens for editing, and in the phone view once it has items', async ({ browser }) => {
  const options = { viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true };
  const phone = await browser.newContext(options);
  const later = await browser.newContext(options);
  try {
    const page = await phone.newPage();
    await page.goto('/shopping');
    await page.getByLabel('New list').fill('E2E Empty');
    await page.getByRole('button', { name: 'Create' }).click();
    await expect(page.getByTestId('list-empty')).toBeVisible();
    await expect(page.getByTestId('add-manual')).toBeVisible();
    const url = page.url();
    expect(url).toMatch(/\/shopping\/\d+$/);

    // Adding the first item leaves the person where they are adding.
    await page.getByTestId('add-manual').getByLabel('Item', { exact: true }).fill('e2e candles');
    await page.getByTestId('add-manual').getByRole('button', { name: 'Add item' }).click();
    await expect(item(page, 'e2e candles')).toBeVisible();
    expect(page.url()).toBe(url);

    const reopened = await later.newPage();
    await reopened.goto(url);
    await expect(reopened).toHaveURL(`${url}/live`);
  } finally {
    await phone.close();
    await later.close();
  }
});

test('a list opened sideways and edited upright stays on the list', async ({ browser }) => {
  for (const refused of [false, true]) {
    const phone = await browser.newContext({ viewport: { width: 844, height: 390 }, hasTouch: true, isMobile: true });
    try {
      const page = await phone.newPage();
      await page.goto(`/shopping/${listID}`);
      await expect(page).toHaveURL(`${origin}/shopping/${listID}`);
      await page.setViewportSize({ width: 390, height: 844 });
      if (refused) {
        await addRecipe(page, 'E2E Pancakes', 'lots');
        await expect(page.getByTestId('problem')).toContainText('multiplier');
      } else {
        // Wait for the page the form lands on, not the one it was sent from.
        await page.evaluate(() => { document.body.dataset.sent = 'yes'; });
        await page.getByRole('button', { name: 'Refresh', exact: true }).click();
        await page.waitForFunction(() => document.readyState === 'complete' && !document.body.dataset.sent);
        await expect(page).toHaveURL(`${origin}/shopping/${listID}`);
      }
      await expect(page.getByTestId('print')).toBeVisible();
    } finally {
      await phone.close();
    }
  }
});

test('a wide screen opens the list itself, and the toggle sits right of its name', async ({ page }) => {
  await page.goto(`/shopping/${listID}`);
  await expect(page.getByTestId('print')).toBeVisible();
  expect(page.url()).toBe(`${origin}/shopping/${listID}`);
  const name = (await page.getByRole('heading', { level: 1 }).boundingBox())!;
  const toggle = (await page.getByTestId('phone-toggle').boundingBox())!;
  expect(toggle.x).toBeGreaterThanOrEqual(name.x + name.width);
  expect(Math.min(toggle.width, toggle.height)).toBeGreaterThanOrEqual(44);
});

test('printing leaves the name and the unticked items, on light paper', async ({ page }) => {
  await page.goto(`/shopping/${listID}`);
  await page.evaluate(() => {
    document.documentElement.setAttribute('data-mode', 'dark');
    window.print = () => { document.body.dataset.printed = 'yes'; };
  });
  await page.getByTestId('print').click();
  await expect(page.locator('body')).toHaveAttribute('data-printed', 'yes');

  // Tick the first item in the page alone; the shared list stays as it is.
  const ticked = page.getByTestId('item').first();
  await ticked.evaluate((el) => el.setAttribute('data-checked', 'true'));
  const open = page.locator('[data-testid="item"][data-checked="false"]').first();
  await page.emulateMedia({ media: 'print' });
  await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
  await expect(open.getByTestId('item-name')).toBeVisible();
  await expect(open.getByTestId('item-amount')).toBeVisible();
  await expect(ticked).toBeHidden();
  for (const gone of [page.getByRole('banner'), page.getByTestId('list-rail'), page.getByTestId('phone-toggle'), page.getByTestId('add-manual'), page.getByTestId('item-sources').first()]) {
    await expect(gone).toBeHidden();
  }
  expect(await page.evaluate(() => getComputedStyle(document.body).backgroundColor)).toBe('rgb(252, 250, 245)');

  // A refused form's message stays off the paper.
  await page.emulateMedia({ media: 'screen' });
  await addRecipe(page, 'E2E Pancakes', 'lots');
  await expect(page.getByTestId('problem')).toBeVisible();
  await page.emulateMedia({ media: 'print' });
  await expect(page.getByTestId('problem')).toBeHidden();
});

test('the group toggle and the by-recipe rows are at least 44px tall', async ({ page }) => {
  for (const path of [`/shopping/${listID}`, `/shopping/${listID}?group=recipe`, `/shopping/${listID}/live?group=recipe`]) {
    await page.goto(path);
    for (const t of [page.getByTestId('group-aisle'), page.getByTestId('group-recipe')]) {
      const box = await t.boundingBox();
      expect(box, `${path}: toggle is on the page`).not.toBeNull();
      expect(box!.height).toBeGreaterThanOrEqual(44);
    }
  }
  await page.goto(`/shopping/${listID}/live?group=recipe`);
  const row = await page.getByRole('checkbox').first().boundingBox();
  expect(row!.height).toBeGreaterThanOrEqual(44);
});

test("another household cannot see or watch this household's list or pantry", async ({ page }) => {
  // The other household's member gets 404 for the list on every read route
  // (the event stream included), an index without it, and an empty pantry.
  const other = await pwRequest.newContext({ baseURL: origin, ...asIdentity(OTHER) });
  try {
    for (const path of [`/shopping/${listID}`, `/shopping/${listID}/live`, `/shopping/${listID}/events`, `/shopping/${listID}/export.txt`]) {
      expect((await other.get(path)).status(), path).toBe(404);
    }
    const index = await other.get('/shopping');
    expect(index.status()).toBe(200);
    expect(await index.text()).not.toContain('E2E Week');
    expect(await (await other.get('/shopping/pantry')).text()).toContain('The pantry is empty.');
  } finally {
    await other.dispose();
  }
  // The owner still has it.
  expect((await page.request.get(`/shopping/${listID}`)).status()).toBe(200);
});

test('one tap on a recipe page puts the recipe on the newest list at the page multiplier', async ({ page }) => {
  // A newer list than the rest, so it is the one the tap lands on.
  await page.goto('/shopping');
  await page.locator('#name').fill('E2E One Tap');
  await page.getByRole('button', { name: 'Create', exact: true }).click();
  await expect(page).toHaveURL(/\/shopping\/\d+$/);
  const tapList = page.url().split('/').pop();

  await page.goto(`/recipes/${ids.pancakes}?scale=2`);
  const add = page.getByTestId('shopping-add');
  expect((await add.boundingBox())!.height).toBeGreaterThanOrEqual(44);
  await add.click();
  await expect(page).toHaveURL(new RegExp(`/shopping/${tapList}$`));
  await expect(page.getByText('E2E Pancakes').first()).toBeVisible();
  const mult = page.getByTestId('entry').locator('input[name="multiplier"]');
  await expect(mult).toHaveValue('2');

  // Tapping again at another multiplier updates the entry instead of failing.
  await page.goto(`/recipes/${ids.pancakes}?scale=3`);
  await page.getByTestId('shopping-add').click();
  await expect(page).toHaveURL(new RegExp(`/shopping/${tapList}$`));
  await expect(page.getByTestId('entry')).toHaveCount(1);
  await expect(page.getByTestId('entry').locator('input[name="multiplier"]')).toHaveValue('3');
});

test('the rail renames a list, unticks it and deletes it', async ({ page, browser }) => {
  await page.goto('/shopping');
  await page.getByLabel('New list').fill('E2E Rail');
  await page.getByRole('button', { name: 'Create' }).click();
  await expect(page).toHaveURL(/\/shopping\/\d+$/);
  const url = page.url();
  await addRecipe(page, 'E2E Waffles');
  await expect(page.getByTestId('untick-all')).toHaveCount(0);

  for (const t of [page.getByTestId('rename'), page.getByTestId('print'), page.getByTestId('delete-list')]) {
    expect((await t.boundingBox())!.height).toBeGreaterThanOrEqual(44);
  }

  await page.getByTestId('rename').click();
  await page.getByLabel('List name').fill('E2E Renamed');
  await page.getByTestId('rename-form').getByRole('button', { name: 'Save' }).click();
  await expect(page.getByRole('heading', { name: 'E2E Renamed', level: 1 })).toBeVisible();

  // An open phone view follows the untick, and hears that the list is gone.
  const phone = await browser.newContext({ viewport: { width: 390, height: 844 } });
  try {
    const live = await phone.newPage();
    await live.goto(`${url}/live`);
    await expect(live.getByTestId('live-status')).toHaveText('Live');
    const flour = live.getByRole('checkbox', { name: /e2e flour/ });
    // The tick shows before it is saved, and the reload needs it saved.
    const saved = live.waitForResponse('**/check');
    await flour.click();
    await expect(flour).toHaveAttribute('aria-checked', 'true');
    await saved;

    await page.reload();
    await page.getByTestId('untick-all').click();
    await expect(page.getByTestId('untick-all')).toHaveCount(0);
    await expect(flour).toHaveAttribute('aria-checked', 'false');

    await page.getByTestId('delete-list').click();
    await expect(page.getByRole('heading', { name: 'Delete E2E Renamed?' })).toBeVisible();
    await page.getByTestId('delete-cancel').click();
    await expect(page).toHaveURL(url);
    await page.getByTestId('delete-list').click();
    await page.getByTestId('delete-submit').click();
    await expect(page).toHaveURL(/\/shopping$/);
    await expect(page.getByTestId('list-row').filter({ hasText: 'E2E Renamed' })).toHaveCount(0);
    await expect(live.getByTestId('live-status')).toHaveText('This list was deleted.');
  } finally {
    await phone.close();
  }
  expect((await page.request.get(url)).status()).toBe(404);
});

test('the rail stays inside a phone screen', async ({ browser }) => {
  const phone = await browser.newContext({ viewport: { width: 360, height: 780 } });
  try {
    const page = await phone.newPage();
    await page.goto(`/shopping/${listID}`);
    await page.getByTestId('rename').click();
    await expect(page.getByLabel('List name')).toBeVisible();
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(360);
  } finally {
    await phone.close();
  }
});

// Ticks in the phone view, on a list of their own.
test.describe('ticking', () => {
  let url = '';
  let live: Page;
  const flour = () => live.getByRole('checkbox', { name: /e2e flour/ });
  const status = () => live.getByTestId('live-status');

  test.beforeEach(async ({ browser, request }) => {
    const made = await request.post('/shopping', { form: { name: 'E2E Ticks' } });
    url = made.url();
    for (const recipe of [ids.pancakes, ids.waffles]) {
      expect((await request.post(`${url}/recipes`, { form: { recipe: String(recipe), multiplier: '1' } })).ok()).toBe(true);
    }
    live = await (await browser.newContext({ viewport: { width: 390, height: 844 } })).newPage();
  });
  test.afterEach(async () => { await live.context().close(); });

  const open = async (query = '') => {
    await live.goto(`${url}/live${query}`);
    await expect(status()).toHaveText('Live');
  };

  test('a tick shows before the save is answered, and quick taps end on the last one', async ({ request }) => {
    const sent: string[] = [];
    let release = () => {};
    const held = new Promise<void>((resolve) => { release = resolve; });
    await live.route('**/check', async (route) => {
      sent.push(new URLSearchParams(route.request().postData() ?? '').get('checked') ?? '');
      if (sent.length === 1) await held;
      await route.continue();
    });
    await open();
    await expect(live.getByTestId('basket-count')).toHaveText(/^0 of /);
    await flour().click();
    await expect(flour()).toHaveAttribute('aria-checked', 'true');
    await expect(live.getByTestId('basket-count')).toHaveText(/^1 of /);

    // A list that does not have the tick yet arrives, and does not undo it.
    expect((await request.post(`${url}/manual`, { form: { text: 'E2E napkins' } })).ok()).toBe(true);
    await expect(live.getByTestId('item').filter({ hasText: 'E2E napkins' })).toBeVisible();
    await expect(flour()).toHaveAttribute('aria-checked', 'true');

    // Off and on and off again while the first save waits: one more save, the last.
    await flour().click();
    await flour().click();
    await flour().click();
    await expect(flour()).toHaveAttribute('aria-checked', 'false');
    expect(sent).toEqual(['1']);
    release();
    await expect.poll(() => sent).toEqual(['1', '0']);
    await expect(live.getByTestId('basket-count')).toHaveText(/^0 of /);
    await expect.poll(async () => (await request.get(`${url}/live`)).text()).not.toContain('aria-checked="true"');
    await expect(flour()).toHaveAttribute('aria-checked', 'false');
  });

  test('a tap that the server only confirms leaves the rows in place', async () => {
    // Count the lists the stream delivers, ahead of the page's own handler.
    await live.addInitScript(() => {
      const w = window as unknown as { lists: number };
      w.lists = 0;
      const Real = window.EventSource;
      window.EventSource = class extends Real {
        constructor(from: string | URL) {
          super(from);
          this.addEventListener('list', () => { w.lists += 1; });
        }
      };
    });
    const lists = () => live.evaluate(() => (window as unknown as { lists: number }).lists);
    await open();
    // A property, not an attribute: the markup must stay what the server sends.
    await flour().evaluate((el) => { (el as unknown as { kept: boolean }).kept = true; });
    for (const name of [/e2e flour/, /e2e milk/, /e2e milk/]) {
      const before = await lists();
      await live.getByRole('checkbox', { name }).click();
      await expect.poll(lists).toBeGreaterThan(before);
    }
    await expect(live.getByTestId('basket-count')).toHaveText(/^1 of /);
    expect(await flour().evaluate((el) => (el as unknown as { kept?: boolean }).kept)).toBe(true);
  });

  test('by recipe, an item ticks in every group and counts once', async () => {
    await live.route('**/check', () => {}); // never answered
    await open('?group=recipe');
    await expect(flour()).toHaveCount(2);
    await flour().first().click();
    for (const row of await flour().all()) await expect(row).toHaveAttribute('aria-checked', 'true');
    await expect(live.getByTestId('basket-count')).toHaveText(/^1 of /);
  });

  test('with no signal a tick stays and is saved once it returns', async ({ request }) => {
    await open();
    await live.context().setOffline(true);
    await flour().click();
    await expect(flour()).toHaveAttribute('aria-checked', 'true');
    await expect(status()).toHaveText('Not saved yet. Retrying.');
    // Reloading would lose the tick, so it is not offered.
    await expect(live.getByTestId('live-reload')).toBeHidden();
    await live.context().setOffline(false);
    await expect.poll(async () => (await request.get(`${url}/live`)).text()).toContain('aria-checked="true"');
    await expect(status()).toHaveText('Live', { timeout: 10_000 });
    await expect(flour()).toHaveAttribute('aria-checked', 'true');
  });

  test('a tick is sent as soon as the signal returns, without sitting out the wait', async ({ request }) => {
    await live.clock.install({ time: 0 });
    await open();
    // On a paused clock the retry timer never fires, so only the return of the
    // signal can send the save.
    await live.clock.pauseAt(600_000);
    await live.context().setOffline(true);
    await flour().click();
    await expect(status()).toHaveText('Not saved yet. Retrying.');
    await live.context().setOffline(false);
    await expect.poll(async () => (await request.get(`${url}/live`)).text()).toContain('aria-checked="true"');
    await expect(flour()).toHaveAttribute('aria-checked', 'true');
  });

  test('a tick stays while the server restarts and is saved after', async ({ request }) => {
    let hits = 0;
    let release = () => {};
    const held = new Promise<void>((resolve) => { release = resolve; });
    await live.route('**/check', async (route) => {
      hits += 1;
      if (hits === 1) return route.fulfill({ status: 502, body: 'bad gateway' });
      await held;
      return route.continue();
    });
    await open();
    await flour().click();
    await expect(status()).toHaveText('Not saved yet. Retrying.');
    await expect(flour()).toHaveAttribute('aria-checked', 'true');
    await expect(live.getByTestId('live-reload')).toBeHidden();
    release();
    await expect.poll(async () => (await request.get(`${url}/live`)).text()).toContain('aria-checked="true"');
    await expect(status()).toHaveText('Live');
    await expect(flour()).toHaveAttribute('aria-checked', 'true');
  });

  test('a saved tick gives way to a list that disagrees once its hold ends', async ({ request }) => {
    // Answered as saved without reaching the server, so the server's list is
    // the one it would send had somebody unticked the item straight after.
    await live.route('**/check', (route) => route.fulfill({ status: 204 }));
    await live.clock.install({ time: 0 });
    await open();
    await live.clock.pauseAt(600_000);
    const saved = live.waitForResponse('**/check');
    await flour().click();
    await saved;
    expect((await request.post(`${url}/manual`, { form: { text: 'E2E napkins' } })).ok()).toBe(true);
    await expect(live.getByTestId('item').filter({ hasText: 'E2E napkins' })).toBeVisible();
    await expect(flour()).toHaveAttribute('aria-checked', 'true');
    await live.clock.runFor(2_000);
    await expect(flour()).toHaveAttribute('aria-checked', 'false');
    await expect(live.getByTestId('basket-count')).toHaveText(/^0 of /);
  });

  test('an unticked item takes "Basket full" away before the save is answered', async () => {
    await open();
    for (const row of await live.getByRole('checkbox').all()) await row.click();
    await expect(live.getByTestId('basket-full')).toBeVisible();
    await live.route('**/check', () => {}); // never answered
    await flour().click();
    await expect(flour()).toHaveAttribute('aria-checked', 'false');
    await expect(live.getByTestId('basket-full')).toHaveCount(0);
  });

  test('a refused tick goes back and says so', async () => {
    await live.route('**/check', (route) => route.fulfill({ status: 401, body: 'sign-in required' }));
    await open();
    await flour().click();
    await expect(status()).toHaveText('Could not save that tap. Try again.');
    await expect(flour()).toHaveAttribute('aria-checked', 'false');
    await expect(live.getByTestId('basket-count')).toHaveText(/^0 of /);
  });
});
