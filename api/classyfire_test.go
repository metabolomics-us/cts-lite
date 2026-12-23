package api

import (
	"bytes"
	"context"
	"ctslite/model"
	"encoding/csv"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSidecar stands in for classyfire/server.py: answer gets each /classify batch and
// returns an HTTP status and the results. It clears the cache and returns the batches it saw
func fakeSidecar(t *testing.T, answer func(smiles []string) (int, []cfbSidecarResult)) *[][]string {
	t.Helper()
	var mu sync.Mutex
	var calls [][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		var smiles []string
		if err := json.NewDecoder(r.Body).Decode(&smiles); err != nil {
			t.Errorf("sidecar got a body that is not a list of SMILES: %v", err)
		}
		mu.Lock()
		calls = append(calls, smiles)
		mu.Unlock()
		status, results := answer(smiles)
		w.WriteHeader(status)
		if results != nil {
			_ = json.NewEncoder(w).Encode(results)
		}
	}))
	t.Cleanup(srv.Close)

	origURL, origDelay := classyFireURL, cfbRetryDelay
	SetClassyFireURL(srv.URL)
	cfbRetryDelay = 0
	t.Cleanup(func() { classyFireURL, cfbRetryDelay = origURL, origDelay })
	clearCfbCache(t)
	setCfbServiceUp(t, true)
	return &calls
}

func clearCfbCache(t *testing.T) {
	t.Helper()
	clear := func() {
		cfbCache.Range(func(k, _ any) bool { cfbCache.Delete(k); return true })
	}
	clear()
	t.Cleanup(clear)
}

func classifiedResult() cfbSidecarResult {
	return cfbSidecarResult{
		Status:       "classified",
		Kingdom:      "Organic compounds",
		Superclass:   "Organoheterocyclic compounds",
		Class:        "Imidazopyrimidines",
		Subclass:     "Purines and purine derivatives",
		DirectParent: "Xanthines",
		Description:  "A xanthine alkaloid.",
	}
}

// allClassified answers every SMILES as classified
func allClassified(smiles []string) (int, []cfbSidecarResult) {
	results := make([]cfbSidecarResult, len(smiles))
	for i := range results {
		results[i] = classifiedResult()
	}
	return http.StatusOK, results
}

// keyed builds n distinct compounds, one per query
func keyed(n int) []*model.SingleResult {
	var results []*model.SingleResult
	for i := range n {
		key := string(rune('A'+i%26)) + string(rune('A'+i/26)) + "YVLZVUVIJVGH-UHFFFAOYSA-N"
		results = append(results, &model.SingleResult{MatchFound: true,
			Matches: []*model.Compound{{InChIKey: key, Smiles: "C" + key}}})
	}
	return results
}

// Each status maps to its note, and only definite answers are cached
func TestEnrichWithClassyFireMapsStatuses(t *testing.T) {
	statuses := []string{"classified", "invalid_smiles", "mixture", "no_carbon", "inorganic", "no_match", "timeout", "error", "surprise"}
	fakeSidecar(t, func(smiles []string) (int, []cfbSidecarResult) {
		results := make([]cfbSidecarResult, len(smiles))
		for i := range smiles {
			results[i] = cfbSidecarResult{Status: statuses[i]}
		}
		results[0] = classifiedResult()
		return http.StatusOK, results
	})
	results := keyed(len(statuses))
	enrichWithClassyFire(context.Background(), results)

	want := []string{"", "Not classifiable: SMILES could not be read", "Not classifiable: mixture",
		"Not classifiable: no carbon atom", "Not classifiable: inorganic compound",
		"No classification available", "Classification timed out", "Classification failed", "Classification failed"}
	wantCached := []bool{true, true, true, true, true, true, false, false, false}
	for i, r := range results {
		c := r.Matches[0]
		if c.ClassyFire == nil || c.ClassyFire.Error != want[i] {
			t.Errorf("%s: error = %+v, want %q", statuses[i], c.ClassyFire, want[i])
		}
		if _, cached := cfbCacheLookup(c.InChIKey); cached != wantCached[i] {
			t.Errorf("%s: cached = %v, want %v", statuses[i], cached, wantCached[i])
		}
	}
	if got := results[0].Matches[0].ClassyFire; got.DirectParent != "Xanthines" || got.Description == "" {
		t.Errorf("classified fields not carried over: %+v", got)
	}
}

// Keys go out in batches of up to 20, and a cached key is never sent again
func TestEnrichWithClassyFireBatchesAndCaches(t *testing.T) {
	calls := fakeSidecar(t, allClassified)
	enrichWithClassyFire(context.Background(), keyed(45))

	var sizes []int
	for _, c := range *calls {
		sizes = append(sizes, len(c))
	}
	if !slices.Equal(sizes, []int{20, 20, 5}) {
		t.Errorf("batch sizes = %v, want [20 20 5]", sizes)
	}

	enrichWithClassyFire(context.Background(), keyed(45))
	if len(*calls) != 3 {
		t.Errorf("cached keys were sent again: %d calls", len(*calls))
	}
}

// A failed call is retried once and its answer used
func TestEnrichWithClassyFireRetriesOnce(t *testing.T) {
	first := true
	calls := fakeSidecar(t, func(smiles []string) (int, []cfbSidecarResult) {
		if first {
			first = false
			return http.StatusServiceUnavailable, nil
		}
		return allClassified(smiles)
	})
	results := keyed(1)
	enrichWithClassyFire(context.Background(), results)

	if len(*calls) != 2 {
		t.Errorf("calls = %d, want 2", len(*calls))
	}
	if cf := results[0].Matches[0].ClassyFire; cf == nil || cf.Error != "" {
		t.Errorf("expected a classification after the retry, got %+v", cf)
	}
}

// Two failures mark the rest of the request unavailable without more calls, uncached
func TestEnrichWithClassyFireUnavailableAfterRetry(t *testing.T) {
	calls := fakeSidecar(t, func([]string) (int, []cfbSidecarResult) {
		return http.StatusInternalServerError, nil
	})
	results := keyed(25)
	enrichWithClassyFire(context.Background(), results)

	if len(*calls) != 2 {
		t.Errorf("calls = %d, want 2 (one batch and its retry)", len(*calls))
	}
	for i, r := range results {
		c := r.Matches[0]
		if c.ClassyFire == nil || c.ClassyFire.Error != cfbUnavailableNote {
			t.Errorf("result %d: got %+v, want the unavailable note", i, c.ClassyFire)
		}
		if _, cached := cfbCacheLookup(c.InChIKey); cached {
			t.Errorf("result %d: unavailable answer was cached", i)
		}
	}
	if cfbServiceUp.Load() {
		t.Error("expected the service flag down after the sidecar failed twice")
	}
}

// A result count that does not match the batch is a failed call
func TestEnrichWithClassyFireShortResponseFails(t *testing.T) {
	fakeSidecar(t, func([]string) (int, []cfbSidecarResult) {
		return http.StatusOK, []cfbSidecarResult{}
	})
	results := keyed(2)
	enrichWithClassyFire(context.Background(), results)
	if cf := results[0].Matches[0].ClassyFire; cf == nil || cf.Error != cfbUnavailableNote {
		t.Errorf("got %+v, want the unavailable note", cf)
	}
}

// Only the top 5 matches of a query are sent, and a match without SMILES never is
func TestClassifiableKeysCapsAndSkipsMissingSmiles(t *testing.T) {
	results := keyed(7)
	var matches []*model.Compound
	for _, r := range results {
		matches = append(matches, r.Matches[0])
	}
	matches[1].Smiles = ""
	keys := classifiableKeys([]*model.SingleResult{{MatchFound: true, Matches: matches}})

	if len(keys) != 4 {
		t.Errorf("keys = %d, want 4 (top 5 minus the one without SMILES)", len(keys))
	}
	if cf := matches[1].ClassyFire; cf == nil || cf.Error != cfbNoStructureNote {
		t.Errorf("match without SMILES: got %+v", cf)
	}
	for i := cfbMaxMatchesPerQuery; i < len(matches); i++ {
		if cf := matches[i].ClassyFire; cf == nil || cf.Error != cfbCappedNote {
			t.Errorf("match %d: got %+v, want the capped note", i, cf)
		}
	}
}

// A client leaving mid-call is not a failure: nothing is emitted and the service stays up
func TestStreamClassyFireCancelIsNotAFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	fakeSidecar(t, func(smiles []string) (int, []cfbSidecarResult) {
		cancel()
		return allClassified(smiles)
	})
	var logBuf bytes.Buffer
	orig := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(orig) })

	var emitted int
	streamClassyFire(ctx, cfbKeyChan(classifiableKeys(keyed(3))), func(string, *model.ClassyFireInfo) {
		emitted++
	})

	if emitted != 0 {
		t.Errorf("expected no results after the cancel, got %d", emitted)
	}
	if !cfbServiceUp.Load() {
		t.Error("a cancelled call marked the service down")
	}
	if strings.Contains(logBuf.String(), "ERROR") {
		t.Errorf("a cancelled call logged an error: %q", logBuf.String())
	}
}

func TestCfbCacheSweepDropsOnlyExpired(t *testing.T) {
	clearCfbCache(t)
	now := time.Now()
	cfbCache.Store("old", cfbCacheEntry{&model.ClassyFireInfo{}, now.Add(-time.Minute)})
	cfbCache.Store("new", cfbCacheEntry{&model.ClassyFireInfo{}, now.Add(time.Minute)})

	if removed := cfbCacheSweep(now); removed != 1 {
		t.Errorf("removed = %d, want 1", removed)
	}
	if _, ok := cfbCache.Load("new"); !ok {
		t.Error("an unexpired entry was swept")
	}
}

func TestCfbHealthProbeReadsSidecarHealth(t *testing.T) {
	status := http.StatusServiceUnavailable
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
	}))
	defer srv.Close()
	orig := classyFireURL
	SetClassyFireURL(srv.URL)
	t.Cleanup(func() { classyFireURL = orig })

	if cfbHealthProbe() {
		t.Error("a sidecar still starting (503) read as up")
	}
	status = http.StatusOK
	if !cfbHealthProbe() {
		t.Error("a ready sidecar read as down")
	}
}

func setCfbServiceUp(t *testing.T, up bool) {
	t.Helper()
	orig := cfbServiceUp.Load()
	cfbServiceUp.Store(up)
	t.Cleanup(func() { cfbServiceUp.Store(orig) })
}

func TestClassyFireStatusReportsFlag(t *testing.T) {
	for _, up := range []bool{true, false} {
		setCfbServiceUp(t, up)
		rec := httptest.NewRecorder()
		ClassyFireStatus(rec, httptest.NewRequest(http.MethodGet, "/classyfire/status", nil))

		if rec.Code != http.StatusOK {
			t.Fatalf("status code = %d, want 200", rec.Code)
		}
		var body struct {
			Up bool `json:"up"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decoding response: %v", err)
		}
		if body.Up != up {
			t.Errorf("up = %v, want %v", body.Up, up)
		}
	}
}

// StartClassyFireHealthCheck runs the probe immediately, so a stubbed-down probe
// should flip the flag to down shortly after launch
func TestStartClassyFireHealthCheckUpdatesFlag(t *testing.T) {
	setCfbServiceUp(t, true)
	origProbe := cfbHealthProbe
	cfbHealthProbe = func() bool { return false }
	t.Cleanup(func() { cfbHealthProbe = origProbe })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	StartClassyFireHealthCheck(ctx)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !cfbServiceUp.Load() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("cfbServiceUp not set to false after health check launch")
}

func TestClassyFireQueryLimitExceeded(t *testing.T) {
	// ClassyFire enabled limits queries to 5,000 entries/identifiers
	queries := strings.TrimRight(strings.Repeat("O ", maxClassyFireQueries+1), " ")
	req := httptest.NewRequest(http.MethodPost, "/match?classyfire=true", strings.NewReader(`{"queries":"`+queries+`"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	Match(mockIndex, w, req)

	if w.Result().StatusCode != http.StatusBadRequest {
		t.Errorf("expected 400 for >5,000 entries with ClassyFire enabled, got %d", w.Result().StatusCode)
	}
}

func TestClassyFireDisabledByDefault(t *testing.T) {
	calls := fakeSidecar(t, allClassified)

	res := doMatchRequest(t, `{"queries":"O"}`, nil, false)
	parseMatchResults(t, res)

	if len(*calls) != 0 {
		t.Error("expected the sidecar not to be called when classyfire param is absent")
	}
}

func TestClassyFireEnabledAttachesClassification(t *testing.T) {
	calls := fakeSidecar(t, allClassified)

	req := httptest.NewRequest(http.MethodPost, "/match?classyfire=true", strings.NewReader(`{"queries":"O"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	Match(mockIndex, w, req)

	results := parseMatchResults(t, w.Result())
	if len(results) != 1 || len(results[0].Matches) != 1 {
		t.Fatalf("expected 1 result with 1 match")
	}
	cf := results[0].Matches[0].ClassyFire
	if cf == nil {
		t.Fatal("expected ClassyFire info, got nil")
	}
	if cf.Kingdom != "Organic compounds" {
		t.Errorf("Kingdom: want %q, got %q", "Organic compounds", cf.Kingdom)
	}
	// The sidecar gets the match's SMILES, not the InChIKey
	if len(*calls) != 1 || !slices.Equal((*calls)[0], []string{"O"}) {
		t.Errorf("sidecar calls = %v, want [[O]]", *calls)
	}
}

func TestClassyFireNoMatchDoesNotCallSidecar(t *testing.T) {
	calls := fakeSidecar(t, allClassified)

	req := httptest.NewRequest(http.MethodPost, "/match?classyfire=true", strings.NewReader(`{"queries":"InChI=1S/NOTHING"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	Match(mockIndex, w, req)

	parseMatchResults(t, w.Result())
	if len(*calls) != 0 {
		t.Error("expected the sidecar not to be called for unmatched query")
	}
}

func TestClassyFireSidecarDownDoesNotFailRequest(t *testing.T) {
	// Even if ClassyFire is unavailable, the match result must still be returned
	fakeSidecar(t, allClassified)
	SetClassyFireURL("http://127.0.0.1:1") // nothing listens here

	req := httptest.NewRequest(http.MethodPost, "/match?classyfire=true", strings.NewReader(`{"queries":"O"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	Match(mockIndex, w, req)

	res := w.Result()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 even on ClassyFire error, got %d", res.StatusCode)
	}
	results := parseMatchResults(t, res)
	if !results[0].MatchFound {
		t.Error("expected compound match regardless of ClassyFire failure")
	}
	cf := results[0].Matches[0].ClassyFire
	if cf == nil || cf.Error != cfbUnavailableNote {
		t.Errorf("expected the unavailable note, got %+v", cf)
	}
}

func TestClassyFireClassifiesUniqueInChIKeysOnce(t *testing.T) {
	calls := fakeSidecar(t, allClassified)

	queries := strings.TrimRight(strings.Repeat("O ", 10), " ") // 10x water
	req := httptest.NewRequest(http.MethodPost, "/match?classyfire=true", strings.NewReader(`{"queries":"`+queries+`"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	Match(mockIndex, w, req)

	results := parseMatchResults(t, w.Result())
	if len(results) != 10 {
		t.Fatalf("expected 10 results, got %d", len(results))
	}
	if len(*calls) != 1 || len((*calls)[0]) != 1 {
		t.Errorf("expected 1 SMILES sent for 10 identical InChIKeys, got %v", *calls)
	}
	// Every occurrence should still receive the shared classification
	for i, r := range results {
		if len(r.Matches) == 0 || r.Matches[0].ClassyFire == nil {
			t.Errorf("result[%d]: expected ClassyFire info attached", i)
		}
	}
}

func TestMatchStreamingClassyFire(t *testing.T) {
	fakeSidecar(t, allClassified)

	req := httptest.NewRequest(http.MethodPost, "/match?classyfire=true&stream=true", strings.NewReader(`{"queries":"O"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	Match(mockIndex, w, req)

	res := w.Result()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", res.StatusCode)
	}
	if ct := res.Header.Get("Content-Type"); ct != "application/x-ndjson" {
		t.Errorf("expected NDJSON content type, got %q", ct)
	}

	type streamMsg struct {
		Type     string                `json:"type"`
		Results  []*model.SingleResult `json:"results"`
		Unique   int                   `json:"unique"`
		InChIKey string                `json:"inchikey"`
		Info     *model.ClassyFireInfo `json:"info"`
	}

	body, _ := io.ReadAll(res.Body)
	if strings.Contains(string(body), `"queue"`) {
		t.Errorf("stream still carries a queue field: %s", body)
	}
	var msgs []streamMsg
	for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
		if line == "" {
			continue
		}
		var m streamMsg
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("invalid NDJSON line %q: %v", line, err)
		}
		msgs = append(msgs, m)
	}

	if len(msgs) < 3 {
		t.Fatalf("expected at least matches+classyfire+done lines, got %d", len(msgs))
	}
	if msgs[0].Type != "matches" {
		t.Errorf("first line: want type=matches, got %q", msgs[0].Type)
	}
	if msgs[0].Unique != 1 {
		t.Errorf("matches line: want unique=1, got %d", msgs[0].Unique)
	}
	if len(msgs[0].Results) != 1 || len(msgs[0].Results[0].Matches) != 1 {
		t.Fatalf("matches line should carry the single match")
	}
	if msgs[len(msgs)-1].Type != "done" {
		t.Errorf("last line: want type=done, got %q", msgs[len(msgs)-1].Type)
	}

	var sawClassyfire bool
	for _, m := range msgs {
		if m.Type == "classyfire" {
			sawClassyfire = true
			if m.Info == nil || m.Info.Kingdom != "Organic compounds" {
				t.Errorf("classyfire line missing expected info: %+v", m.Info)
			}
		}
	}
	if !sawClassyfire {
		t.Error("expected at least one classyfire line in the stream")
	}
}

func TestMatchStreamingRespectsClassyFireLimit(t *testing.T) {
	// The cap is validated before streaming begins, so it still
	// returns a 400 (not a 200 stream) even with stream=true
	queries := strings.TrimRight(strings.Repeat("O ", maxClassyFireQueries+1), " ")
	req := httptest.NewRequest(http.MethodPost, "/match?classyfire=true&stream=true", strings.NewReader(`{"queries":"`+queries+`"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	Match(mockIndex, w, req)

	if w.Result().StatusCode != http.StatusBadRequest {
		t.Errorf("expected 400 for >5,000 entries even when streaming, got %d", w.Result().StatusCode)
	}
}

func TestClassyFireCSVHeader(t *testing.T) {
	fakeSidecar(t, allClassified)

	req := httptest.NewRequest(http.MethodPost, "/match?classyfire=true", strings.NewReader(`{"queries":"O"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/csv")
	w := httptest.NewRecorder()
	Match(mockIndex, w, req)

	res := w.Result()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", res.StatusCode)
	}
	records, err := csv.NewReader(res.Body).ReadAll()
	if err != nil {
		t.Fatalf("failed to parse CSV: %v", err)
	}
	if len(records) < 2 {
		t.Fatalf("expected header + data row, got %d rows", len(records))
	}

	// ClassyFire columns must be appended to the standard header
	wantSuffix := []string{
		"classyfire_kingdom", "classyfire_superclass", "classyfire_class",
		"classyfire_subclass", "classyfire_direct_parent", "classyfire_description",
		"classyfire_error",
	}
	header := records[0]
	if len(header) != 26 {
		t.Fatalf("expected 26 CSV columns with classyfire enabled, got %d", len(header))
	}
	for i, want := range wantSuffix {
		got := header[19+i]
		if got != want {
			t.Errorf("header[%d]: want %q, got %q", 19+i, want, got)
		}
	}

	// Data row must contain ClassyFire values
	row := records[1]
	if row[19] != "Organic compounds" {
		t.Errorf("classyfire_kingdom: want %q, got %q", "Organic compounds", row[19])
	}
}

func TestClassyFireCSVNoExtraColumnsWhenDisabled(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/match", strings.NewReader(`{"queries":"O"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/csv")
	w := httptest.NewRecorder()
	Match(mockIndex, w, req)

	records, err := csv.NewReader(w.Result().Body).ReadAll()
	if err != nil {
		t.Fatalf("failed to parse CSV: %v", err)
	}
	if len(records[0]) != 19 {
		t.Errorf("expected 19 columns without classyfire, got %d", len(records[0]))
	}
}

// A normal request (ClassyFire off) must not emit a classyfire field in the JSON
func TestMatchResponseOmitsClassyFireWhenDisabled(t *testing.T) {
	res := doMatchRequest(t, `{"queries":"O"}`, nil, false)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", res.StatusCode)
	}
	body, _ := io.ReadAll(res.Body)
	if strings.Contains(string(body), "classyfire") {
		t.Errorf("expected no classyfire key when disabled, got body: %s", body)
	}
}

// A no-match query with ClassyFire enabled has no classyfire object (nothing to classify)
func TestClassyFireEnabledNonMatchHasNoClassyFireObject(t *testing.T) {
	fakeSidecar(t, allClassified)

	req := httptest.NewRequest(http.MethodPost, "/match?classyfire=true", strings.NewReader(`{"queries":"ZZZZZZZZZZZZZZ-ZZZZZZZZZZ-Z"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	Match(mockIndex, w, req)

	res := w.Result()
	body, _ := io.ReadAll(res.Body)
	if strings.Contains(string(body), "classyfire") {
		t.Errorf("expected no classyfire object for a no-match, got body: %s", body)
	}
}

// A no-match CSV row with ClassyFire enabled still carries the 7 empty classyfire columns
func TestClassyFireCSVNoMatchRowHasEmptyColumns(t *testing.T) {
	fakeSidecar(t, allClassified)

	req := httptest.NewRequest(http.MethodPost, "/match?classyfire=true", strings.NewReader(`{"queries":"ZZZZZZZZZZZZZZ-ZZZZZZZZZZ-Z"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/csv")
	w := httptest.NewRecorder()
	Match(mockIndex, w, req)

	records, err := csv.NewReader(w.Result().Body).ReadAll()
	if err != nil {
		t.Fatalf("failed to parse CSV: %v", err)
	}
	if len(records) < 2 {
		t.Fatalf("expected header + no-match row, got %d rows", len(records))
	}
	row := records[1]
	if len(row) != 26 {
		t.Fatalf("expected 26 columns on the no-match row, got %d", len(row))
	}
	if row[3] != "false" {
		t.Errorf("expected found_match=false, got %q", row[3])
	}
	for i := 19; i < 26; i++ {
		if row[i] != "" {
			t.Errorf("classyfire column %d should be empty on a no-match, got %q", i, row[i])
		}
	}
}

// Streaming caps a query at the top hits: extras carry the cap note and only the top hits are classified
func TestStreamMatchResultsCapsAndStreams(t *testing.T) {
	fakeSidecar(t, allClassified)

	var matches []*model.Compound
	for _, r := range keyed(7) {
		matches = append(matches, r.Matches[0])
	}
	results := []*model.SingleResult{{MatchFound: true, Matches: matches}}

	req := httptest.NewRequest(http.MethodPost, "/match?classyfire=true&stream=true", nil)
	w := httptest.NewRecorder()
	streamMatchResults(w, req, results, true, func(func(int)) {})

	type streamMsg struct {
		Type    string                `json:"type"`
		Results []*model.SingleResult `json:"results"`
		Unique  int                   `json:"unique"`
	}
	var msgs []streamMsg
	var classyfireLines int
	for _, line := range strings.Split(strings.TrimSpace(w.Body.String()), "\n") {
		if line == "" {
			continue
		}
		var m streamMsg
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("invalid NDJSON line %q: %v", line, err)
		}
		if m.Type == "classyfire" {
			classyfireLines++
		}
		msgs = append(msgs, m)
	}

	if msgs[0].Type != "matches" {
		t.Fatalf("first line: want matches, got %q", msgs[0].Type)
	}
	if msgs[0].Unique != cfbMaxMatchesPerQuery {
		t.Errorf("unique: want %d, got %d", cfbMaxMatchesPerQuery, msgs[0].Unique)
	}
	if classyfireLines != cfbMaxMatchesPerQuery {
		t.Errorf("expected %d classyfire lines, got %d", cfbMaxMatchesPerQuery, classyfireLines)
	}
	if msgs[len(msgs)-1].Type != "done" {
		t.Errorf("last line: want done, got %q", msgs[len(msgs)-1].Type)
	}

	// Matches beyond the top hits must carry the capped note in the initial matches line
	streamed := msgs[0].Results[0].Matches
	for i := cfbMaxMatchesPerQuery; i < len(streamed); i++ {
		cf := streamed[i].ClassyFire
		if cf == nil || cf.Error != cfbCappedNote {
			t.Errorf("match[%d]: expected capped note, got %+v", i, cf)
		}
	}
}

// ClassyFire starts on local hits while the fallback is still running, and the
// PubChem hits join the same stream once each of them settles. The total starts
// as an upper bound counting every pending row at the cap and shrinks as rows settle
func TestStreamMatchResultsClassifiesDuringFallback(t *testing.T) {
	localKey, liveKey, missKey := "AYYVLZVUVIJVGH-UHFFFAOYSA-N", "BYYVLZVUVIJVGH-UHFFFAOYSA-N", "CYYVLZVUVIJVGH-UHFFFAOYSA-N"
	localClassified := make(chan struct{})
	var once sync.Once
	fakeSidecar(t, func(smiles []string) (int, []cfbSidecarResult) {
		if slices.Contains(smiles, "C"+localKey) {
			once.Do(func() { close(localClassified) })
		}
		return allClassified(smiles)
	})

	results := []*model.SingleResult{
		{Query: localKey, QueryType: "inchikey", MatchFound: true, Matches: []*model.Compound{{InChIKey: localKey, Smiles: "C" + localKey}}},
		{Query: liveKey, QueryType: "inchikey"},
		{Query: missKey, QueryType: "inchikey"},
	}

	req := httptest.NewRequest(http.MethodPost, "/match?classyfire=true&stream=true", nil)
	w := httptest.NewRecorder()
	streamMatchResults(w, req, results, true, func(onSettled func(int)) {
		// Simulate the fallback settling after the local key was classified
		select {
		case <-localClassified:
		case <-time.After(2 * time.Second):
			t.Error("ClassyFire did not start before the fallback settled")
		}
		onSettled(2) // PubChem has no match, so the bound drops
		results[1].MatchFound = true
		results[1].Matches = []*model.Compound{{InChIKey: liveKey, Smiles: "C" + liveKey}}
		onSettled(1) // a hit with one key settles the bound to the exact count
	})

	var types []string
	var uniques []int
	classified := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(w.Body.String()), "\n") {
		var m struct {
			Type     string `json:"type"`
			Unique   int    `json:"unique"`
			InChIKey string `json:"inchikey"`
		}
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("invalid NDJSON line %q: %v", line, err)
		}
		types = append(types, m.Type)
		if m.Type == "matches" || m.Type == "classifying" {
			uniques = append(uniques, m.Unique)
		}
		if m.Type == "classyfire" {
			classified[m.InChIKey] = true
		}
	}

	if !classified[localKey] || !classified[liveKey] {
		t.Errorf("expected both keys classified, got %v", classified)
	}
	// 1 local + 2 pending at the cap, then the miss, then the hit
	if !slices.Equal(uniques, []int{11, 6, 2}) {
		t.Errorf("totals: want [11 6 2], got %v", uniques)
	}
	if types[len(types)-1] != "done" {
		t.Errorf("last line: want done, got %v", types)
	}
}

// streamTotals runs streamMatchResults with ClassyFire on and returns every
// matches/classifying total in order plus how many keys were classified
func streamTotals(t *testing.T, results []*model.SingleResult, fallback func(func(int))) (totals []int, classified int) {
	t.Helper()
	fakeSidecar(t, allClassified)
	req := httptest.NewRequest(http.MethodPost, "/match?classyfire=true&stream=true", nil)
	w := httptest.NewRecorder()
	streamMatchResults(w, req, results, true, fallback)
	for _, line := range strings.Split(strings.TrimSpace(w.Body.String()), "\n") {
		var m struct {
			Type   string `json:"type"`
			Unique int    `json:"unique"`
		}
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("invalid NDJSON line %q: %v", line, err)
		}
		switch m.Type {
		case "matches", "classifying":
			totals = append(totals, m.Unique)
		case "classyfire":
			classified++
		}
	}
	return totals, classified
}

// With every query matched locally there is nothing pending, so the total is exact from the start
func TestStreamMatchResultsAllLocalTotalIsExact(t *testing.T) {
	totals, classified := streamTotals(t, keyed(3), func(func(int)) {})

	if !slices.Equal(totals, []int{3}) {
		t.Errorf("totals: want [3], got %v", totals)
	}
	if classified != 3 {
		t.Errorf("expected 3 classyfire lines, got %d", classified)
	}
}

// When no query matches locally or on PubChem the bound shrinks to 0 and nothing is classified
func TestStreamMatchResultsNoMatchesShrinksToZero(t *testing.T) {
	var results []*model.SingleResult
	for _, k := range []string{"AYYVLZVUVIJVGH-UHFFFAOYSA-N", "BYYVLZVUVIJVGH-UHFFFAOYSA-N", "CYYVLZVUVIJVGH-UHFFFAOYSA-N"} {
		results = append(results, &model.SingleResult{Query: k, QueryType: "inchikey"})
	}

	totals, classified := streamTotals(t, results, func(onSettled func(int)) {
		for i := range results {
			onSettled(i)
		}
	})

	if !slices.Equal(totals, []int{15, 10, 5, 0}) {
		t.Errorf("totals: want [15 10 5 0], got %v", totals)
	}
	if classified != 0 {
		t.Errorf("expected no classyfire lines, got %d", classified)
	}
}
