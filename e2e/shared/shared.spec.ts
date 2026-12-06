import { test, expect, type Browser, type Page } from '@playwright/test';
import { execFileSync, spawn, type ChildProcess } from 'node:child_process';
import { cpSync, mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { DEV, OTHER, STRANGER, asIdentity } from '../fixtures/identity';
import { portsFromEnv } from '../fixtures/ports.mjs';

// The public page of a share link (ADR-00060, mockup states "Not signed in",
// "Dialog closed", "Other household", "No household, sign-up on" and "No
// household, sign-up off"). Its data is seeded through the real
// store (seed/main.go): a recipe of the dev household with private notes, a
// made-it entry, a rating and an older revision, and three links to it, one
// live, one revoked, one expired.
//
// Three servers run on copies of the seeded data. One has the dev bypass, so a
// request is any identity the spec names: DEV is a member of the recipe's own
// household, OTHER of another, STRANGER of none. The second runs as in
// production, without the bypass, so a request with no session is a visitor
// with no identity. The third is the first with the operator's setting that
// lets a person in no household start one from a shared page turned on.
const bin = process.env.GOBBLER_E2E_BIN;
if (!bin) throw new Error('GOBBLER_E2E_BIN is not set; run through `make e2e`');

const [port, anonPort, signupPort] = await portsFromEnv(process.env, [
  'GOBBLER_E2E_SHARED_PORT',
  'GOBBLER_E2E_SHARED_ANONYMOUS_PORT',
  'GOBBLER_E2E_SHARED_SIGNUP_PORT',
]);
const origin = `http://127.0.0.1:${port}`;
// The same data with the operator's sign-up-from-shared-recipes setting on.
const signupOrigin = `http://127.0.0.1:${signupPort}`;
const anonOrigin = `http://127.0.0.1:${anonPort}`;
const repoRoot = fileURLToPath(new URL('../..', import.meta.url));

const TITLE = 'Red wine braised short ribs';
const MAKER = 'Sam Rivera';

let work = '';
let seeded: { recipe: number; token: string; revoked: string; expired: string; expires: string };
const servers: ChildProcess[] = [];

test.describe.configure({ mode: 'serial' });

async function waitHealthy(url: string) {
  const deadline = Date.now() + 20_000;
  for (;;) {
    try {
      if ((await fetch(`${url}/healthz`)).ok) return;
    } catch {
      // not listening yet
    }
    if (Date.now() > deadline) throw new Error(`the server at ${url} did not start`);
    await new Promise((r) => setTimeout(r, 100));
  }
}

function start(dataDir: string, listen: number, anonymous: boolean) {
  const env: Record<string, string> = {
    PATH: process.env.PATH ?? '',
    GOBBLER_LISTEN_ADDR: `127.0.0.1:${listen}`,
    GOBBLER_DATA_DIR: dataDir,
    GOBBLER_LOG_LEVEL: 'warn',
    ...(anonymous
      ? {
          // Without the bypass the issuer and base URL must be https; nothing
          // here starts a sign-in, so the .invalid issuer is never contacted.
          GOBBLER_OIDC_ISSUER: 'https://issuer.e2e.invalid',
          GOBBLER_OIDC_CLIENT_ID: 'gobbler-e2e-shared',
          GOBBLER_OIDC_CLIENT_SECRET: 'e2e-fake-client-secret',
          GOBBLER_PUBLIC_BASE_URL: 'https://gobbler.e2e.invalid',
        }
      : { GOBBLER_DEV_AUTH_BYPASS: 'true' }),
  };
  servers.push(spawn(bin!, ['serve'], { env, stdio: 'inherit' }));
}

test.beforeAll(async () => {
  test.setTimeout(120_000);
  for (const u of [origin, anonOrigin, signupOrigin]) {
    if (await fetch(`${u}/healthz`).then(() => true, () => false)) throw new Error(`something already listens on ${u}`);
  }
  work = mkdtempSync(join(tmpdir(), 'gobbler-e2e-shared-'));
  const withDev = join(work, 'dev');
  const withoutDev = join(work, 'anonymous');
  seeded = JSON.parse(execFileSync('go', ['run', './e2e/shared/seed', withDev], { cwd: repoRoot, encoding: 'utf8' }));
  // The seed has finished and closed its database, so a copy is a whole one.
  cpSync(withDev, withoutDev, { recursive: true });
  const withSignup = join(work, 'signup');
  execFileSync('go', ['run', './e2e/shared/seed', withSignup, 'signup'], { cwd: repoRoot, encoding: 'utf8' });
  start(withDev, port, false);
  start(withoutDev, anonPort, true);
  start(withSignup, signupPort, false);
  await Promise.all([waitHealthy(origin), waitHealthy(anonOrigin), waitHealthy(signupOrigin)]);
});

test.afterAll(async () => {
  await Promise.all(
    servers
      .filter((s) => s.exitCode === null)
      .map((s) => {
        const exited = new Promise((resolve) => s.once('exit', resolve));
        s.kill('SIGTERM');
        return exited;
      }),
  );
  if (work) rmSync(work, { recursive: true, force: true });
});

/** A browser page that opens origin as who, or as a visitor with no session. */
async function open(browser: Browser, who: string | null): Promise<Page> {
  const ctx = await browser.newContext(who === null ? { baseURL: anonOrigin } : { baseURL: origin, ...asIdentity(who) });
  return ctx.newPage();
}

/** The link's last day as the dialog words it, in UTC: "5 January". */
function untilText(): string {
  return new Date(seeded.expires).toLocaleDateString('en-GB', { day: 'numeric', month: 'long', timeZone: 'UTC' });
}

const filterOf = (page: Page) => page.locator('#recipe').evaluate((el) => getComputedStyle(el).filter);

test.describe('someone with no identity', () => {
  test('sees the recipe blurred behind a dialog that names who shared it and when the link stops', async ({ browser }) => {
    const page = await open(browser, null);
    const res = await page.goto(`/shared/${seeded.token}`);
    expect(res?.status()).toBe(200);

    const gate = page.getByTestId('shared-gate');
    await expect(gate).toBeVisible();
    await expect(gate.getByRole('heading', { name: 'Keep this recipe' })).toBeVisible();
    await expect(gate).toContainText(`${MAKER} shared ${TITLE} with you. Sign in to add it to your recipes.`);
    await expect(page.getByTestId('shared-expiry')).toHaveText(`This link works until ${untilText()}`);
    // The recipe is there, blurred and out of reach.
    await expect(page.getByRole('heading', { name: TITLE, level: 1 })).toBeAttached();
    expect(await filterOf(page)).toContain('blur');
    // Signing in returns to this page with the add pending (ADR-00030).
    await expect(page.locator('form:has([data-testid="shared-signin"])')).toHaveAttribute('action', `/shared/${seeded.token}/signin`);
    await expect(page.getByRole('button', { name: 'Sign in with Google' })).toBeVisible();
    await page.context().close();
  });

  test('can close the dialog with Just read it, the corner button or Escape, and then reads the recipe', async ({ browser }) => {
    const page = await open(browser, null);
    for (const close of [
      () => page.getByTestId('shared-read').click(),
      () => page.getByTestId('shared-gate-close').click(),
      () => page.keyboard.press('Escape'),
    ]) {
      await page.goto(`/shared/${seeded.token}`);
      await expect(page.getByTestId('shared-gate')).toBeVisible();
      await close();
      await expect(page.getByTestId('shared-gate')).toBeHidden();
      expect(await filterOf(page)).toBe('none');
      await expect(page.getByRole('heading', { name: TITLE, level: 1 })).toBeVisible();
      await expect(page.getByTestId('shared-by')).toContainText(`Shared by ${MAKER}`);
    }
    // Closed, there is nothing to add with: the recipe is for reading.
    await expect(page.getByTestId('shared-add')).toHaveCount(0);
    await page.context().close();
  });

  test('is shown the recipe and none of the household’s own data', async ({ browser }) => {
    const page = await open(browser, null);
    await page.goto(`/shared/${seeded.token}`);
    await page.getByTestId('shared-read').click();
    const recipe = page.locator('#recipe');
    await expect(recipe).toContainText('A slow oven braise with a sharp gremolata.');
    await expect(recipe.getByText('Braise for three hours.')).toBeVisible();
    await expect(recipe.getByText('any dry red you would drink works')).toBeVisible();
    await expect(recipe.getByText('e2e sender fruit')).toBeVisible();

    const html = await page.content();
    for (const private_ of ['e2e household private', 'older description that only a revision holds', 'dev@localhost', 'Made 1']) {
      expect(html, `the page holds ${private_}`).not.toContain(private_);
    }
    for (const gone of ['rating', 'made-count', 'tip', 'journal-slot', 'history-link', 'edit-link', 'clone-button', 'delete-link', 'cook-link', 'shopping-add', 'share-open']) {
      await expect(page.getByTestId(gone), gone).toHaveCount(0);
    }
    // "New" would say the recipe was never rated, and the rating is the household's own.
    await expect(page.getByTestId('rating-new')).toBeHidden();
    await expect(page.getByRole('link', { name: 'Library' })).toHaveCount(0);
    await expect(page.getByRole('navigation', { name: 'Primary' }).getByRole('link')).toHaveCount(0);
    // Nothing on the page points into a household's private pages.
    const hrefs = await page.locator('main a[href], main form[action]').evaluateAll((els) => els.map((e) => e.getAttribute('href') ?? e.getAttribute('action') ?? ''));
    for (const h of hrefs) expect(h, `a private link: ${h}`).not.toMatch(/^\/(recipes|shopping|shares|household|catalog|ingest)\b/);
    await page.context().close();
  });

  test('scales the recipe on the shared address', async ({ browser }) => {
    const page = await open(browser, null);
    await page.goto(`/shared/${seeded.token}`);
    await page.getByTestId('shared-read').click();
    await expect(page.getByTestId('servings')).toHaveText('4');
    await page.getByRole('link', { name: '2×' }).click();
    await expect(page.getByTestId('servings')).toHaveText('8');
    await expect(page).toHaveURL(new RegExp(`/shared/${seeded.token}\\?scale=2$`));
    await page.context().close();
  });

  test('reads at phone width without scrolling sideways', async ({ browser }) => {
    const page = await open(browser, null);
    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto(`/shared/${seeded.token}`);
    await page.getByTestId('shared-read').click();
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
    await page.context().close();
  });

  test('cannot reach a private page through the shared prefix, and /sharedx is not public', async ({ playwright }) => {
    const ctx = await playwright.request.newContext({ baseURL: anonOrigin, maxRedirects: 0 });
    for (const path of ['/sharedx', `/sharedx/${seeded.token}`, '/shared', `/recipes/${seeded.recipe}`]) {
      const res = await ctx.get(path);
      expect([302, 303, 401, 403, 404], `${path}: ${res.status()}`).toContain(res.status());
      expect(await res.text(), `${path} leaks the recipe`).not.toContain(TITLE);
    }
    // Nor does the dot-segment dodge reach a private page from the public prefix.
    const dodge = await ctx.get(`/shared/${seeded.token}/../../recipes/${seeded.recipe}`);
    expect(await dodge.text()).not.toContain(TITLE);
    await ctx.dispose();
  });

  test('is sent to sign in by the dialog, with the add marked as pending for that sign-in only', async ({ playwright }) => {
    const ctx = await playwright.request.newContext({ baseURL: anonOrigin, maxRedirects: 0 });
    const res = await ctx.post(`/shared/${seeded.token}/signin`, { headers: { Origin: anonOrigin } });
    expect(res.status()).toBe(303);
    expect(res.headers().location).toBe(`/login?next=${encodeURIComponent(`/shared/${seeded.token}`)}`);
    expect(res.headers()['set-cookie']).toMatch(/gobbler_share_add=E2ESharedLiveToken0001;.*HttpOnly.*SameSite=Lax/i);
    // Another site cannot mark an add as pending: a cross-site POST is refused and a GET has no route.
    const cross = await ctx.post(`/shared/${seeded.token}/signin`, { headers: { Origin: 'https://attacker.example' } });
    expect(cross.status()).toBe(403);
    expect(cross.headers()['set-cookie'] ?? '').not.toContain('gobbler_share_add');
    const get = await ctx.get(`/shared/${seeded.token}/signin`);
    expect(get.status()).toBe(405);
    expect(get.headers()['set-cookie'] ?? '').not.toContain('gobbler_share_add');
    await ctx.dispose();
  });

  test('is sent to sign in, not given an add, by the add route', async ({ playwright }) => {
    const ctx = await playwright.request.newContext({ baseURL: anonOrigin, maxRedirects: 0 });
    const res = await ctx.post(`/shared/${seeded.token}/add`, { headers: { Origin: anonOrigin } });
    expect([302, 303, 403]).toContain(res.status());
    await ctx.dispose();
  });
});

test.describe('a member of another household', () => {
  test('is offered Add to my recipes and no dialog, and the copy records where it came from', async ({ browser }) => {
    const page = await open(browser, OTHER);
    await page.goto(`/shared/${seeded.token}`);
    await expect(page.getByRole('heading', { name: TITLE, level: 1 })).toBeVisible();
    await expect(page.getByTestId('shared-gate')).toHaveCount(0);
    expect(await filterOf(page)).toBe('none');
    await expect(page.getByTestId('shared-by')).toContainText(`Shared by ${MAKER}`);

    await page.getByTestId('shared-add').click();
    await expect(page).toHaveURL(/\/recipes\/\d+-red-wine-braised-short-ribs$/);
    await expect(page.getByRole('heading', { name: TITLE, level: 1 })).toBeVisible();
    // The origin is in columns of the copy, and nothing of the household's own came with it.
    await expect(page.getByTestId('shared-origin')).toContainText(`Shared by ${MAKER}, Dev household`);
    await page.goto(`${page.url()}/journal`);
    expect(await page.content()).not.toContain('e2e household private');
    await page.context().close();
  });

  test('presses the pending add once after signing in, and never again', async ({ browser }) => {
    const page = await open(browser, OTHER);
    const copies = async () => {
      await page.goto('/recipes');
      return page.getByRole('link', { name: TITLE }).count();
    };
    const before = await copies();
    // An address that asks for an add, with no mark from the sign-in route, adds nothing.
    await page.goto(`/shared/${seeded.token}?add=1`);
    await expect(page.getByTestId('shared-add')).toBeVisible();
    expect(await copies()).toBe(before);

    // Back from sign-in with the mark the route sets, the page presses Add once.
    await page.context().addCookies([{ name: 'gobbler_share_add', value: seeded.token, domain: '127.0.0.1', path: '/shared/', secure: true, httpOnly: true, sameSite: 'Lax' }]);
    await page.goto(`/shared/${seeded.token}`);
    await expect(page).toHaveURL(/\/recipes\/\d+-red-wine-braised-short-ribs$/);
    expect(await copies()).toBe(before + 1);
    // Back and a reload find the mark used up.
    for (let i = 0; i < 4 && !page.url().includes(`/shared/${seeded.token}`); i++) await page.goBack();
    await expect(page).toHaveURL(new RegExp(`/shared/${seeded.token}(\\?add=1)?$`));
    await page.reload();
    await expect(page.getByTestId('shared-add')).toBeVisible();
    expect(await copies()).toBe(before + 1);
    await page.context().close();
  });
});

test.describe('a member of the recipe’s own household', () => {
  test('is sent to the recipe page', async ({ browser }) => {
    const page = await open(browser, DEV);
    await page.goto(`/shared/${seeded.token}`);
    await expect(page).toHaveURL(new RegExp(`/recipes/${seeded.recipe}-red-wine-braised-short-ribs$`));
    await expect(page.getByTestId('history-link')).toBeVisible();
    await page.context().close();
  });

  test('adding adds nothing: the add route goes to the recipe it already has', async ({ playwright }) => {
    const ctx = await playwright.request.newContext({ baseURL: origin, maxRedirects: 0, ...asIdentity(DEV) });
    const res = await ctx.post(`/shared/${seeded.token}/add`, { headers: { Origin: origin } });
    expect(res.status()).toBe(303);
    expect(res.headers().location).toBe(`/recipes/${seeded.recipe}`);
    await ctx.dispose();
  });
});

/** A browser page that opens the sign-up server as who. */
async function openSignup(browser: Browser, who: string): Promise<Page> {
  const ctx = await browser.newContext({ baseURL: signupOrigin, ...asIdentity(who) });
  return ctx.newPage();
}

test.describe('someone signed in who belongs to no household, with sign-up off', () => {
  test('is told an invitation is needed, can close the dialog and read the recipe, and has nothing to add with', async ({ browser }) => {
    const page = await open(browser, STRANGER);
    const res = await page.goto(`/shared/${seeded.token}`);
    expect(res?.status()).toBe(200);
    const gate = page.getByTestId('shared-gate');
    await expect(gate).toBeVisible();
    await expect(gate.getByRole('heading', { name: 'You need an invitation' })).toBeVisible();
    await expect(gate).toContainText(`Ask ${MAKER} for one, and you can add this recipe once you have joined.`);
    await expect(page.getByTestId('shared-expiry')).toHaveText(`This link works until ${untilText()}`);
    // Nothing on the dialog can make a household or sign in again.
    await expect(gate.locator('form, input')).toHaveCount(0);
    await expect(page.getByRole('button', { name: 'Sign in with Google' })).toHaveCount(0);
    expect(await filterOf(page)).toContain('blur');

    await page.getByTestId('shared-read').click();
    await expect(page.getByTestId('shared-gate')).toBeHidden();
    expect(await filterOf(page)).toBe('none');
    await expect(page.getByRole('heading', { name: TITLE, level: 1 })).toBeVisible();
    await expect(page.getByTestId('shared-add')).toHaveCount(0);
    await page.context().close();
  });

  test('is refused when posting the household form by hand, and no household is made', async ({ playwright }) => {
    const ctx = await playwright.request.newContext({ baseURL: origin, maxRedirects: 0, ...asIdentity(STRANGER) });
    const res = await ctx.post(`/shared/${seeded.token}/household`, { headers: { Origin: origin }, form: { name: 'Sneaky' } });
    expect(res.status()).toBe(403);
    // Still in no household: the library is not theirs to open.
    const library = await ctx.get('/recipes');
    expect(library.status()).not.toBe(200);
    await ctx.dispose();
  });

  test('reaches the shared page and nothing more than a person in no household may', async ({ playwright }) => {
    const ctx = await playwright.request.newContext({ baseURL: origin, maxRedirects: 0, ...asIdentity(STRANGER) });
    expect((await ctx.get(`/shared/${seeded.token}`)).status()).toBe(200);
    for (const path of ['/recipes', `/recipes/${seeded.recipe}`, '/shopping', '/household']) {
      const res = await ctx.get(path);
      expect([302, 303, 403], `${path}: ${res.status()}`).toContain(res.status());
      expect(await res.text(), `${path} leaks the recipe`).not.toContain(TITLE);
    }
    await ctx.dispose();
  });
});

test.describe('someone signed in who belongs to no household, with sign-up on', () => {
  test('is offered to start a household, can close the dialog and read the recipe', async ({ browser }) => {
    const page = await openSignup(browser, STRANGER);
    await page.goto(`/shared/${seeded.token}`);
    const gate = page.getByTestId('shared-gate');
    await expect(gate).toBeVisible();
    await expect(gate.getByRole('heading', { name: 'Start your household' })).toBeVisible();
    await expect(page.getByTestId('shared-expiry')).toHaveText(`This link works until ${untilText()}`);
    await expect(gate.getByLabel('Household name')).toBeVisible();
    await expect(gate.getByRole('button', { name: 'Start household and add recipe' })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Sign in with Google' })).toHaveCount(0);
    expect(await filterOf(page)).toContain('blur');

    await page.getByTestId('shared-read').click();
    await expect(page.getByTestId('shared-gate')).toBeHidden();
    expect(await filterOf(page)).toBe('none');
    await expect(page.getByRole('heading', { name: TITLE, level: 1 })).toBeVisible();
    await page.context().close();
  });

  test('starts a household with the name given and gets the recipe in it', async ({ browser }) => {
    const page = await openSignup(browser, STRANGER);
    await page.goto(`/shared/${seeded.token}`);
    // A name is required: the browser does not post an empty one.
    await page.getByTestId('shared-start').click();
    await expect(page).toHaveURL(new RegExp(`/shared/${seeded.token}$`));
    await page.getByLabel('Household name').fill('The Strangers');
    await page.getByTestId('shared-start').click();
    await expect(page).toHaveURL(/\/recipes\/\d+-red-wine-braised-short-ribs$/);
    await expect(page.getByRole('heading', { name: TITLE, level: 1 })).toBeVisible();
    await expect(page.getByTestId('shared-origin')).toContainText(`Shared by ${MAKER}, Dev household`);
    // They are now a member of the household they named, and the recipe is in its library.
    await page.goto('/recipes');
    await expect(page.getByRole('link', { name: TITLE }).first()).toBeVisible();
    await page.goto('/household');
    await expect(page.getByText('The Strangers').first()).toBeVisible();
    // A second visit offers Add, as to any member, and no dialog.
    await page.goto(`/shared/${seeded.token}`);
    await expect(page.getByTestId('shared-gate')).toHaveCount(0);
    await expect(page.getByTestId('shared-add')).toBeVisible();
    await page.context().close();
  });

  test('cannot start a second household by posting the form again', async ({ playwright }) => {
    const ctx = await playwright.request.newContext({ baseURL: signupOrigin, maxRedirects: 0, ...asIdentity(STRANGER) });
    const res = await ctx.post(`/shared/${seeded.token}/household`, { headers: { Origin: signupOrigin }, form: { name: 'Again' } });
    expect(res.status()).toBe(303);
    expect(res.headers().location).toBe(`/shared/${seeded.token}`);
    await ctx.dispose();
  });

  test('is refused a cross-site post, and a dead link answers the one 404', async ({ playwright }) => {
    const ctx = await playwright.request.newContext({ baseURL: signupOrigin, maxRedirects: 0, ...asIdentity('another-newcomer@e2e.example') });
    const cross = await ctx.post(`/shared/${seeded.token}/household`, { headers: { Origin: 'https://attacker.example' }, form: { name: 'Cross' } });
    expect(cross.status()).toBe(403);
    const bodies: string[] = [];
    for (const token of ['zzzzzzzzzzzzzzzzzzzzzz', seeded.revoked, seeded.expired]) {
      const res = await ctx.post(`/shared/${token}/household`, { headers: { Origin: signupOrigin }, form: { name: 'Dead' } });
      expect(res.status(), token).toBe(404);
      bodies.push((await res.text()).split(token).join('TOKEN'));
    }
    expect(bodies[1]).toBe(bodies[0]);
    expect(bodies[2]).toBe(bodies[0]);
    // Nothing was made: they still see the start dialog on a live link.
    const page = await ctx.get(`/shared/${seeded.token}`);
    expect(await page.text()).toContain('Start your household');
    await ctx.dispose();
  });
});

test.describe('a link that is not live', () => {
  test('an unknown, a revoked and an expired token are one 404', async ({ playwright }) => {
    for (const who of [null, OTHER]) {
      const ctx = await playwright.request.newContext(who === null ? { baseURL: anonOrigin } : { baseURL: origin, ...asIdentity(who) });
      const bodies: string[] = [];
      for (const token of ['zzzzzzzzzzzzzzzzzzzzzz', seeded.revoked, seeded.expired]) {
        const res = await ctx.get(`/shared/${token}`);
        expect(res.status(), `${who}: ${token}`).toBe(404);
        bodies.push((await res.text()).split(token).join('TOKEN'));
        for (const sub of ['picture', 'avatar', 'thumbnail']) expect((await ctx.get(`/shared/${token}/${sub}`)).status()).toBe(404);
        expect((await ctx.post(`/shared/${token}/signin`, { headers: { Origin: who === null ? anonOrigin : origin } })).status()).toBe(404);
      }
      expect(bodies[1]).toBe(bodies[0]);
      expect(bodies[2]).toBe(bodies[0]);
      await ctx.dispose();
    }
  });

  test('a live link serves its video preview under the share, and the page draws it from there', async ({ playwright }) => {
    const ctx = await playwright.request.newContext({ baseURL: anonOrigin });
    const res = await ctx.get(`/shared/${seeded.token}/thumbnail`);
    expect(res.status()).toBe(200);
    expect(res.headers()['content-type']).toBe('image/png');
    const page = await ctx.get(`/shared/${seeded.token}`);
    const html = await page.text();
    expect(html).toContain(`src="/shared/${seeded.token}/thumbnail"`);
    expect(html).not.toContain('/video/thumbnail');
    await ctx.dispose();
  });

  test('a live link whose recipe has no picture or uploaded avatar answers 404 for both, which leaves the placeholder', async ({ playwright }) => {
    const ctx = await playwright.request.newContext({ baseURL: anonOrigin });
    expect((await ctx.get(`/shared/${seeded.token}/picture`)).status()).toBe(404);
    expect((await ctx.get(`/shared/${seeded.token}/avatar`)).status()).toBe(404);
    await ctx.dispose();
  });
});
