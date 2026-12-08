package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestHealthzUniformShape pins the uniform WCMC MCP healthz shape consumed by
// wcmc-mcp conform and the portal status page
func TestHealthzUniformShape(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	w := httptest.NewRecorder()

	Healthz(mockIndex, "test-version")(w, req)

	if w.Result().StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Result().StatusCode)
	}
	if ct := w.Result().Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}

	var body struct {
		Status  string `json:"status"`
		Version string `json:"version"`
		Checks  []struct {
			Name      string  `json:"name"`
			Status    string  `json:"status"`
			LatencyMS float64 `json:"latency_ms"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("healthz body is not valid JSON: %v", err)
	}

	if body.Version != "test-version" {
		t.Errorf("version = %q, want test-version", body.Version)
	}
	switch body.Status {
	case "ok", "degraded", "down":
	default:
		t.Errorf("status = %q, want ok, degraded or down", body.Status)
	}

	seen := map[string]bool{}
	for _, check := range body.Checks {
		seen[check.Name] = true
		switch check.Status {
		case "ok", "degraded", "down":
		default:
			t.Errorf("check %q status = %q, want ok, degraded or down", check.Name, check.Status)
		}
		if check.LatencyMS < 0 {
			t.Errorf("check %q latency_ms = %f, want >= 0", check.Name, check.LatencyMS)
		}
	}
	for _, name := range []string{"database", "classyfire"} {
		if !seen[name] {
			t.Errorf("checks missing %q (got %v)", name, body.Checks)
		}
	}
}
