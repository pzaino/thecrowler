package crawler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	rules "github.com/pzaino/thecrowler/v2/pkg/ruleset"
)

func newWorkerIsolationContext(t *testing.T, baseURL string, sourceID uint64) *ProcessContext {
	t.Helper()
	status := &Status{}
	status.SetIdentity(0, sourceID, baseURL)
	status.SetStartTime(time.Now())
	status.PipelineRunning.Store(1)
	status.PipelineStage.Store(PipelineStageRunning)
	return &ProcessContext{
		config: cfg.Config{Crawler: cfg.Crawler{
			Interval:             "0",
			BrowsingMode:         optBrowsingRecu,
			ResetCookiesPolicy:   "never",
			PreventDuplicateURLs: false,
		}},
		source:       &cdb.Source{ID: sourceID, URL: baseURL, Restricted: 1},
		Status:       status,
		srcCfg:       map[string]interface{}{},
		re:           &rules.RuleEngine{},
		visitedLinks: map[string]bool{},
		crawlCtx:     context.Background(),
	}
}

func newWorkerFixtureServer(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<html><body><a href="%s/next">next</a></body></html>`, "http://"+r.Host)
	}))
	t.Cleanup(server.Close)
	return server
}

func workerJobs(base string, paths ...string) chan LinkItem {
	jobs := make(chan LinkItem, len(paths))
	for _, path := range paths {
		target := base + path
		jobs <- LinkItem{PageURL: base + "/", Link: target, ResolvedLink: target}
	}
	close(jobs)
	return jobs
}

func TestWorkerCollectionsCompleteIndependently(t *testing.T) {
	oldProcessJob := processJobForWorker
	t.Cleanup(func() { processJobForWorker = oldProcessJob })

	t.Run("collection A completes while B has pending jobs", func(t *testing.T) {
		server := newWorkerFixtureServer(t)
		ctxA := newWorkerIsolationContext(t, server.URL, 101)
		ctxB := newWorkerIsolationContext(t, server.URL, 102)

		enteredB := make(chan struct{})
		releaseB := make(chan struct{})
		var once sync.Once
		var mu sync.Mutex
		processed := map[uint64][]string{}
		processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
			resp, err := http.Get(target) //nolint:gosec // local httptest fixture
			if err != nil {
				return err
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			sourceID := ctx.Status.Snapshot().SourceID
			mu.Lock()
			processed[sourceID] = append(processed[sourceID], target)
			mu.Unlock()
			if sourceID == 102 && len(target) > 0 && target == server.URL+"/b1" {
				once.Do(func() { close(enteredB) })
				<-releaseB
			}
			return nil
		}

		bDone := make(chan error, 1)
		go func() {
			bDone <- worker(ctxB, 1, workerJobs(server.URL, "/b1", "/b2", "/b3"))
		}()
		select {
		case <-enteredB:
		case <-time.After(2 * time.Second):
			t.Fatal("collection B did not start its first job")
		}

		if err := worker(ctxA, 1, workerJobs(server.URL, "/a1", "/a2")); err != nil {
			t.Fatalf("collection A worker: %v", err)
		}
		ctxA.Status.PipelineRunning.Store(2)
		ctxA.Status.PipelineStage.Store(PipelineStageCompleted)
		ctxA.Status.SetEndTime(time.Now())
		ctxA.Status.Finalized.Store(true)

		if got := ctxA.Status.TotalPages.Load(); got != 2 {
			t.Fatalf("collection A pages = %d, want 2", got)
		}
		if got := ctxB.Status.TotalPages.Load(); got != 0 {
			t.Fatalf("collection B pages advanced while blocked: %d", got)
		}
		close(releaseB)
		select {
		case err := <-bDone:
			if err != nil {
				t.Fatalf("collection B worker terminated unexpectedly: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("collection B did not finish after A completed")
		}
		if got := ctxB.Status.TotalPages.Load(); got != 3 {
			t.Fatalf("collection B pages = %d, want 3", got)
		}
		if got := ctxB.Status.TotalErrors.Load(); got != 0 {
			t.Fatalf("collection B errors = %d, want 0", got)
		}
		if got := ctxA.Status.TotalPages.Load(); got != 2 {
			t.Fatalf("collection A pages changed after B completion: %d", got)
		}
		mu.Lock()
		bProcessed := append([]string(nil), processed[102]...)
		mu.Unlock()
		if len(bProcessed) != 3 {
			t.Fatalf("collection B processed %v, want all 3 eligible links", bProcessed)
		}
	})

	t.Run("collection A fails while B continues", func(t *testing.T) {
		server := newWorkerFixtureServer(t)
		ctxA := newWorkerIsolationContext(t, server.URL, 201)
		ctxB := newWorkerIsolationContext(t, server.URL, 202)

		enteredB := make(chan struct{})
		releaseB := make(chan struct{})
		var once sync.Once
		var mu sync.Mutex
		processed := map[uint64][]string{}
		processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
			sourceID := ctx.Status.Snapshot().SourceID
			mu.Lock()
			processed[sourceID] = append(processed[sourceID], target)
			mu.Unlock()
			if sourceID == 201 {
				return errors.New("collection A failure")
			}
			if target == server.URL+"/b1" {
				once.Do(func() { close(enteredB) })
				<-releaseB
			}
			return nil
		}

		bDone := make(chan error, 1)
		go func() {
			bDone <- worker(ctxB, 1, workerJobs(server.URL, "/b1", "/b2", "/b3"))
		}()
		select {
		case <-enteredB:
		case <-time.After(2 * time.Second):
			t.Fatal("collection B did not start its first job")
		}

		if err := worker(ctxA, 1, workerJobs(server.URL, "/a1", "/a2")); err != nil {
			t.Fatalf("collection A worker returned terminal error: %v", err)
		}
		if got := ctxA.Status.TotalErrors.Load(); got != 2 {
			t.Fatalf("collection A errors = %d, want 2", got)
		}
		ctxA.Status.PipelineRunning.Store(3)
		ctxA.Status.PipelineStage.Store(PipelineStageFailed)
		ctxA.Status.SetLastError("collection A failed")
		ctxA.abortCrawl("collection A failed")

		close(releaseB)
		select {
		case err := <-bDone:
			if err != nil {
				t.Fatalf("collection B worker terminated because A failed: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("collection B did not finish after A failed")
		}
		if got := ctxB.Status.TotalPages.Load(); got != 3 {
			t.Fatalf("collection B pages = %d, want 3", got)
		}
		if got := ctxB.Status.TotalErrors.Load(); got != 0 {
			t.Fatalf("collection B errors = %d, want 0", got)
		}
		if got := ctxB.Status.PipelineRunning.Load(); got != 1 {
			t.Fatalf("collection B pipeline state = %d, want still active", got)
		}
		mu.Lock()
		bProcessed := append([]string(nil), processed[202]...)
		mu.Unlock()
		if len(bProcessed) != 3 {
			t.Fatalf("collection B processed %v, want all 3 eligible links", bProcessed)
		}
	})
}

func TestWorkerAbortIsReturnedNotSilentlySuccessful(t *testing.T) {
	oldProcessJob := processJobForWorker
	t.Cleanup(func() { processJobForWorker = oldProcessJob })

	for _, tc := range []struct {
		name   string
		abort  func(*ProcessContext)
		status int32
	}{
		{
			name: "attempt-owned terminal status",
			abort: func(ctx *ProcessContext) {
				ctx.Status.PipelineRunning.Store(3)
				ctx.Status.SetLastError("critical collection failure")
			},
			status: 3,
		},
		{
			name: "attempt context cancellation",
			abort: func(ctx *ProcessContext) {
				ctx.abortCrawl("timeout")
			},
			status: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := newWorkerFixtureServer(t)
			ctx := newWorkerIsolationContext(t, server.URL, 301)
			if tc.name == "attempt context cancellation" {
				crawlCtx, cancel := context.WithCancel(context.Background())
				ctx.crawlCtx = crawlCtx
				ctx.crawlCancel = cancel
			}
			var mu sync.Mutex
			processed := 0
			processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
				mu.Lock()
				processed++
				mu.Unlock()
				return nil
			}
			ctx.Status.PipelineRunning.Store(tc.status)
			tc.abort(ctx)

			err := worker(ctx, 1, workerJobs(server.URL, "/p1", "/p2"))
			if err == nil || !errors.Is(err, errCrawlAborted) {
				t.Fatalf("worker error = %v, want errCrawlAborted", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if processed != 0 {
				t.Fatalf("worker processed %d links after attempt abort, want 0", processed)
			}
			if ctx.Status.TotalPages.Load() != 0 {
				t.Fatalf("aborted worker counted pages: %d", ctx.Status.TotalPages.Load())
			}
		})
	}
}

func TestWorkerStopsOnSharedTerminalStatusWithoutSilentSuccess(t *testing.T) {
	oldProcessJob := processJobForWorker
	t.Cleanup(func() { processJobForWorker = oldProcessJob })

	server := newWorkerFixtureServer(t)
	shared := &Status{}
	shared.SetIdentity(0, 401, server.URL)
	shared.PipelineRunning.Store(1)
	ctx := &ProcessContext{
		config: cfg.Config{Crawler: cfg.Crawler{
			Interval: "0", BrowsingMode: optBrowsingRecu, ResetCookiesPolicy: "never",
		}},
		source:       &cdb.Source{ID: 401, URL: server.URL, Restricted: 1},
		Status:       shared,
		srcCfg:       map[string]interface{}{},
		re:           &rules.RuleEngine{},
		visitedLinks: map[string]bool{},
		crawlCtx:     context.Background(),
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
		if target == server.URL+"/p1" {
			once.Do(func() { close(entered) })
			<-release
		}
		return nil
	}
	done := make(chan error, 1)
	go func() { done <- worker(ctx, 1, workerJobs(server.URL, "/p1", "/p2")) }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not start first job")
	}
	// Simulate the legacy collision: another collection overwrites the shared
	// status as completed while this worker still has unread jobs.
	shared.PipelineRunning.Store(2)
	close(release)
	select {
	case err := <-done:
		if err == nil || !errors.Is(err, errCrawlAborted) {
			t.Fatalf("worker error = %v, want errCrawlAborted instead of silent success", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not finish")
	}
	if got := shared.TotalPages.Load(); got != 1 {
		t.Fatalf("worker pages = %d, want 1 processed link before abort", got)
	}
}

func TestWorkerPreservesMaxLinksLimitWithoutErrors(t *testing.T) {
	oldProcessJob := processJobForWorker
	t.Cleanup(func() { processJobForWorker = oldProcessJob })

	server := newWorkerFixtureServer(t)
	ctx := newWorkerIsolationContext(t, server.URL, 501)
	ctx.config.Crawler.MaxLinks = 1
	var mu sync.Mutex
	processed := 0
	processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
		mu.Lock()
		processed++
		mu.Unlock()
		return nil
	}

	if err := worker(ctx, 1, workerJobs(server.URL, "/p1", "/p2", "/p3")); err != nil {
		t.Fatalf("max_links worker error = %v, want intentional nil stop", err)
	}
	mu.Lock()
	gotProcessed := processed
	mu.Unlock()
	if gotProcessed != 1 {
		t.Fatalf("processed = %d, want 1 due max_links", gotProcessed)
	}
	if got := ctx.Status.TotalPages.Load(); got != 1 {
		t.Fatalf("TotalPages = %d, want 1", got)
	}
	if got := ctx.Status.TotalErrors.Load(); got != 0 {
		t.Fatalf("TotalErrors = %d, want 0 for intentional limit", got)
	}
}
