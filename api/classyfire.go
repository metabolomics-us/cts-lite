package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ctslite/model"
	"ctslite/telemetry"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
)

// classyFireURL is the ClassyFire sidecar, on localhost in the same ECS task
var classyFireURL = "http://localhost:8000"

// SetClassyFireURL points the client at a sidecar other than the localhost default (i.e. for testing)
func SetClassyFireURL(u string) {
	classyFireURL = strings.TrimRight(u, "/")
}

const cfbCacheTTL = 24 * time.Hour
const cfbCacheSweepInterval = 24 * time.Hour

// cfbBatchSize is the most SMILES per sidecar call, small so concurrent requests interleave on its workers
const cfbBatchSize = 20

// A sidecar that is down fails fast. There is no overall call timeout, the sidecar's
// per-molecule timeout ends every batch and a batch may be queued behind other requests
const cfbConnectTimeout = 5 * time.Second

// cfbRetryDelay is the wait before the one retry of a failed batch
var cfbRetryDelay = time.Second

const cfbUnavailableNote = "ClassyFire is currently unavailable"
const cfbNoStructureNote = "No structure available for classification"
const cfbFailedNote = "Classification failed"

// cfbStatusNotes maps each sidecar status other than classified to the error shown to users
var cfbStatusNotes = map[string]string{
	"invalid_smiles": "Not classifiable: SMILES could not be read",
	"mixture":        "Not classifiable: mixture",
	"no_carbon":      "Not classifiable: no carbon atom",
	"inorganic":      "Not classifiable: inorganic compound",
	"no_match":       "No classification available",
	"timeout":        "Classification timed out",
	"error":          cfbFailedNote,
}

// Enum for the classification outcomes
type cfbOutcome int

const (
	cfbOutClassified cfbOutcome = iota // successful classification
	cfbOutNotFound                     // no classification (no_match or a rejected input)
	cfbOutFailed                       // timeout, error or the sidecar unavailable
)

// cfbSidecarResult is one molecule's answer from the sidecar's /classify
type cfbSidecarResult struct {
	Status       string `json:"status"`
	Kingdom      string `json:"kingdom"`
	Superclass   string `json:"superclass"`
	Class        string `json:"class"`
	Subclass     string `json:"subclass"`
	DirectParent string `json:"direct_parent"`
	Description  string `json:"description"`
}

// cfbInterpret turns a sidecar result into the user-facing info, its outcome, and whether it may be cached
func cfbInterpret(res cfbSidecarResult) (info *model.ClassyFireInfo, outcome cfbOutcome, cacheable bool) {
	switch res.Status {
	case "classified":
		return &model.ClassyFireInfo{
			Kingdom:      res.Kingdom,
			Superclass:   res.Superclass,
			Class:        res.Class,
			Subclass:     res.Subclass,
			DirectParent: res.DirectParent,
			Description:  res.Description,
		}, cfbOutClassified, true
	case "no_match", "invalid_smiles", "mixture", "no_carbon", "inorganic":
		return &model.ClassyFireInfo{Error: cfbStatusNotes[res.Status]}, cfbOutNotFound, true
	case "timeout", "error":
		return &model.ClassyFireInfo{Error: cfbStatusNotes[res.Status]}, cfbOutFailed, false
	}
	log.Printf("ClassyFire sidecar returned unknown status %q", res.Status)
	return &model.ClassyFireInfo{Error: cfbFailedNote}, cfbOutFailed, false
}

// cfbOutcomeOf classifies a cached answer, which is only ever classified or not found
func cfbOutcomeOf(info *model.ClassyFireInfo) cfbOutcome {
	if info != nil && info.Error == "" {
		return cfbOutClassified
	}
	return cfbOutNotFound
}

// Each sidecar call is a child span under the classyfire span
var cfbHTTPClient = &http.Client{
	Transport: telemetry.NewHTTPTransport(cfbSidecarTransport(), "ClassyFire"),
}

// cfbSidecarTransport is the default transport with a short connect timeout
func cfbSidecarTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = (&net.Dialer{Timeout: cfbConnectTimeout, KeepAlive: 30 * time.Second}).DialContext
	return t
}

// cfbClassifyBatch sends one batch of SMILES to the sidecar, a var so tests can mock it
var cfbClassifyBatch = func(ctx context.Context, smiles []string) ([]cfbSidecarResult, error) {
	body, err := json.Marshal(smiles)
	if err != nil {
		return nil, fmt.Errorf("encoding batch: %w", err)
	}
	// The context carries the classyfire span and a client disconnect cancels the call
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, classyFireURL+"/classify", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("building request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := cfbHTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("calling ClassyFire sidecar: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ClassyFire sidecar HTTP %d", resp.StatusCode)
	}

	var results []cfbSidecarResult
	if err := json.NewDecoder(resp.Body).Decode(&results); err != nil {
		return nil, fmt.Errorf("decoding ClassyFire sidecar response: %w", err)
	}
	if len(results) != len(smiles) {
		return nil, fmt.Errorf("ClassyFire sidecar returned %d results for %d SMILES", len(results), len(smiles))
	}
	return results, nil
}

var cfbCache sync.Map // in-memory cache of classifications, cfbCacheTTL lifetime
type cfbCacheEntry struct {
	info    *model.ClassyFireInfo
	expires time.Time
}

func cfbCacheLookup(inchikey string) (*model.ClassyFireInfo, bool) {
	if v, ok := cfbCache.Load(inchikey); ok {
		entry := v.(cfbCacheEntry)
		if time.Now().Before(entry.expires) {
			return entry.info, true
		}
		cfbCache.Delete(inchikey)
	}
	return nil, false
}

// cfbCacheSweep deletes every expired entry
func cfbCacheSweep(now time.Time) int {
	removed := 0
	cfbCache.Range(func(key, v any) bool {
		if !now.Before(v.(cfbCacheEntry).expires) {
			cfbCache.Delete(key)
			removed++
		}
		return true
	})
	return removed
}

// StartClassyFireCacheSweeper clears expired cache entries periodically
func StartClassyFireCacheSweeper(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(cfbCacheSweepInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				cfbCacheSweep(time.Now())
			}
		}
	}()
}

// cfbServiceUp = last known reachability of the sidecar, updated by a
// periodic background probe and by live request outcomes
var cfbServiceUp atomic.Bool

func init() { cfbServiceUp.Store(true) }

const (
	cfbHealthProbeInterval = 30 * time.Second
	cfbHealthProbeTimeout  = 5 * time.Second
)

// cfbHealthProbe asks the sidecar whether its workers are ready, a var so tests can mock it
var cfbHealthProbe = func() bool {
	client := &http.Client{Timeout: cfbHealthProbeTimeout}
	resp, err := client.Get(classyFireURL + "/health")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// StartClassyFireHealthCheck probes the sidecar on startup and then intermittently
func StartClassyFireHealthCheck(ctx context.Context) {
	// Export the current reachability as an observable gauge for the uptime timeline
	telemetry.RegisterClassyFireServiceGauge(func() bool { return cfbServiceUp.Load() })
	go func() {
		check := func() { cfbServiceUp.Store(cfbHealthProbe()) }
		check()
		ticker := time.NewTicker(cfbHealthProbeInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				check()
			}
		}
	}()
}

// ClassyFireStatus reports whether the ClassyFire service is currently reachable
func ClassyFireStatus(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(map[string]bool{"up": cfbServiceUp.Load()}); err != nil {
		log.Printf("Failed to encode ClassyFire status response: %v", err)
	}
}

// sleepCtx waits for d or until ctx is cancelled, whichever comes first
// It returns ctx.Err() if the context is (or becomes) done, else nil
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

const cfbMaxMatchesPerQuery = 5
const cfbCappedNote = "Only the top 5 hits of each query are classified for latency considerations"

// cfbKey is one compound to classify, cached by InChIKey and sent to the sidecar as SMILES
type cfbKey struct {
	InChIKey string
	Smiles   string
}

// Determine the compounds to be classified, deduplicated by InChIKey. Matches past the
// cap and matches without a SMILES get their note here and are never sent
func classifiableKeys(results []*model.SingleResult) []cfbKey {
	seen := make(map[string]bool)
	var keys []cfbKey
	for _, r := range results {
		for i, c := range r.Matches {
			if i >= cfbMaxMatchesPerQuery {
				c.ClassyFire = &model.ClassyFireInfo{Error: cfbCappedNote}
				continue
			}
			if c.Smiles == "" {
				c.ClassyFire = &model.ClassyFireInfo{Error: cfbNoStructureNote}
				continue
			}
			if !seen[c.InChIKey] {
				seen[c.InChIKey] = true
				keys = append(keys, cfbKey{InChIKey: c.InChIKey, Smiles: c.Smiles})
			}
		}
	}
	return keys
}

// cfbKeyChan feeds a fixed key list to streamClassyFire
func cfbKeyChan(keys []cfbKey) <-chan cfbKey {
	ch := make(chan cfbKey, len(keys))
	for _, k := range keys {
		ch <- k
	}
	close(ch)
	return ch
}

// cfbNextBatch blocks for one key, then takes whatever else is already waiting, up to cfbBatchSize.
// ok is false once the channel is closed and drained
func cfbNextBatch(keys <-chan cfbKey) (batch []cfbKey, ok bool) {
	k, ok := <-keys
	if !ok {
		return nil, false
	}
	batch = append(batch, k)
	for len(batch) < cfbBatchSize {
		select {
		case k, ok := <-keys:
			if !ok {
				return batch, true
			}
			batch = append(batch, k)
		default:
			return batch, true
		}
	}
	return batch, true
}

// Classify each compound received on keys, in batches, until the channel is closed
func streamClassyFire(ctx context.Context, keys <-chan cfbKey, onResult func(key string, info *model.ClassyFireInfo)) {
	start := time.Now()
	ctx, span := telemetry.StartSpan(ctx, "classyfire")
	var received, completed, misses, failures, batches int
	cached := 0          // answered from cfbCache, also counted in completed or misses
	unavailable := false // the sidecar failed twice, remaining compounds fail fast
	cancelled := false
	// Deferred so outcomes are still counted when the client cancels mid-request
	defer func() {
		telemetry.RecordClassyFireOutcomes(ctx, completed, misses, failures)
		span.SetAttributes(
			attribute.Int("classyfire.keys", received),
			attribute.Int("classyfire.classified", completed),
			attribute.Int("classyfire.not_found", misses),
			attribute.Int("classyfire.failed", failures),
			attribute.Int("classyfire.batches", batches),
			attribute.Bool("classyfire.unavailable", unavailable),
		)
		if unavailable {
			span.SetStatus(codes.Error, "ClassyFire sidecar unavailable")
		}
		span.End()
	}()

	count := func(outcome cfbOutcome) {
		switch outcome {
		case cfbOutClassified:
			completed++
		case cfbOutNotFound:
			misses++
		case cfbOutFailed:
			failures++
		}
	}

	for {
		batch, ok := cfbNextBatch(keys)
		if !ok {
			break
		}
		received += len(batch)
		// Keep draining after a cancel so a producer still sending never blocks
		if ctx.Err() != nil {
			if !cancelled {
				cancelled = true
				log.Printf("ClassyFire request cancelled by client; stopping after %d compounds", received-len(batch))
			}
			continue
		}

		// Cached keys are answered at once, the rest go to the sidecar
		var send []cfbKey
		for _, k := range batch {
			if info, ok := cfbCacheLookup(k.InChIKey); ok {
				cached++
				count(cfbOutcomeOf(info))
				onResult(k.InChIKey, info)
				continue
			}
			if unavailable {
				failures++
				onResult(k.InChIKey, &model.ClassyFireInfo{Error: cfbUnavailableNote})
				continue
			}
			send = append(send, k)
		}
		if len(send) == 0 {
			continue
		}

		smiles := make([]string, len(send))
		for i, k := range send {
			smiles[i] = k.Smiles
		}
		results, err := cfbClassifyWithRetry(ctx, smiles)
		batches++
		if ctx.Err() != nil {
			continue // the client went away, not a failure
		}
		if err != nil {
			unavailable = true
			cfbServiceUp.Store(false)
			log.Printf("ERROR: ClassyFire sidecar failed twice (%v); failing remaining compounds for this request", err)
			for _, k := range send {
				failures++
				onResult(k.InChIKey, &model.ClassyFireInfo{Error: cfbUnavailableNote})
			}
			continue
		}
		cfbServiceUp.Store(true)
		for i, k := range send {
			info, outcome, cacheable := cfbInterpret(results[i])
			if cacheable {
				cfbCache.Store(k.InChIKey, cfbCacheEntry{info, time.Now().Add(cfbCacheTTL)})
			}
			count(outcome)
			onResult(k.InChIKey, info)
		}
	}

	if completed+misses+failures == 0 {
		return
	}
	summary := fmt.Sprintf("%d classifications completed with ClassyFire", completed)
	if misses > 0 {
		summary += fmt.Sprintf(", %d misses", misses)
	}
	if failures > 0 {
		summary += fmt.Sprintf(", %d failures", failures)
	}
	log.Printf("%s in %s (%d from cache, %d sidecar calls)", summary, time.Since(start).Round(time.Millisecond), cached, batches)
}

// cfbClassifyWithRetry sends a batch, retrying once after cfbRetryDelay if it fails
func cfbClassifyWithRetry(ctx context.Context, smiles []string) ([]cfbSidecarResult, error) {
	results, err := cfbClassifyBatch(ctx, smiles)
	if err == nil || ctx.Err() != nil {
		return results, err
	}
	log.Printf("ClassyFire sidecar call failed (%v); retrying once", err)
	if sleepCtx(ctx, cfbRetryDelay) != nil {
		return nil, ctx.Err()
	}
	return cfbClassifyBatch(ctx, smiles)
}

// The non-streaming ClassyFire call (plain JSON and CSV responses)
// ctx cancels the work if the client disconnects
func enrichWithClassyFire(ctx context.Context, results []*model.SingleResult) {
	keys := classifiableKeys(results)
	if len(keys) == 0 {
		return
	}

	// Stream results into map and wait until completed before returning result
	cfMap := make(map[string]*model.ClassyFireInfo, len(keys))
	streamClassyFire(ctx, cfbKeyChan(keys), func(key string, info *model.ClassyFireInfo) {
		cfMap[key] = info
	})

	for _, r := range results {
		for _, c := range r.Matches {
			if c.ClassyFire != nil {
				continue // already capped or without a structure, set by classifiableKeys
			}
			if info, ok := cfMap[c.InChIKey]; ok {
				c.ClassyFire = info
			}
		}
	}
}
