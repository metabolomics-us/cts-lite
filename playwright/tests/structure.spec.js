const { test, expect } = require('./fixtures');

// Structure thumbnails, the structure popup and its gallery. /match is answered with a canned JSON array and
// every PubChem image by the structureImages fixture, so nothing reaches PubChem

const PUBCHEM = 'https://pubchem.ncbi.nlm.nih.gov';

// Thumbnails load only once in view, and at the default 720px the first card sits below the fold
test.use({ viewport: { width: 1280, height: 1100 } });

function match(cid) {
  return {
    identifier: String(cid),
    compound_name: `Compound ${cid}`,
    inchikey: 'RYYVLZVUVIJVGH-UHFFFAOYSA-N',
    molecular_formula: 'C8H10N4O2',
  };
}

function result(cids, query = `query ${cids[0]}`) {
  return {
    query,
    query_type: 'name',
    found_match: true,
    match_level: 'Exact Name',
    matches: cids.map(match),
    error_message: '',
  };
}

// Submits with /match answering the given results. Top Hit Only is turned off first when allHits is set,
// which is what shows "Match X of Y" in the popup
async function submit(page, results, { allHits = false } = {}) {
  await page.route('**/classyfire/status', (route) =>
    route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ up: true }) }));
  await page.route('**/match*', (route) =>
    route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(results) }));
  await page.goto('/');
  if (allHits) {
    await page.locator('#settings-toggle').click();
    await page.locator('label[aria-label="Top hit only"]').click();
  }
  await page.fill('#query-input', results.map((r) => r.query).join('\n'));
  await page.click('button[type="submit"]');
  await expect(page.locator('.structure-thumb').first()).toBeVisible();
}

const thumb = (page, cid) => page.locator(`.structure-thumb[data-cid="${cid}"]`).first();
const modal = (page) => page.locator('#structure-modal');

test('thumbnail loads the small PubChem render', async ({ page, structureImages }) => {
  await submit(page, [result([2519])]);

  await expect(thumb(page, 2519).locator('img')).toBeVisible();
  await expect(thumb(page, 2519).locator('img')).toHaveAttribute('src', `${PUBCHEM}/rest/pug/compound/cid/2519/PNG?image_size=small`);
  expect(structureImages.requests.map((r) => r.cid)).toEqual(['2519']);
});

// The site sets no third-party cookies, so no structure image may send or store NCBI's
test('structure images are anonymous and never send or store PubChem cookies', async ({ page, context, structureImages }) => {
  await context.addCookies([{ name: 'ncbi_sid', value: 'existing', domain: 'pubchem.ncbi.nlm.nih.gov', path: '/', sameSite: 'None', secure: true }]);
  await submit(page, [result([2519, 702])], { allHits: true });
  await expect(thumb(page, 2519).locator('img')).toBeVisible();

  // Popup and gallery images too
  await thumb(page, 2519).click();
  await expect(page.locator('#structure-modal-image img')).toBeVisible();
  await page.locator('#structure-view-all').click();
  await expect(page.locator('.structure-gallery-image img').last()).toBeVisible();

  await expect(page.locator('img[src*="pubchem.ncbi.nlm.nih.gov"]:not([crossorigin="anonymous"])')).toHaveCount(0);
  expect(structureImages.requests.length).toBeGreaterThan(0);
  for (const request of structureImages.requests) expect(request.headers.cookie, request.url).toBeUndefined();
  const cookies = await context.cookies(PUBCHEM);
  expect(cookies.map((c) => c.value)).toEqual(['existing']);
});

test('a failed thumbnail shows n/a and retries on click', async ({ page, structureImages }) => {
  structureImages.failCids.add('2519');
  await submit(page, [result([2519])]);

  await expect(thumb(page, 2519)).toHaveText('n/a');
  await expect(thumb(page, 2519)).toHaveAttribute('title', 'No image from PubChem, click to retry');

  structureImages.failCids.delete('2519');
  await thumb(page, 2519).click();
  await expect(thumb(page, 2519).locator('img')).toBeVisible();
  await expect(modal(page)).toBeHidden();
  expect(structureImages.requests.length).toBe(2);
});

// The fields menu only shows with results, so Structure is hidden after a first search and checked on a second
test('hiding the Structure field removes thumbnails and fetches nothing', async ({ page, structureImages }) => {
  await submit(page, [result([1, 2])]);
  await expect(page.locator('.query-match-count .structure-view-all')).toBeVisible();
  await page.locator('#fields-toggle').click();
  await page.locator('#fields-panel input[data-field="structure"]').uncheck();
  await page.keyboard.press('Escape');
  await expect(page.locator('.structure-thumb')).toHaveCount(0);
  await expect(page.locator('.query-match-count .structure-view-all')).toHaveCount(0);

  await page.unroute('**/match*');
  await page.route('**/match*', (route) =>
    route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify([result([2519, 702])]) }));
  await page.fill('#query-input', 'query 2519');
  await page.click('button[type="submit"]');
  await expect(page.locator('.match-item', { hasText: 'Compound 2519' })).toBeVisible();

  await expect(page.locator('.structure-thumb')).toHaveCount(0);
  await page.waitForTimeout(500);
  expect(structureImages.requests.map((r) => r.cid)).not.toContain('2519');
  expect(structureImages.requests.map((r) => r.cid)).not.toContain('702');
});

// PubChem throttles an IP past 5 requests a second, and off-screen cards should cost nothing
test('only thumbnails in view are fetched, spaced at least 250ms apart', async ({ page, structureImages }) => {
  const cids = Array.from({ length: 10 }, (_, i) => 100 + i);
  await submit(page, cids.map((cid) => result([cid])));
  // Puts several cards in view at once
  await thumb(page, 100).evaluate((el) => el.scrollIntoView({ block: 'start' }));

  await expect.poll(() => structureImages.requests.length).toBeGreaterThanOrEqual(2);
  await page.waitForTimeout(1500);
  const fetched = structureImages.requests.length;
  expect(fetched).toBeLessThan(cids.length);
  const times = structureImages.requests.map((r) => r.time);
  for (let i = 1; i < times.length; i++) expect(times[i] - times[i - 1]).toBeGreaterThanOrEqual(200);

  // Scrolling the last card into view fetches it
  await thumb(page, 109).scrollIntoViewIfNeeded();
  await expect.poll(() => structureImages.requests.map((r) => r.cid)).toContain('109');
});

test('clicking a thumbnail opens the popup with the large render', async ({ page }) => {
  await submit(page, [result([2519])]);
  await thumb(page, 2519).click();

  await expect(modal(page)).toBeVisible();
  await expect(page.locator('#structure-modal-close')).toBeFocused();
  await expect(page.locator('#structure-modal-title')).toHaveText('Compound 2519');
  await expect(page.locator('#structure-modal-title')).toHaveAttribute('href', `${PUBCHEM}/compound/2519`);
  await expect(page.locator('#structure-modal-cid')).toHaveText('PubChem CID 2519');
  await expect(page.locator('#structure-modal-query-text')).toHaveText('query 2519');
  await expect(page.locator('#structure-modal-image img')).toHaveAttribute('src', `${PUBCHEM}/rest/pug/compound/cid/2519/PNG`);
  // A lone match has nothing to step through
  await expect(page.locator('#structure-prev')).toBeHidden();
  await expect(page.locator('#structure-view-all-group')).toBeHidden();
});

test('prev/next buttons and arrow keys step through the query matches', async ({ page }) => {
  await submit(page, [result([1, 2, 3])], { allHits: true });
  await thumb(page, 1).click();

  const text = page.locator('#structure-modal-match-text');
  await expect(text).toHaveText('Match 1 of 3');
  await expect(page.locator('#structure-prev')).toHaveAttribute('aria-disabled', 'true');

  await page.locator('#structure-next').click();
  await expect(text).toHaveText('Match 2 of 3');
  await expect(page.locator('#structure-modal-title')).toHaveText('Compound 2');

  await page.keyboard.press('ArrowRight');
  await expect(text).toHaveText('Match 3 of 3');
  await expect(page.locator('#structure-next')).toHaveAttribute('aria-disabled', 'true');
  await page.keyboard.press('ArrowRight');
  await expect(text).toHaveText('Match 3 of 3');

  await page.keyboard.press('ArrowLeft');
  await page.locator('#structure-prev').click();
  await expect(text).toHaveText('Match 1 of 3');
});

// The prev/next buttons are drawn beside the box but must tab in reading order, before the details button
test('popup tab order reaches prev, then next, then View compound details', async ({ page }) => {
  await submit(page, [result([1, 2, 3])], { allHits: true });
  await thumb(page, 2).click();

  const order = [];
  for (let i = 0; i < 8; i++) {
    await page.keyboard.press('Tab');
    order.push(await page.evaluate(() => document.activeElement.id));
  }
  const prev = order.indexOf('structure-prev');
  const next = order.indexOf('structure-next');
  const details = order.indexOf('structure-details');
  expect(prev, order.join(', ')).toBeGreaterThanOrEqual(0);
  expect(next).toBeGreaterThan(prev);
  expect(details).toBeGreaterThan(next);
});

test('the page does not scroll while the popup is open', async ({ page }) => {
  await submit(page, [result([2519])]);
  const overflow = () => page.evaluate(() => getComputedStyle(document.documentElement).overflow);

  await thumb(page, 2519).click();
  expect(await overflow()).toBe('hidden');
  await page.keyboard.press('Escape');
  expect(await overflow()).not.toBe('hidden');
});

test('Escape, the close button and the backdrop close the popup and focus the thumbnail', async ({ page }) => {
  await submit(page, [result([2519])]);

  await thumb(page, 2519).click();
  await page.keyboard.press('Escape');
  await expect(modal(page)).toBeHidden();
  await expect(thumb(page, 2519)).toBeFocused();

  await thumb(page, 2519).click();
  await page.locator('#structure-modal-close').click();
  await expect(modal(page)).toBeHidden();
  await expect(thumb(page, 2519)).toBeFocused();

  await thumb(page, 2519).click();
  await modal(page).click({ position: { x: 5, y: 5 } });
  await expect(modal(page)).toBeHidden();
  await expect(thumb(page, 2519)).toBeFocused();
});

test('View compound details closes the popup on the shown match card', async ({ page }) => {
  await submit(page, [result([1, 2, 3])], { allHits: true });
  await thumb(page, 1).click();
  await page.locator('#structure-next').click();
  await page.locator('#structure-details').click();

  await expect(modal(page)).toBeHidden();
  await expect(thumb(page, 2)).toBeFocused();
  await expect(thumb(page, 2)).toBeInViewport();
});

test('View gallery on a multi-match card opens every match as a tile', async ({ page }) => {
  await submit(page, [result([1, 2, 3])]);
  const viewGallery = page.locator('.query-match-count .structure-view-all');
  await expect(page.locator('.query-match-count')).toContainText('3 matches');
  await viewGallery.click();

  await expect(page.locator('#structure-gallery')).toBeVisible();
  await expect(page.locator('#structure-focus')).toBeHidden();
  await expect(page.locator('#structure-gallery-title')).toHaveText('All 3 Matches');
  const tiles = page.locator('.structure-gallery-item');
  await expect(tiles).toHaveCount(3);
  await expect(tiles.first()).toBeFocused();
  await expect(page.locator('.structure-gallery-image img')).toHaveCount(3);

  await page.keyboard.press('Escape');
  await expect(viewGallery).toBeFocused();
});

test('a gallery tile opens its match, and View all goes back to the gallery', async ({ page }) => {
  await submit(page, [result([1, 2, 3])], { allHits: true });
  await thumb(page, 1).click();
  await page.locator('#structure-view-all').click();
  await expect(page.locator('.structure-gallery-item.current')).toHaveAttribute('data-match-index', '0');

  // Arrow keys do not step while the gallery is shown
  await page.keyboard.press('ArrowRight');
  await expect(page.locator('#structure-gallery')).toBeVisible();

  await page.locator('.structure-gallery-item').nth(2).click();
  await expect(page.locator('#structure-gallery')).toBeHidden();
  await expect(page.locator('#structure-modal-match-text')).toHaveText('Match 3 of 3');
  await expect(page.locator('#structure-view-all')).toBeFocused();

  await page.locator('#structure-view-all').click();
  await expect(page.locator('.structure-gallery-item.current')).toHaveAttribute('data-match-index', '2');
});
