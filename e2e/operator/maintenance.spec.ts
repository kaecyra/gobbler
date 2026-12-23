import { test, expect } from '@playwright/test';
import { OPERATOR, asIdentity } from '../fixtures/identity';

// The Maintenance section of the Deployment page (ADR-00061), on the shared
// server, which runs `gobbler serve` with its real tasks: the backup, the
// proposal and picture sweeps, the OpenRouter price sync and the ingredient
// densities. The backup is the task Run now records here: on this server it is
// a local snapshot of a throwaway database, with no network and no S3. The
// sweeps, the price sync and the densities run at start-up; the price sync has
// no model to price on a fresh database, so it fetches nothing.
test.describe('maintenance', () => {
  test.use(asIdentity(OPERATOR));

  test('lists every task by name with its schedule', async ({ page }) => {
    const res = await page.goto('/operator/settings');
    expect(res?.status()).toBe(200);
    const section = page.getByTestId('maintenance');
    await expect(section.getByRole('heading', { name: 'Maintenance', level: 2 })).toBeVisible();
    // One tab per task, its accessible name carrying the last run's outcome.
    await expect(section.getByRole('tab')).toHaveText([/^Backup, /, /^Draft and picture clean-up, /, /^LLM price sync, /, /^Ingredient densities, /, /^New ingredients, /]);
    await expect(page.getByTestId('task-backup').getByTestId('task-schedule')).toHaveText(/^Daily at \d{2}:\d{2}$/);
    await expect(page.getByTestId('task-sweeps').getByTestId('task-schedule')).toHaveText('Every hour');
    await expect(page.getByTestId('task-price-sync').getByTestId('task-schedule')).toHaveText('Every 24 hours');
    await expect(page.getByTestId('task-catalog-densities').getByTestId('task-schedule')).toHaveText('Every 24 hours');
    await expect(page.getByTestId('task-ingredient-completion').getByTestId('task-schedule')).toHaveText('Every hour');
    // The start-up sweep is recorded with what it did.
    await expect(page.getByTestId('task-sweeps').getByTestId('task-run').first()).toContainText('Proposals:');
  });

  test('a tab shows its task and the arrow keys move between tabs', async ({ page }) => {
    await page.goto('/operator/settings');
    const section = page.getByTestId('maintenance');
    // One panel shows at a time.
    await expect(section.getByRole('tabpanel')).toHaveCount(1);
    await section.getByRole('tab', { name: /^Draft and picture clean-up/ }).click();
    await expect(section.getByRole('tab', { name: /^Draft and picture clean-up/ })).toHaveAttribute('aria-selected', 'true');
    await expect(page.getByTestId('task-sweeps')).toBeVisible();
    await expect(section.getByRole('tabpanel')).toHaveCount(1);
    await expect(section.getByRole('tabpanel')).toHaveAccessibleName(/^Draft and picture clean-up/);

    await page.keyboard.press('ArrowRight');
    const prices = section.getByRole('tab', { name: /^LLM price sync/ });
    await expect(prices).toBeFocused();
    await expect(prices).toHaveAttribute('aria-selected', 'true');
    await expect(prices).toHaveAttribute('tabindex', '0');
    await expect(page.getByTestId('task-price-sync')).toBeVisible();
    await expect(page.getByTestId('task-sweeps')).toBeHidden();
    await page.keyboard.press('Home');
    await expect(section.getByRole('tab', { name: /^Backup/ })).toBeFocused();
    await expect(page.getByTestId('task-backup')).toBeVisible();
  });

  test('the tab whose Run now was pressed stays open after the section is redrawn', async ({ page }) => {
    await page.goto('/operator/settings');
    const section = page.getByTestId('maintenance');
    await section.getByRole('tab', { name: /^Draft and picture clean-up/ }).click();
    const answered = page.waitForResponse((r) => r.url().endsWith('/operator/settings/maintenance/sweeps/run') && r.request().method() === 'POST');
    await page.getByRole('button', { name: 'Run Draft and picture clean-up now' }).click();
    expect((await answered).status()).toBe(200);
    await expect(section.getByRole('tab', { name: /^Draft and picture clean-up/ })).toHaveAttribute('aria-selected', 'true');
    await expect(page.getByTestId('task-sweeps')).toBeVisible();
    await expect(section.getByRole('tabpanel')).toHaveCount(1);
  });

  test('Run now records a run of the backup', async ({ page }) => {
    await page.goto('/operator/settings');
    // The backup's panel shows once its tab is selected.
    await page.getByTestId('maintenance').getByRole('tab', { name: /^Backup/ }).click();
    const backup = page.getByTestId('task-backup');
    const runsBefore = await backup.getByTestId('task-run').count();
    const answered = page.waitForResponse((r) => r.url().endsWith('/operator/settings/maintenance/backup/run') && r.request().method() === 'POST');
    await backup.getByRole('button', { name: 'Run Backup now' }).click();
    expect((await answered).status()).toBe(200);
    // Run now queues the run; the page shows it once it has ended.
    await expect(async () => {
      await page.reload();
      await expect(page.getByTestId('task-backup').getByTestId('task-run')).toHaveCount(runsBefore + 1, { timeout: 1000 });
    }).toPass({ timeout: 20_000 });
    // The newest run is the first row of the task's runs table.
    const lastRun = page.getByTestId('task-backup').getByTestId('task-run').first();
    await expect(lastRun.locator('.tag')).toHaveText('ok');
    await expect(lastRun).toContainText('snapshot');
    await expect(page.getByTestId('task-backup').getByTestId('task-last-success')).not.toHaveText('Never');
  });

  test.describe('without scripts', () => {
    test.use({ javaScriptEnabled: false });

    test('every task shows, stacked under its name', async ({ page }) => {
      await page.goto('/operator/settings');
      const section = page.getByTestId('maintenance');
      await expect(section.getByRole('tablist')).toBeHidden();
      await expect(section.getByRole('heading', { level: 3 })).toHaveText(['Backup', 'Draft and picture clean-up', 'LLM price sync', 'Ingredient densities', 'New ingredients']);
      for (const task of ['backup', 'sweeps', 'price-sync', 'catalog-densities', 'ingredient-completion']) {
        await expect(page.getByTestId(`task-${task}`)).toBeVisible();
      }
    });
  });

  test('Run now refuses a task that is not registered', async ({ request }) => {
    const headers = { 'Sec-Fetch-Site': 'same-origin' };
    const run = await request.post('/operator/settings/maintenance/no-such-task/run', { headers, maxRedirects: 0 });
    expect(run.status()).toBe(404);
  });
});
