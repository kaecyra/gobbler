import { test, expect } from '@playwright/test';
import { OPERATOR, asIdentity } from '../fixtures/identity';

// The Households section of the Deployment page (ADR-00060): sign-up from
// shared recipes is off until the operator turns it on. What the setting lets a
// person do is covered by internal/api/households.
test.describe('sign-up from shared recipes setting', () => {
  test.use(asIdentity(OPERATOR));
  test.describe.configure({ mode: 'serial' });

  // The server is shared with every other spec: whatever the test left, the
  // setting goes back to Off even when an assertion failed.
  test.afterEach(async ({ page }) => {
    await page.goto('/operator/settings');
    const section = page.getByTestId('integration-households');
    await section.getByLabel('Sign-up from shared recipes').selectOption('');
    await section.getByRole('button', { name: 'Save' }).click();
    await expect(page.getByTestId('integration-households').getByLabel('Sign-up from shared recipes')).toHaveValue('');
  });

  test('is off by default, can be turned on and off, and the choice persists', async ({ page }) => {
    await page.goto('/operator/settings');
    const section = page.getByTestId('integration-households');
    await expect(section.getByRole('heading', { name: 'Households' })).toBeVisible();
    const select = section.getByLabel('Sign-up from shared recipes');
    await expect(select).toHaveValue('');
    await expect(select.locator('option:checked')).toHaveText('Off');

    await select.selectOption('on');
    await section.getByRole('button', { name: 'Save' }).click();
    await expect(select).toHaveValue('on');
    await page.reload();
    await expect(select).toHaveValue('on');

    await select.selectOption('');
    await section.getByRole('button', { name: 'Save' }).click();
    await page.reload();
    await expect(select).toHaveValue('');
  });
});
