const { test, expect } = require('./fixtures');

test('docs link navigates to documentation page', async ({ page }) => {
  await page.goto('/');
  await page.locator('a[href="/docs"]').first().click();

  await expect(page).toHaveURL(/\/docs/);
  await expect(page.locator('body')).not.toBeEmpty();
});

test('documentation page loads without error', async ({ page }) => {
  await page.goto('/docs');

  await expect(page).toHaveURL(/\/docs/);
  await expect(page.locator('body')).not.toBeEmpty();
});

test('logo on docs page navigates back to home', async ({ page }) => {
  await page.goto('/docs');
  await page.locator('#navbar-logo').click();

  await expect(page).toHaveURL(/\/$/);
  await expect(page.locator('#query-form')).toBeVisible();
});

test('docs heading anchor button updates URL hash', async ({ page }) => {
  await page.goto('/docs');
  await page.locator('#rest-api .heading-anchor').click({ force: true });

  expect(page.url()).toContain('#rest-api');
});

// The docs show the example script by fetching the same file the download link serves
test('docs Example Code shows the downloadable Python script', async ({ page }) => {
  await page.goto('/docs#example-code');
  const script = (await (await page.request.get('/examples/cts_lite_example.py')).text()).trim();

  expect(script).toContain('/match');
  await expect(page.locator('#example-script-code')).toHaveText(script);
  await expect(page.locator('#example-code ~ p a[download]')).toHaveAttribute('href', '/examples/cts_lite_example.py');
});

// The license link sits under the version pill inside the page's contentinfo footer
test('footer links the license under the version pill', async ({ page }) => {
  await page.goto('/');
  const footer = page.getByRole('contentinfo');

  await expect(footer.locator('.version-stamp')).toBeVisible();
  await expect(footer.locator('.license-link')).toHaveText('GPL-3.0 License');
  await expect(footer.locator('.license-link')).toHaveAttribute('href', /\/LICENSE$/);
});
