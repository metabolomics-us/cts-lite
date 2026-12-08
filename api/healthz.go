package api

import (
	"encoding/json"
	"log"
	"net/http"
	"time"

	"ctslite/model"
)

// Health states of the uniform healthz shape, matching the WCMC MCP contract
// (ok | degraded | down)
const (
	healthOK       = "ok"
	healthDegraded = "degraded"
	healthDown     = "down"
)

// healthCheck is one dependency row of the uniform healthz shape
type healthCheck struct {
	Name      string  `json:"name"`
	Status    string  `json:"status"`
	LatencyMS float64 `json:"latency_ms"`
}

// Healthz reports service health in the uniform WCMC MCP healthz shape that
// the wcmc-mcp conform suite and the portal status page consume:
//
//	{"status": "ok|degraded|down", "version": "...", "checks": [{name, status, latency_ms}]}
//
// The database is the core dependency: down means down. ClassyFire is an
// optional enhancement: unreachable means degraded, never down.
func Healthz(index *model.PubChemIndex, version string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		checks := make([]healthCheck, 0, 2)

		start := time.Now()
		dbOK := index.DB().PingContext(r.Context()) == nil
		checks = append(checks, healthCheck{
			Name:      "database",
			Status:    healthStatus(dbOK),
			LatencyMS: elapsedMS(start),
		})

		start = time.Now()
		// The classyfire flag is maintained by the background service probe,
		// so this read is local and near-instant
		cfbUp := cfbServiceUp.Load()
		checks = append(checks, healthCheck{
			Name:      "classyfire",
			Status:    healthStatus(cfbUp),
			LatencyMS: elapsedMS(start),
		})

		status := healthOK
		if !dbOK {
			status = healthDown
		} else if !cfbUp {
			status = healthDegraded
		}

		if err := json.NewEncoder(w).Encode(map[string]any{
			"status":  status,
			"version": version,
			"checks":  checks,
		}); err != nil {
			log.Printf("Failed to encode healthz response: %v", err)
		}
	}
}

func healthStatus(up bool) string {
	if up {
		return healthOK
	}
	return healthDown
}

func elapsedMS(start time.Time) float64 {
	return float64(time.Since(start).Microseconds()) / 1000.0
}
