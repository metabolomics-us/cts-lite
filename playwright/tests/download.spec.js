const { test, expect } = require('./fixtures');
const fs = require('fs');

// The status check turns ClassyFire off (no sidecar in tests), wait for it so downloads match the plain API
async function gotoWithClassyFireOff(page) {
  await page.goto('/');
  await expect(page.locator('#classyfire-enabled')).not.toBeChecked();
}

async function submitAndWaitForResults(page, query) {
  await gotoWithClassyFireOff(page);
  await page.fill('#query-input', query);
  await page.click('button[type="submit"]');
  await expect(page.locator('.result-item').first()).toBeVisible();
}

// The CSV and JSON options live in the download menu, open it unless it already is
async function openDownloads(page) {
  const toggle = page.locator('#download-toggle');
  if (await toggle.getAttribute('aria-expanded') !== 'true') await toggle.click();
}

// Covers the structure and ID query types that match the test dataset:
//   inchikey, inchi, smiles, formula, pubchem_id
const QUERY_ALL_TYPES = [
  'MYFAKEINCHIKEY-ISRIGHTHER-E',   // inchikey      → Water
  'InChI=1S/CH4/h1H4',             // inchi         → Methane
  'C=O',                            // smiles        → Formaldehyde
  'H2O',                            // formula       → Water
  '3',                              // pubchem_id    → Formaldehyde
  'CH4',                            // formula (hydrogen rule) → Methane
].join(' ');

const SETTINGS_CASES = [
  {
    label: 'default settings',
    apiParams: '',
    uiSetup: async (_page) => {},
  },
  {
    label: 'top_hit_only=false',
    apiParams: 'top_hit_only=false',
    uiSetup: async (page) => {
      await page.locator('#settings-toggle').click();
      await page.locator('label[aria-label="Top hit only"]').click();
    },
  },
  {
    label: 'first_block_matches=false',
    apiParams: 'first_block_matches=false',
    uiSetup: async (page) => {
      await page.locator('#settings-toggle').click();
      await page.locator('label[aria-label="First block matches"]').click();
    },
  },
  {
    label: 'top_hit_only=false, first_block_matches=false',
    apiParams: 'top_hit_only=false&first_block_matches=false',
    uiSetup: async (page) => {
      await page.locator('#settings-toggle').click();
      await page.locator('label[aria-label="Top hit only"]').click();
      await page.locator('label[aria-label="First block matches"]').click();
    },
  },
];

async function submitWithSettings(page, query, uiSetup) {
  await gotoWithClassyFireOff(page);
  await uiSetup(page);
  await page.fill('#query-input', query);
  await page.click('button[type="submit"]');
  await expect(page.locator('.result-item').first()).toBeVisible();
}

test('download buttons hidden before first query', async ({ page }) => {
  await page.goto('/');
  await expect(page.locator('#download-buttons')).not.toBeVisible();
});

test('download buttons appear after successful query', async ({ page }) => {
  await submitAndWaitForResults(page, 'MYFAKEINCHIKEY-ISRIGHTHER-E');
  await expect(page.locator('#download-buttons')).toBeVisible();
});

test('CSV download contains correct headers', async ({ page }) => {
  await submitAndWaitForResults(page, 'MYFAKEINCHIKEY-ISRIGHTHER-E');

  await openDownloads(page);
  const [download] = await Promise.all([
    page.waitForEvent('download'),
    page.locator('#download-csv').click(),
  ]);

  const filePath = await download.path();
  const content = fs.readFileSync(filePath, 'utf-8');
  const header = content.split('\n')[0];

  expect(header).toBe(
    'query,query_type,converted_query,found_match,match_level,error_message,pubchem_cid,inchikey,inchi,smiles,compound_name,molecular_formula,exact_mass,literature_count,patent_count,annotation_type_count,cas_ids,hmdb_ids,chebi_ids'
  );
});

test('CSV download contains correct data for matched compound', async ({ page }) => {
  await submitAndWaitForResults(page, 'MYFAKEINCHIKEY-ISRIGHTHER-E');

  await openDownloads(page);
  const [download] = await Promise.all([
    page.waitForEvent('download'),
    page.locator('#download-csv').click(),
  ]);

  const filePath = await download.path();
  const lines = fs.readFileSync(filePath, 'utf-8').trim().split('\n');

  expect(lines).toHaveLength(2); // header + 1 data row
  expect(lines[1]).toContain('MYFAKEINCHIKEY-ISRIGHTHER-E');
  expect(lines[1]).toContain('inchikey');
  expect(lines[1]).toContain('true');
  expect(lines[1]).toContain('Water');
  expect(lines[1]).toContain('H2O');
  expect(lines[1]).toContain('7732-18-5,HMDB0002111;HMDB0062587');
});

test('CSV download has empty compound fields for no-match', async ({ page }) => {
  await submitAndWaitForResults(page, 'ZZZZZZZZZZZZZZ-ZZZZZZZZZZ-Z');
  await expect(page.locator('.match-status')).toHaveText('✗ No match');

  await openDownloads(page);
  const [download] = await Promise.all([
    page.waitForEvent('download'),
    page.locator('#download-csv').click(),
  ]);

  const filePath = await download.path();
  const lines = fs.readFileSync(filePath, 'utf-8').trim().split('\n');

  expect(lines).toHaveLength(2);
  const headerCols = lines[0].split(',').length;
  const dataCols = lines[1].split(',').length;
  expect(dataCols).toBe(headerCols);
  expect(lines[1]).toContain('false');
  // pubchem_cid and compound fields are empty, so the row ends with many commas
  expect(lines[1]).toMatch(/false,[^,]*,[^,]*,,,,,,,,,,,,,$/);
});

// Mix of matches and no-matches, compares the client CSV's empty-compound rows against
// the server's CSV output. Guards against a no-match row dropping a column (it once
// missed converted_query and came out one field short of the header)
const QUERY_WITH_NOMATCH = [
  'MYFAKEINCHIKEY-ISRIGHTHER-E',  // inchikey → match
  'ZZZZZZZZZZZZZZ-ZZZZZZZZZZ-Z',  // inchikey → no match
  'C=O',                           // smiles   → match
].join(' ');

test('CSV download matches API response including no-match rows', async ({ page }) => {
  const apiResponse = await page.request.post('/match?format=csv', {
    data: { queries: QUERY_WITH_NOMATCH },
    headers: { 'Content-Type': 'application/json' },
  });
  const apiCsv = await apiResponse.text();

  await submitAndWaitForResults(page, QUERY_WITH_NOMATCH);

  await openDownloads(page);
  const [download] = await Promise.all([
    page.waitForEvent('download'),
    page.locator('#download-csv').click(),
  ]);
  const csv = fs.readFileSync(await download.path(), 'utf-8');

  expect(csv).toBe(apiCsv);
});

test('JSON download matches API response structure', async ({ page }) => {
  await submitAndWaitForResults(page, 'MYFAKEINCHIKEY-ISRIGHTHER-E MYFAKEINCHIKEY-ANOTHERONE-E');

  await openDownloads(page);
  const [download] = await Promise.all([
    page.waitForEvent('download'),
    page.locator('#download-json').click(),
  ]);

  const filePath = await download.path();
  const data = JSON.parse(fs.readFileSync(filePath, 'utf-8'));

  expect(data).toHaveLength(2);
  expect(data[0].query).toBe('MYFAKEINCHIKEY-ISRIGHTHER-E');
  expect(data[0].found_match).toBe(true);
  expect(data[0].matches[0].compound_name).toBe('Water');
  expect(data[1].query).toBe('MYFAKEINCHIKEY-ANOTHERONE-E');
  expect(data[1].matches[0].compound_name).toBe('Methane');
});

for (const { label, apiParams, uiSetup } of SETTINGS_CASES) {
  test(`JSON download matches API response (${label})`, async ({ page }) => {
    const url = apiParams ? `/match?${apiParams}` : '/match';
    const apiResponse = await page.request.post(url, {
      data: { queries: QUERY_ALL_TYPES },
      headers: { 'Content-Type': 'application/json' },
    });
    const apiData = await apiResponse.json();

    await submitWithSettings(page, QUERY_ALL_TYPES, uiSetup);

    await openDownloads(page);
    const [download] = await Promise.all([
      page.waitForEvent('download'),
      page.locator('#download-json').click(),
    ]);
    const data = JSON.parse(fs.readFileSync(await download.path(), 'utf-8'));

    expect(data).toEqual(apiData);
  });

  test(`CSV download matches API CSV response (${label})`, async ({ page }) => {
    const csvParams = apiParams ? `${apiParams}&format=csv` : 'format=csv';
    const apiResponse = await page.request.post(`/match?${csvParams}`, {
      data: { queries: QUERY_ALL_TYPES },
      headers: { 'Content-Type': 'application/json' },
    });
    const apiCsv = await apiResponse.text();

    await submitWithSettings(page, QUERY_ALL_TYPES, uiSetup);

    await openDownloads(page);
    const [download] = await Promise.all([
      page.waitForEvent('download'),
      page.locator('#download-csv').click(),
    ]);
    const csv = fs.readFileSync(await download.path(), 'utf-8');

    expect(csv).toBe(apiCsv);
  });
}

// Every compound field checkbox in the field menu, as JSON keys
const ALL_FIELDS = [
  'identifier', 'inchikey', 'inchi', 'smiles', 'compound_name', 'molecular_formula', 'exact_mass',
  'literature_count', 'patent_count', 'annotation_type_count', 'cas_ids', 'hmdb_ids', 'chebi_ids',
];

// The CSV column of a compound field, only the CID is renamed
const csvColumn = (key) => (key === 'identifier' ? 'pubchem_cid' : key);

// Minimal CSV parser for quoted cells (InChI and SMILES can carry commas)
function parseCsv(text) {
  const rows = [];
  let row = [];
  let cell = '';
  let quoted = false;
  for (let i = 0; i < text.length; i++) {
    const c = text[i];
    if (quoted) {
      if (c === '"' && text[i + 1] === '"') { cell += '"'; i++; }
      else if (c === '"') quoted = false;
      else cell += c;
    } else if (c === '"') quoted = true;
    else if (c === ',') { row.push(cell); cell = ''; }
    else if (c === '\n') { row.push(cell); rows.push(row); row = []; cell = ''; }
    else cell += c;
  }
  return rows;
}

// Downloads the CSV or JSON option and returns the file's text
async function downloadText(page, format) {
  await openDownloads(page);
  const [download] = await Promise.all([
    page.waitForEvent('download'),
    page.locator(`#download-${format}`).click(),
  ]);
  return fs.readFileSync(await download.path(), 'utf-8');
}

// Unchecks the given fields in the field menu
async function hideFields(page, keys) {
  await page.locator('#fields-toggle').click();
  for (const key of keys) {
    await page.locator(`#fields-panel input[data-field="${key}"]`).uncheck();
  }
}

// Each case hides fields through the menu, the download must equal the API response minus those fields
const FIELD_CASES = [
  {
    label: 'a mix of fields',
    hidden: ['identifier', 'inchi', 'exact_mass', 'cas_ids'],
    setup: (page) => hideFields(page, ['identifier', 'inchi', 'exact_mass', 'cas_ids']),
  },
  {
    label: 'only one field',
    hidden: ALL_FIELDS.filter((k) => k !== 'inchikey'),
    setup: (page) => hideFields(page, ALL_FIELDS.filter((k) => k !== 'inchikey')),
  },
  {
    label: '0 fields',
    hidden: ALL_FIELDS,
    setup: async (page) => {
      await page.locator('#fields-toggle').click();
      await page.locator('#fields-select-toggle').click(); // Deselect all
    },
  },
  {
    label: 'select all after hiding',
    hidden: [],
    setup: async (page) => {
      await hideFields(page, ['smiles', 'hmdb_ids']);
      await page.locator('#fields-select-toggle').click(); // Select all
    },
  },
];

for (const { label, hidden, setup } of FIELD_CASES) {
  test(`CSV download keeps only the selected fields (${label})`, async ({ page }) => {
    const apiResponse = await page.request.post('/match?format=csv', {
      data: { queries: QUERY_WITH_NOMATCH },
      headers: { 'Content-Type': 'application/json' },
    });
    const apiRows = parseCsv(await apiResponse.text());
    const hiddenColumns = new Set(hidden.map(csvColumn));
    const keep = apiRows[0].map((col, i) => (hiddenColumns.has(col) ? -1 : i)).filter((i) => i >= 0);
    const expected = apiRows.map((row) => keep.map((i) => row[i]));

    await submitAndWaitForResults(page, QUERY_WITH_NOMATCH);
    await setup(page);
    const rows = parseCsv(await downloadText(page, 'csv'));

    expect(rows).toEqual(expected);
  });

  test(`JSON download keeps only the selected fields (${label})`, async ({ page }) => {
    const apiResponse = await page.request.post('/match', {
      data: { queries: QUERY_WITH_NOMATCH },
      headers: { 'Content-Type': 'application/json' },
    });
    const expected = (await apiResponse.json()).map((r) => (!r.matches ? r : {
      ...r,
      matches: r.matches.map((m) => Object.fromEntries(Object.entries(m).filter(([k]) => !hidden.includes(k)))),
    }));

    await submitAndWaitForResults(page, QUERY_WITH_NOMATCH);
    await setup(page);
    const data = JSON.parse(await downloadText(page, 'json'));

    expect(data).toEqual(expected);
  });
}

// With every field hidden the CSV is just the result columns, one row per query
test('CSV download with 0 fields has only result columns', async ({ page }) => {
  await submitAndWaitForResults(page, QUERY_WITH_NOMATCH);
  await page.locator('#fields-toggle').click();
  await page.locator('#fields-select-toggle').click();
  const lines = (await downloadText(page, 'csv')).trim().split('\n');

  expect(lines[0]).toBe('query,query_type,converted_query,found_match,match_level,error_message');
  expect(lines).toHaveLength(4); // header + 3 queries
});
