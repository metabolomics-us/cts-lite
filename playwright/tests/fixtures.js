const base = require('@playwright/test');

// Every PubChem 2D structure image (thumbnail, popup and gallery) the frontend can request
const STRUCTURE_IMAGE_URL = /^https:\/\/pubchem\.ncbi\.nlm\.nih\.gov\/rest\/pug\/compound\/cid\/([^/?]+)\/PNG/;

// A 1x1 transparent PNG
const PNG = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==',
  'base64',
);

// The images load with crossorigin="anonymous", so without this header the browser rejects them. The cookie
// stands in for NCBI's ncbi_sid, which an anonymous request must never store
const CORS = {
  'access-control-allow-origin': '*',
  'set-cookie': 'ncbi_sid=test; Path=/; SameSite=None; Secure',
};

// Answers structure images locally in every test, so no spec reaches the real PubChem. Tests that check the
// requests take the structureImages fixture: requests lists each one as { cid, url, time, headers }, and a CID
// added to failCids gets a 404 until it is removed
const test = base.test.extend({
  structureImages: [async ({ page }, use) => {
    const images = { requests: [], failCids: new Set() };
    await page.route(STRUCTURE_IMAGE_URL, async (route) => {
      const request = route.request();
      const cid = decodeURIComponent(request.url().match(STRUCTURE_IMAGE_URL)[1]);
      images.requests.push({ cid, url: request.url(), time: Date.now(), headers: await request.allHeaders() });
      if (images.failCids.has(cid)) return route.fulfill({ status: 404, headers: CORS });
      return route.fulfill({ status: 200, contentType: 'image/png', headers: CORS, body: PNG });
    });
    await use(images);
  }, { auto: true }],
  // The test server runs without the ClassyFire sidecar, so its status reads down and the toggle starts off.
  // Specs that need it up route the status themselves, which takes precedence over this one
  classyfireDown: [async ({ page }, use) => {
    await page.route('**/classyfire/status', (route) =>
      route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ up: false }) }));
    await use();
  }, { auto: true }],
});

module.exports = { test, expect: base.expect };
