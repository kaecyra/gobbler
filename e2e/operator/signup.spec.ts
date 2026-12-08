import { test, expect, type Page } from '@playwright/test';
import { OPERATOR, asIdentity } from '../fixtures/identity';

// The sign-up switch in the Deployment page's Features panel (ADR-00060):
// sign-up from shared recipes is off until the operator turns it on. What the
// setting lets a person do is covered by internal/api/households.

const signupSwitch = (page: Page) => page.getByTestId('feature-signup').getByRole('switch', { name: 'Sign-up from shared recipes' });

// press clicks the switch and waits for the answer, so a reload after it
// cannot cancel the post.
async function press(page: Page) {
  const answered = page.waitForResponse((r) => r.url().endsWith('/operator/settings/features/signup') && r.request().method() === 'POST');
  await signupSwitch(page).click();
  await answered;
}

test.describe('sign-up from shared recipes setting', () => {
  test.use(asIdentity(OPERATOR));
  test.describe.configure({ mode: 'serial' });

  // The server is shared with every other spec: whatever the test left, the
  // setting goes back to off even when an assertion failed.
  test.afterEach(async ({ request }) => {
    const res = await request.post('/operator/settings/features/signup', {
      form: { signup_from_shares: '' },
      headers: { 'Sec-Fetch-Site': 'same-origin' },
      maxRedirects: 0,
    });
    expect(res.status()).toBe(303);
  });

  test('is off by default, can be turned on and off, and the choice persists', async ({ page }) => {
    await page.goto('/operator/settings');
    await expect(signupSwitch(page)).toHaveAttribute('aria-checked', 'false');

    await press(page);
    await expect(signupSwitch(page)).toHaveAttribute('aria-checked', 'true');
    await page.reload();
    await expect(signupSwitch(page)).toHaveAttribute('aria-checked', 'true');

    await press(page);
    await expect(signupSwitch(page)).toHaveAttribute('aria-checked', 'false');
    await page.reload();
    await expect(signupSwitch(page)).toHaveAttribute('aria-checked', 'false');
  });

  test('works without scripts, through a post and a redirect', async ({ browser, baseURL }) => {
    const context = await browser.newContext({ baseURL, ...asIdentity(OPERATOR), javaScriptEnabled: false });
    const page = await context.newPage();
    try {
      await page.goto('/operator/settings');
      // Without scripts the tabs are hidden and every integration is shown.
      await expect(page.getByTestId('integration-tabs')).toBeHidden();
      for (const name of ['llm', 'mail', 'youtube']) await expect(page.getByTestId(`integration-${name}`)).toBeVisible();
      await signupSwitch(page).click();
      await expect(page).toHaveURL(/\/operator\/settings$/);
      await expect(signupSwitch(page)).toHaveAttribute('aria-checked', 'true');
      await signupSwitch(page).click();
      await expect(signupSwitch(page)).toHaveAttribute('aria-checked', 'false');
    } finally {
      await context.close();
    }
  });
});
