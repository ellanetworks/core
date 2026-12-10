// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

func TestRouteEndpoint(t *testing.T) {
	tests := []struct {
		path    string
		pattern string
		want    string
	}{
		{"/api/v1/subscribers/001010000000001", "GET /api/v1/subscribers/{imsi}", "/api/v1/subscribers"},
		{"/api/v1/status", "GET /api/v1/status", "/api/v1/status"},
		{"/api/v1/pprof/heap", "GET /api/v1/pprof/{profile}", "/api/v1/pprof"},
		{"/api/v1/no-such-resource", "/", unmatchedAPIEndpoint},
		{"/api/v1/status", "", unmatchedAPIEndpoint},
		{"/assets/index.js", "/", "/assets/index.js"},
	}

	for _, tt := range tests {
		if got := routeEndpoint(tt.path, tt.pattern); got != tt.want {
			t.Errorf("routeEndpoint(%q, %q) = %q, want %q", tt.path, tt.pattern, got, tt.want)
		}
	}
}

func TestMetricMethod(t *testing.T) {
	for _, m := range []string{"GET", "HEAD", "POST", "PUT", "DELETE", "CONNECT", "OPTIONS", "TRACE", "PATCH"} {
		if got := metricMethod(m); got != m {
			t.Errorf("metricMethod(%q) = %q, want %q", m, got, m)
		}
	}

	for _, m := range []string{"M1", "PROPFIND", "get", ""} {
		if got := metricMethod(m); got != "_OTHER" {
			t.Errorf("metricMethod(%q) = %q, want _OTHER", m, got)
		}
	}
}

func TestMetricsMiddlewareKeepsLabelsBounded(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/metricstest/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})

	handler := MetricsMiddleware(SecurityHeadersMiddleware(false, MaxBodySizeMiddleware(mux)))

	for i := range 30 {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, fmt.Sprintf("/api/v1/metricsprobe%d", i), nil)
		handler.ServeHTTP(httptest.NewRecorder(), req)
	}

	for i := range 5 {
		req := httptest.NewRequestWithContext(t.Context(), fmt.Sprintf("M%d", i), "/api/v1/metricstest/1", nil)
		handler.ServeHTTP(httptest.NewRecorder(), req)
	}

	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/metricstest/42", nil))

	endpoints := map[string]bool{}
	methods := map[string]bool{}

	for _, m := range collectCounter(t, APIRequestsTotal) {
		for _, l := range m.GetLabel() {
			switch l.GetName() {
			case "endpoint":
				endpoints[l.GetValue()] = true
			case "method":
				methods[l.GetValue()] = true
			}
		}
	}

	for e := range endpoints {
		if strings.HasPrefix(e, "/api/v1/metricsprobe") {
			t.Errorf("unmatched path leaked into endpoint label: %q", e)
		}
	}

	for m := range methods {
		if len(m) == 2 && strings.HasPrefix(m, "M") {
			t.Errorf("unknown method leaked into method label: %q", m)
		}
	}

	if !endpoints[unmatchedAPIEndpoint] {
		t.Errorf("endpoint %q not recorded", unmatchedAPIEndpoint)
	}

	if !endpoints["/api/v1/metricstest"] {
		t.Errorf("endpoint %q not recorded", "/api/v1/metricstest")
	}

	if !methods["_OTHER"] {
		t.Error("method _OTHER not recorded")
	}
}

func collectCounter(t *testing.T, c prometheus.Collector) []*dto.Metric {
	t.Helper()

	ch := make(chan prometheus.Metric, 1024)
	c.Collect(ch)
	close(ch)

	var out []*dto.Metric

	for m := range ch {
		var pb dto.Metric
		if err := m.Write(&pb); err != nil {
			t.Fatalf("write metric: %v", err)
		}

		out = append(out, &pb)
	}

	return out
}
