import { test, expect } from '@playwright/test';
import { OPERATOR, asIdentity } from '../fixtures/identity';

// The Maintenance section of the Deployment page (ADR-00061), on the shared
// server, which runs `gobbler serve` with its real tasks: the backup, the
// proposal and picture sweeps and the OpenRouter price sync. The backup is the
// task Run now records here: on this server it is a local snapshot of a
// throwaway database, with no network and no S3. The sweeps and the price sync
// run at start-up; the price sync has no model to price on a fresh database,
// so it fetches nothing.
test.describe('maintenance', () => {
  test.use(asIdentity(OPERATOR));

  test('lists the backup, the sweeps and the price sync with their schedules', async ({ page }) => {
    const res = await page.goto('/operator/settings');
    expect(res?.status()).toBe(200);
    const section = page.getByTestId('maintenance');
    await expect(section.getByRole('heading', { name: 'Maintenance', level: 2 })).toBeVisible();
    await expect(section.getByRole('heading', { level: 3 })).toHaveText(['backup', 'sweeps', 'price-sync']);
    await expect(page.getByTestId('task-backup').getByTestId('task-schedule')).toHaveText(/^Daily at \d{2}:\d{2}$/);
    await expect(page.getByTestId('task-sweeps').getByTestId('task-schedule')).toHaveText('Every hour');
    await expect(page.getByTestId('task-price-sync').getByTestId('task-schedule')).toHaveText('Every 24 hours');
    // The start-up sweep is recorded with what it did.
    await expect(page.getByTestId('task-sweeps').getByTestId('task-run').first()).toContainText('Proposals:');
  });

  test('Run now records a run of the backup', async ({ page }) => {
    await page.goto('/operator/settings');
    const backup = page.getByTestId('task-backup');
    const runsBefore = await backup.getByTestId('task-run').count();
    const answered = page.waitForResponse((r) => r.url().endsWith('/operator/settings/maintenance/backup/run') && r.request().method() === 'POST');
    await backup.getByRole('button', { name: 'Run backup now' }).click();
    expect((await answered).status()).toBe(200);
    // Run now queues the run; the page shows it once it has ended.
    await expect(async () => {
      await page.reload();
      await expect(page.getByTestId('task-backup').getByTestId('task-run')).toHaveCount(runsBefore + 1, { timeout: 1000 });
    }).toPass({ timeout: 20_000 });
    const lastRun = page.getByTestId('task-backup').getByTestId('task-last-run');
    await expect(lastRun.locator('.tag')).toHaveText('ok');
    await expect(page.getByTestId('task-backup').getByTestId('task-run').first()).toContainText('snapshot');
    await expect(page.getByTestId('task-backup').getByTestId('task-last-success')).not.toHaveText('Never');
    await expect(page.getByTestId('backup-last-success')).toBeVisible();
  });

  test('Run now and the push URL refuse a task that is not registered', async ({ request }) => {
    const headers = { 'Sec-Fetch-Site': 'same-origin' };
    const run = await request.post('/operator/settings/maintenance/no-such-task/run', { headers, maxRedirects: 0 });
    expect(run.status()).toBe(404);
    const save = await request.post('/operator/settings/maintenance/no-such-task/push-url', {
      headers,
      form: { push_url: 'https://kuma.example/api/push/e2etoken' },
      maxRedirects: 0,
    });
    expect(save.status()).toBe(404);
    expect(await save.text()).not.toContain('e2etoken');
    const clear = await request.post('/operator/settings/maintenance/no-such-task/push-url/clear', { headers, maxRedirects: 0 });
    expect(clear.status()).toBe(404);
  });
});
