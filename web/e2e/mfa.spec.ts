import { expect, test, type Page } from '@playwright/test';

const DESKTOP = { width: 1440, height: 900 };
const PHONE = { width: 390, height: 844 };
const shot = (name: string) => `test-results/screens/${name}.png`;

async function collectErrors(page: Page) {
  const errors: string[] = [];
  page.on('pageerror', (e) => errors.push(e.message));
  page.on('console', (m) => m.type() === 'error' && errors.push(m.text()));
  return errors;
}

async function noOverflow(page: Page, width: number) {
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
  expect(overflow, `horizontal overflow at ${width}px`).toBeLessThanOrEqual(0);
}

// The mock server keeps its state until the page reloads, so each width runs
// the whole story in one page: set up, sign out, sign in with the code.
test('two-factor sign-in: set up on My account, then the second sign-in step, at desktop and phone width', async ({ page }) => {
  const errors = await collectErrors(page);
  for (const [name, size] of [['1440', DESKTOP], ['390', PHONE]] as const) {
    await page.setViewportSize(size);
    // A reload resets the mock server, but not the CSRF cookie its last sign-in set.
    await page.context().clearCookies();
    await page.goto('/account');
    const panel = page.getByRole('region', { name: 'Two-factor sign-in' });
    await panel.getByRole('button', { name: 'Set up two-factor sign-in' }).click();
    await expect(panel.getByRole('img', { name: /QR code to add/ })).toBeVisible();
    await expect(panel.getByTestId('totp-key')).toHaveText(/^[A-Z2-7]{4}( [A-Z2-7]{4}){7}$/);
    await page.evaluate(() => document.fonts.ready);
    await panel.screenshot({ path: shot(`mfa-setup-${name}`) });
    await noOverflow(page, size.width);

    await panel.getByLabel('Six-digit code').fill('123456');
    await panel.getByRole('button', { name: 'Turn on two-factor sign-in' }).click();
    await expect(panel.getByRole('list', { name: 'Recovery codes' }).getByRole('listitem')).toHaveCount(10);
    await panel.screenshot({ path: shot(`mfa-codes-${name}`) });
    await noOverflow(page, size.width);
    await panel.getByText('I have saved the recovery codes').click();
    await panel.getByRole('button', { name: 'Done' }).click();
    await expect(panel.getByText('10 left')).toBeVisible();

    await page.getByRole('button', { name: /^Account/ }).click();
    await page.getByRole('menuitem', { name: 'Sign out' }).click();
    await expect(page).toHaveURL(/\/login/);
    await page.getByLabel('Username').fill('d.ismoilov');
    await page.getByLabel('Password').fill('password1234');
    await page.getByRole('button', { name: 'Sign in' }).click();
    const code = page.getByLabel('Six-digit code');
    await expect(code).toBeFocused();
    await page.screenshot({ path: shot(`mfa-signin-${name}`) });
    await noOverflow(page, size.width);
    await code.fill('000000');
    await page.getByRole('button', { name: 'Verify' }).click();
    await expect(page.getByRole('alert')).toHaveText(/That code is not valid/);
    await code.fill('654321');
    await page.getByRole('button', { name: 'Verify' }).click();
    await expect(page.getByRole('heading', { level: 1, name: 'What do you need today?' })).toBeVisible();
  }
  // The wrong code answers 401 on purpose; the browser logs that.
  expect(errors.filter((e) => !/status of 401/.test(e))).toEqual([]);
});

test('a user the policy covers sets up two-factor sign-in before anything else', async ({ page }) => {
  const errors = await collectErrors(page);
  await page.setViewportSize(PHONE);
  await page.goto('/account');
  await page.getByRole('button', { name: /^Account/ }).click();
  await page.getByRole('menuitem', { name: 'Sign out' }).click();
  await page.getByLabel('Username').fill('mfa-required');
  await page.getByLabel('Password').fill('password1234');
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page.getByRole('heading', { level: 1, name: 'Set up two-factor sign-in' })).toBeVisible();
  await expect(page.getByRole('img', { name: /QR code to add/ })).toBeVisible();
  await page.screenshot({ path: shot('mfa-required-390'), fullPage: true });
  await noOverflow(page, PHONE.width);
  await page.getByLabel('Six-digit code').fill('123456');
  await page.getByRole('button', { name: 'Turn on two-factor sign-in' }).click();
  await page.getByText('I have saved the recovery codes').click();
  await page.getByRole('button', { name: 'Continue' }).click();
  await expect(page.getByRole('heading', { level: 1, name: 'What do you need today?' })).toBeVisible();
  expect(errors).toEqual([]);
});
