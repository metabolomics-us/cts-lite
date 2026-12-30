let allData = [];
let currentPage = 1;
let pageSize = 10;
let activeController = null;
let classyfireRequested = false; // did this request use ClassyFire? classyfireEnabled tracks current checkbox state
let allHitsRequested = false; // was this request sent with Top Hit Only off? Snapshot like classyfireRequested
let activeFilter = "all"; // match-status class from getMatchStatus, defaults to "all"
let hiddenFields = new Set(); // JSON keys of compound fields hidden by user
const loadedStructures = new Set(); // Image URLs already loaded, redrawn at once from the browser cache
const failedStructures = new Set(); // Image URLs PubChem could not serve, not asked again
const loadingStructures = new Set(); // Image URLs in flight, a re-render joins them without waiting out the dwell again

// Result columns that are always present, regardless of hidden fields
const RESULT_COLUMNS = ["query", "query_type", "converted_query", "found_match", "match_level", "error_message"];

// Compound fields in the server's CSV column order. key is the JSON key, column the CSV header
const COMPOUND_FIELDS = [
  { key: "identifier", column: "pubchem_cid" },
  { key: "inchikey", column: "inchikey" },
  { key: "inchi", column: "inchi" },
  { key: "smiles", column: "smiles" },
  { key: "compound_name", column: "compound_name" },
  { key: "molecular_formula", column: "molecular_formula" },
  { key: "exact_mass", column: "exact_mass" },
  { key: "literature_count", column: "literature_count" },
  { key: "patent_count", column: "patent_count" },
  { key: "annotation_type_count", column: "annotation_type_count" },
  { key: "cas_ids", column: "cas_ids" },
  { key: "hmdb_ids", column: "hmdb_ids" },
  { key: "chebi_ids", column: "chebi_ids" },
];

// Fields shown on the cards only, never downloaded. structure is the PubChem 2D image
const DISPLAY_FIELDS = ["structure"];
const FIELD_KEYS = [...COMPOUND_FIELDS.map(f => f.key), ...DISPLAY_FIELDS];

// ClassyFire keys, written as classyfire_<key> CSV columns
const CLASSYFIRE_KEYS = ["kingdom", "superclass", "class", "subclass", "direct_parent", "description", "error"];

// ClassyFire fields in the field menu, keyed by their CSV column. error has no checkbox, it shows while any of these does
const CLASSYFIRE_FIELDS = CLASSYFIRE_KEYS.filter(k => k !== "error").map(k => "classyfire_" + k);

// Field menu keys for the current results, the ClassyFire ones only when the request used it
function menuFieldKeys() {
  return classyfireRequested ? [...FIELD_KEYS, ...CLASSYFIRE_FIELDS] : FIELD_KEYS;
}

// ClassyFire keys not hidden by the field menu, error included while any field is shown
function shownClassyfireKeys() {
  const anyShown = CLASSYFIRE_FIELDS.some(f => !hiddenFields.has(f));
  return CLASSYFIRE_KEYS.filter(k => k === "error" ? anyShown : !hiddenFields.has("classyfire_" + k));
}

// Queries used by the 'try an example' button
const EXAMPLE_QUERIES = [
  "Caffeine",
  "CC(=O)Oc1ccccc1C(=O)O",
  "InChI=1S/C2H6O/c1-2-3/h3H,2H2,1H3",
  "RYYVLZVUVIJVGH-AAAAAAAAAA-N",
  "C6H12O6",
  "gly pro",
  "50-78-2",
  "HMDB0000001",
  "CHEBI:27732",
  "170000000",
  "AAAAAAAAAAAAAA-UHFFFAOYSA-N",
];

// Splits a line on whitespace, keeping each quoted span as one token. Mirrors tokenizeLine in api/handler.go:
// a quote opens only at the start of a word and closes only at the end of one, an unmatched quote is dropped
function tokenizeLine(line) {
  const words = line.split(/\s+/).filter(Boolean);
  const isBare = (t) => t.replace(/"/g, "") === "";
  const tokens = [];
  let quoted = false;
  for (let i = 0; i < words.length; i++) {
    let w = words[i];
    if (w.startsWith('"')) {
      // The closer is the first word ending in a quote, this word only if the quote is not its opener
      let end = -1;
      for (let j = i; j < words.length; j++) {
        if (words[j].endsWith('"') && (j > i || w.length > 1)) {
          end = j;
          break;
        }
      }
      if (end >= 0) {
        const span = words.slice(i, end + 1);
        span[0] = span[0].slice(1);
        span[span.length - 1] = span[span.length - 1].replace(/"$/, "");
        const kept = span.filter((t) => !isBare(t));
        if (kept.length) {
          tokens.push(kept.join(" "));
          quoted = true;
        }
        i = end;
        continue;
      }
      w = w.slice(1); // unmatched opener
    }
    w = w.replace(/"$/, ""); // a closer with nothing open is dropped
    if (!isBare(w)) tokens.push(w);
  }
  return { tokens, quoted };
}

// Disable download buttons while ClassyFire is running
function setDownloadsLoading(loading) {
  const buttons = document.getElementById("download-buttons");
  if (!buttons) return;
  buttons.classList.toggle("loading", loading);
  buttons.querySelectorAll(".download-btn").forEach(b => { b.disabled = loading; });
}

// Update the ClassyFire progress bar. While PubChem rows are pending the total is
// an upper bound that shrinks as they settle, so it carries an asterisk explained
// by the note below the PubChem line
function showCfProgress(done, total, upperBound = false) {
  const wrap = document.getElementById("cf-progress");
  const note = document.querySelector("#cf-progress .cf-progress-note");
  if (note) note.hidden = !(upperBound && total > 0);
  if (!wrap) return;
  if (total <= 0) { wrap.hidden = true; return; }
  wrap.hidden = false;
  const pct = Math.round((done / total) * 100);
  wrap.querySelector(".cf-progress-fill").style.width = pct + "%";
  wrap.querySelector(".cf-progress-label").textContent =
    `Classifying with ClassyFire: ${done} / ${total}${upperBound ? "*" : ""}`;
}

// Update the PubChem Live status line
function showPcbProgress(done, total) {
  const wrap = document.getElementById("pcb-progress");
  if (!wrap) return;
  if (total <= 0 || done >= total) { wrap.hidden = true; return; }
  wrap.hidden = false;
  wrap.querySelector(".pcb-progress-label").textContent =
    `PubChem Live lookups: ${done} / ${total}`;
}

// Hide the ClassyFire progress bar (i.e. when classification is done)
function hideCfProgress() {
  const wrap = document.getElementById("cf-progress");
  if (wrap) wrap.hidden = true;
  const note = document.querySelector("#cf-progress .cf-progress-note");
  if (note) note.hidden = true;
}

function closeSettingsPanel() {
  document.getElementById("settings-panel").classList.remove("open");
  document.getElementById("settings-toggle").setAttribute("aria-expanded", "false");
}

// Show the "ClassyFire is down" popup and move focus to its close button
function showCfDownModal() {
  const m = document.getElementById("cf-down-modal");
  if (!m) return;
  m.hidden = false;
  document.getElementById("cf-modal-close").focus();
}

// Hide the "ClassyFire is down" popup
function hideCfDownModal() {
  const m = document.getElementById("cf-down-modal");
  if (m) m.hidden = true;
}

// Check whether the ClassyFire backend is reachable. If it is down, disable the
// settings toggle and popup the modal when the row is clicked
async function initClassyfireStatus() {
  const row = document.getElementById("classyfire-row");
  const checkbox = document.getElementById("classyfire-enabled");
  if (!row || !checkbox) return;

  let up = true;
  try {
    const res = await fetch("/classyfire/status");
    if (res.ok) up = (await res.json()).up !== false;
  } catch (e) {
    // Network error reaching our own status endpoint, leave the toggle usable
    return;
  }
  if (up) return;

  checkbox.checked = false;
  checkbox.disabled = true;
  row.classList.add("cf-disabled");
  row.title = "ClassyFire is currently unavailable";
  row.addEventListener("click", (e) => {
    if (e.target.closest("a")) return; // let the docs question-mark link work
    e.preventDefault();
    showCfDownModal();
  });
}

// Read NDJSON stream, dispatching each message by type
async function consumeMatchStream(response, { onMatches, onPubchem, onClassifying, onClassyfire, onDone }) {
  const reader = response.body.getReader();
  const decoder = new TextDecoder();
  let buffer = "";
  const dispatch = (line) => {
    const text = line.trim();
    if (!text) return;
    const msg = JSON.parse(text);
    if (msg.type === "matches") onMatches(msg);
    else if (msg.type === "pubchem") onPubchem(msg);
    else if (msg.type === "classifying") onClassifying(msg);
    else if (msg.type === "classyfire") onClassyfire(msg);
    else if (msg.type === "done") onDone();
  };
  while (true) {
    const { value, done } = await reader.read();
    if (done) break;
    buffer += decoder.decode(value, { stream: true });
    let nl;
    while ((nl = buffer.indexOf("\n")) >= 0) {
      dispatch(buffer.slice(0, nl));
      buffer = buffer.slice(nl + 1);
    }
  }
  dispatch(buffer); // flush any trailing line without a newline
}

document.addEventListener("DOMContentLoaded", () => {
  // Settings panel
  const settingsToggle = document.getElementById("settings-toggle");
  const settingsPanel = document.getElementById("settings-panel");
  settingsToggle.addEventListener("click", () => {
    const isOpen = settingsPanel.classList.toggle("open");
    settingsToggle.setAttribute("aria-expanded", String(isOpen));
  });
  document.addEventListener("click", (e) => {
    if (!settingsToggle.contains(e.target) && !settingsPanel.contains(e.target)) closeSettingsPanel();
  });
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape") closeSettingsPanel();
  });

  // ClassyFire availability: lock the toggle and wire the down-modal
  initClassyfireStatus();
  const cfModal = document.getElementById("cf-down-modal");
  document.getElementById("cf-modal-close").addEventListener("click", hideCfDownModal);
  cfModal.addEventListener("click", (e) => {
    if (e.target === cfModal) hideCfDownModal(); // click on the backdrop
  });
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape") hideCfDownModal();
  });

  // Structure popup opened from a match card's thumbnail
  const structureModal = document.getElementById("structure-modal");
  document.getElementById("structure-modal-close").addEventListener("click", hideStructureModal);
  structureModal.addEventListener("click", (e) => {
    if (e.target === structureModal) hideStructureModal(); // click on the backdrop to close
  });
  document.getElementById("structure-prev").addEventListener("click", () => { stepStructureMatch(-1); });
  document.getElementById("structure-next").addEventListener("click", () => { stepStructureMatch(1); });
  document.getElementById("structure-view-all").addEventListener("click", showStructureGallery);
  document.getElementById("structure-details").addEventListener("click", showStructureMatchCard);
  document.getElementById("structure-gallery-grid").addEventListener("click", (e) => {
    const item = e.target.closest(".structure-gallery-item");
    if (!item) return;
    showStructureMatch(structureModalQuery, Number(item.dataset.matchIndex));
    document.getElementById("structure-view-all").focus();
  });
  document.addEventListener("keydown", (e) => {
    if (structureModal.hidden) return;
    if (e.key === "Escape") hideStructureModal();
    // Arrow keys step through matches in the single match view
    else if ((e.key === "ArrowLeft" || e.key === "ArrowRight") && document.getElementById("structure-gallery").hidden) {
      stepStructureMatch(e.key === "ArrowLeft" ? -1 : 1);
    }
  });

  // Pagination buttons (set up once, always reference current allData/currentPage)
  document.getElementById("prev-page").addEventListener("click", () => {
    goToPage(currentPage - 1);
  });
  document.getElementById("next-page").addEventListener("click", () => {
    goToPage(currentPage + 1);
  });

  // Results-per-page dropdown
  document.getElementById("page-size-select").addEventListener("change", (e) => {
    pageSize = parseInt(e.target.value, 10);
    currentPage = 1;
    if (allData.length > 0) renderPage();
  });

  // A forced query type grays out every other format tag in the input label
  const queryTypeSelect = document.getElementById("query-type-select");
  const formatTags = document.querySelectorAll(".format-tag[data-type]");
  const resetTag = document.getElementById("format-tag-reset");
  const updateFormatTags = () => {
    const forced = queryTypeSelect.value;
    // The Reset tag shows while any type is forced, however it was chosen
    resetTag.classList.toggle("shown", forced !== "auto");
    resetTag.inert = forced === "auto";
    formatTags.forEach((tag) => {
      const isForced = tag.dataset.type === forced;
      tag.classList.toggle("muted", forced !== "auto" && !isForced);
      tag.setAttribute("aria-pressed", String(isForced));
      tag.title = isForced ? `Only querying for ${tag.textContent}` : `Only query for ${tag.textContent}`;
    });
  };
  queryTypeSelect.addEventListener("change", updateFormatTags);
  // The browser may restore a previous choice on reload
  updateFormatTags();

  // Clicking a format tag forces its type, the Reset tag goes back to Auto
  formatTags.forEach((tag) => {
    tag.addEventListener("click", () => {
      queryTypeSelect.value = tag.dataset.type;
      updateFormatTags();
    });
  });
  resetTag.addEventListener("click", () => {
    queryTypeSelect.value = "auto";
    updateFormatTags();
  });

  // Result filter menu, opened like the settings panel
  const filterToggle = document.getElementById("filter-toggle");
  const filterPanel = document.getElementById("filter-panel");
  filterToggle.addEventListener("click", () => {
    const isOpen = filterPanel.classList.toggle("open");
    filterToggle.setAttribute("aria-expanded", String(isOpen));
  });
  document.addEventListener("click", (e) => {
    if (!filterToggle.contains(e.target) && !filterPanel.contains(e.target)) closeFilterPanel();
  });
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape") closeFilterPanel();
  });
  filterPanel.querySelectorAll(".filter-option").forEach(btn => {
    btn.addEventListener("click", () => {
      setFilter(btn.dataset.filter);
      closeFilterPanel();
    });
  });
  // Field selection menu, a checkbox change re-renders results
  const fieldsToggle = document.getElementById("fields-toggle");
  const fieldsPanel = document.getElementById("fields-panel");
  fieldsToggle.addEventListener("click", () => {
    const isOpen = fieldsPanel.classList.toggle("open");
    fieldsToggle.setAttribute("aria-expanded", String(isOpen));
  });
  document.addEventListener("click", (e) => {
    if (!fieldsToggle.contains(e.target) && !fieldsPanel.contains(e.target)) closeFieldsPanel();
  });
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape") closeFieldsPanel();
  });
  loadHiddenFields();
  fieldsPanel.querySelectorAll("input[data-field]").forEach(box => {
    box.addEventListener("change", () => {
      if (box.checked) hiddenFields.delete(box.dataset.field);
      else hiddenFields.add(box.dataset.field);
      setHiddenFields(hiddenFields);
    });
  });
  // Selects every field while any is hidden, otherwise deselects them all
  document.getElementById("fields-select-toggle").addEventListener("click", () => {
    const keys = menuFieldKeys();
    setHiddenFields(keys.some(k => hiddenFields.has(k)) ? new Set() : new Set(keys));
  });

  // Download menu
  const downloadToggle = document.getElementById("download-toggle");
  const downloadPanel = document.getElementById("download-panel");
  downloadToggle.addEventListener("click", () => {
    const isOpen = downloadPanel.classList.toggle("open");
    downloadToggle.setAttribute("aria-expanded", String(isOpen));
    if (isOpen) {
      document.getElementById("download-csv-size").textContent = formatBytes(new Blob([buildCsv()]).size);
      document.getElementById("download-json-size").textContent = formatBytes(new Blob([buildJson()]).size);
    }
  });
  document.addEventListener("click", (e) => {
    if (!downloadToggle.contains(e.target) && !downloadPanel.contains(e.target)) closeDownloadPanel();
  });
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape") closeDownloadPanel();
  });

  // Download buttons (set up once, always reference current allData). Both follow the field menu
  document.getElementById("download-csv").addEventListener("click", () => {
    triggerDownload("data:text/csv;charset=utf-8," + encodeURIComponent(buildCsv()), `ctsl_${timestamp()}.csv`);
  });

  document.getElementById("download-json").addEventListener("click", () => {
    triggerDownload(
      "data:text/json;charset=utf-8," + encodeURIComponent(buildJson()),
      `ctsl_${timestamp()}.json`
    );
  });

  // Form submission
  const form = document.getElementById("query-form");
  const input = document.getElementById("query-input");
  const output = document.getElementById("output-text");
  const outputLabel = document.getElementById("output-label");
  const appliedSettingsLabel = document.getElementById("applied-settings-label");
  const downloadButtons = document.getElementById("download-buttons");
  const paginationControls = document.getElementById("pagination-controls");
  const submitButton = form.querySelector("button[type='submit']");

  // Try an example only shows while the box is empty, Clear takes its corner once there is any input
  const exampleButton = document.getElementById("try-example");
  const clearButton = document.getElementById("clear-input");
  const updateExampleButton = () => {
    const empty = input.value.trim() === "";
    exampleButton.hidden = !empty;
    clearButton.hidden = empty;
  };
  clearButton.addEventListener("click", () => {
    input.focus();
    input.select();
    if (!document.execCommand("delete")) input.value = ""; // retains history, allows Ctrl+Z for undo
    updateExampleButton();
  });
  input.addEventListener("input", updateExampleButton);
  updateExampleButton();
  // Ctrl+Enter (Cmd+Enter on Mac) submits the form
  input.addEventListener("keydown", (e) => {
    if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) {
      e.preventDefault();
      form.requestSubmit();
    }
  });
  exampleButton.addEventListener("click", () => {
    queryTypeSelect.value = "auto";
    updateFormatTags();
    const examples = EXAMPLE_QUERIES.join("\n");
    input.focus();
    input.select();
    if (!document.execCommand("insertText", false, examples)) input.value = examples; // retains history like 'clear'
    updateExampleButton();
    form.requestSubmit();
  });

  form.addEventListener("submit", async (event) => {
    event.preventDefault();

    const query = input.value.trim();
    document.getElementById("output-container").classList.add("visible");
    document.getElementById("api-hint").hidden = true;
    downloadButtons.style.display = "none";
    setDownloadsLoading(false);
    hideCfProgress();
    showPcbProgress(0, 0);
    paginationControls.style.display = "none";
    document.getElementById("result-filters").hidden = true;
    document.getElementById("result-fields").hidden = true;
    setFilterChip("all");

    // Bare quotes are dropped by the API, so a query of only those counts as blank
    const lines = query.split("\n").map(tokenizeLine);
    const hasQuery = lines.some((l) => l.tokens.length > 0);

    if (!hasQuery) {
      outputLabel.textContent = "Error";
      appliedSettingsLabel.style.display = "none";
      output.textContent = "Please enter a query";
      return;
    }

    const maxQueryLength = 100000;
    const queryType = document.getElementById("query-type-select").value;
    const queryCount = lines.reduce((n, { tokens, quoted }) => {
      if (quoted || tokens.length <= 1) return n + tokens.length; // each quoted span and unquoted word is one query
      if (queryType === "name") return n + 1; // one name per line if forced name
      if (queryType !== "auto") return n + tokens.length; // all words on line counted if not auto or name
      return n + (tokens.length > 10 ? tokens.length : 1); // known names are checked on the server, so up to 10 words counts once
    }, 0);
    if (queryCount > maxQueryLength) {
      outputLabel.textContent = "Error";
      appliedSettingsLabel.style.display = "none";
      output.textContent = `Query contains ${queryCount.toLocaleString()} identifiers - please limit to ${maxQueryLength.toLocaleString()} per submission`;
      return;
    }

    // ClassyFire is slower than matching, max 5000 queries
    if (document.getElementById("classyfire-enabled").checked && queryCount > 5000) {
      outputLabel.textContent = "Error";
      appliedSettingsLabel.style.display = "none";
      output.innerHTML = `ClassyFire is enabled - please <strong>limit to 5,000 identifiers</strong> per submission (currently ${queryCount.toLocaleString()}).<br><br>Turn off ClassyFire in Settings to submit up to 100,000 identifiers.`;
      return;
    }

    output.innerHTML = "<span class='ellipsis-animate'>Matching</span>";
    outputLabel.textContent = "Results";
    appliedSettingsLabel.style.display = "none";

    const topHitOnly = document.getElementById("top-hit-only").checked;
    const firstBlockMatches = document.getElementById("first-block-matches").checked;
    const classyfireEnabled = document.getElementById("classyfire-enabled").checked;
    classyfireRequested = classyfireEnabled; // snapshot for displayResults (survives later toggling from the settings panel)
    document.getElementById("fields-classyfire").hidden = !classyfireRequested;
    updateFieldsToggle();
    allHitsRequested = !topHitOnly;
    let url = "/match?";
    if (!topHitOnly) {
      url += "&top_hit_only=false";
    }
    if (!firstBlockMatches) {
      url += "&first_block_matches=false";
    }
    if (classyfireEnabled) {
      url += "&classyfire=true";
    }
    if (queryType !== "auto") {
      url += "&query_type=" + queryType;
    }

    url += "&stream=true"; // Always stream frontend results for pubchem fallback

    if (activeController) {
      console.log("New request received. Aborting previous request.");
      activeController.abort();
    }
    submitButton.disabled = true;

    const controller = new AbortController();
    activeController = controller;
    const signal = controller.signal;

    const slowTimer = setTimeout(() => {
      if (output.querySelector(".ellipsis-animate")) {
        const slowNote = classyfireEnabled
          ? "<div class='doc-note'>You have <strong>ClassyFire</strong> classification enabled, which adds time to each match. Classes fill in as they are ready.</div>"
          : "<div class='doc-note'><strong>Sorry</strong>, this is taking longer than usual. Hold tight!</div>";
        output.innerHTML += slowNote;
      }
    }, 5000);

    const updateHeader = () => {
      const numMatches = countNumMatches(allData);
      outputLabel.innerHTML = `Results &mdash; ${numMatches} / ${allData.length} ${allData.length === 1 ? "match" : "matches"}`;
      const topHitText = topHitOnly ? "Top Hit Only" : "All Hits";
      const firstBlockText = firstBlockMatches ? "First Block Matches" : "Exact Matches Only";
      const classyfireText = classyfireEnabled ? ", ClassyFire" : "";
      const queryTypeSelect = document.getElementById("query-type-select");
      const queryTypeText = queryType !== "auto" ? `, Forced ${queryTypeSelect.querySelector(`option[value="${queryType}"]`).textContent}` : "";
      appliedSettingsLabel.title = "Applied settings";
      appliedSettingsLabel.innerHTML = `<img src="assets/settings-icon.svg" alt="" width="14" height="14" style="vertical-align:middle;margin-right:4px;">${topHitText}, ${firstBlockText}${classyfireText}${queryTypeText}`;
      appliedSettingsLabel.style.display = "block";
    };

    try {
      const response = await fetch(url, {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-CTSL-Client": "frontend" },
        body: JSON.stringify({ queries: query }),
        signal,
      });

      if (!response.ok) {
        outputLabel.textContent = "Error";
        throw new Error(`Server returned ${response.status} - ${await response.text()}`);
      }

      // A server without flushing support falls back to a plain JSON array
      if ((response.headers.get("Content-Type") || "").includes("application/x-ndjson")) {
        clearTimeout(slowTimer);

        let inchikeyIndex = new Map(); // inchikey -> [match, ...] for O(1) live updates
        const cfInfo = new Map(); // inchikey -> info already streamed, for PubChem rows that arrive later
        let totalUnique = 0;
        let classified = 0;
        let pcbTotal = 0;
        let pcbDone = 0;
        let rafScheduled = false;
        const scheduleRender = () => {
          if (rafScheduled) return;
          rafScheduled = true;
          requestAnimationFrame(() => { rafScheduled = false; renderPage(); updateHeader(); });
        };
        const refreshCfProgress = () => showCfProgress(classified, totalUnique, pcbDone < pcbTotal);
        const indexMatches = (r) => (r.matches || []).forEach(m => {
          // Matches beyond the top hit cap already carry a note; don't overwrite them
          if (m.classyfire) return;
          // A key the stream already classified for another row won't get a second line
          if (cfInfo.has(m.inchikey)) { m.classyfire = cfInfo.get(m.inchikey); return; }
          if (!inchikeyIndex.has(m.inchikey)) inchikeyIndex.set(m.inchikey, []);
          inchikeyIndex.get(m.inchikey).push(m);
        });

        await consumeMatchStream(response, {
          onMatches: (msg) => {
            allData = msg.results || [];
            resetStructures();
            currentPage = 1;
            output.textContent = "";
            downloadButtons.style.display = "flex";
            setDownloadsLoading(true);
            pcbTotal = allData.filter(r => r.pending).length;
            showPcbProgress(0, pcbTotal);
            if (classyfireEnabled) {
              allData.forEach(indexMatches);
              totalUnique = msg.unique || 0;
              refreshCfProgress();
            }
            renderPage();
            updateHeader();
          },
          onPubchem: (msg) => {
            allData[msg.index] = msg.result;
            pcbDone++;
            showPcbProgress(pcbDone, pcbTotal);
            if (classyfireEnabled) {
              indexMatches(msg.result);
              // The last settled row makes the total exact even when it did not change
              refreshCfProgress();
            }
            scheduleRender();
          },
          // The total is an upper bound while PubChem rows are pending and only shrinks
          onClassifying: (msg) => {
            totalUnique = msg.unique || 0;
            refreshCfProgress();
          },
          onClassyfire: (msg) => {
            cfInfo.set(msg.inchikey, msg.info);
            const matches = inchikeyIndex.get(msg.inchikey);
            if (matches) matches.forEach(m => { m.classyfire = msg.info; });
            inchikeyIndex.delete(msg.inchikey);
            classified++;
            refreshCfProgress();
            scheduleRender();
          },
          onDone: () => {
            renderPage();
            updateHeader();
            hideCfProgress();
            showPcbProgress(0, 0);
            setDownloadsLoading(false);
          },
        });
      } else {
        // Non-streaming path, a single JSON array
        allData = await response.json();
        resetStructures();
        currentPage = 1;
        clearTimeout(slowTimer);

        output.textContent = "";
        downloadButtons.style.display = "flex";
        renderPage();
        updateHeader();
      }

    } catch (err) {
      clearTimeout(slowTimer);
      hideCfProgress();
      showPcbProgress(0, 0);
      setDownloadsLoading(false);
      if (err.name !== "AbortError") {
        output.textContent = `Error: ${err.message}`;
      }
    } finally {
      if (activeController === controller) activeController = null;
      submitButton.disabled = false;
    }
  });
});

function goToPage(n) {
  const paginationEl = document.getElementById("pagination-controls");
  const before = paginationEl.getBoundingClientRect().bottom;
  currentPage = n;
  renderPage();
  const after = paginationEl.getBoundingClientRect().bottom;
  window.scrollBy(0, after - before);
}

// The CSV download of the current results (does not download hidden fields)
function buildCsv() {
  const cfKeys = shownClassyfireKeys();
  const hasClassyfire = cfKeys.length > 0 && allData.some(r => r.matches && r.matches.some(m => m.classyfire));
  const fields = COMPOUND_FIELDS.filter(f => !hiddenFields.has(f.key));
  const header = [...RESULT_COLUMNS, ...fields.map(f => f.column)];
  if (hasClassyfire) {
    header.push(...cfKeys.map(k => "classyfire_" + k));
  }
  let csv = header.join(",") + "\n";
  allData.forEach(result => {
    const resultCells = RESULT_COLUMNS.map(c => csvField(result[c]));
    // A result without matches still writes one row, with empty compound fields
    const matches = result.matches && result.matches.length > 0 ? result.matches : [{}];
    matches.forEach(match => {
      const row = [...resultCells, ...fields.map(f => csvField(csvValue(match[f.key])))];
      if (hasClassyfire) {
        const cf = match.classyfire || {};
        row.push(...cfKeys.map(k => csvField(cf[k])));
      }
      csv += row.join(",") + "\n";
    });
  });
  return csv;
}

// The JSON download of the current results (does not download hidden fields)
function buildJson() {
  const cfKeys = shownClassyfireKeys();
  const trimClassyfire = cfKeys.length < CLASSYFIRE_KEYS.length;
  // A match's classyfire object keeps only the shown keys, and goes when none are
  const trimMatch = (m) => {
    const out = Object.fromEntries(Object.entries(m).filter(([k]) => !hiddenFields.has(k)));
    if (out.classyfire && trimClassyfire) {
      if (cfKeys.length === 0) delete out.classyfire;
      else out.classyfire = Object.fromEntries(Object.entries(out.classyfire).filter(([k]) => cfKeys.includes(k)));
    }
    return out;
  };
  const data = !COMPOUND_FIELDS.some(f => hiddenFields.has(f.key)) && !trimClassyfire ? allData : allData.map(r => !r.matches ? r : {
    ...r,
    matches: r.matches.map(trimMatch),
  });
  return JSON.stringify(data, null, 2);
}

// B, KB or MB
function formatBytes(bytes) {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

function closeDownloadPanel() {
  document.getElementById("download-panel").classList.remove("open");
  document.getElementById("download-toggle").setAttribute("aria-expanded", "false");
}

function closeFilterPanel() {
  document.getElementById("filter-panel").classList.remove("open");
  document.getElementById("filter-toggle").setAttribute("aria-expanded", "false");
}

// Mark a menu option as the active filter without rendering
function setFilterChip(filter) {
  activeFilter = filter;
  let activeName = "";
  document.querySelectorAll("#filter-panel .filter-option").forEach(btn => {
    const active = btn.dataset.filter === filter;
    btn.classList.toggle("active", active);
    btn.setAttribute("aria-pressed", String(active));
    if (active) activeName = btn.querySelector(".filter-name").textContent;
  });
  const toggle = document.getElementById("filter-toggle");
  const label = filter === "all" ? "Filter results" : `Filter results (showing ${activeName})`;
  toggle.classList.toggle("filtered", filter !== "all");
  toggle.dataset.filter = filter;
  toggle.title = label;
  toggle.setAttribute("aria-label", label);
}

function setFilter(filter) {
  setFilterChip(filter);
  currentPage = 1;
  renderPage();
}

function closeFieldsPanel() {
  document.getElementById("fields-panel").classList.remove("open");
  document.getElementById("fields-toggle").setAttribute("aria-expanded", "false");
}

// Read the hidden fields from the checkboxes
function loadHiddenFields() {
  const hidden = new Set();
  document.querySelectorAll("#fields-panel input[data-field]").forEach(box => {
    if (!box.checked) hidden.add(box.dataset.field);
  });
  setHiddenFields(hidden);
}

// Apply a set of hidden fields to the checkboxes, the toggle and the shown page
function setHiddenFields(hidden) {
  hiddenFields = hidden;
  document.querySelectorAll("#fields-panel input[data-field]").forEach(box => {
    box.checked = !hidden.has(box.dataset.field);
  });
  updateFieldsToggle();
  if (allData.length > 0) renderPage();
}

function updateFieldsToggle() {
  const hiddenCount = menuFieldKeys().filter(k => hiddenFields.has(k)).length;
  const toggle = document.getElementById("fields-toggle");
  const label = hiddenCount === 0 ? "Choose fields to show" : `Choose fields to show (${hiddenCount} hidden)`;
  toggle.classList.toggle("filtered", hiddenCount > 0);
  toggle.title = label;
  toggle.setAttribute("aria-label", label);
  document.getElementById("fields-select-toggle").textContent = hiddenCount > 0 ? "Select all" : "Deselect all";
}

// Results under the active filter, each paired with its index in allData so query numbers stay stable.
function filteredResults() {
  const entries = allData.map((result, i) => ({ result, i }));
  if (activeFilter === "all") return entries;
  return entries.filter(e => getMatchStatus(e.result).className === activeFilter);
}

// Refresh the count on every menu option and show the filter button once there are results
function updateFilterCounts() {
  const counts = { all: allData.length };
  allData.forEach(r => {
    const cls = getMatchStatus(r).className;
    counts[cls] = (counts[cls] || 0) + 1;
  });
  const wrap = document.getElementById("result-filters");
  wrap.hidden = allData.length === 0;
  document.getElementById("result-fields").hidden = allData.length === 0;
  wrap.querySelectorAll(".filter-option").forEach(btn => {
    const count = counts[btn.dataset.filter] || 0;
    btn.querySelector(".filter-count").textContent = count;
    btn.disabled = count === 0; // disable if no results
  });
}

function renderPage() {
  const output = document.getElementById("output-text");
  output.textContent = "";
  const rows = filteredResults();
  const start = (currentPage - 1) * pageSize;
  displayResults(rows.slice(start, start + pageSize), output);
  updateFilterCounts();
  updatePagination(rows.length);
}

function updatePagination(count) {
  const totalPages = Math.ceil(count / pageSize);
  const controls = document.getElementById("pagination-controls");

  if (totalPages <= 1) {
    controls.style.display = "none";
    return;
  }

  document.getElementById("prev-page").disabled = currentPage <= 1;
  document.getElementById("next-page").disabled = currentPage >= totalPages;

  const pageInfo = document.getElementById("page-info");
  pageInfo.innerHTML = "";
  getPaginationRange(currentPage, totalPages).forEach(p => {
    if (p === "...") {
      const ellipsis = document.createElement("span");
      ellipsis.textContent = "…";
      ellipsis.className = "page-ellipsis";
      pageInfo.appendChild(ellipsis);
    } else {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.textContent = p;
      btn.className = "pagination-btn page-num-btn" + (p === currentPage ? " active" : "");
      btn.disabled = p === currentPage;
      btn.addEventListener("click", () => { goToPage(p); });
      pageInfo.appendChild(btn);
    }
  });

  controls.style.display = "flex";
}

function getPaginationRange(current, total) {
  if (total <= 7) {
    return Array.from({ length: total }, (_, i) => i + 1);
  }
  // Always returns exactly 7 slots so the pagination bar never changes width.
  if (current <= 4)        return [1, 2, 3, 4, 5, "...", total];
  if (current >= total - 3) return [1, "...", total-4, total-3, total-2, total-1, total];
  return [1, "...", current - 1, current, current + 1, "...", total];
}

// data holds { result, i } entries from filteredResults, i being the index in allData
function displayResults(data, outputElement) {
  // The card title keeps the compound name and PubChem link whatever the field menu hides
  const shown = (key) => !hiddenFields.has(key);
  // The classification section shows while any ClassyFire field is selected
  const classyfireShown = classyfireRequested && CLASSYFIRE_FIELDS.some(shown);
  // Hide horizontal line if no fields are selected and classyfire is off
  const hasDetails = COMPOUND_FIELDS.some(f => !hiddenFields.has(f.key)) || classyfireShown;
  data.forEach(({ result, i: queryIndex }, index) => {
    // A pending row still carries the local miss message, which the PubChem answer will replace
    const errorHtml = result.error_message && !result.pending
      ? `<div class="error-message">${escapeHtml(result.error_message).replace("see documentation", '<a href="/docs#query-types" target="_blank">see documentation</a>')}</div>`
      : "";

    const matchesHtml = (result.matches && result.matches.length > 0)
      ? `<div class="matches-section">${result.matches.map((match, i) => `
          ${i > 0 ? "<br>" : ""}
          <div class="match-item">
            <div class="match-header">
              ${shown("structure") ? structureThumbHtml(queryIndex, match, i) : ""}
              <span>
                MATCH${result.matches.length > 1 ? ` ${i + 1}` : ""} &mdash;
                <strong><a href="https://pubchem.ncbi.nlm.nih.gov/compound/${match.identifier}" target="_blank" class="match-title-link">${escapeHtml(match.compound_name || "Unnamed Compound").toUpperCase()}</a></strong>
              </span>
            </div>
            ${hasDetails ? "<hr>" : ""}
            <div class="match-details">
              ${shown("identifier") ? `<div class="match-field"><label>PubChem CID:</label><span class="monospace">${escapeHtml(match.identifier)}</span></div>` : ""}
              ${shown("inchikey") ? `<div class="match-field"><label>InChIKey:</label><span class="monospace">${escapeHtml(match.inchikey)}</span></div>` : ""}
              ${shown("inchi") ? `<div class="match-field"><label>InChI:</label><span class="monospace small-text">${escapeHtml(match.inchi)}</span></div>` : ""}
              ${shown("smiles") ? `<div class="match-field"><label>SMILES:</label><span class="monospace small-text">${escapeHtml(match.smiles)}</span></div>` : ""}
              ${shown("cas_ids") ? `<div class="match-field"><label>CAS IDs:</label>${match.cas_ids?.length ? `<div class="monospace id-list">${idListHtml(match.cas_ids)}</div>` : `<span class="monospace id-none">None found</span>`}</div>` : ""}
              ${shown("hmdb_ids") ? `<div class="match-field"><label>HMDB IDs:</label>${match.hmdb_ids?.length ? `<div class="monospace id-list">${idListHtml(match.hmdb_ids)}</div>` : `<span class="monospace id-none">None found</span>`}</div>` : ""}
              ${shown("chebi_ids") ? `<div class="match-field"><label>ChEBI IDs:</label>${match.chebi_ids?.length ? `<div class="monospace id-list">${idListHtml(match.chebi_ids)}</div>` : `<span class="monospace id-none">None found</span>`}</div>` : ""}
              ${shown("compound_name") ? `<div class="match-field"><label>Compound Name:</label><span class="monospace small-text">${escapeHtml(match.compound_name)}</span></div>` : ""}
              ${shown("molecular_formula") ? `<div class="match-field"><label>Mol. Formula:</label><span class="monospace">${escapeHtml(match.molecular_formula)}</span></div>` : ""}
              ${shown("exact_mass") ? `<div class="match-field"><label>Exact Mass:</label><span class="monospace">${match.exact_mass}</span></div>` : ""}
              ${shown("literature_count") ? `<div class="match-field"><label>Literature Count:</label><span class="monospace">${match.literature_count}</span></div>` : ""}
              ${shown("patent_count") ? `<div class="match-field"><label>Patent Count:</label><span class="monospace">${match.patent_count}</span></div>` : ""}
              ${shown("annotation_type_count") ? `<div class="match-field"><label>Anno. Type Count:</label><span class="monospace">${match.annotation_type_count}</span></div>` : ""}
              ${classyfireShown ? `
              <div class="match-field classyfire-heading"><label>Chemical Classification</label></div>
              ${!match.classyfire ? `<div class="match-field cf-queued"><span>Queued</span><span class="inline-spinner" aria-hidden="true"></span></div>`
              : match.classyfire.error ? `<div class="match-field"><label>${match.classyfire.error.startsWith("Only the top") ? "Skipped:" : "Error:"}</label><span class="monospace small-text" style="word-break: normal;">${escapeHtml(match.classyfire.error)}</span></div>`
              : (match.classyfire.kingdom || match.classyfire.superclass || match.classyfire.class || match.classyfire.subclass || match.classyfire.direct_parent || match.classyfire.description) ? `
              ${shown("classyfire_kingdom") && match.classyfire.kingdom ? `<div class="match-field"><label>Kingdom:</label><span class="monospace">${escapeHtml(match.classyfire.kingdom)}</span></div>` : ""}
              ${shown("classyfire_superclass") && match.classyfire.superclass ? `<div class="match-field"><label>Superclass:</label><span class="monospace">${escapeHtml(match.classyfire.superclass)}</span></div>` : ""}
              ${shown("classyfire_class") && match.classyfire.class ? `<div class="match-field"><label>Class:</label><span class="monospace">${escapeHtml(match.classyfire.class)}</span></div>` : ""}
              ${shown("classyfire_subclass") && match.classyfire.subclass ? `<div class="match-field"><label>Subclass:</label><span class="monospace">${escapeHtml(match.classyfire.subclass)}</span></div>` : ""}
              ${shown("classyfire_direct_parent") && match.classyfire.direct_parent ? `<div class="match-field"><label>Direct Parent:</label><span class="monospace">${escapeHtml(match.classyfire.direct_parent)}</span></div>` : ""}
              ${shown("classyfire_description") && match.classyfire.description ? `<div class="match-field"><label>Description:</label><span class="small-text" style="word-break: normal; overflow-wrap: anywhere;">${escapeHtml(match.classyfire.description)}</span></div>` : ""}
              ` : `<div class="match-field"><span class="monospace small-text">No classification found</span></div>`}
              ` : ""}
            </div>
          </div>`).join("")}
        </div>`
      : "";

    const isConverted = (result.query_type === "converted_smiles" || result.query_type === "converted_inchi") && result.converted_query;
    // A name variant carries the rewrite it matched as, shown the same way as a conversion
    const isNameVariant = result.query_type === "name" && result.converted_query;
    // An HMDB ID is padded to 7 digits and uppercased, still an exact match, so only the bubble shows it
    const isHMDBRewrite = result.query_type === "hmdb" && result.converted_query;
    // A ChEBI ID is uppercased and loses any leading zeros, shown the same way
    const isChEBIRewrite = result.query_type === "chebi" && result.converted_query;
    const transId = `trans-${queryIndex}`;
    const expandable = (title, label) => `<div class="query-type-expandable-wrapper" title="${title}"><button type="button" class="query-type-expandable-btn" aria-expanded="false" aria-controls="${transId}" tabindex="-1">Type: ${formatQueryType(escapeHtml(result.query_type))}<span class="query-type-chevron" aria-hidden="true"><img src="assets/chevron-icon.svg" alt=""></span></button><div id="${transId}" class="query-type-conversion" hidden>${label}<br>${escapeHtml(result.converted_query)}</div></div>`;

    const queryTypeBubble = isConverted
      ? expandable("Converted with RDKit", "to InChIKey:")
      : isNameVariant
        ? expandable("Matched a rewritten spelling", "read as:")
        : isHMDBRewrite
          ? expandable("Normalized to 7 digits", "read as:")
          : isChEBIRewrite
            ? expandable("Normalized ChEBI ID", "read as:")
            : `<span class="query-type">Type: ${formatQueryType(escapeHtml(result.query_type))}</span>`;

    const matchStatus = getMatchStatus(result);

    const resultDiv = document.createElement("div");
    resultDiv.className = "result-item";
    resultDiv.innerHTML = `
      <div class="query-section">
        <div class="query-header">
          <h3><span class="query-label">Query ${queryIndex + 1}:</span> <span class="query-text">${escapeHtml(result.query)}</span></h3>
          <button type="button" class="collapse-btn" aria-label="Toggle result"><img src="assets/chevron-icon.svg" alt=""></button>
        </div>
        <div class="query-details">
          ${queryTypeBubble}
          <span class="match-status ${matchStatus.className}">${matchStatus.text}${result.pending ? '<span class="inline-spinner" aria-hidden="true"></span>' : ""}</span>
        </div>
        ${result.matches?.length > 1 ? `<p class="query-match-count">${result.matches.length} matches${shown("structure") ? ` &middot; <button type="button" class="structure-view-all" data-query-index="${queryIndex}" aria-label="View gallery of ${result.matches.length} matches for query ${queryIndex + 1}">View gallery</button>` : ""}</p>` : ""}
      </div>
      <div class="result-body">
        ${errorHtml}
        ${matchesHtml}
      </div>
    `;

    resultDiv.querySelector(".collapse-btn").addEventListener("click", () => {
      resultDiv.classList.toggle("collapsed");
    });

    // Toggles the list of CAS, HMDB or ChEBI IDs between "+N more" and "Show less"
    resultDiv.querySelectorAll(".id-more-btn").forEach(btn => {
      btn.addEventListener("click", () => {
        const expanded = btn.getAttribute("aria-expanded") === "true";
        btn.previousElementSibling.hidden = expanded;
        btn.setAttribute("aria-expanded", String(!expanded));
        btn.textContent = expanded ? btn.dataset.more : "Show less";
      });
    });

    resultDiv.querySelectorAll(".structure-thumb").forEach(thumb => {
      thumb.addEventListener("click", () => { onStructureThumbClick(thumb); });
    });
    resultDiv.querySelector(".query-match-count .structure-view-all")?.addEventListener("click", () => { openStructureGallery(queryIndex); });

    const expandBtn = resultDiv.querySelector(".query-type-expandable-btn");
    if (expandBtn) {
      expandBtn.addEventListener("click", () => {
        const expanded = expandBtn.getAttribute("aria-expanded") === "true";
        expandBtn.setAttribute("aria-expanded", String(!expanded));
        document.getElementById(expandBtn.getAttribute("aria-controls")).hidden = expanded;
      });
    }

    outputElement.appendChild(resultDiv);

    if (index < data.length - 1) {
      outputElement.insertAdjacentHTML("beforeend", '<hr class="result-separator">');
    }
  });
  watchStructures(pageStructures, outputElement.querySelectorAll(".structure-thumb"));
}

// How many CAS, HMDB or ChEBI IDs a match card shows before "+N more"
const ID_PREVIEW_COUNT = 3;

// One ID per line, "+N more" toggle after ID_PREVIEW_COUNT
function idListHtml(ids) {
  const items = list => list.map(id => `<div class="id-item">${escapeHtml(id)}</div>`).join("");
  if (ids.length <= ID_PREVIEW_COUNT) return items(ids);
  const extra = ids.length - ID_PREVIEW_COUNT;
  return `${items(ids.slice(0, ID_PREVIEW_COUNT))}<div class="id-more" hidden>${items(ids.slice(ID_PREVIEW_COUNT))}</div>`
    + `<button type="button" class="id-more-btn" aria-expanded="false" data-more="+${extra} more">+${extra} more</button>`;
}

// A thumbnail loads only after staying in view this long, so scrolling past matches doesn't fetch them wastefully
const STRUCTURE_DWELL_MS = 150;

// PubChem throttles an IP past 5 requests a second, so thumbnails start loading at most once per gap
const STRUCTURE_GAP_MS = 250;
// Keys past their dwell, waiting for a slot in insertion order, each with the watcher that drew it. A thumbnail leaving view drops out
const structureQueue = new Map();
let structureGapTimer = null;

// Watches thumbnails in view of root (the page when null) and queues each one that stays STRUCTURE_DWELL_MS
function structureWatcher(root) {
  const watcher = {
    // Dwell timers by key, not by element, so the stream's re-renders do not restart them
    timers: new Map(),
    // The thumbnail currently drawn for each key still waiting to load
    thumbs: new Map(),
  };
  watcher.observer = new IntersectionObserver(entries => {
    entries.forEach(({ target, isIntersecting }) => {
      const key = target.dataset.key;
      if (!isIntersecting) {
        clearTimeout(watcher.timers.get(key));
        watcher.timers.delete(key);
        structureQueue.delete(key);
      } else if (!watcher.timers.has(key) && !structureQueue.has(key)) {
        watcher.timers.set(key, setTimeout(() => {
          watcher.timers.delete(key);
          queueStructure(key, watcher);
        }, STRUCTURE_DWELL_MS));
      }
    });
  }, { root, rootMargin: "100px" });
  return watcher;
}

// Match card thumbnails, keyed "queryIndex:cid"
const pageStructures = structureWatcher(null);
// Gallery thumbnails, keyed "g:queryIndex:cid" so they never share a queue entry with the page. Made on first open, it watches the gallery's scrolling grid
let galleryStructures = null;

function queueStructure(key, watcher) {
  structureQueue.set(key, watcher);
  if (!structureGapTimer) loadNextStructure();
}

// Starts the next queued thumbnail still drawn, then waits out the gap before the next one
function loadNextStructure() {
  structureGapTimer = null;
  for (const [key, watcher] of structureQueue) {
    structureQueue.delete(key);
    const thumb = watcher.thumbs.get(key);
    if (thumb?.isConnected) {
      loadStructure(thumb, watcher);
      structureGapTimer = setTimeout(loadNextStructure, STRUCTURE_GAP_MS);
      return;
    }
  }
}

// PubChem PUG REST 2D structure image for a CID. The thumbnail uses image_size=small, a 100x100 render without
// atom labels that is fine at 44px. The popup's 300x300 render is a separate request, made only on click
function structureImageUrl(cid, large = false) {
  return `https://pubchem.ncbi.nlm.nih.gov/rest/pug/compound/cid/${encodeURIComponent(cid)}/PNG${large ? "" : "?image_size=small"}`;
}

// "No image" does not fit the thumbnail, so it shows n/a and says the rest in its tooltip
const STRUCTURE_THUMB_FAILED = '<span class="structure-error">n/a</span>';
const STRUCTURE_THUMB_FAILED_TITLE = "No image from PubChem, click to retry";

function resetStructures() {
  pageStructures.timers.forEach(clearTimeout);
  pageStructures.timers.clear();
  structureQueue.clear();
}

// Escapes text for a double-quoted HTML attribute
function escapeAttr(text) {
  return escapeHtml(text).replace(/"/g, "&quot;");
}

// Anonymous request to PubChem so no cookies are stored
const STRUCTURE_IMG_PENDING = '<span class="inline-spinner" aria-hidden="true"></span><img alt="" crossorigin="anonymous" hidden>';

// A thumbnail's inside: the image when the browser has it, n/a when PubChem had none, else a spinner until it loads
function structureThumbContent(url) {
  return failedStructures.has(url) ? STRUCTURE_THUMB_FAILED
    : loadedStructures.has(url) ? `<img src="${url}" alt="" crossorigin="anonymous">`
    : STRUCTURE_IMG_PENDING;
}

// The small thumbnail before a match card's title. Its image is only fetched once it has been in view
function structureThumbHtml(queryIndex, match, matchIndex) {
  if (!match.identifier) return "";
  const cid = String(match.identifier);
  const name = escapeAttr(match.compound_name || `CID ${cid}`);
  const failed = failedStructures.has(structureImageUrl(cid));
  return `<button type="button" class="structure-thumb" data-key="${escapeAttr(`${queryIndex}:${cid}`)}" data-cid="${escapeAttr(cid)}" data-query-index="${queryIndex}" data-match-index="${matchIndex}" aria-haspopup="dialog" aria-label="View 2D structure of ${name}" title="${failed ? STRUCTURE_THUMB_FAILED_TITLE : "View structure"}">${structureThumbContent(structureImageUrl(cid))}</button>`;
}

// Watches the thumbnails still waiting to load. The previous drawing's elements are dropped, and so are timers and queue entries of keys no longer drawn
function watchStructures(watcher, thumbs) {
  watcher.observer.disconnect();
  watcher.thumbs.clear();
  thumbs.forEach(thumb => {
    if (!thumb.querySelector("img[hidden]")) return;
    if (loadingStructures.has(structureImageUrl(thumb.dataset.cid))) {
      loadStructure(thumb, watcher);
      return;
    }
    watcher.thumbs.set(thumb.dataset.key, thumb);
    watcher.observer.observe(thumb);
  });
  watcher.timers.forEach((timer, key) => {
    if (!watcher.thumbs.has(key)) {
      clearTimeout(timer);
      watcher.timers.delete(key);
    }
  });
  structureQueue.forEach((owner, key) => {
    if (owner === watcher && !watcher.thumbs.has(key)) structureQueue.delete(key);
  });
}

// Fetches the image at the thumbnail's current size, then swaps out the spinner, or shows a note if PubChem has none
function loadStructure(thumb, watcher) {
  watcher.observer.unobserve(thumb);
  watcher.thumbs.delete(thumb.dataset.key);
  const img = thumb.querySelector("img");
  if (!img) return;
  const url = structureImageUrl(thumb.dataset.cid);
  loadingStructures.add(url);
  img.addEventListener("load", () => {
    loadingStructures.delete(url);
    loadedStructures.add(url);
    thumb.querySelector(".inline-spinner")?.remove();
    img.hidden = false;
  }, { once: true });
  img.addEventListener("error", () => {
    loadingStructures.delete(url);
    failedStructures.add(url);
    thumb.innerHTML = STRUCTURE_THUMB_FAILED;
    // A gallery click opens the match instead of retrying, so only card thumbnails say "click to retry"
    if (watcher === pageStructures) thumb.title = STRUCTURE_THUMB_FAILED_TITLE;
  }, { once: true });
  img.src = url;
}

// A failed thumbnail retries on click, PubChem may only have been throttling. Otherwise the click opens the popup
function onStructureThumbClick(thumb) {
  const url = structureImageUrl(thumb.dataset.cid);
  if (failedStructures.has(url)) {
    failedStructures.delete(url);
    thumb.title = "View structure";
    thumb.innerHTML = STRUCTURE_IMG_PENDING;
    loadStructure(thumb, pageStructures);
    return;
  }
  structureModalOpener = `.structure-thumb[data-key="${CSS.escape(thumb.dataset.key)}"]`;
  showStructureMatch(Number(thumb.dataset.queryIndex), Number(thumb.dataset.matchIndex));
  document.getElementById("structure-modal").hidden = false;
  document.getElementById("structure-modal-close").focus();
}

// "View gallery" under a query's type and status opens the popup straight into the gallery
function openStructureGallery(queryIndex) {
  structureModalOpener = `.query-match-count .structure-view-all[data-query-index="${queryIndex}"]`;
  structureModalQuery = queryIndex;
  structureModalMatch = -1;
  // Unhidden first so the gallery can scroll and focus inside it
  document.getElementById("structure-modal").hidden = false;
  showStructureGallery();
}

// A selector for the element that opened the popup, focused again when it closes
let structureModalOpener = null;

// The query and match the popup shows. The previous and next buttons step through that query's matches
let structureModalQuery = 0;
let structureModalMatch = 0;
// Waits out STRUCTURE_DWELL_MS before fetching the large image, so arrowing through matches only fetches where it stops
let structureImageTimer = null;

// Switches the popup between one match and the gallery of all the query's matches
function setStructureGallery(gallery) {
  const frame = document.getElementById("structure-modal-frame");
  frame.classList.toggle("gallery", gallery);
  frame.setAttribute("aria-labelledby", gallery ? "structure-gallery-title" : "structure-modal-title");
  document.getElementById("structure-focus").hidden = gallery;
  document.getElementById("structure-gallery").hidden = !gallery;
  clearTimeout(structureImageTimer);
  if (!gallery && galleryStructures) watchStructures(galleryStructures, []);
}

// The gray query box, "Query N" above and the query itself below
function setStructureQuery(labelId, textId, queryIndex) {
  const query = allData[queryIndex].query;
  document.getElementById(labelId).textContent = `Query ${queryIndex + 1}`;
  const text = document.getElementById(textId);
  text.textContent = query;
  text.parentElement.title = query;
}

// Shows one match large over a darkened page
function showStructureMatch(queryIndex, matchIndex) {
  setStructureGallery(false);
  structureModalQuery = queryIndex;
  structureModalMatch = matchIndex;
  const matches = allData[queryIndex].matches;
  const cid = String(matches[matchIndex].identifier);
  const name = matches[matchIndex].compound_name || `CID ${cid}`;
  const title = document.getElementById("structure-modal-title");
  title.textContent = name;
  title.title = name;
  title.href = `https://pubchem.ncbi.nlm.nih.gov/compound/${encodeURIComponent(cid)}`;
  document.getElementById("structure-modal-cid").textContent = `PubChem CID ${cid}`;
  // With all hits requested every popup shows its match number, 1 of 1 included
  document.getElementById("structure-modal-match").hidden = !allHitsRequested;
  document.getElementById("structure-modal-match-text").textContent = `Match ${matchIndex + 1} of ${matches.length}`;
  setStructureQuery("structure-modal-query-label", "structure-modal-query-text", queryIndex);

  // Stepping and the gallery only exist for a query with more than one match
  const single = matches.length < 2;
  const prev = document.getElementById("structure-prev");
  const next = document.getElementById("structure-next");
  prev.hidden = next.hidden = single;
  prev.setAttribute("aria-disabled", String(matchIndex === 0));
  next.setAttribute("aria-disabled", String(matchIndex === matches.length - 1));
  // "View all" only present on multiple matches, so a lone match reads just "Match 1 of 1"
  document.getElementById("structure-view-all-group").hidden = single;
  document.getElementById("structure-view-all").setAttribute("aria-label", `View all ${matches.length} matches`);

  const url = structureImageUrl(cid, true);
  const frame = document.getElementById("structure-modal-image");
  const img = document.createElement("img");
  img.crossOrigin = "anonymous";
  img.alt = `2D structure of ${name}`;
  if (loadedStructures.has(url)) {
    img.src = url;
    frame.replaceChildren(img);
    return;
  }
  const spinner = Object.assign(document.createElement("span"), { className: "inline-spinner" });
  spinner.setAttribute("aria-hidden", "true");
  img.hidden = true;
  frame.replaceChildren(spinner, img);
  img.addEventListener("load", () => { loadedStructures.add(url); spinner.remove(); img.hidden = false; }, { once: true });
  img.addEventListener("error", () => {
    frame.replaceChildren(Object.assign(document.createElement("span"), {
      className: "structure-error",
      textContent: "Structure image unavailable from PubChem",
    }));
  }, { once: true });
  structureImageTimer = setTimeout(() => { img.src = url; }, STRUCTURE_DWELL_MS);
}

function stepStructureMatch(step) {
  const matchIndex = structureModalMatch + step;
  if (matchIndex < 0 || matchIndex >= allData[structureModalQuery].matches.length) return;
  showStructureMatch(structureModalQuery, matchIndex);
}

// All the query's matches in order as small images, loaded through the same paced queue as the cards
function showStructureGallery() {
  setStructureGallery(true);
  const queryIndex = structureModalQuery;
  const matches = allData[queryIndex].matches;
  document.getElementById("structure-gallery-title").textContent = `All ${matches.length} Matches`;
  setStructureQuery("structure-gallery-query-label", "structure-gallery-query-text", queryIndex);
  const grid = document.getElementById("structure-gallery-grid");
  grid.innerHTML = matches.map((match, i) => {
    const cid = String(match.identifier);
    const name = escapeAttr(match.compound_name || `CID ${cid}`);
    return `<button type="button" class="structure-gallery-item${i === structureModalMatch ? " current" : ""}" data-match-index="${i}" title="${name}">
      <span class="structure-gallery-image" data-key="${escapeAttr(`g:${queryIndex}:${cid}`)}" data-cid="${escapeAttr(cid)}">${structureThumbContent(structureImageUrl(cid))}</span>
      <span class="structure-gallery-match">Match ${i + 1}</span>
      <span class="structure-gallery-name">${name}</span>
    </button>`;
  }).join("");
  galleryStructures ??= structureWatcher(grid);
  watchStructures(galleryStructures, grid.querySelectorAll(".structure-gallery-image"));
  // Opens on the match the popup was showing, or at the top when opened from the query's "View gallery"
  const current = grid.children[structureModalMatch] ?? grid.firstElementChild;
  current.scrollIntoView({ block: "center" });
  current.focus({ preventScroll: true });
}

// Closing focuses the thumbnail that opened the popup without scrolling, so the page stays where it was
function hideStructureModal() {
  const modal = document.getElementById("structure-modal");
  if (modal.hidden) return;
  modal.hidden = true;
  setStructureGallery(false);
  document.querySelector(structureModalOpener)?.focus({ preventScroll: true });
  structureModalOpener = null;
}

// "View compound details" closes the popup and scrolls to the card of the match it was showing. Centered, since the
// fixed navbar would cover a card scrolled to the top
function showStructureMatchCard() {
  const cid = String(allData[structureModalQuery].matches[structureModalMatch].identifier);
  hideStructureModal();
  const thumb = document.querySelector(`.structure-thumb[data-key="${CSS.escape(`${structureModalQuery}:${cid}`)}"]`);
  thumb?.closest(".match-item").scrollIntoView({ block: "center", behavior: "smooth" });
  thumb?.focus({ preventScroll: true });
}

function escapeHtml(text) {
  if (!text) return "";
  const div = document.createElement("div");
  div.textContent = text;
  return div.innerHTML;
}

// Classifies a result once and returns both the badge text and its CSS class
function getMatchStatus(result) {
  if (result.pending) return { text: "Using PubChem Live lookup", className: "pending-lookup" };
  if (!result.found_match) return { text: "✗ No match", className: "no-match" };
  const level = (result.match_level || "").toLowerCase();
  if (level.startsWith("pubchem live:")) {
    return { text: "✓ Match Found: PubChem Live", className: "pubchem-live-match" };
  }
  if (level === "name variant") return { text: "✓ Match Found: Name Variant", className: "name-variant-match" };
  if (level.includes("exact")) return { text: "✓ Match Found: Exact", className: "exact-match" };
  if (level.includes("first block")) return { text: "✓ Match Found: First Block", className: "first-block-match" };
  if (result.match_level) return { text: `✓ Match Found: ${result.match_level}`, className: "found" };
  return { text: "✓ Match Found", className: "found" };
}

function formatQueryType(queryType) {
  switch (queryType.toLowerCase()) {
    case "pubchem_id":        return "PubChem CID";
    case "inchikey":          return "InChIKey";
    case "smiles":            return "SMILES";
    case "converted_smiles":  return "Converted SMILES";
    case "inchi":             return "InChI";
    case "converted_inchi":   return "Converted InChI";
    case "formula":           return "Molecular Formula";
    case "smiles_or_formula": return "SMILES/Mol. Formula";
    case "bad_inchi":         return "Malformed InChI";
    case "bad_inchikey":      return "Malformed InChIKey";
    case "bad_pubchem_id":    return "Malformed PubChem CID";
    case "name":              return "Compound Name";
    case "cas":               return "CAS ID";
    case "bad_cas":           return "Malformed CAS ID";
    case "hmdb":              return "HMDB ID";
    case "bad_hmdb":          return "Malformed HMDB ID";
    case "chebi":             return "ChEBI ID";
    case "bad_chebi":         return "Malformed ChEBI ID";
    case "unidentified":      return "Unidentified";
    default:                  return queryType;
  }
}

function countNumMatches(data) {
  return data.filter(r => r.found_match).length;
}

function csvField(value) {
  const s = value == null ? "" : String(value);
  if (s.includes(",") || s.includes('"')) {
    return '"' + s.replace(/"/g, '""') + '"';
  }
  return s;
}

// One CSV cell from a compound field, ID lists use the same separator as the server's CSV
function csvValue(value) {
  return Array.isArray(value) ? value.join(";") : value;
}

function timestamp() {
  return new Date().toISOString().slice(0, 19);
}

function triggerDownload(dataUri, filename) {
  const a = document.createElement("a");
  a.href = dataUri;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  a.remove();
}
