package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	crowler "github.com/pzaino/thecrowler/v2/pkg/crawler"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
)

func configureTestPrometheus(t *testing.T, engine string) func() []string {
	t.Helper()
	t.Setenv("MICROSERVICE_NAME", engine)
	var mu sync.Mutex
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	host, portText, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	oldConfig := config
	t.Cleanup(func() { config = oldConfig; server.Close() })
	configMutex.Lock()
	config.Prometheus.Enabled = true
	config.Prometheus.Host = host
	config.Prometheus.Port = port
	configMutex.Unlock()
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), requests...)
	}
}

func gaugeHasLabels(vec *prometheus.GaugeVec, labels prometheus.Labels) bool {
	ch := make(chan prometheus.Metric, 32)
	vec.Collect(ch)
	close(ch)
	for metric := range ch {
		var out dto.Metric
		if err := metric.Write(&out); err != nil {
			continue
		}
		if len(out.Label) != len(labels) {
			continue
		}
		matched := true
		for _, pair := range out.Label {
			if labels[pair.GetName()] != pair.GetValue() {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func TestMetricsLifecycleDeletesReleasedAndPreservesActiveReusedLabels(t *testing.T) {
	_ = configureTestPrometheus(t, "engine-metrics-test")
	registry := newPipelineStatusRegistry(8)
	old := acquireTestStatus(t, registry, 501, "https://reused.example/")
	oldStatus := old.Status()
	oldStatus.PipelineRunning.Store(1)
	updateMetricsForRegistry(registry, oldStatus, oldStatus.Snapshot())
	labels := prometheus.Labels{
		"engine":      "engine-metrics-test",
		"pipeline_id": strconv.FormatUint(old.PipelineID(), 10),
		"source":      "https://reused.example/",
	}
	if !gaugeHasLabels(gaugeTotalPages, labels) {
		t.Fatal("active attempt metrics were not recorded")
	}
	if !registry.Release(old) {
		t.Fatal("old release failed")
	}
	// Reuse the same numerical pipeline ID and source URL before delayed cleanup.
	reused := acquireTestStatus(t, registry, 502, "https://reused.example/")
	if reused.PipelineID() != old.PipelineID() {
		t.Fatalf("pipeline ID not reused: old=%d new=%d", old.PipelineID(), reused.PipelineID())
	}
	retireAttemptMetrics(registry, oldStatus.Snapshot())
	// No delete request occurred while the newer attempt still owns the labels.
	if !gaugeHasLabels(gaugeTotalPages, labels) {
		t.Fatal("delayed cleanup removed newer active attempt series with reused labels")
	}
	reused.Status().PipelineRunning.Store(2)
	if !registry.Release(reused) {
		t.Fatal("reused release failed")
	}
	retireAttemptMetrics(registry, reused.Status().Snapshot())
	if gaugeHasLabels(gaugeTotalPages, labels) {
		t.Fatal("released metrics were not removed from the local registry")
	}
}

func TestMetricsPushGroupingUsesEngineIDAndLocalDeletion(t *testing.T) {
	getRequests := configureTestPrometheus(t, "engine-group-test")
	registry := newPipelineStatusRegistry(8)
	attempt := acquireTestStatus(t, registry, 601, "https://grouped.example/")
	status := attempt.Status()
	status.PipelineRunning.Store(1)
	updateMetricsForRegistry(registry, status, status.Snapshot())
	foundGrouped := false
	for _, req := range getRequests() {
		if strings.HasPrefix(req, "PUT /metrics/job/crowler_engine/engine_id/engine-group-test") ||
			strings.HasPrefix(req, "POST /metrics/job/crowler_engine/engine_id/engine-group-test") {
			foundGrouped = true
			break
		}
	}
	if !foundGrouped {
		t.Fatalf("Pushgateway grouping by engine_id missing: %v", getRequests())
	}
	status.PipelineRunning.Store(2)
	if !registry.Release(attempt) {
		t.Fatal("release failed")
	}
	pipelineMetricsMu.Lock()
	deleteLocalStatusMetrics(status.Snapshot())
	pipelineMetricsMu.Unlock()
	labels := prometheus.Labels{
		"engine":      "engine-group-test",
		"pipeline_id": strconv.FormatUint(attempt.PipelineID(), 10),
		"source":      "https://grouped.example/",
	}
	if gaugeHasLabels(gaugeTotalPages, labels) {
		t.Fatal("local gauge series remained after deletion")
	}
}

func TestHasActiveMetricLabelsOnlyMatchesExactSource(t *testing.T) {
	registry := newPipelineStatusRegistry(8)
	attempt := acquireTestStatus(t, registry, 701, "https://exact.example/")
	if !registry.hasActiveMetricLabels(attempt.PipelineID(), "https://exact.example/") {
		t.Fatal("active exact labels not detected")
	}
	if registry.hasActiveMetricLabels(attempt.PipelineID(), "https://other.example/") {
		t.Fatal("different source matched active labels")
	}
	// Snapshot identity is tied to the active status object.
	snapshot := attempt.Status().Snapshot()
	if snapshot.PipelineID != attempt.PipelineID() || snapshot.Source != "https://exact.example/" {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	var _ = crowler.StatusSnapshot{}
	var _ = cdb.Source{}
	registry.Release(attempt)
}
