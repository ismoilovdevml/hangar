import { expect, test, type Page } from '@playwright/test';

const DESKTOP = { width: 1440, height: 900 };
const PHONE = { width: 390, height: 844 };
const SIZES = [
  ['1440', DESKTOP],
  ['390', PHONE],
] as const;
const shot = (name: string) => `test-results/screens/${name}.png`;
const NOW = new Date('2026-11-03T09:00:00Z');

function collectErrors(page: Page) {
  const errors: string[] = [];
  page.on('pageerror', (e) => errors.push(e.message));
  page.on('console', (m) => m.type() === 'error' && errors.push(m.text()));
  return errors;
}

async function checkFrame(page: Page, name: string) {
  await page.evaluate(() => document.fonts.ready);
  await page.screenshot({ path: shot(name), fullPage: true });
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
  expect(overflow, `horizontal overflow on ${name}`).toBeLessThanOrEqual(0);
}

test.beforeEach(async ({ page }) => {
  await page.clock.setFixedTime(NOW);
});

test('cleanup policy editor previews before saving at desktop and phone width', async ({ page }) => {
  const errors = collectErrors(page);
  for (const [w, size] of SIZES) {
    await page.setViewportSize(size);
    await page.goto('/cleanup?policy=docker-lean');
    await expect(page.getByRole('heading', { level: 2, name: 'docker-lean' })).toBeVisible();
    await expect(page.getByLabel('Days since published')).toHaveValue('90');
    if (w === '1440') {
      // Full-page shots stretch the sticky sidebar; keep a plain viewport shot too.
      await page.evaluate(() => document.fonts.ready);
      await page.screenshot({ path: shot('cleanup-viewport-1440') });
    }
    await page.getByRole('button', { name: 'Preview', exact: true }).click();
    await expect(page.getByRole('heading', { name: /would be freed/ })).toBeVisible();
    await checkFrame(page, `cleanup-${w}`);
  }
  await page.setViewportSize(DESKTOP);
  await page.getByRole('button', { name: /Run now/ }).click();
  const dialog = page.getByRole('alertdialog', { name: 'Run docker-lean now?' });
  await expect(dialog).toBeVisible();
  await page.screenshot({ path: shot('cleanup-run-confirm-1440') });
  await page.keyboard.press('Escape');
  await expect(dialog).toBeHidden();
  expect(errors).toEqual([]);
});

test('new cleanup policy shows the schedule in plain words', async ({ page }) => {
  await page.setViewportSize(DESKTOP);
  await page.goto('/cleanup?create=true');
  await page.getByLabel('How often').click();
  await page.getByRole('option', { name: 'Every week' }).click();
  await page.getByLabel('Name').fill('weekly-prune');
  await expect(page.getByText(/Every Sunday at 03:00 UTC/).first()).toBeVisible();
});

test('scheduled tasks run with live progress at desktop and phone width', async ({ page }) => {
  const errors = collectErrors(page);
  for (const [w, size] of SIZES) {
    await page.setViewportSize(size);
    await page.goto('/tasks');
    await expect(page.getByRole('region', { name: /Running now: Rebuild search index/ })).toBeVisible();
    await expect(page.getByRole('link', { name: 'Backup database' })).toBeVisible();
    await checkFrame(page, `tasks-${w}`);
  }
  await page.setViewportSize(DESKTOP);
  await page.getByRole('button', { name: 'Run Backup database now' }).click();
  const banner = page.getByRole('region', { name: 'Running now: Backup database' });
  await expect(banner).toBeVisible();
  await expect(banner.getByRole('meter')).not.toHaveAttribute('aria-valuenow', '0', { timeout: 5_000 });
  await expect(banner).toBeHidden({ timeout: 15_000 });
  await page.getByRole('link', { name: 'Backup database' }).click();
  await expect(page.getByRole('heading', { level: 1, name: 'Backup database' })).toBeVisible();
  await expect(page.getByText('done: Completed')).toBeVisible();
  expect(errors).toEqual([]);
});

test('task run detail shows the log at desktop and phone width', async ({ page }) => {
  for (const [w, size] of SIZES) {
    await page.setViewportSize(size);
    await page.goto('/tasks/t_reindex');
    await expect(page.getByText('maven-central: 12 components without metadata, skipped')).toBeVisible();
    await checkFrame(page, `task-detail-${w}`);
  }
});

test('new import task fits the screen and opens the created task', async ({ page }) => {
  const errors = collectErrors(page);
  for (const [w, size] of SIZES) {
    await page.setViewportSize(size);
    await page.goto('/tasks/new?kind=import&repository=npm-internal');
    await expect(page.getByRole('form', { name: 'New task' })).toBeVisible();
    await checkFrame(page, `task-new-import-${w}`);
    await page.goto('/tasks/new?kind=prewarm&repository=npmjs-proxy');
    await expect(page.getByLabel(/^Coordinates/)).toBeVisible();
    await checkFrame(page, `task-new-prewarm-${w}`);
  }
  await page.setViewportSize(DESKTOP);
  await page.goto('/tasks/new?kind=import&repository=npm-internal');
  await page.getByLabel('Task name').fill('import-e2e');
  await page.getByLabel('Source URL').fill('https://old.example.com/npm/');
  await page.getByLabel('Run now').uncheck();
  await page.getByRole('button', { name: 'Create task' }).click();
  await expect(page.getByRole('heading', { level: 1, name: 'import-e2e' })).toBeVisible();
  await expect(page.getByText('https://old.example.com/npm/')).toBeVisible();
  expect(errors).toEqual([]);
});

test('audit log filters through the URL at desktop and phone width', async ({ page }) => {
  const errors = collectErrors(page);
  for (const [w, size] of SIZES) {
    await page.setViewportSize(size);
    await page.goto('/audit');
    await expect(page.getByRole('cell', { name: 'cleanup.policy.update' }).first()).toBeVisible();
    await page.getByRole('button', { name: 'Show details of event 5000' }).click();
    await expect(page.getByText('criteria.older_than_days')).toBeVisible();
    await checkFrame(page, `audit-${w}`);
  }
  await page.setViewportSize(DESKTOP);
  await page.getByLabel('Outcome').click();
  await page.getByRole('option', { name: 'Denied' }).click();
  await expect(page).toHaveURL(/outcome=denied/);
  await expect(page.getByRole('cell', { name: 'Success' })).toHaveCount(0);
  await expect(page.getByRole('link', { name: 'Export CSV' })).toHaveAttribute('href', /outcome=denied/);

  // Actor: usernames are suggested from part of the name; a prefix matches ignoring case.
  await page.goto('/audit');
  const actor = page.getByLabel('Actor');
  await actor.fill('ismo');
  await page.getByRole('option', { name: 'd.ismoilov' }).click();
  await expect(actor).toHaveValue('d.ismoilov');
  await actor.fill('D.ISM*');
  await page.getByRole('button', { name: 'Apply filters' }).click();
  await expect(page).toHaveURL(/actor=D\.ISM(\*|%2A)/);
  await expect(page.getByRole('cell', { name: 'd.ismoilov', exact: true }).first()).toBeVisible();
  await expect(page.getByRole('cell', { name: 'gitea-runner' })).toHaveCount(0);

  // Actor: a display name finds the username.
  await actor.fill('Dilshod');
  await page.getByRole('option', { name: /d\.ismoilov/ }).click();
  await expect(actor).toHaveValue('d.ismoilov');

  // Target: part of a repository name suggests the repository.
  await page.goto('/audit');
  const target = page.getByLabel('Target');
  await target.fill('docker-pr');
  await page.getByRole('option', { name: /^repo:docker-prod\b/ }).click();
  await expect(target).toHaveValue('repo:docker-prod');
  await page.getByRole('button', { name: 'Apply filters' }).click();
  await expect(page).toHaveURL(/target=repo(:|%3A)docker-prod/);
  await expect(page.getByRole('cell', { name: 'repo:docker-prod' }).first()).toBeVisible();
  await expect(page.getByRole('cell', { name: 'repo:helm-charts' })).toHaveCount(0);
  expect(errors).toEqual([]);
});

test('system about tab at desktop and phone width', async ({ page }) => {
  const errors = collectErrors(page);
  for (const [w, size] of SIZES) {
    await page.setViewportSize(size);
    await page.goto('/system/about');
    // The mock cluster has a degraded and a silent node; the page says what System → Status says.
    await expect(page.getByText('Degraded', { exact: true }).first()).toBeVisible();
    await expect(page.getByRole('navigation', { name: 'System sections' }).getByRole('link', { name: 'About' })).toHaveAttribute('aria-current', 'page');
    await expect(page.getByRole('region', { name: 'Configuration' })).toContainText('hangar.yaml');
    await checkFrame(page, `system-about-${w}`);
  }
  expect(errors).toEqual([]);
});

test('old addresses lead into the System area and Settings', async ({ page }) => {
  await page.setViewportSize(DESKTOP);
  for (const [from, to] of [
    ['/cluster', /\/system\/nodes$/],
    ['/system', /\/system\/status$/],
    ['/settings/system#endpoints-title', /\/system\/about#endpoints-title$/],
    ['/settings', /\/settings\/authentication$/],
    ['/access?tab=audit&events=signins', /\/audit\?action=auth\.\*$/],
  ] as const) {
    await page.goto(from);
    await expect(page).toHaveURL(to);
  }
});

test('the System tabs share one header, crumb and sidebar entry', async ({ page }) => {
  await page.setViewportSize(DESKTOP);
  const nav = page.getByRole('navigation', { name: 'Primary' });
  const crumbs = page.getByRole('navigation', { name: 'Breadcrumb' });
  const tabs = page.getByRole('navigation', { name: 'System sections' });
  for (const [path, tab] of [
    ['/system/status', 'Status'],
    ['/system/nodes', 'Nodes'],
    ['/system/logs', 'Logs'],
    ['/system/about', 'About'],
  ] as const) {
    await page.goto(path);
    await expect(page.getByRole('heading', { level: 1, name: 'System' })).toBeVisible();
    await expect(tabs.getByRole('link', { name: tab })).toHaveAttribute('aria-current', 'page');
    await expect(crumbs.getByRole('link', { name: 'System' })).toHaveAttribute('href', '/system');
    await expect(nav.getByRole('link', { name: 'System', exact: true })).toHaveAttribute('aria-current', 'page');
  }
  // Keyboard: the tabs are links in reading order.
  await tabs.getByRole('link', { name: 'Status' }).focus();
  await page.keyboard.press('Tab');
  await expect(tabs.getByRole('link', { name: 'Nodes' })).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(page).toHaveURL(/\/system\/nodes$/);
});

