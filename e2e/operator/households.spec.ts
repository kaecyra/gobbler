import { test, expect, type Page } from '@playwright/test';
import { OPERATOR, asIdentity } from '../fixtures/identity';
import { startHousehold } from '../household/support';
import { expectTapTargets } from '../fixtures/tap';

// The operator's households list (ADR-00062): every household's metadata, and
// rename, note, suspend and delete on each household's own page. The shared
// dev-auth server lists OPERATOR (a member of no household) as an operator.
// Other specs start households on the same server, so each test starts its own
// under a name no other uses.

const unique = (label: string) => `${label} ${Date.now().toString(36)}${Math.random().toString(36).slice(2, 6)}`;

/** The list's row of the household named name. */
const rowOf = (page: Page, name: string) =>
  page.getByTestId('household-row').filter({ has: page.getByTestId('household-name').getByText(name, { exact: true }) });

/** Opens the household's own page from the list and returns its id. */
async function open(page: Page, name: string): Promise<string> {
  await page.goto('/operator/households');
  await rowOf(page, name).getByTestId('household-name').click();
  await expect(page.getByRole('heading', { name, level: 1 })).toBeVisible();
  const id = page.url().match(/\/operator\/households\/(\d+)$/)?.[1];
  expect(id).toBeTruthy();
  return id!;
}

test.describe('the operator', () => {
  test.use(asIdentity(OPERATOR));

  test('lists a household with its founder and counts, and reaches it from the rail', async ({ page, browser, baseURL }) => {
    const name = unique('Listed');
    const { email, ctx } = await startHousehold(browser, baseURL, name);
    await ctx.close();

    await page.goto('/operator');
    await page.getByRole('navigation', { name: 'Operator' }).getByRole('link', { name: 'Households' }).click();
    await expect(page).toHaveURL(/\/operator\/households$/);
    await expect(page.getByRole('heading', { name: 'Households', level: 1 })).toBeVisible();
    await expect(page.getByRole('navigation', { name: 'Operator' }).getByRole('link', { name: 'Households' })).toHaveAttribute('aria-current', 'page');

    const row = rowOf(page, name);
    await expect(row).toHaveCount(1);
    await expect(row.getByTestId('household-founder')).toContainText(email.split('@')[0]);
    await expect(row.getByTestId('household-founder')).toContainText(email);
    await expect(row.getByTestId('household-members')).toHaveText('1');
    await expect(row.getByTestId('household-recipes')).toHaveText('0');
    await expect(row.getByTestId('household-cost-recent')).toHaveText('$0.00');
    await expect(row.getByTestId('household-suspended')).toHaveCount(0);
    // The founder signed in to start it, so the household has been active.
    await expect(row.getByTestId('household-last-seen')).toHaveText('Today');
  });

  test('renames a household and writes a note on it', async ({ page, browser, baseURL }) => {
    const name = unique('Rename');
    const { ctx } = await startHousehold(browser, baseURL, name);
    await ctx.close();
    const id = await open(page, name);
    await expect(page.getByTestId('rename-form')).toHaveAttribute('action', `/operator/households/${id}/rename`);
    await expect(page.getByTestId('note-form')).toHaveAttribute('action', `/operator/households/${id}/note`);

    const renamed = unique('Renamed');
    await page.getByLabel('Household name').first().fill(renamed);
    await page.getByRole('button', { name: 'Rename' }).click();
    await expect(page).toHaveURL(new RegExp(`/operator/households/${id}$`));
    await expect(page.getByRole('heading', { name: renamed, level: 1 })).toBeVisible();
    const crumbs = page.getByRole('navigation', { name: 'Breadcrumb' });
    await expect(crumbs.getByRole('link', { name: 'Households' })).toHaveAttribute('href', '/operator/households');
    await expect(crumbs.locator('[aria-current="page"]')).toHaveText(renamed);

    await page.getByTestId('note-field').fill('Pays for the disk.\nAsk before deleting.');
    await page.getByRole('button', { name: 'Save note' }).click();
    await expect(page.getByTestId('note-field')).toHaveValue('Pays for the disk.\nAsk before deleting.');

    await page.goto('/operator/households');
    await expect(rowOf(page, renamed).getByTestId('household-note')).toHaveText('Pays for the disk.\nAsk before deleting.');
    await expect(rowOf(page, name)).toHaveCount(0);
  });

  test('a blank name is refused on the page', async ({ page, browser, baseURL }) => {
    const name = unique('Blank');
    const { ctx } = await startHousehold(browser, baseURL, name);
    await ctx.close();
    const id = await open(page, name);
    const res = await page.request.post(`/operator/households/${id}/rename`, { form: { name: ' ' }, headers: { 'Sec-Fetch-Site': 'same-origin' }, maxRedirects: 0 });
    expect(res.status()).toBe(422);
    expect(await res.text()).toContain('data-testid="household-problem"');
  });

  test('suspends and unsuspends a household', async ({ page, browser, baseURL }) => {
    const name = unique('Suspend');
    const { ctx } = await startHousehold(browser, baseURL, name);
    await ctx.close();
    const id = await open(page, name);

    await expect(page.locator(`form[action="/operator/households/${id}/suspend"]`)).toHaveCount(1);
    await page.getByTestId('suspend').click();
    await expect(page).toHaveURL(new RegExp(`/operator/households/${id}$`));
    await expect(page.getByTestId('household-detail').getByTestId('household-suspended')).toBeVisible();
    await expect(page.getByTestId('suspend')).toHaveCount(0);
    await page.goto('/operator/households');
    await expect(rowOf(page, name).getByTestId('household-suspended')).toHaveText('Suspended');

    await page.goto(`/operator/households/${id}`);
    await expect(page.locator(`form[action="/operator/households/${id}/unsuspend"]`)).toHaveCount(1);
    await page.getByTestId('unsuspend').click();
    await expect(page.getByTestId('household-detail').getByTestId('household-active')).toBeVisible();
    await page.goto('/operator/households');
    await expect(rowOf(page, name).getByTestId('household-suspended')).toHaveCount(0);
  });

  test('deletes a household only when its name is typed', async ({ page, browser, baseURL }) => {
    const name = unique('Delete');
    const { ctx } = await startHousehold(browser, baseURL, name);
    const id = await open(page, name);
    await expect(page.getByTestId('delete-form')).toHaveAttribute('action', `/operator/households/${id}/delete`);

    const confirm = page.getByTestId('delete-form').getByLabel('Household name');
    await confirm.fill(name.toLowerCase());
    await page.getByRole('button', { name: 'Delete the household and all its data' }).click();
    await expect(page.getByTestId('household-problem')).toContainText('does not match');
    await page.goto('/operator/households');
    await expect(rowOf(page, name)).toHaveCount(1);

    await page.goto(`/operator/households/${id}`);
    await page.getByTestId('delete-form').getByLabel('Household name').fill(name);
    await page.getByRole('button', { name: 'Delete the household and all its data' }).click();
    await expect(page).toHaveURL(/\/operator\/households$/);
    await expect(rowOf(page, name)).toHaveCount(0);
    expect((await page.request.get(`/operator/households/${id}`)).status()).toBe(404);

    // The former member now belongs to no household.
    const member = await ctx.newPage();
    expect((await member.goto('/recipes'))?.status()).toBe(403);
    await expect(member.getByTestId('nonmember-email')).toBeVisible();
    await ctx.close();
  });

  test('the list scrolls sideways inside its panel on a phone', async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 800 });
    await page.goto('/operator/households');
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
  });

  test('the pages keep every control at least 44px tall', async ({ page, browser, baseURL }) => {
    const name = unique('Tap');
    const { ctx } = await startHousehold(browser, baseURL, name);
    await ctx.close();
    await open(page, name);
    expect(await expectTapTargets(page)).toBeGreaterThan(5);
    await page.goto('/operator/households');
    expect(await expectTapTargets(page)).toBeGreaterThan(5);
  });
});
