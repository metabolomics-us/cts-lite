// Package mcp exposes CTS-Lite's chemical translation over the Model Context
// Protocol (MCP). The tools are thin, faithful wrappers over the same
// api.Match code path the REST /match endpoint uses, so an MCP result is
// always identical to the equivalent REST call, match quality fields included
// (match_level distinguishes local, first-block and PubChem Live hits).
//
// The endpoint is public and unauthenticated like the REST API, so requests
// are rate limited per client IP and logged.
package mcp

import (
	"bytes"
	"context"
	"ctslite/api"
	"ctslite/model"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	mcpgo "github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"
)

// MaxBatchIdentifiers is the most identifiers a single convert_batch call may
// carry. The REST endpoint allows far more per request, but MCP clients
// iterate a list through a model, so a smaller page keeps calls responsive
const MaxBatchIdentifiers = 1_000

// Options configures the MCP endpoint
type Options struct {
	// Version is reported by cts_service_info and the MCP initialize handshake
	Version string
	// RateLimit controls the per-client-IP token bucket
	RateLimit RateLimitOptions
}

// RateLimitOptions is a per-IP token bucket: Rate tokens are added per
// second, up to Burst. Rate <= 0 disables limiting
type RateLimitOptions struct {
	Rate  float64
	Burst int
}

// DefaultRateLimit is the production posture: a burst of 20 calls, refilling
// at 2 calls per second per client IP
var DefaultRateLimit = RateLimitOptions{Rate: 2, Burst: 20}

// identifierTypes are the identifier and structure types the dataset matches,
// as accepted by the query_type parameter
var identifierTypes = []string{"name", "pubchem_cid", "inchikey", "inchi", "smiles", "formula", "cas", "hmdb", "chebi"}

// toFields maps each convert target type to the compound field carrying it
var toFields = map[string]string{
	"pubchem_cid": "identifier",
	"name":        "compound_name",
	"inchi":       "inchi",
	"inchikey":    "inchikey",
	"smiles":      "smiles",
	"formula":     "molecular_formula",
	"cas":         "cas_ids",
	"hmdb":        "hmdb_ids",
	"chebi":       "chebi_ids",
}

// NewHandler returns the HTTP handler for the /mcp endpoint: CORS, per-IP
// rate limiting, request logging, and a stateless Streamable HTTP MCP server
func NewHandler(index *model.PubChemIndex, opts Options) http.Handler {
	if opts.RateLimit.Rate <= 0 && opts.RateLimit.Burst <= 0 {
		opts.RateLimit = DefaultRateLimit
	}

	srv := mcpserver.NewMCPServer(
		"cts-lite",
		opts.Version,
		mcpserver.WithToolCapabilities(false),
		mcpserver.WithInstructions("CTS-Lite translates chemical identifiers (names, InChI, InChIKey, SMILES, formulas, PubChem CIDs, HMDB IDs, ChEBI IDs, CAS IDs) against a local PubChem-derived database. Use convert for a single identifier and convert_batch for a list. Results carry match_level, which distinguishes exact local matches from first-block and PubChem Live fallback hits."),
	)

	tools := &tools{index: index, opts: opts}
	srv.AddTool(convertTool(), tools.convert)
	srv.AddTool(convertBatchTool(), tools.convertBatch)
	srv.AddTool(serviceInfoTool(), tools.serviceInfo)
	srv.AddTool(healthTool(), tools.health)

	streamable := mcpserver.NewStreamableHTTPServer(srv, mcpserver.WithStateLess(true))

	handler := http.Handler(streamable)
	handler = logRequests(handler)
	handler = newRateLimiter(opts.RateLimit).middleware(handler)
	return corsMiddleware(handler)
}

// corsMiddleware mirrors the REST API's CORS posture and additionally exposes
// the MCP session header so browser clients can read it
func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers",
			"Accept, Content-Type, Mcp-Session-Id, MCP-Protocol-Version, Last-Event-ID, X-CTSL-Client")
		w.Header().Set("Access-Control-Expose-Headers", "Mcp-Session-Id, MCP-Protocol-Version")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// logRequests logs one line per request: client, JSON-RPC method, status and
// duration. The JSON-RPC method is sniffed from a bounded prefix of the body
func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}

		rpcMethod := ""
		if r.Method == http.MethodPost && r.Body != nil {
			const sniffLimit = 1 << 16 // 64 KB is far more than any single message header
			prefix := make([]byte, sniffLimit)
			n, err := io.ReadFull(r.Body, prefix)
			prefix = prefix[:max(n, 0)]
			if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
				rpcMethod = "<unreadable>"
			} else {
				rpcMethod = sniffRPCMethod(prefix)
			}
			r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(prefix), r.Body))
		}

		next.ServeHTTP(rec, r)
		log.Printf("mcp: client=%s method=%s rpc=%s status=%d duration=%s",
			clientIP(r), r.Method, rpcMethod, rec.status, time.Since(start).Round(time.Millisecond))
	})
}

// sniffRPCMethod pulls the "method" value out of a JSON-RPC payload without a
// full decode, handling both a single object and an array of messages
func sniffRPCMethod(body []byte) string {
	text := string(body)
	_, rest, _ := strings.Cut(text, `"method"`)
	if rest == "" {
		return ""
	}
	_, rest, _ = strings.Cut(rest, ":")
	rest = strings.TrimSpace(rest)
	if !strings.HasPrefix(rest, `"`) {
		return ""
	}
	end := strings.Index(rest[1:], `"`)
	if end < 0 {
		return ""
	}
	return rest[1 : 1+end]
}

// statusRecorder tracks the response status for logging
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// clientIP resolves the client address, honoring the first X-Forwarded-For
// entry when the service sits behind a proxy
func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if first, _, ok := strings.Cut(xff, ","); ok && strings.TrimSpace(first) != "" {
			return strings.TrimSpace(first)
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// rateLimiter is a per-IP token bucket. Buckets idle longer than sweepAfter
// are dropped so the map cannot grow without bound
type rateLimiter struct {
	mu         sync.Mutex
	buckets    map[string]*bucket
	rate       float64
	burst      int
	sweepAfter time.Duration
	lastSweep  time.Time
}

type bucket struct {
	tokens  float64
	updated time.Time
}

func newRateLimiter(opts RateLimitOptions) *rateLimiter {
	return &rateLimiter{
		buckets:    map[string]*bucket{},
		rate:       opts.Rate,
		burst:      opts.Burst,
		sweepAfter: 10 * time.Minute,
		lastSweep:  time.Now(),
	}
}

func (l *rateLimiter) allow(ip string, now time.Time) bool {
	if l.rate <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	if now.Sub(l.lastSweep) > l.sweepAfter {
		for key, b := range l.buckets {
			if now.Sub(b.updated) > l.sweepAfter {
				delete(l.buckets, key)
			}
		}
		l.lastSweep = now
	}

	b, ok := l.buckets[ip]
	if !ok {
		b = &bucket{tokens: float64(l.burst), updated: now}
		l.buckets[ip] = b
	}
	b.tokens = min(b.tokens+now.Sub(b.updated).Seconds()*l.rate, float64(l.burst))
	b.updated = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

func (l *rateLimiter) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !l.allow(clientIP(r), time.Now()) {
			w.Header().Set("Retry-After", "1")
			http.Error(w, "Too many MCP requests, slow down", http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// tools holds the shared state for every tool handler
type tools struct {
	index *model.PubChemIndex
	opts  Options
}

// matchOpts are the optional parameters shared by convert and convert_batch,
// mapping one-to-one onto the REST /match query parameters
type matchOpts struct {
	queryType         string
	topHitOnly        bool
	firstBlockMatches bool
	classyfire        bool
}

func (t *tools) parseMatchOpts(args map[string]any) (matchOpts, error) {
	opts := matchOpts{topHitOnly: true, firstBlockMatches: true}
	if v := args["query_type"]; v != nil {
		s, ok := v.(string)
		if !ok {
			return opts, fmt.Errorf("query_type must be a string")
		}
		opts.queryType = s
	}
	if opts.queryType != "" && opts.queryType != "auto" && !slices.Contains(identifierTypes, opts.queryType) {
		return opts, fmt.Errorf("query_type must be one of auto, %s", strings.Join(identifierTypes, ", "))
	}
	for name, target := range map[string]*bool{"top_hit_only": &opts.topHitOnly, "first_block_matches": &opts.firstBlockMatches, "classyfire": &opts.classyfire} {
		if v := args[name]; v != nil {
			b, ok := v.(bool)
			if !ok {
				return opts, fmt.Errorf("%s must be a boolean", name)
			}
			*target = b
		}
	}
	return opts, nil
}

// runMatch calls the same api.Match entry point the REST endpoint uses, so
// results are identical to the equivalent /match call. queries is either a
// string (REST line-splitting applies) or a []string (never split)
func (t *tools) runMatch(ctx context.Context, queries any, opts matchOpts) ([]byte, error) {
	body, err := json.Marshal(map[string]any{"queries": queries})
	if err != nil {
		return nil, err
	}

	params := make([]string, 0, 4)
	if !opts.topHitOnly {
		params = append(params, "top_hit_only=false")
	}
	if !opts.firstBlockMatches {
		params = append(params, "first_block_matches=false")
	}
	if opts.classyfire {
		params = append(params, "classyfire=true")
	}
	if opts.queryType != "" && opts.queryType != "auto" {
		queryType := opts.queryType
		// The MCP schema uses pubchem_cid, while /match accepts pubchem_id.
		if queryType == "pubchem_cid" {
			queryType = "pubchem_id"
		}
		params = append(params, "query_type="+queryType)
	}
	url := "/match"
	if len(params) > 0 {
		url += "?" + strings.Join(params, "&")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	rec := httptest.NewRecorder()
	api.Match(t.index, rec, req)
	res := rec.Result()
	if res.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(rec.Body.String())
		if msg == "" {
			msg = res.Status
		}
		return nil, fmt.Errorf("match failed (HTTP %d): %s", res.StatusCode, msg)
	}
	return rec.Body.Bytes(), nil
}

// toFilter keeps result-level fields and only the requested compound fields
func toFilter(raw []byte, to []string) ([]byte, error) {
	if len(to) == 0 {
		return raw, nil
	}
	keep := make(map[string]bool, len(to))
	for _, target := range to {
		field, ok := toFields[target]
		if !ok {
			return nil, fmt.Errorf("unknown to target %q, expected one of %s", target, strings.Join(sortedTargets(), ", "))
		}
		keep[field] = true
	}

	var results []map[string]any
	if err := json.Unmarshal(raw, &results); err != nil {
		return nil, err
	}
	for _, result := range results {
		matches, ok := result["matches"].([]any)
		if !ok {
			continue
		}
		filtered := make([]any, 0, len(matches))
		for _, m := range matches {
			match, ok := m.(map[string]any)
			if !ok {
				filtered = append(filtered, m)
				continue
			}
			slim := make(map[string]any, len(keep))
			for field := range keep {
				if v, present := match[field]; present {
					slim[field] = v
				}
			}
			filtered = append(filtered, slim)
		}
		result["matches"] = filtered
	}
	return json.Marshal(results)
}

func sortedTargets() []string {
	out := make([]string, 0, len(toFields))
	for target := range toFields {
		out = append(out, target)
	}
	sort.Strings(out)
	return out
}

// matchQualityNote documents the match-quality fields every convert result
// carries, appended to both convert tool descriptions. Tool descriptions are
// capped at 300 characters by the wcmc-mcp conformance suite, so this stays
// tight on purpose
const matchQualityNote = " Results carry match quality: match_level tells exact local matches, first-block matches and PubChem Live fallback hits apart."

// convertToolOptions are the options shared by convert and convert_batch
func convertToolOptions() []mcpgo.ToolOption {
	return []mcpgo.ToolOption{
		mcpgo.WithString("query_type",
			mcpgo.Description("Force one query type instead of auto-detection"),
			mcpgo.Enum(append([]string{"auto"}, identifierTypes...)...),
		),
		mcpgo.WithArray("to",
			mcpgo.Description("Only return these target types per match; omit to get every field"),
			mcpgo.WithStringEnumItems(sortedTargets()),
		),
		mcpgo.WithBoolean("top_hit_only",
			mcpgo.Description("Return only the highest-scoring match per query"), mcpgo.DefaultBool(true)),
		mcpgo.WithBoolean("first_block_matches",
			mcpgo.Description("Allow InChIKey first-block (skeleton) matches"), mcpgo.DefaultBool(true)),
		mcpgo.WithBoolean("classyfire",
			mcpgo.Description("Attach ClassyFire chemical classification to matches"), mcpgo.DefaultBool(false)),
	}
}

func convertTool() mcpgo.Tool {
	opts := append(convertToolOptions(),
		mcpgo.WithDescription("Translate one chemical identifier (name, InChI, InChIKey, SMILES, formula, PubChem CID, HMDB ID, ChEBI ID or CAS ID) to its other identifiers and properties."+matchQualityNote),
		mcpgo.WithString("identifier",
			mcpgo.Description("The identifier to translate: a compound name, InChI, InChIKey, SMILES, molecular formula, PubChem CID, HMDB ID, ChEBI ID or CAS ID"),
			mcpgo.Required(),
		),
	)
	return mcpgo.NewTool("convert", opts...)
}

func convertBatchTool() mcpgo.Tool {
	opts := append(convertToolOptions(),
		mcpgo.WithDescription("Translate many chemical identifiers in one call, with the same semantics as convert. One result per identifier, in order."+matchQualityNote),
		mcpgo.WithArray("identifiers",
			mcpgo.Description(fmt.Sprintf("The identifiers to translate, each element one identifier (up to %d per call)", MaxBatchIdentifiers)),
			mcpgo.Required(),
			mcpgo.MinItems(1),
			mcpgo.MaxItems(MaxBatchIdentifiers),
		),
	)
	return mcpgo.NewTool("convert_batch", opts...)
}

func serviceInfoTool() mcpgo.Tool {
	// Tool names are prefixed cts_ because the MCP portal (wcmc-mcp
	// manifest.yaml) enforces one global tool namespace across servers and
	// "service_info"/"health" are too generic to own (denoise holds
	// service_info; flasheic prefixes its status tool the same way).
	return mcpgo.NewTool("cts_service_info",
		mcpgo.WithDescription("Describe this MCP server: dataset provenance, supported identifier types, version and documentation"),
	)
}

func healthTool() mcpgo.Tool {
	return mcpgo.NewTool("cts_health",
		mcpgo.WithDescription("Report server, dataset and ClassyFire backend health"),
	)
}

// convert handles the convert tool
func (t *tools) convert(ctx context.Context, request mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
	identifier, err := request.RequireString("identifier")
	if err != nil {
		return mcpgo.NewToolResultError(err.Error()), nil
	}
	if strings.TrimSpace(identifier) == "" {
		return mcpgo.NewToolResultError("identifier must not be empty"), nil
	}

	raw, err := t.runConvert(ctx, []any{identifier}, request.GetArguments())
	if err != nil {
		return mcpgo.NewToolResultError(err.Error()), nil
	}
	return mcpgo.NewToolResultText(string(raw)), nil
}

// convertBatch handles the convert_batch tool
func (t *tools) convertBatch(ctx context.Context, request mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
	list, ok := request.GetArguments()["identifiers"].([]any)
	if !ok {
		return mcpgo.NewToolResultError("identifiers must be an array of strings"), nil
	}
	if len(list) == 0 {
		return mcpgo.NewToolResultError("identifiers must not be empty"), nil
	}
	if len(list) > MaxBatchIdentifiers {
		return mcpgo.NewToolResultError(fmt.Sprintf("identifiers holds %d entries, limit is %d", len(list), MaxBatchIdentifiers)), nil
	}
	identifiers := make([]string, 0, len(list))
	for i, v := range list {
		s, ok := v.(string)
		if !ok {
			return mcpgo.NewToolResultError(fmt.Sprintf("identifiers[%d] is not a string", i)), nil
		}
		if strings.TrimSpace(s) == "" {
			return mcpgo.NewToolResultError(fmt.Sprintf("identifiers[%d] is empty", i)), nil
		}
		identifiers = append(identifiers, s)
	}

	raw, err := t.runConvert(ctx, identifiers, request.GetArguments())
	if err != nil {
		return mcpgo.NewToolResultError(err.Error()), nil
	}
	return mcpgo.NewToolResultText(string(raw)), nil
}

// runConvert parses the shared options and the to filter, runs the match and
// applies the filter
func (t *tools) runConvert(ctx context.Context, queries any, args map[string]any) ([]byte, error) {
	opts, err := t.parseMatchOpts(args)
	if err != nil {
		return nil, err
	}

	var to []string
	if v := args["to"]; v != nil {
		list, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("to must be an array of strings")
		}
		for _, item := range list {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("to entries must be strings")
			}
			to = append(to, s)
		}
	}

	raw, err := t.runMatch(ctx, queries, opts)
	if err != nil {
		return nil, err
	}
	filtered, err := toFilter(raw, to)
	if err != nil {
		return nil, err
	}
	return filtered, nil
}

// serviceInfo describes the server, its dataset and its documentation
func (t *tools) serviceInfo(_ context.Context, _ mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
	info := map[string]any{
		"name":        "cts-lite",
		"version":     t.opts.Version,
		"description": "CTS-Lite is a lightweight Chemical Translation Service from the UC Davis Fiehn Lab. It translates compound names, InChIs, InChIKeys, SMILES, molecular formulas, PubChem CIDs, HMDB IDs, ChEBI IDs and CAS IDs against a local PubChem-derived database, with an optional ClassyFire chemical classification and a live PubChem fallback for compounds the local database misses.",
		"dataset": map[string]any{
			"source":   "PubChem (curated subset)",
			"engine":   "local SQLite, no per-query network dependency except the optional live PubChem fallback",
			"taxonomy": "ClassyFire (optional, via the classyfire parameter)",
			"fallback": "live PubChem lookup for local misses; match_level marks these results with a PubChem Live prefix",
		},
		"identifier_types": identifierTypes,
		"match_levels":     []string{"Exact ...", "Name Variant", "First Block", "PubChem Live: ..."},
		"tools":            []string{"convert", "convert_batch", "cts_service_info", "cts_health"},
		"endpoint":         "https://cts-lite.metabolomics.us/mcp",
		"docs_url":         "https://cts-lite.metabolomics.us/docs#mcp-server",
		"rest_api":         "https://cts-lite.metabolomics.us/docs#rest-api",
	}
	raw, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return mcpgo.NewToolResultError(err.Error()), nil
	}
	return mcpgo.NewToolResultText(string(raw)), nil
}

// health reports server, database and ClassyFire backend status
func (t *tools) health(ctx context.Context, _ mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
	health := map[string]any{"server": "up"}

	if err := t.index.DB().PingContext(ctx); err != nil {
		health["database"] = "down"
	} else {
		health["database"] = "up"
	}

	// The ClassyFire status endpoint answers with {"up": bool}
	rec := httptest.NewRecorder()
	api.ClassyFireStatus(rec, httptest.NewRequest(http.MethodGet, "/classyfire/status", nil))
	var cf struct {
		Up bool `json:"up"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &cf); err != nil || rec.Code != http.StatusOK {
		health["classyfire"] = "unknown"
	} else if cf.Up {
		health["classyfire"] = "up"
	} else {
		health["classyfire"] = "down"
	}

	raw, err := json.MarshalIndent(health, "", "  ")
	if err != nil {
		return mcpgo.NewToolResultError(err.Error()), nil
	}
	return mcpgo.NewToolResultText(string(raw)), nil
}
