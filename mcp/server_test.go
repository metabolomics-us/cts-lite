package mcp_test

import (
	"context"
	"ctslite/api"
	"ctslite/mcp"
	"ctslite/model"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	mcpclient "github.com/mark3labs/mcp-go/client"
	mcpgo "github.com/mark3labs/mcp-go/mcp"
)

// newTestHandler builds an MCP handler backed by the in-memory test database
func newTestHandler(t *testing.T) http.Handler {
	t.Helper()
	index, err := model.LoadCSVToPrivateMemory("../dataset/test_datasets/unittest_data.csv")
	if err != nil {
		t.Fatalf("failed to load test database: %v", err)
	}
	t.Cleanup(func() { _ = index.DB().Close() })
	return mcp.NewHandler(index, mcp.Options{
		Version:   "test",
		RateLimit: mcp.RateLimitOptions{Rate: 1000, Burst: 1000},
	})
}

// rpc posts a raw JSON-RPC payload to the handler and returns the decoded
// response body. Handles both plain JSON and SSE framed responses.
func rpc(t *testing.T, h http.Handler, payload string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	res := w.Result()
	body, _ := io.ReadAll(res.Body)
	text := string(body)
	if strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		// Take the last data: line, which carries the response
		var last string
		for _, line := range strings.Split(text, "\n") {
			if v, ok := strings.CutPrefix(line, "data:"); ok {
				last = strings.TrimSpace(v)
			}
		}
		text = last
	}
	var decoded map[string]any
	if text != "" {
		if err := json.Unmarshal([]byte(text), &decoded); err != nil {
			t.Fatalf("failed to decode RPC response %q: %v", text, err)
		}
	}
	return res.StatusCode, decoded
}

const initializePayload = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{` +
	`"protocolVersion":"2025-03-26","capabilities":{},` +
	`"clientInfo":{"name":"cts-lite-mcp-test","version":"0.0.1"}}}`

func mustRPC(t *testing.T, h http.Handler, payload string) map[string]any {
	t.Helper()
	status, res := rpc(t, h, payload)
	if status != http.StatusOK {
		t.Fatalf("expected 200 from RPC, got %d", status)
	}
	if res == nil {
		t.Fatalf("expected a response to %s", payload)
	}
	return res
}

// callTool invokes a tool and returns its first text content block
func callTool(t *testing.T, h http.Handler, name string, arguments map[string]any) (string, bool) {
	t.Helper()
	args, _ := json.Marshal(arguments)
	payload := `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"` + name + `","arguments":` + string(args) + `}}`
	res := mustRPC(t, h, payload)
	result, ok := res["result"].(map[string]any)
	if !ok {
		t.Fatalf("tools/call returned no result: %v", res)
	}
	isError, _ := result["isError"].(bool)
	content, ok := result["content"].([]any)
	if !ok || len(content) == 0 {
		t.Fatalf("tools/call returned no content: %v", result)
	}
	first, ok := content[0].(map[string]any)
	if !ok {
		t.Fatalf("tools/call content is not an object: %v", content[0])
	}
	text, _ := first["text"].(string)
	return text, isError
}

func TestToolsListReturnsExactlyThePlannedTools(t *testing.T) {
	h := newTestHandler(t)
	mustRPC(t, h, initializePayload)
	res := mustRPC(t, h, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	result := res["result"].(map[string]any)
	tools, ok := result["tools"].([]any)
	if !ok {
		t.Fatalf("tools/list returned no tools: %v", res)
	}
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.(map[string]any)["name"].(string))
	}
	slices.Sort(names)
	want := []string{"convert", "convert_batch", "cts_health", "cts_service_info"}
	if !slices.Equal(names, want) {
		t.Errorf("tools = %v, want exactly %v", names, want)
	}
}

// restMatch runs the equivalent REST /match call and returns its raw JSON body
func restMatch(t *testing.T, index *model.PubChemIndex, query string, params string) []byte {
	t.Helper()
	var body io.Reader = strings.NewReader(`{"queries":` + queryJSON(query) + `}`)
	req := httptest.NewRequest(http.MethodPost, "/match"+params, body)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	api.Match(index, w, req)
	res := w.Result()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("REST /match returned %d", res.StatusCode)
	}
	raw, _ := io.ReadAll(res.Body)
	return raw
}

func queryJSON(q string) string {
	b, _ := json.Marshal(q)
	return string(b)
}

func testIndex(t *testing.T) *model.PubChemIndex {
	t.Helper()
	index, err := model.LoadCSVToPrivateMemory("../dataset/test_datasets/unittest_data.csv")
	if err != nil {
		t.Fatalf("failed to load test database: %v", err)
	}
	t.Cleanup(func() { _ = index.DB().Close() })
	return index
}

// decodeResults parses a REST JSON body into SingleResults for comparison
func decodeResults(t *testing.T, raw []byte) []map[string]any {
	t.Helper()
	var results []map[string]any
	if err := json.Unmarshal(raw, &results); err != nil {
		t.Fatalf("failed to parse results %q: %v", raw, err)
	}
	return results
}

func TestConvertMatchesTheEquivalentRestCall(t *testing.T) {
	index := testIndex(t)
	h := newTestHandler(t)
	mustRPC(t, h, initializePayload)

	for _, tc := range []struct {
		name   string
		args   map[string]any
		params string
	}{
		{"name query", map[string]any{"identifier": "Water"}, ""},
		{"pubchem id", map[string]any{"identifier": "1"}, ""},
		{"explicit PubChem CID", map[string]any{"identifier": "1", "query_type": "pubchem_cid"}, "?query_type=pubchem_id"},
		{"inchikey", map[string]any{"identifier": "MYFAKEINCHIKEY-ISRIGHTHER-E"}, ""},
		{"no match", map[string]any{"identifier": "not_a_real_compound_xyzzy"}, ""},
		{"all hits", map[string]any{"identifier": "oxidane", "top_hit_only": false}, "?top_hit_only=false"},
		{"to filter", map[string]any{"identifier": "Water", "to": []string{"inchi", "formula"}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, isError := callTool(t, h, "convert", tc.args)
			if isError {
				t.Fatalf("convert returned an error: %s", text)
			}
			var got []map[string]any
			if err := json.Unmarshal([]byte(text), &got); err != nil {
				t.Fatalf("convert output is not JSON: %v", err)
			}

			// The equivalent REST call, with MCP-only parameters removed since
			// REST has no such parameters
			restArgs := mapsClone(tc.args)
			delete(restArgs, "to")
			identifier, _ := restArgs["identifier"].(string)
			delete(restArgs, "identifier")
			want := decodeResults(t, restMatch(t, index, identifier, tc.params))

			// Match quality must be carried: the REST fields are present
			if len(got) > 0 {
				for _, field := range []string{"query", "query_type", "found_match", "match_level"} {
					if _, ok := got[0][field]; !ok {
						t.Errorf("convert result missing match-quality field %q", field)
					}
				}
			}

			if _, hasTo := tc.args["to"]; hasTo {
				// Filtered output keeps result-level fields and only the selected
				// compound fields
				if len(got) != len(want) {
					t.Fatalf("got %d results, want %d", len(got), len(want))
				}
				matches, _ := got[0]["matches"].([]any)
				if len(matches) == 0 {
					t.Fatal("filtered result has no matches to inspect")
				}
				match, _ := matches[0].(map[string]any)
				allowed := []string{"identifier", "compound_name", "inchi", "inchikey", "smiles", "molecular_formula", "cas_ids", "hmdb_ids"}
				for field := range match {
					if !slices.Contains(allowed, field) {
						t.Errorf("filtered match carries unexpected field %q", field)
					}
				}
				if _, present := match["smiles"]; present {
					t.Error("filtered match should not carry smiles when not requested")
				}
				if _, present := match["inchi"]; !present {
					t.Error("filtered match should carry inchi when requested")
				}
				return
			}

			if diff := cmp.Diff(want, got); diff != "" {
				t.Errorf("convert result differs from REST (-want +got):\n%s", diff)
			}
		})
	}
}

func mapsClone(m map[string]any) map[string]any {
	return maps.Clone(m)
}

func TestConvertBatchMatchesTheEquivalentRestCall(t *testing.T) {
	index := testIndex(t)
	h := newTestHandler(t)
	mustRPC(t, h, initializePayload)

	args := map[string]any{"identifiers": []string{"Water", "1", "MYFAKEINCHIKEY-ISRIGHTHER-E", "not_a_real_compound_xyzzy"}}
	text, isError := callTool(t, h, "convert_batch", args)
	if isError {
		t.Fatalf("convert_batch returned an error: %s", text)
	}
	var got []map[string]any
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("convert_batch output is not JSON: %v", err)
	}

	listJSON, _ := json.Marshal(args["identifiers"])
	req := httptest.NewRequest(http.MethodPost, "/match", strings.NewReader(`{"queries":`+string(listJSON)+`}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	api.Match(index, w, req)
	if w.Result().StatusCode != http.StatusOK {
		t.Fatalf("REST /match returned %d", w.Result().StatusCode)
	}
	raw, _ := io.ReadAll(w.Result().Body)
	want := decodeResults(t, raw)

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("convert_batch result differs from REST (-want +got):\n%s", diff)
	}
}

func TestConvertBatchWithExplicitPubChemCID(t *testing.T) {
	h := newTestHandler(t)
	mustRPC(t, h, initializePayload)

	text, isError := callTool(t, h, "convert_batch", map[string]any{
		"identifiers": []string{"1", "2"},
		"query_type":  "pubchem_cid",
		"to":          []string{"formula"},
	})
	if isError {
		t.Fatalf("convert_batch returned an error: %s", text)
	}

	results := decodeResults(t, []byte(text))
	if len(results) != 2 {
		t.Fatalf("expected two results, got %d", len(results))
	}
	for i, wantFormula := range []string{"H2O", "CH4"} {
		result := results[i]
		matches, _ := result["matches"].([]any)
		if result["found_match"] != true || len(matches) != 1 {
			t.Fatalf("result %d did not match exactly one compound: %v", i, result)
		}
		match, _ := matches[0].(map[string]any)
		if got := match["molecular_formula"]; got != wantFormula {
			t.Errorf("result %d formula = %v, want %s", i, got, wantFormula)
		}
	}
}

func TestConvertBatchEnforcesTheIdentifierLimit(t *testing.T) {
	h := newTestHandler(t)
	mustRPC(t, h, initializePayload)
	identifiers := make([]string, mcp.MaxBatchIdentifiers+1)
	for i := range identifiers {
		identifiers[i] = "Water"
	}
	_, isError := callTool(t, h, "convert_batch", map[string]any{"identifiers": identifiers})
	if !isError {
		t.Error("convert_batch should reject more than the max identifiers")
	}
}

func TestServiceInfoDescribesTheServer(t *testing.T) {
	h := newTestHandler(t)
	mustRPC(t, h, initializePayload)
	text, isError := callTool(t, h, "cts_service_info", map[string]any{})
	if isError {
		t.Fatalf("cts_service_info returned an error: %s", text)
	}
	var info map[string]any
	if err := json.Unmarshal([]byte(text), &info); err != nil {
		t.Fatalf("cts_service_info output is not JSON: %v", err)
	}
	for _, field := range []string{"name", "version", "description", "dataset", "identifier_types", "endpoint", "docs_url"} {
		if _, ok := info[field]; !ok {
			t.Errorf("cts_service_info missing field %q", field)
		}
	}
	if info["version"] != "test" {
		t.Errorf("service_info version = %v, want test", info["version"])
	}
	types, ok := info["identifier_types"].([]any)
	if !ok || len(types) == 0 {
		t.Errorf("service_info identifier_types missing: %v", info["identifier_types"])
	}
}

func TestHealthReportsServerDatasetAndClassyFire(t *testing.T) {
	h := newTestHandler(t)
	mustRPC(t, h, initializePayload)
	text, isError := callTool(t, h, "cts_health", map[string]any{})
	if isError {
		t.Fatalf("health returned an error: %s", text)
	}
	var health map[string]any
	if err := json.Unmarshal([]byte(text), &health); err != nil {
		t.Fatalf("health output is not JSON: %v", err)
	}
	if health["server"] != "up" {
		t.Errorf("health.server = %v, want up", health["server"])
	}
	if health["database"] != "up" {
		t.Errorf("health.database = %v, want up", health["database"])
	}
	if _, ok := health["classyfire"]; !ok {
		t.Error("health missing classyfire status")
	}
}

func TestRateLimitRejectsWith429(t *testing.T) {
	index, err := model.LoadCSVToPrivateMemory("../dataset/test_datasets/unittest_data.csv")
	if err != nil {
		t.Fatalf("failed to load test database: %v", err)
	}
	t.Cleanup(func() { _ = index.DB().Close() })
	h := mcp.NewHandler(index, mcp.Options{Version: "test", RateLimit: mcp.RateLimitOptions{Rate: 1, Burst: 2}})

	// Drain the bucket
	for range 4 {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(initializePayload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.RemoteAddr = "203.0.113.7:1234"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Result().StatusCode == http.StatusTooManyRequests {
			break
		}
	}

	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(initializePayload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.RemoteAddr = "203.0.113.7:1234"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Result().StatusCode != http.StatusTooManyRequests {
		t.Errorf("expected 429 once the bucket is drained, got %d", w.Result().StatusCode)
	}

	// A different client is not affected
	req2 := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(initializePayload))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Accept", "application/json, text/event-stream")
	req2.RemoteAddr = "203.0.113.8:1234"
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, req2)
	if w2.Result().StatusCode == http.StatusTooManyRequests {
		t.Error("rate limit leaked across client IPs")
	}
}

func TestDocsPageDescribesTheMcpServer(t *testing.T) {
	raw, err := os.ReadFile("../web/pages/docs.html")
	if err != nil {
		t.Fatalf("failed to read docs page: %v", err)
	}
	docs := string(raw)
	for _, want := range []string{
		"/mcp", "Streamable HTTP", "convert_batch", "cts_service_info",
		`id="mcp-server"`, `href="#mcp-server"`,
	} {
		if !strings.Contains(docs, want) {
			t.Errorf("docs page missing %q", want)
		}
	}
}

// TestRealMcpClientConnectsAndCallsTools proves a stock MCP SDK client can
// initialize, list and call tools over the handler with no special handling
func TestRealMcpClientConnectsAndCallsTools(t *testing.T) {
	h := newTestHandler(t)
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)

	client, err := mcpclient.NewStreamableHttpClient(ts.URL)
	if err != nil {
		t.Fatalf("failed to create MCP client: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	ctx := context.Background()
	initResult, err := client.Initialize(ctx, mcpgo.InitializeRequest{
		Params: mcpgo.InitializeParams{
			ProtocolVersion: mcpgo.LATEST_PROTOCOL_VERSION,
			ClientInfo:      mcpgo.Implementation{Name: "cts-lite-e2e-test", Version: "0.0.1"},
			Capabilities:    mcpgo.ClientCapabilities{},
		},
	})
	if err != nil {
		t.Fatalf("initialize failed: %v", err)
	}
	if initResult.ServerInfo.Name != "cts-lite" {
		t.Errorf("serverInfo.name = %q, want cts-lite", initResult.ServerInfo.Name)
	}

	toolsResult, err := client.ListTools(ctx, mcpgo.ListToolsRequest{})
	if err != nil {
		t.Fatalf("tools/list failed: %v", err)
	}
	names := make([]string, 0, len(toolsResult.Tools))
	for _, tool := range toolsResult.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	if want := []string{"convert", "convert_batch", "cts_health", "cts_service_info"}; !slices.Equal(names, want) {
		t.Errorf("client sees tools %v, want %v", names, want)
	}

	callResult, err := client.CallTool(ctx, mcpgo.CallToolRequest{
		Params: mcpgo.CallToolParams{
			Name:      "convert",
			Arguments: map[string]any{"identifier": "Water"},
		},
	})
	if err != nil {
		t.Fatalf("tools/call failed: %v", err)
	}
	if callResult.IsError {
		t.Fatalf("convert returned an error: %v", callResult.Content)
	}
	text, ok := callResult.Content[0].(mcpgo.TextContent)
	if !ok || !strings.Contains(text.Text, `"found_match":true`) || !strings.Contains(text.Text, `"match_level":"Exact Name"`) {
		t.Errorf("convert result missing a found match: %v", callResult.Content)
	}
}

// TestToolsSatisfyWcmcConformGates pins the limits the wcmc-mcp conformance
// suite enforces on every tool, so a description edit cannot silently break
// portal registration
func TestToolsSatisfyWcmcConformGates(t *testing.T) {
	h := newTestHandler(t)

	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	var resp struct {
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				InputSchema struct {
					Properties map[string]any `json:"properties"`
				} `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("tools/list response unparseable: %v", err)
	}

	namePattern := regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+)*$`)
	for _, tool := range resp.Result.Tools {
		if !namePattern.MatchString(tool.Name) {
			t.Errorf("%q is not snake_case", tool.Name)
		}
		if tool.Description == "" {
			t.Errorf("%q has no description", tool.Name)
		}
		if len(tool.Description) > 300 {
			t.Errorf("%q description is %d chars, max 300", tool.Name, len(tool.Description))
		}
		if n := len(tool.InputSchema.Properties); n > 8 {
			t.Errorf("%q has %d top-level parameters, max 8", tool.Name, n)
		}
	}
}
