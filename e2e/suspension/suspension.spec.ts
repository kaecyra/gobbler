import { test, expect } from '@playwright/test';
import { execFileSync, spawn, type ChildProcess } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { DEV, OTHER, asIdentity } from '../fixtures/identity';
import { portFromEnv } from '../fixtures/ports.mjs';

// A suspended household (ADR-00062). The seed (seed/main.go) gives the dev
// household a recipe with a live share link and suspends it; the spec then
// lifts the suspension in the running server's database, as the operator's
// page would, and finds every path open again with no other step.
//
// The server runs with the dev bypass on a data directory of its own, since
// suspending the dev household on the shared server would close it for every
// other spec.
const bin = process.env.GOBBLER_E2E_BIN;
if (!bin) throw new Error('GOBBLER_E2E_BIN is not set; run through `make e2e`');

const port = await portFromEnv(process.env, 'GOBBLER_E2E_SUSPENSION_PORT');
const origin = `http://127.0.0.1:${port}`;
const repoRoot = fileURLToPath(new URL('../..', import.meta.url));

const TOKEN = 'E2ESuspendedLinkToken1';
const TITLE = 'Suspended household toast';
const SUSPENDED = 'Your household is suspended';

let work = '';
let server: ChildProcess | undefined;

test.describe.configure({ mode: 'serial' });

function seed(action: string) {
  execFileSync('go', ['run', './e2e/suspension/seed', work, action], { cwd: repoRoot, encoding: 'utf8' });
}

test.beforeAll(async () => {
  test.setTimeout(120_000);
  if (await fetch(`${origin}/healthz`).then(() => true, () => false)) throw new Error(`something already listens on ${origin}`);
  work = mkdtempSync(join(tmpdir(), 'gobbler-e2e-suspension-'));
  seed('seed');
  server = spawn(bin!, ['serve'], {
    env: {
      PATH: process.env.PATH ?? '',
      GOBBLER_LISTEN_ADDR: `127.0.0.1:${port}`,
      GOBBLER_DATA_DIR: work,
      GOBBLER_LOG_LEVEL: 'warn',
      GOBBLER_DEV_AUTH_BYPASS: 'true',
    },
    stdio: 'inherit',
  });
  const deadline = Date.now() + 20_000;
  for (;;) {
    if (await fetch(`${origin}/healthz`).then((r) => r.ok, () => false)) break;
    if (Date.now() > deadline) throw new Error(`the server at ${origin} did not start`);
    await new Promise((r) => setTimeout(r, 100));
  }
});

test.afterAll(async () => {
  if (server && server.exitCode === null) {
    const exited = new Promise((resolve) => server!.once('exit', resolve));
    server.kill('SIGTERM');
    await exited;
  }
  if (work) rmSync(work, { recursive: true, force: true });
});

test('a suspended household is closed, and lifting the suspension opens it again', async ({ browser }) => {
  const dev = await browser.newContext({ baseURL: origin, ...asIdentity(DEV) });
  const page = await dev.newPage();

  for (const path of ['/', '/recipes']) {
    const res = await page.goto(path);
    expect(res?.status(), path).toBe(403);
    await expect(page.getByRole('heading', { name: SUSPENDED }), path).toBeVisible();
    await expect(page.locator('body'), path).not.toContainText(TITLE);
  }
  // The member's profile still opens.
  expect((await page.goto('/profile'))?.status()).toBe(200);

  // The share link answers as an unknown token does.
  const visitor = await browser.newContext({ baseURL: origin, ...asIdentity(OTHER) });
  for (const path of [`/shared/${TOKEN}`, `/shared/${TOKEN}/picture`, `/shared/${TOKEN}/thumbnail`]) {
    expect((await visitor.request.get(path)).status(), path).toBe(404);
  }
  expect((await visitor.request.post(`/shared/${TOKEN}/add`)).status()).toBe(404);
  // Another household is untouched.
  expect((await visitor.request.get('/recipes')).status()).toBe(200);

  seed('unsuspend');

  const res = await page.goto('/recipes');
  expect(res?.status()).toBe(200);
  await expect(page.getByRole('link', { name: TITLE }).first()).toBeVisible();
  const shared = await visitor.newPage();
  expect((await shared.goto(`/shared/${TOKEN}`))?.status()).toBe(200);
  await expect(shared.getByRole('heading', { name: TITLE, level: 1 })).toBeVisible();

  await dev.close();
  await visitor.close();
});
