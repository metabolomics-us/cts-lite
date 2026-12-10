# ClassyFire 2.0 (open-classyfire) migration handoff

Written 2026-12-10, before open-classyfire was released. Treat everything under
"Expected" as a plan to check against the real release, not as fact.

## What we know

From email with the ClassyFire developer (Dec 2026):

- open-classyfire ("ClassyFire 2.0") is nearly done, and its manuscript is being written. No release date yet
- **The original ClassyFire will be shut down**, not run alongside it, because its commercial
  dependencies are no longer available. open-classyfire becomes the new baseline
- Results agree with the original on **more than 94% of direct parents** they checked. Some
  original direct parents become alternative parents or ancestors in open-classyfire
- It ships as an **installable Python package**, and the code will be public. The developer
  recommends running it locally because it is faster and easier to call and parse
- A hosted web server is also planned

What this means for CTS-Lite:

- When Wishart's `classyfire.wishartlab.com` goes away, cfb (`cfb.metabolomics.us`) can only answer
  from its cache. Every cfb cache miss becomes a failure, so the current integration slowly stops working
- The classifier runs locally, so the rate limits behind most of `api/classyfire.go` no longer apply
- Some classifications will change for users. That needs a release note and a docs update

## How it works today

ClassyFire is optional (`classyfire=true` on `/match`, a checkbox in the web settings panel).
See the "ClassyFire pacing gate" section in CLAUDE.md for the full design. In short:

| Piece | Where |
|---|---|
| Lookup by InChIKey: `GET <base>/entities/<inchikey>.json`, cfb first, then Wishart directly | `api/classyfire.go` `fetchClassification`, `fetchOnce`, `lookupKey` |
| Response parsing: `kingdom/superclass/class/subclass/direct_parent` are `{name}` nodes, plus `description` | `cfbAPIResponse` in `api/classyfire.go` |
| Public shape of the output | `model.ClassyFireInfo` in `model/model.go` |
| Rate limiting (slots, 429 cooldowns, caffeine service check, breaker, route skipping) | `api/classyfire.go` |
| In-process 24h cache keyed by InChIKey | `cfbCache` |
| Only the top hit per query is classified | `cfbMaxMatchesPerQuery`, `cfbCappedNote` |
| 1,000-query limit when ClassyFire is on | `maxClassyFireQueries` in `api/handler.go`, mirrored in `web/script.js` |
| Streaming `classifying` / `classyfire` NDJSON lines, queue depth | `streamMatchResults`, `streamClassyFire` |
| Health: `/classyfire/status`, `/healthz`, MCP `cts_health` | `ClassyFireStatus`, `api/healthz.go`, `mcp/server.go` |
| CSV columns `classyfire_kingdom` ... `classyfire_error` | `api/output.go`, `CLASSYFIRE_KEYS` in `web/script.js` |
| UI card fields, progress bar, "ClassyFire is down" popup, latency notes | `web/script.js`, `web/index.html` |
| Docs and examples | `web/pages/docs.html` (`#classyfire`), `web/examples/cts_lite_example.py`, README |
| Metrics `classyfire_classifications_total`, `classyfire_service_up` | `telemetry/instrumentation.go` |
| Tests | `api/classyfire_test.go` (mocks `classyFireFetcher` / `wishartFetcher`), `playwright/tests/classyfire.spec.js` |

## Recommended approach

The server is Go and open-classyfire is a Python package, so something has to sit between them.
In order of preference:

1. **Python sidecar (recommended).** A small HTTP service (FastAPI or similar) that wraps the
   package and runs next to the Go server, in the same container or as a second container in the
   same task. The Go side calls it on localhost. This is what the developer suggests (run it
   yourself), keeps us off any shared rate limit, and keeps the Go code an HTTP client like today.
   Give it a batch endpoint (many structures per call), since it will be fast.
2. **Their hosted web server.** Least work, almost a URL swap, but we are back to sharing someone
   else's capacity and limits. Good as a stopgap if the sidecar is not ready when Wishart shuts down.
3. **Precompute at build time (later, optional).** Classify every compound while building the
   database in `dataset/cmd/build-db` and store it in a new table, so local matches need no live call.
   Only worth it if 13M classifications run in reasonable time. PubChem Live hits would still need
   the sidecar.

Do not shell out to Python per request.

## Expected changes

### Keep stable (public contract)

- The `classyfire` object on each match and its keys: `kingdom`, `superclass`, `class`, `subclass`,
  `direct_parent`, `description`, `error`. API users, the CSV columns, the web UI and the MCP tools
  all depend on these names. Adding fields is fine, renaming or removing them is a breaking change
- The `classyfire=true` parameter and the streaming message types (`classifying`, `classyfire`)
- `/classyfire/status` returning `{"up": bool}` (the frontend and docs page read it)

### Worth adding

- `alternative_parents` (list), since some original direct parents now land there. Add it to
  `ClassyFireInfo`, CSV (`;`-joined like `cas_ids`), the card and the docs
- A classifier version (for example `classyfire_version`), so users can tell 1.0 results from 2.0
  results in files they saved earlier
- Include the classifier version in the cache key if the cache stays

### Input changes

The current API is a **lookup by InChIKey** in Wishart's precomputed database. A local classifier
will most likely need a **structure** (SMILES or InChI). Every match already carries `smiles` and
`inchi`, so send those. Things that follow from this:

- "Not found in ClassyFire" (404) mostly goes away. New failure: the structure could not be parsed
  or classified. Map it to `error` with a clear message
- The `UHFFFAOYSA` standard-block retry (`cfbStandardKey`) is no longer needed
- Still dedupe by InChIKey so one compound is classified once per request

### Likely to remove or shrink

With a local sidecar most of the pacing machinery has no reason to exist:

- `cfbSlots`, `cfb429Cooldown`, 429 retries, the cfb to Wishart fallback, route skipping,
  the caffeine `cfbServiceCheck` and the 500 handling. Replace with: a timeout, a small retry on
  network errors, and a simple health probe against the sidecar
- `cfbMaxMatchesPerQuery` (top hit only) and `maxClassyFireQueries` (1,000): raise or remove
  once speed is measured. Update `web/script.js`, docs and the CLAUDE.md file map to match
- The queue depth message and "~3s per query" latency notes in `web/script.js` and the docs
- `cfbBaseURL` / `wishartBaseURL` become one configurable sidecar URL (an env var, like `DB_PATH`)

Keep the streaming structure (`streamClassyFire` fed by a channel alongside the PubChem fallback).
It is still the right shape even when each answer is fast.

### Docs, telemetry and release

- `web/pages/docs.html` `#classyfire`: new source, the ~94% agreement note, any new fields, new limits.
  The "ClassyFire" link currently points at cfb
- Credit and cite the open-classyfire paper once it is out
- Keep metric names so existing Grafana dashboards keep working
- Update `web/examples/cts_lite_example.py` if fields change
- Update the README, CLAUDE.md (file map, "ClassyFire pacing gate" section) and the version stamp in
  `web/index.html`. This is a visible behavior change, so a minor version bump at least

## Validation before v1.0 shuts down

1. Build a sample of a few thousand InChIKeys (common metabolites plus PubChem Live hits) and
   classify each one with both the current integration (while it still works) and open-classyfire. Save
   the 1.0 answers now, they may not be retrievable later
2. Compare by level. Expect about 94% direct-parent agreement. Check the disagreements against the
   alternative-parent explanation
3. Time batches of 1, 100 and 1,000 to choose the new query limit
4. Update `api/classyfire_test.go` (swap the fetcher mocks for a sidecar mock) and
   `playwright/tests/classyfire.spec.js`, then run the full Go and Playwright suites
   (see `.claude/commands.md`)

## Questions for the ClassyFire developers

- Package name, license, Python version and install footprint (memory, model files, startup time)?
- Input: SMILES, InChI, mol block? Is there a batch call?
- Output schema: same `{name}` nodes per level? Are alternative parents and ancestors included?
  Is `description` still generated?
- Is it deterministic, and is there a version string we can report?
- When does the original service shut down, and will cfb's cache stay reachable after that?
- URL and limits of the hosted web server?
