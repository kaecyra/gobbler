import { test, expect } from '@playwright/test';
import { OPERATOR, asIdentity } from '../fixtures/identity';

// The Maintenance section of the Deployment page (ADR-00061). `gobbler serve`
// registers no maintenance task yet (cmd/gobbler/tasks.go), and the e2e
// harness cannot register one without a test-only hook in the binary, so what
// the shared server can show is that the section is absent and that each
// maintenance route answers 404 for a task that is not registered. Listing a
// task with its last run and last success, Run now recording a run, and the
// write-only push URL are covered over a real runner and store in
// internal/web/settings/maintenance_test.go.
test.describe('maintenance', () => {
  test.use(asIdentity(OPERATOR));

  test('with no task registered the Deployment page shows no maintenance section', async ({ page }) => {
    const res = await page.goto('/operator/settings');
    expect(res?.status()).toBe(200);
    await expect(page.getByTestId('backup')).toBeVisible();
    await expect(page.getByTestId('maintenance')).toHaveCount(0);
    await expect(page.getByRole('heading', { name: 'Maintenance' })).toHaveCount(0);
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
