package crawler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	"github.com/pzaino/thecrowler/v2/pkg/ruleset"
	vdi "github.com/pzaino/thecrowler/v2/pkg/vdi"
)

func newMaxLinksTestContext(sourceID uint64, sourceURL string, maxLinks, maxDepth int) *ProcessContext {
	status := &Status{}
	status.SetIdentity(0, sourceID, sourceURL)
	status.PipelineRunning.Store(1)
	status.PipelineStage.Store(PipelineStageRunning)
	return &ProcessContext{
		config: cfg.Config{Crawler: cfg.Crawler{
			Interval:           "0",
			BrowsingMode:       optBrowsingRecu,
			ResetCookiesPolicy: "never",
			MaxLinks:           maxLinks,
			MaxDepth:           maxDepth,
		}},
		source:       &cdb.Source{ID: sourceID, URL: sourceURL, Restricted: 1},
		Status:       status,
		srcCfg:       map[string]interface{}{"crawling_config": map[string]interface{}{}},
		re:           &ruleset.RuleEngine{},
		visitedLinks: map[string]bool{},
		crawlCtx:     context.Background(),
	}
}

func newMaxLinksSQLiteContext(t *testing.T, sourceURL string, maxLinks, maxDepth int) (*ProcessContext, cdb.Handler, uint64) {
	t.Helper()
	handler := openB2RSQLiteHandler(t)
	sourceID := seedFencedRefreshSource(t, handler, fmt.Sprintf("max-links-%d", time.Now().UnixNano()), sourceURL, "max links fixture")
	if _, err := handler.Exec(`UPDATE Sources SET restricted = 1 WHERE source_id = ?`, sourceID); err != nil {
		t.Fatalf("set source restricted: %v", err)
	}
	ctx := newMaxLinksTestContext(sourceID, sourceURL, maxLinks, maxDepth)
	ctx.db = &handler
	return ctx, handler, sourceID
}

func indexMaxLinksPage(t *testing.T, ctx *ProcessContext, pageURL string, links []LinkItem) {
	t.Helper()
	if ctx == nil || ctx.db == nil || *ctx.db == nil {
		t.Fatalf("indexMaxLinksPage(%s): database handler is nil", pageURL)
	}
	handler := *ctx.db
	tx, err := handler.BeginTx(ctx.crawlContext(), nil)
	if err != nil {
		t.Fatalf("begin index transaction: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	var indexID uint64
	if err := tx.QueryRow(`
		INSERT INTO SearchIndex (page_url, title, summary, detected_lang, detected_type, last_updated_at)
		VALUES (?, ?, ?, '', '', CURRENT_TIMESTAMP)
		ON CONFLICT (page_url) DO UPDATE SET
			title = excluded.title,
			summary = excluded.summary,
			last_updated_at = CURRENT_TIMESTAMP
		RETURNING index_id`,
		pageURL, "fixture "+pageURL, "fixture summary").Scan(&indexID); err != nil {
		t.Fatalf("upsert SearchIndex(%s): %v", pageURL, err)
	}
	if _, err := tx.Exec(`INSERT INTO SourceSearchIndex (source_id, index_id) VALUES (?, ?)
		ON CONFLICT (source_id, index_id) DO NOTHING`, ctx.source.ID, indexID); err != nil {
		t.Fatalf("link SourceSearchIndex: %v", err)
	}
	rawLinks := make([]string, 0, len(links))
	for _, link := range links {
		rawLinks = append(rawLinks, link.Link)
	}
	details, err := json.Marshal(map[string]interface{}{"links": rawLinks})
	if err != nil {
		t.Fatalf("marshal fixture details: %v", err)
	}
	hash := sha256.Sum256([]byte(pageURL))
	var objectID int64
	if err := tx.QueryRow(`
		INSERT INTO WebObjects (object_hash, object_content, object_html, details)
		VALUES (?, ?, ?, ?)
		RETURNING object_id`,
		hex.EncodeToString(hash[:]), "fixture body "+pageURL,
		"<html><body>fixture "+pageURL+"</body></html>", string(details)).Scan(&objectID); err != nil {
		t.Fatalf("insert WebObjects(%s): %v", pageURL, err)
	}
	if _, err := tx.Exec(`INSERT INTO WebObjectsIndex (index_id, object_id) VALUES (?, ?)
		ON CONFLICT (index_id, object_id) DO NOTHING`, indexID, objectID); err != nil {
		t.Fatalf("link WebObjectsIndex: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit fixture index: %v", err)
	}
}

func appendMaxLinksNewLinks(ctx *ProcessContext, links ...LinkItem) {
	ctx.linksMutex.Lock()
	ctx.newLinks = append(ctx.newLinks, links...)
	ctx.linksMutex.Unlock()
}

func maxLinksLinkItem(pageURL, raw, resolved string) LinkItem {
	return LinkItem{PageURL: pageURL, Link: raw, ResolvedLink: resolved}
}

func countMaxLinksSourcePages(t *testing.T, handler cdb.Handler, sourceID uint64) int {
	t.Helper()
	var count int
	if err := handler.QueryRow(`SELECT COUNT(*) FROM SourceSearchIndex WHERE source_id = ?`, sourceID).Scan(&count); err != nil {
		t.Fatalf("count source pages: %v", err)
	}
	return count
}

func countMaxLinksIndexedURL(t *testing.T, handler cdb.Handler, pageURL string) int {
	t.Helper()
	var count int
	if err := handler.QueryRow(`SELECT COUNT(*) FROM SearchIndex WHERE page_url = ?`, pageURL).Scan(&count); err != nil {
		t.Fatalf("count indexed url %s: %v", pageURL, err)
	}
	return count
}

func storedMaxLinksPageLinks(t *testing.T, handler cdb.Handler, pageURL string) string {
	t.Helper()
	var details string
	if err := handler.QueryRow(`
		SELECT wo.details
		FROM WebObjects wo
		JOIN WebObjectsIndex wi ON wi.object_id = wo.object_id
		JOIN SearchIndex si ON si.index_id = wi.index_id
		WHERE si.page_url = ?`, pageURL).Scan(&details); err != nil {
		t.Fatalf("read stored details for %s: %v", pageURL, err)
	}
	return details
}

func TestMaxLinksRepeatedNavigationMenusReachBudget(t *testing.T) {
	oldProcessJob := processJobForWorker
	t.Cleanup(func() { processJobForWorker = oldProcessJob })

	const sourceURL = "https://menu.example.test/"
	ctx, handler, sourceID := newMaxLinksSQLiteContext(t, sourceURL, 40, 2)

	initialLinks := make([]LinkItem, 0, 5)
	for i := 1; i <= 5; i++ {
		dest := sourceURL + "l1/" + strconv.Itoa(i)
		initialLinks = append(initialLinks, maxLinksLinkItem(sourceURL, "/l1/"+strconv.Itoa(i), dest))
	}
	indexMaxLinksPage(t, ctx, sourceURL, initialLinks)
	ctx.Status.TotalPages.Store(1)
	ctx.markVisitedLink(sourceURL)

	// The same navigation menu (40 already-visited first-level/home links)
	// appears before every page's unique second-level links.
	menuLinks := make([]LinkItem, 0, 40)
	for i := 0; i < 40; i++ {
		visitedIndex := i % len(initialLinks)
		menuLinks = append(menuLinks, initialLinks[visitedIndex])
	}

	processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
		links := make([]LinkItem, 0, 52)
		rel := strings.TrimPrefix(target, sourceURL)
		if strings.HasPrefix(rel, "l1/") && !strings.Contains(strings.TrimPrefix(rel, "l1/"), "/") {
			links = append(links, menuLinks...)
			for i := 1; i <= 12; i++ {
				dest := target + "/l2/" + strconv.Itoa(i)
				links = append(links, maxLinksLinkItem(target, dest, dest))
			}
			appendMaxLinksNewLinks(ctx, links...)
		}
		indexMaxLinksPage(t, ctx, target, links)
		return nil
	}

	if err := ctx.crawlWebFrontier(initialLinks, 1); err != nil {
		t.Fatalf("crawlWebFrontier error: %v", err)
	}
	if got := ctx.Status.TotalPages.Load(); got != 40 {
		t.Fatalf("TotalPages = %d, want 40; crawl stopped prematurely or overshot", got)
	}
	if got := countMaxLinksSourcePages(t, handler, sourceID); got != 40 {
		t.Fatalf("SourceSearchIndex pages = %d, want 40", got)
	}
	diag := ctx.buildMaxLinksCompletionDiagnostics()
	if diag.MaxLinks != 40 || diag.SuccessfulPages != 40 || !diag.MaxLinksReached ||
		!diag.TruncatedByMaxLinks || diag.EligibleUnattemptedDestinations != 26 ||
		diag.StopReason != crawlStopReasonMaxLinksTruncated {
		t.Fatalf("completion diagnostics = %+v, want 40 pages with 26 eligible omitted destinations", diag)
	}
	if got := ctx.pageReservationCount(); got != 0 {
		t.Fatalf("page reservations leaked: %d", got)
	}
}

func TestMaxLinksFilteredCandidatesDoNotConsumeBudget(t *testing.T) {
	oldProcessJob := processJobForWorker
	t.Cleanup(func() { processJobForWorker = oldProcessJob })

	const sourceURL = "https://site.example.test/"
	ctx, handler, sourceID := newMaxLinksSQLiteContext(t, sourceURL, 5, 2)
	ctx.config.Crawler.CheckForRobots = true
	policy := testRobotsPolicy(t, "User-agent: *\nDisallow: /robots\n")
	policy.origin = "https://site.example.test"
	ctx.setRobotsPolicy(policy)
	ctx.compiledUURLs = map[string]*regexp.Regexp{"unwanted": regexp.MustCompile(`/unwanted`)}
	ctx.userURLPatterns = []string{"!^https://site\\.example\\.test/private", "^https://site\\.example\\.test/"}
	ctx.markVisitedLink(sourceURL + "visited")

	p1 := sourceURL + "first"
	initialLinks := []LinkItem{maxLinksLinkItem(sourceURL, "/first", p1)}
	indexMaxLinksPage(t, ctx, sourceURL, initialLinks)
	ctx.Status.TotalPages.Store(1)
	ctx.markVisitedLink(sourceURL)

	filteredAndEligible := []LinkItem{
		maxLinksLinkItem(p1, "https://external.example.test/x", "https://external.example.test/x"),
		maxLinksLinkItem(p1, "/unwanted", sourceURL+"unwanted"),
		maxLinksLinkItem(p1, "/private/page", sourceURL+"private/page"),
		maxLinksLinkItem(p1, "/robots/file", sourceURL+"robots/file"),
		maxLinksLinkItem(p1, "/visited", sourceURL+"visited"),
		maxLinksLinkItem(p1, sourceURL+"visited", sourceURL+"visited"),
		maxLinksLinkItem(p1, sourceURL, sourceURL),
		maxLinksLinkItem(p1, "/good/1", sourceURL+"good/1"),
		maxLinksLinkItem(p1, sourceURL+"good/1", sourceURL+"good/1"),
		maxLinksLinkItem(p1, "/good/2", sourceURL+"good/2"),
		maxLinksLinkItem(p1, "/good/3", sourceURL+"good/3"),
		maxLinksLinkItem(p1, "/good/4", sourceURL+"good/4"),
	}
	processed := map[string]int{}
	processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
		processed[target]++
		if target == p1 {
			appendMaxLinksNewLinks(ctx, filteredAndEligible...)
			indexMaxLinksPage(t, ctx, target, filteredAndEligible)
			return nil
		}
		indexMaxLinksPage(t, ctx, target, nil)
		return nil
	}

	if err := ctx.crawlWebFrontier(initialLinks, 1); err != nil {
		t.Fatalf("crawlWebFrontier error: %v", err)
	}
	if got := ctx.Status.TotalPages.Load(); got != 5 {
		t.Fatalf("TotalPages = %d, want 5", got)
	}
	for _, target := range []string{p1, sourceURL + "good/1", sourceURL + "good/2", sourceURL + "good/3"} {
		if processed[target] != 1 {
			t.Fatalf("eligible target %s processed %d times, want 1: %#v", target, processed[target], processed)
		}
	}
	if processed[sourceURL+"good/4"] != 0 {
		t.Fatalf("budget-exhausted target good/4 was processed: %#v", processed)
	}
	if got := countMaxLinksSourcePages(t, handler, sourceID); got != 5 {
		t.Fatalf("SourceSearchIndex pages = %d, want 5", got)
	}
	if got := ctx.Status.TotalSkipped.Load(); got != 5 {
		t.Fatalf("TotalSkipped = %d, want 5 (external/unwanted/negative/robots/source)", got)
	}
	if got := ctx.Status.TotalDuplicates.Load(); got != 3 {
		t.Fatalf("TotalDuplicates = %d, want 3 (visited relative+absolute and duplicate good/1)", got)
	}
	if got := ctx.Status.TotalErrors.Load(); got != 0 {
		t.Fatalf("TotalErrors = %d, want 0", got)
	}
	diag := ctx.buildMaxLinksCompletionDiagnostics()
	if diag.StopReason != crawlStopReasonMaxLinksTruncated || !diag.TruncatedByMaxLinks ||
		diag.EligibleUnattemptedDestinations != 1 || !diag.MaxLinksReached {
		t.Fatalf("completion diagnostics = %+v, want one omitted eligible destination", diag)
	}

	// Filtering the navigation frontier must not remove discovery evidence from
	// the page that contained the links.
	storedLinks := storedMaxLinksPageLinks(t, handler, p1)
	for _, raw := range []string{
		"https://external.example.test/x", "/unwanted", "/private/page",
		"/robots/file", "/visited", sourceURL + "good/1", "/good/4",
	} {
		if !strings.Contains(storedLinks, raw) {
			t.Fatalf("stored discovery links for %s missing raw link %q: %s", p1, raw, storedLinks)
		}
	}
}

func TestMaxLinksFailedCandidateReleasesSlotForSameDepthRefill(t *testing.T) {
	tests := []struct {
		name           string
		jobErr         error
		wantErrors     int32
		wantSkipped    int32
		wantBadVisited bool
	}{
		{name: "navigation failure", jobErr: errors.New("navigation failed"), wantErrors: 1, wantSkipped: 0, wantBadVisited: true},
		{name: "final URL refusal", jobErr: fmt.Errorf("%w: redirect escaped", errFinalURLOutOfScope), wantErrors: 0, wantSkipped: 1, wantBadVisited: false},
		{name: "robots refusal", jobErr: fmt.Errorf("%w: final document denied", errRobotsDisallowed), wantErrors: 0, wantSkipped: 1, wantBadVisited: false},
		{name: "click no navigation", jobErr: errClickNoNavigation, wantErrors: 0, wantSkipped: 1, wantBadVisited: false},
		{name: "click new window", jobErr: errClickNewWindow, wantErrors: 0, wantSkipped: 1, wantBadVisited: false},
		{name: "no page collected", jobErr: errNoPageCollected, wantErrors: 0, wantSkipped: 1, wantBadVisited: false},
	}

	oldProcessJob := processJobForWorker
	t.Cleanup(func() { processJobForWorker = oldProcessJob })

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			const sourceURL = "https://refill.example.test/"
			ctx, handler, sourceID := newMaxLinksSQLiteContext(t, sourceURL, 2, 1)
			indexMaxLinksPage(t, ctx, sourceURL, nil)
			ctx.Status.TotalPages.Store(1)
			ctx.markVisitedLink(sourceURL)

			badTarget := sourceURL + "bad"
			goodTarget := sourceURL + "good"
			initialLinks := []LinkItem{
				maxLinksLinkItem(sourceURL, "/bad", badTarget),
				maxLinksLinkItem(sourceURL, "/good", goodTarget),
			}
			enteredBad := make(chan struct{})
			releaseBad := make(chan struct{})
			var badOnce sync.Once
			processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
				if target == badTarget {
					badOnce.Do(func() { close(enteredBad) })
					<-releaseBad
					return tc.jobErr
				}
				indexMaxLinksPage(t, ctx, target, nil)
				return nil
			}

			done := make(chan error, 1)
			go func() { done <- ctx.crawlWebFrontier(initialLinks, 1) }()
			select {
			case <-enteredBad:
			case <-time.After(3 * time.Second):
				t.Fatal("bad candidate was not admitted")
			}
			if got := ctx.pageReservationCount(); got != 1 {
				t.Fatalf("reserved slots while admitted candidate was blocked = %d, want 1", got)
			}
			close(releaseBad)
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("crawlWebFrontier error: %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("crawlWebFrontier did not finish after refill")
			}

			if got := ctx.Status.TotalPages.Load(); got != 2 {
				t.Fatalf("TotalPages = %d, want 2 (initial + refill)", got)
			}
			if got := countMaxLinksSourcePages(t, handler, sourceID); got != 2 {
				t.Fatalf("SourceSearchIndex pages = %d, want 2", got)
			}
			if got := countMaxLinksIndexedURL(t, handler, goodTarget); got != 1 {
				t.Fatalf("refill page indexed %d times, want 1", got)
			}
			if got := countMaxLinksIndexedURL(t, handler, badTarget); got != 0 {
				t.Fatalf("failed page was indexed %d times, want 0", got)
			}
			if got := ctx.Status.TotalErrors.Load(); got != tc.wantErrors {
				t.Fatalf("TotalErrors = %d, want %d", got, tc.wantErrors)
			}
			if got := ctx.Status.TotalSkipped.Load(); got != tc.wantSkipped {
				t.Fatalf("TotalSkipped = %d, want %d", got, tc.wantSkipped)
			}
			if got := ctx.isVisitedOrPendingLink(badTarget); got != tc.wantBadVisited {
				t.Fatalf("bad target visited/pending = %v, want %v", got, tc.wantBadVisited)
			}
			if got := ctx.pageReservationCount(); got != 0 {
				t.Fatalf("page reservations leaked: %d", got)
			}
			if deferred := ctx.takeDeferredLinks(); len(deferred) != 0 {
				t.Fatalf("unexpected deferred links: %#v", deferred)
			}
		})
	}
}

func TestMaxLinksConcurrentAdmissionNeverExceedsBudget(t *testing.T) {
	tests := []struct {
		name          string
		admittedErr   error
		wantProcessed int
		wantErrors    int32
		wantDeferred  int
	}{
		{name: "admitted candidate succeeds", admittedErr: nil, wantProcessed: 1, wantErrors: 0, wantDeferred: 3},
		{name: "admitted candidate fails and waiter refills", admittedErr: errors.New("admitted navigation failed"), wantProcessed: 2, wantErrors: 1, wantDeferred: 2},
	}

	oldProcessJob := processJobForWorker
	t.Cleanup(func() { processJobForWorker = oldProcessJob })

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			const sourceURL = "https://concurrent.example.test/"
			ctx := newMaxLinksTestContext(701, sourceURL, 2, 1)
			ctx.Status.TotalPages.Store(1)
			ctx.markVisitedLink(sourceURL)

			targets := []string{sourceURL + "p1", sourceURL + "p2", sourceURL + "p3", sourceURL + "p4"}
			entered := make(chan struct{})
			release := make(chan struct{})
			var enteredOnce sync.Once
			var processedMu sync.Mutex
			processed := make([]string, 0, 4)
			processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
				processedMu.Lock()
				processed = append(processed, target)
				processedMu.Unlock()
				if target == targets[0] {
					enteredOnce.Do(func() { close(entered) })
					<-release
					return tc.admittedErr
				}
				return nil
			}

			jobs := make(chan LinkItem)
			errChan := make(chan error, 4)
			var workersWG sync.WaitGroup
			for w := 1; w <= 4; w++ {
				workersWG.Add(1)
				go func(id int) {
					defer workersWG.Done()
					if err := worker(ctx, id, jobs); err != nil {
						errChan <- err
					}
				}(w)
			}

			jobs <- maxLinksLinkItem(sourceURL, "/p1", targets[0])
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("first admitted candidate did not start")
			}
			if got := ctx.pageReservationCount(); got != 1 {
				t.Fatalf("reservations = %d, want 1 while admitted candidate is blocked", got)
			}
			for i := 1; i < len(targets); i++ {
				jobs <- maxLinksLinkItem(sourceURL, "/p"+strconv.Itoa(i+1), targets[i])
			}
			close(jobs)
			// Give the other workers a deterministic opportunity to reach the
			// budget wait: all three must have claimed their candidate before
			// the admitted candidate is resolved.
			waitForCrawlerCondition(t, 3*time.Second, func() bool {
				ctx.visitedLinksMutex.RLock()
				pending := len(ctx.pendingVisitedLinks)
				ctx.visitedLinksMutex.RUnlock()
				return pending == 4
			})
			close(release)
			workersWG.Wait()
			close(errChan)
			for err := range errChan {
				if err != nil {
					t.Fatalf("worker error: %v", err)
				}
			}

			if got := ctx.Status.TotalPages.Load(); got != 2 {
				t.Fatalf("TotalPages = %d, want 2 (initial + exactly one slot)", got)
			}
			if got := ctx.Status.TotalErrors.Load(); got != tc.wantErrors {
				t.Fatalf("TotalErrors = %d, want %d", got, tc.wantErrors)
			}
			processedMu.Lock()
			gotProcessed := append([]string(nil), processed...)
			processedMu.Unlock()
			if len(gotProcessed) != tc.wantProcessed {
				t.Fatalf("processed targets = %v, want %d", gotProcessed, tc.wantProcessed)
			}
			if got := ctx.pageReservationCount(); got != 0 {
				t.Fatalf("reservation leak: %d reserved slots remain", got)
			}
			deferred := ctx.takeDeferredLinks()
			if len(deferred) != tc.wantDeferred {
				t.Fatalf("deferred candidates = %d, want %d: %#v", len(deferred), tc.wantDeferred, deferred)
			}
			for _, item := range deferred {
				if item.Link == "" || item.ResolvedLink == "" || item.PageURL == "" {
					t.Fatalf("deferred LinkItem lost raw/resolved fields: %#v", item)
				}
				if ctx.isVisitedOrPendingLink(item.ResolvedLink) {
					t.Fatalf("deferred candidate %q remains claimed/visited", item.ResolvedLink)
				}
			}
		})
	}
}

func TestMaxLinksInitialPageAccounting(t *testing.T) {
	oldProcessJob := processJobForWorker
	t.Cleanup(func() { processJobForWorker = oldProcessJob })

	t.Run("max_links=1 stops after initial page", func(t *testing.T) {
		const sourceURL = "https://initial-one.example.test/"
		ctx := newMaxLinksTestContext(801, sourceURL, 1, 2)
		ctx.Status.TotalPages.Store(1)
		ctx.markVisitedLink(sourceURL)
		initialLinks := []LinkItem{
			maxLinksLinkItem(sourceURL, "/a", sourceURL+"a"),
			maxLinksLinkItem(sourceURL, "/b", sourceURL+"b"),
		}
		processed := 0
		processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
			processed++
			return nil
		}
		if err := ctx.crawlWebFrontier(initialLinks, 4); err != nil {
			t.Fatalf("crawlWebFrontier: %v", err)
		}
		if processed != 0 || ctx.Status.TotalPages.Load() != 1 {
			t.Fatalf("processed=%d TotalPages=%d, want 0/1", processed, ctx.Status.TotalPages.Load())
		}
		diag := ctx.buildMaxLinksCompletionDiagnostics()
		if !diag.MaxLinksReached || !diag.TruncatedByMaxLinks || diag.EligibleUnattemptedDestinations != 2 ||
			diag.StopReason != crawlStopReasonMaxLinksTruncated {
			t.Fatalf("diagnostics = %+v, want both initial links omitted by max_links", diag)
		}
	})

	t.Run("max_links=2 admits exactly one child", func(t *testing.T) {
		const sourceURL = "https://initial-two.example.test/"
		ctx := newMaxLinksTestContext(802, sourceURL, 2, 1)
		ctx.Status.TotalPages.Store(1)
		ctx.markVisitedLink(sourceURL)
		initialLinks := []LinkItem{
			maxLinksLinkItem(sourceURL, "/a", sourceURL+"a"),
			maxLinksLinkItem(sourceURL, "/b", sourceURL+"b"),
			maxLinksLinkItem(sourceURL, "/c", sourceURL+"c"),
		}
		var mu sync.Mutex
		processed := map[string]int{}
		processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
			mu.Lock()
			processed[target]++
			mu.Unlock()
			return nil
		}
		if err := ctx.crawlWebFrontier(initialLinks, 4); err != nil {
			t.Fatalf("crawlWebFrontier: %v", err)
		}
		if ctx.Status.TotalPages.Load() != 2 {
			t.Fatalf("TotalPages = %d, want 2", ctx.Status.TotalPages.Load())
		}
		mu.Lock()
		totalProcessed := 0
		for _, count := range processed {
			totalProcessed += count
		}
		mu.Unlock()
		if totalProcessed != 1 {
			t.Fatalf("processed %d children, want 1: %#v", totalProcessed, processed)
		}
		diag := ctx.buildMaxLinksCompletionDiagnostics()
		if !diag.MaxLinksReached || !diag.TruncatedByMaxLinks || diag.EligibleUnattemptedDestinations != 2 {
			t.Fatalf("diagnostics = %+v, want 2 omitted eligible children", diag)
		}
	})

	t.Run("limit reached at deeper level counts eligible next-level candidates", func(t *testing.T) {
		const sourceURL = "https://initial-deep.example.test/"
		ctx := newMaxLinksTestContext(803, sourceURL, 3, 2)
		ctx.Status.TotalPages.Store(1)
		ctx.markVisitedLink(sourceURL)
		initialLinks := []LinkItem{
			maxLinksLinkItem(sourceURL, "/l1/1", sourceURL+"l1/1"),
			maxLinksLinkItem(sourceURL, "/l1/2", sourceURL+"l1/2"),
		}
		processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
			next := target + "/l2"
			appendMaxLinksNewLinks(ctx, maxLinksLinkItem(target, next, next))
			return nil
		}
		if err := ctx.crawlWebFrontier(initialLinks, 2); err != nil {
			t.Fatalf("crawlWebFrontier: %v", err)
		}
		if got := ctx.Status.TotalPages.Load(); got != 3 {
			t.Fatalf("TotalPages = %d, want 3", got)
		}
		diag := ctx.buildMaxLinksCompletionDiagnostics()
		if !diag.MaxLinksReached || !diag.TruncatedByMaxLinks || diag.EligibleUnattemptedDestinations != 2 {
			t.Fatalf("diagnostics = %+v, want 2 distinct next-level destinations omitted", diag)
		}
	})

	t.Run("multiple workers stop at budget", func(t *testing.T) {
		const sourceURL = "https://initial-concurrent.example.test/"
		ctx := newMaxLinksTestContext(804, sourceURL, 3, 1)
		ctx.Status.TotalPages.Store(1)
		ctx.markVisitedLink(sourceURL)
		initialLinks := make([]LinkItem, 0, 5)
		for i := 1; i <= 5; i++ {
			initialLinks = append(initialLinks, maxLinksLinkItem(sourceURL, "/p"+strconv.Itoa(i), sourceURL+"p"+strconv.Itoa(i)))
		}
		var mu sync.Mutex
		processed := 0
		processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
			mu.Lock()
			processed++
			mu.Unlock()
			return nil
		}
		if err := ctx.crawlWebFrontier(initialLinks, 4); err != nil {
			t.Fatalf("crawlWebFrontier: %v", err)
		}
		if got := ctx.Status.TotalPages.Load(); got != 3 {
			t.Fatalf("TotalPages = %d, want 3", got)
		}
		mu.Lock()
		gotProcessed := processed
		mu.Unlock()
		if gotProcessed != 2 {
			t.Fatalf("processed children = %d, want 2", gotProcessed)
		}
		diag := ctx.buildMaxLinksCompletionDiagnostics()
		if !diag.TruncatedByMaxLinks || diag.EligibleUnattemptedDestinations != 3 {
			t.Fatalf("diagnostics = %+v, want 3 omitted eligible children", diag)
		}
		if got := ctx.pageReservationCount(); got != 0 {
			t.Fatalf("reservation leak: %d", got)
		}
	})

	t.Run("initial page reaches limit with empty frontier", func(t *testing.T) {
		const sourceURL = "https://initial-empty.example.test/"
		ctx := newMaxLinksTestContext(805, sourceURL, 1, 2)
		ctx.Status.TotalPages.Store(1)
		ctx.markVisitedLink(sourceURL)
		if err := ctx.crawlWebFrontier(nil, 2); err != nil {
			t.Fatalf("crawlWebFrontier: %v", err)
		}
		diag := ctx.buildMaxLinksCompletionDiagnostics()
		if !diag.MaxLinksReached || diag.TruncatedByMaxLinks || diag.EligibleUnattemptedDestinations != 0 ||
			diag.StopReason != crawlStopReasonMaxLinksReached {
			t.Fatalf("diagnostics = %+v, want exact limit reached without truncation", diag)
		}
	})
}

func TestMaxLinksUnlimitedCollectsAllEligiblePagesWithinDepth(t *testing.T) {
	oldProcessJob := processJobForWorker
	t.Cleanup(func() { processJobForWorker = oldProcessJob })

	const sourceURL = "https://unlimited.example.test/"
	ctx, handler, sourceID := newMaxLinksSQLiteContext(t, sourceURL, 0, 2)

	initialLinks := make([]LinkItem, 0, 3)
	for i := 1; i <= 3; i++ {
		dest := sourceURL + "l1/" + strconv.Itoa(i)
		initialLinks = append(initialLinks, maxLinksLinkItem(sourceURL, "/l1/"+strconv.Itoa(i), dest))
	}
	indexMaxLinksPage(t, ctx, sourceURL, initialLinks)
	ctx.Status.TotalPages.Store(1)
	ctx.markVisitedLink(sourceURL)

	processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
		links := []LinkItem(nil)
		rel := strings.TrimPrefix(target, sourceURL)
		if strings.HasPrefix(rel, "l1/") && !strings.Contains(strings.TrimPrefix(rel, "l1/"), "/") {
			for i := 1; i <= 2; i++ {
				dest := target + "/l2/" + strconv.Itoa(i)
				links = append(links, maxLinksLinkItem(target, dest, dest))
			}
			appendMaxLinksNewLinks(ctx, links...)
		}
		indexMaxLinksPage(t, ctx, target, links)
		return nil
	}

	if err := ctx.crawlWebFrontier(initialLinks, 1); err != nil {
		t.Fatalf("crawlWebFrontier: %v", err)
	}
	if got := ctx.Status.TotalPages.Load(); got != 10 {
		t.Fatalf("TotalPages = %d, want 10 (initial + 3 first-level + 6 second-level)", got)
	}
	if got := countMaxLinksSourcePages(t, handler, sourceID); got != 10 {
		t.Fatalf("SourceSearchIndex pages = %d, want 10", got)
	}
	diag := ctx.buildMaxLinksCompletionDiagnostics()
	if diag.MaxLinks != 0 || diag.MaxLinksReached || diag.TruncatedByMaxLinks ||
		diag.EligibleUnattemptedDestinations != 0 || diag.StopReason != crawlStopReasonFrontierExhausted {
		t.Fatalf("unlimited completion diagnostics = %+v", diag)
	}
	if got := ctx.pageReservationCount(); got != 0 {
		t.Fatalf("unlimited path leaked reservations: %d", got)
	}
}

func TestMaxLinksDepthBoundariesExcludeBeyondDepthCandidates(t *testing.T) {
	oldProcessJob := processJobForWorker
	t.Cleanup(func() { processJobForWorker = oldProcessJob })

	t.Run("max_depth stops discovered next-level links", func(t *testing.T) {
		const sourceURL = "https://depth-stop.example.test/"
		ctx, handler, sourceID := newMaxLinksSQLiteContext(t, sourceURL, 100, 1)
		initialLinks := []LinkItem{maxLinksLinkItem(sourceURL, "/l1", sourceURL+"l1")}
		indexMaxLinksPage(t, ctx, sourceURL, initialLinks)
		ctx.Status.TotalPages.Store(1)
		ctx.markVisitedLink(sourceURL)

		processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
			links := []LinkItem{maxLinksLinkItem(target, target+"/l2", target+"/l2")}
			appendMaxLinksNewLinks(ctx, links...)
			indexMaxLinksPage(t, ctx, target, links)
			return nil
		}
		if err := ctx.crawlWebFrontier(initialLinks, 2); err != nil {
			t.Fatalf("crawlWebFrontier: %v", err)
		}
		if got := ctx.Status.TotalPages.Load(); got != 2 {
			t.Fatalf("TotalPages = %d, want 2", got)
		}
		if got := countMaxLinksIndexedURL(t, handler, sourceURL+"l1/l2"); got != 0 {
			t.Fatalf("depth-excluded URL was crawled/indexed %d times", got)
		}
		if got := countMaxLinksSourcePages(t, handler, sourceID); got != 2 {
			t.Fatalf("SourceSearchIndex pages = %d, want 2", got)
		}
		if !strings.Contains(storedMaxLinksPageLinks(t, handler, sourceURL+"l1"), "/l1/l2") {
			t.Fatal("depth-excluded link was not retained as discovery evidence")
		}
		diag := ctx.buildMaxLinksCompletionDiagnostics()
		if diag.StopReason != crawlStopReasonMaxDepthReached || diag.MaxLinksReached ||
			diag.TruncatedByMaxLinks || diag.EligibleUnattemptedDestinations != 0 {
			t.Fatalf("depth diagnostics = %+v, want max_depth_reached with no max_links omission", diag)
		}
	})

	t.Run("max_links and max_depth together do not count depth-excluded as omitted", func(t *testing.T) {
		const sourceURL = "https://depth-limit.example.test/"
		ctx := newMaxLinksTestContext(903, sourceURL, 2, 1)
		ctx.Status.TotalPages.Store(1)
		ctx.markVisitedLink(sourceURL)
		initialLinks := []LinkItem{maxLinksLinkItem(sourceURL, "/l1", sourceURL+"l1")}
		processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
			next := target + "/l2"
			appendMaxLinksNewLinks(ctx, maxLinksLinkItem(target, next, next))
			return nil
		}
		if err := ctx.crawlWebFrontier(initialLinks, 1); err != nil {
			t.Fatalf("crawlWebFrontier: %v", err)
		}
		diag := ctx.buildMaxLinksCompletionDiagnostics()
		if !diag.MaxLinksReached || diag.TruncatedByMaxLinks || diag.EligibleUnattemptedDestinations != 0 ||
			diag.StopReason != crawlStopReasonMaxLinksReached {
			t.Fatalf("diagnostics = %+v, want exact max_links without depth-excluded omission", diag)
		}
	})

	t.Run("max_depth zero remains unlimited depth", func(t *testing.T) {
		const sourceURL = "https://depth-unlimited.example.test/"
		ctx := newMaxLinksTestContext(904, sourceURL, 0, 0)
		ctx.Status.TotalPages.Store(1)
		ctx.markVisitedLink(sourceURL)
		initialLinks := []LinkItem{maxLinksLinkItem(sourceURL, "/l1", sourceURL+"l1")}
		processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
			var next string
			switch target {
			case sourceURL + "l1":
				next = sourceURL + "l1/next"
			case sourceURL + "l1/next":
				next = sourceURL + "l1/next/next"
			default:
				return nil
			}
			appendMaxLinksNewLinks(ctx, maxLinksLinkItem(target, next, next))
			return nil
		}
		if err := ctx.crawlWebFrontier(initialLinks, 2); err != nil {
			t.Fatalf("crawlWebFrontier: %v", err)
		}
		if got := ctx.Status.TotalPages.Load(); got != 4 {
			t.Fatalf("TotalPages = %d, want 4 with unlimited depth", got)
		}
		for _, target := range []string{sourceURL + "l1", sourceURL + "l1/next", sourceURL + "l1/next/next"} {
			if !ctx.isVisitedLink(target) {
				t.Fatalf("unlimited-depth URL %s was not collected", target)
			}
		}
	})
}

func TestMaxLinksCompletionDiagnosticsReasons(t *testing.T) {
	oldProcessJob := processJobForWorker
	t.Cleanup(func() { processJobForWorker = oldProcessJob })

	t.Run("limit reached with additional eligible remaining", func(t *testing.T) {
		const sourceURL = "https://diag-truncated.example.test/"
		ctx := newMaxLinksTestContext(1001, sourceURL, 2, 1)
		ctx.Status.TotalPages.Store(1)
		ctx.markVisitedLink(sourceURL)
		initialLinks := []LinkItem{
			maxLinksLinkItem(sourceURL, "/p1", sourceURL+"p1"),
			maxLinksLinkItem(sourceURL, "/p2", sourceURL+"p2"),
		}
		processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error { return nil }
		if err := ctx.crawlWebFrontier(initialLinks, 1); err != nil {
			t.Fatalf("crawlWebFrontier: %v", err)
		}
		diag := ctx.buildMaxLinksCompletionDiagnostics()
		if diag.StopReason != crawlStopReasonMaxLinksTruncated || !diag.MaxLinksReached ||
			!diag.TruncatedByMaxLinks || diag.EligibleUnattemptedDestinations != 1 ||
			diag.SuccessfulPages != 2 || diag.MaxLinks != 2 {
			t.Fatalf("diagnostics = %+v", diag)
		}
	})

	t.Run("limit reached exactly as frontier is exhausted", func(t *testing.T) {
		const sourceURL = "https://diag-exact.example.test/"
		ctx := newMaxLinksTestContext(1002, sourceURL, 2, 1)
		ctx.Status.TotalPages.Store(1)
		ctx.markVisitedLink(sourceURL)
		initialLinks := []LinkItem{maxLinksLinkItem(sourceURL, "/p1", sourceURL+"p1")}
		processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error { return nil }
		if err := ctx.crawlWebFrontier(initialLinks, 1); err != nil {
			t.Fatalf("crawlWebFrontier: %v", err)
		}
		diag := ctx.buildMaxLinksCompletionDiagnostics()
		if diag.StopReason != crawlStopReasonMaxLinksReached || !diag.MaxLinksReached ||
			diag.TruncatedByMaxLinks || diag.EligibleUnattemptedDestinations != 0 {
			t.Fatalf("diagnostics = %+v", diag)
		}
	})

	t.Run("frontier exhausted below limit", func(t *testing.T) {
		const sourceURL = "https://diag-exhausted.example.test/"
		ctx := newMaxLinksTestContext(1003, sourceURL, 10, 2)
		ctx.Status.TotalPages.Store(1)
		ctx.markVisitedLink(sourceURL)
		initialLinks := []LinkItem{maxLinksLinkItem(sourceURL, "/p1", sourceURL+"p1")}
		processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error { return nil }
		if err := ctx.crawlWebFrontier(initialLinks, 1); err != nil {
			t.Fatalf("crawlWebFrontier: %v", err)
		}
		diag := ctx.buildMaxLinksCompletionDiagnostics()
		if diag.StopReason != crawlStopReasonFrontierExhausted || diag.MaxLinksReached ||
			diag.TruncatedByMaxLinks || diag.EligibleUnattemptedDestinations != 0 || diag.SuccessfulPages != 2 {
			t.Fatalf("diagnostics = %+v", diag)
		}
	})

	t.Run("only filtered or previously visited candidates remain", func(t *testing.T) {
		const sourceURL = "https://diag-policy.example.test/"
		ctx := newMaxLinksTestContext(1004, sourceURL, 10, 2)
		ctx.Status.TotalPages.Store(1)
		ctx.markVisitedLink(sourceURL)
		ctx.markVisitedLink(sourceURL + "visited")
		ctx.compiledUURLs = map[string]*regexp.Regexp{"unwanted": regexp.MustCompile(`/unwanted`)}
		initialLinks := []LinkItem{
			maxLinksLinkItem(sourceURL, "/visited", sourceURL+"visited"),
			maxLinksLinkItem(sourceURL, "https://external.example.test/x", "https://external.example.test/x"),
			maxLinksLinkItem(sourceURL, "/unwanted", sourceURL+"unwanted"),
		}
		processed := 0
		processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
			processed++
			return nil
		}
		if err := ctx.crawlWebFrontier(initialLinks, 2); err != nil {
			t.Fatalf("crawlWebFrontier: %v", err)
		}
		if processed != 0 {
			t.Fatalf("filtered/visited candidates processed = %d, want 0", processed)
		}
		if ctx.Status.TotalSkipped.Load() != 2 || ctx.Status.TotalDuplicates.Load() != 1 || ctx.Status.TotalErrors.Load() != 0 {
			t.Fatalf("counters skipped=%d duplicates=%d errors=%d, want 2/1/0",
				ctx.Status.TotalSkipped.Load(), ctx.Status.TotalDuplicates.Load(), ctx.Status.TotalErrors.Load())
		}
		diag := ctx.buildMaxLinksCompletionDiagnostics()
		if diag.StopReason != crawlStopReasonPolicyExhausted || diag.MaxLinksReached ||
			diag.TruncatedByMaxLinks || diag.EligibleUnattemptedDestinations != 0 {
			t.Fatalf("diagnostics = %+v, want policy_exhausted", diag)
		}
	})

	t.Run("cancelled before filling budget", func(t *testing.T) {
		const sourceURL = "https://diag-cancelled.example.test/"
		ctx := newMaxLinksTestContext(1005, sourceURL, 10, 2)
		ctx.Status.TotalPages.Store(1)
		ctx.markVisitedLink(sourceURL)
		crawlCtx, cancel := context.WithCancel(context.Background())
		ctx.crawlCtx = crawlCtx
		ctx.crawlCancel = cancel
		cancel()
		initialLinks := []LinkItem{maxLinksLinkItem(sourceURL, "/p1", sourceURL+"p1")}
		processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
			t.Fatal("cancelled crawl admitted a page")
			return nil
		}
		if err := ctx.crawlWebFrontier(initialLinks, 2); err == nil {
			t.Fatal("cancelled crawl returned nil")
		}
		diag := ctx.buildMaxLinksCompletionDiagnostics()
		if diag.StopReason != crawlStopReasonCancelled || diag.MaxLinksReached ||
			diag.TruncatedByMaxLinks || diag.EligibleUnattemptedDestinations != 0 {
			t.Fatalf("diagnostics = %+v, want cancelled", diag)
		}
	})
}

func TestMaxLinksCompletionDiagnosticsStructuredLog(t *testing.T) {
	ctx := newMaxLinksTestContext(42, "https://log.example.test/", 2, 1)
	ctx.Status.TotalPages.Store(2)
	ctx.Status.CurrentDepth.Store(2)
	ctx.config.Crawler.PreventDuplicateURLs = true
	ctx.sourceCrawl = &fakeSourceCrawlCoordinator{
		sourceID: 42, attemptID: "attempt-42", generation: 1,
		claimedAt: time.Now(), lease: time.Now().Add(time.Hour),
	}
	ctx.recordCrawlLoopOutcome(crawlStopReasonMaxLinksTruncated, 3, true)

	oldWriter := log.Writer()
	oldFlags := log.Flags()
	var buf strings.Builder
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(oldWriter)
		log.SetFlags(oldFlags)
	})
	ctx.logMaxLinksCompletionDiagnostics()
	ctx.logMaxLinksCompletionDiagnostics()
	log.SetOutput(oldWriter)
	log.SetFlags(oldFlags)

	output := buf.String()
	if strings.Count(output, `"event":"crawl_completion"`) != 1 {
		t.Fatalf("completion log count = %d, want 1: %s", strings.Count(output, `"event":"crawl_completion"`), output)
	}
	start := strings.Index(output, `"event":"crawl_completion"`)
	if start < 0 {
		t.Fatalf("completion log missing JSON: %s", output)
	}
	open := strings.LastIndex(output[:start], "{")
	end := strings.LastIndex(output, "}")
	if open < 0 || end <= open {
		t.Fatalf("completion log is not parseable JSON: %s", output)
	}
	var diag maxLinksCompletionDiagnostics
	if err := json.Unmarshal([]byte(output[open:end+1]), &diag); err != nil {
		t.Fatalf("decode completion diagnostics JSON: %v: %s", err, output)
	}
	if diag.SourceID != 42 || diag.AttemptID != "attempt-42" || diag.MaxLinks != 2 ||
		diag.SuccessfulPages != 2 || !diag.MaxLinksReached || !diag.TruncatedByMaxLinks ||
		diag.EligibleUnattemptedDestinations != 3 || diag.CrawlDepth != 2 ||
		diag.StopReason != crawlStopReasonMaxLinksTruncated ||
		diag.EligibilityBasis != crawlEligibilityBasisLocalAdmission ||
		!diag.PreventDuplicateURLs || diag.DatabaseDuplicateEligibilityChecked {
		t.Fatalf("parsed diagnostics = %+v", diag)
	}
}

func TestMaxLinksBrowsingModesAndClickAlternativeRetry(t *testing.T) {
	oldRecursive := processJobForWorker
	oldFuzzing := processFuzzingJobForWorker
	oldHuman := processHumanClickForWorker
	oldRightClick := processRightClickForWorker
	t.Cleanup(func() {
		processJobForWorker = oldRecursive
		processFuzzingJobForWorker = oldFuzzing
		processHumanClickForWorker = oldHuman
		processRightClickForWorker = oldRightClick
	})

	for _, tc := range []struct {
		name string
		mode string
	}{
		{name: "recursive", mode: optBrowsingRecu},
		{name: "fuzzing", mode: "fuzzing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const sourceURL = "https://mode.example.test/"
			ctx := newMaxLinksTestContext(1101, sourceURL, 3, 1)
			ctx.config.Crawler.BrowsingMode = tc.mode
			ctx.Status.TotalPages.Store(1)
			ctx.markVisitedLink(sourceURL)
			initialLinks := []LinkItem{
				maxLinksLinkItem(sourceURL, "/p1", sourceURL+"p1"),
				maxLinksLinkItem(sourceURL, "/p2", sourceURL+"p2"),
			}
			var mu sync.Mutex
			seen := map[string]int{}
			job := func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
				mu.Lock()
				seen[target]++
				mu.Unlock()
				return nil
			}
			processJobForWorker = job
			processFuzzingJobForWorker = job
			if err := ctx.crawlWebFrontier(initialLinks, 2); err != nil {
				t.Fatalf("crawlWebFrontier: %v", err)
			}
			if got := ctx.Status.TotalPages.Load(); got != 3 {
				t.Fatalf("TotalPages = %d, want 3", got)
			}
			if got := ctx.pageReservationCount(); got != 0 {
				t.Fatalf("reservation leak: %d", got)
			}
			if len(seen) != 2 || seen[sourceURL+"p1"] != 1 || seen[sourceURL+"p2"] != 1 {
				t.Fatalf("seen jobs = %#v", seen)
			}
		})
	}

	for _, tc := range []struct {
		name string
		mode string
	}{
		{name: "human click", mode: optBrowsingHuman},
		{name: "right click recursive", mode: optBrowsingRCRecu},
	} {
		t.Run(tc.name+" alternative occurrence retry", func(t *testing.T) {
			const sourceURL = "https://click-mode.example.test/"
			ctx := newMaxLinksTestContext(1102, sourceURL, 3, 1)
			ctx.config.Crawler.BrowsingMode = tc.mode
			ctx.Status.TotalPages.Store(1)
			ctx.markVisitedLink(sourceURL)
			dest := sourceURL + "alt"
			initialLinks := []LinkItem{
				{PageURL: sourceURL, PageLevel: 1, Link: "/alt", ElementID: "first", ResolvedLink: dest},
				{PageURL: sourceURL, PageLevel: 1, Link: dest, ElementID: "second", ResolvedLink: dest},
			}
			entered := make(chan struct{})
			release := make(chan struct{})
			var enteredOnce sync.Once
			var mu sync.Mutex
			calls := make([]LinkItem, 0, 2)
			click := func(ctx *ProcessContext, id string, item LinkItem) error {
				mu.Lock()
				index := len(calls)
				calls = append(calls, item)
				mu.Unlock()
				if index == 0 {
					enteredOnce.Do(func() { close(entered) })
					<-release
					return errClickNoNavigation
				}
				return nil
			}
			processHumanClickForWorker = click
			processRightClickForWorker = click

			done := make(chan error, 1)
			go func() { done <- ctx.crawlWebFrontier(initialLinks, 2) }()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("first click occurrence was not attempted")
			}
			select {
			case <-done:
				t.Fatal("crawl completed before the in-flight click was released")
			default:
			}
			close(release)
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("crawlWebFrontier: %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("crawl did not complete after alternative click retry")
			}
			mu.Lock()
			gotCalls := append([]LinkItem(nil), calls...)
			mu.Unlock()
			if len(gotCalls) != 2 {
				t.Fatalf("click attempts = %d, want 2: %#v", len(gotCalls), gotCalls)
			}
			rawLinks := map[string]bool{}
			elementIDs := map[string]bool{}
			for _, call := range gotCalls {
				if call.PageURL != sourceURL || call.ResolvedLink != dest || call.PageLevel != 1 {
					t.Fatalf("click LinkItem lost identity fields: %#v", call)
				}
				rawLinks[call.Link] = true
				elementIDs[call.ElementID] = true
			}
			if !rawLinks["/alt"] || !rawLinks[dest] || !elementIDs["first"] || !elementIDs["second"] {
				t.Fatalf("raw click occurrence fields were not preserved: %#v", gotCalls)
			}
			if got := ctx.Status.TotalPages.Load(); got != 2 {
				t.Fatalf("TotalPages = %d, want 2 (initial + successful alternative)", got)
			}
			if got := ctx.Status.TotalSkipped.Load(); got != 1 {
				t.Fatalf("TotalSkipped = %d, want 1 for the refused first occurrence", got)
			}
			if got := ctx.Status.TotalErrors.Load(); got != 0 {
				t.Fatalf("TotalErrors = %d, want 0", got)
			}
			if got := ctx.Status.TotalDuplicates.Load(); got != 0 {
				t.Fatalf("TotalDuplicates = %d, want 0", got)
			}
			if got := ctx.pageReservationCount(); got != 0 {
				t.Fatalf("reservation leak: %d", got)
			}
		})
	}
}

func TestMaxLinksAttemptIsolationWithDifferentLimits(t *testing.T) {
	oldProcessJob := processJobForWorker
	t.Cleanup(func() { processJobForWorker = oldProcessJob })

	const sourceA = "https://isolation-a.example.test/"
	const sourceB = "https://isolation-b.example.test/"
	ctxA := newMaxLinksTestContext(1201, sourceA, 2, 1)
	ctxB := newMaxLinksTestContext(1202, sourceB, 5, 1)
	ctxA.Status.TotalPages.Store(1)
	ctxB.Status.TotalPages.Store(1)
	ctxA.markVisitedLink(sourceA)
	ctxB.markVisitedLink(sourceB)

	linksA := make([]LinkItem, 0, 2)
	for i := 1; i <= 2; i++ {
		linksA = append(linksA, maxLinksLinkItem(sourceA, "/a"+strconv.Itoa(i), sourceA+"a"+strconv.Itoa(i)))
	}
	linksB := make([]LinkItem, 0, 5)
	for i := 1; i <= 5; i++ {
		linksB = append(linksB, maxLinksLinkItem(sourceB, "/b"+strconv.Itoa(i), sourceB+"b"+strconv.Itoa(i)))
	}

	enteredB := make(chan struct{})
	releaseB := make(chan struct{})
	var enteredOnce sync.Once
	var mu sync.Mutex
	processed := map[string]int{}
	processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
		mu.Lock()
		processed[target]++
		mu.Unlock()
		if ctx == ctxB {
			enteredOnce.Do(func() { close(enteredB) })
			<-releaseB
		}
		return nil
	}

	doneB := make(chan error, 1)
	go func() { doneB <- ctxB.crawlWebFrontier(linksB, 1) }()
	select {
	case <-enteredB:
	case <-time.After(3 * time.Second):
		t.Fatal("attempt B did not enter its first page")
	}

	if err := ctxA.crawlWebFrontier(linksA, 2); err != nil {
		t.Fatalf("attempt A crawlWebFrontier: %v", err)
	}
	if got := ctxA.Status.TotalPages.Load(); got != 2 {
		t.Fatalf("attempt A TotalPages = %d, want 2", got)
	}
	diagA := ctxA.buildMaxLinksCompletionDiagnostics()
	if !diagA.MaxLinksReached || !diagA.TruncatedByMaxLinks || diagA.EligibleUnattemptedDestinations != 1 {
		t.Fatalf("attempt A diagnostics = %+v", diagA)
	}
	if got := ctxA.pageReservationCount(); got != 0 {
		t.Fatalf("attempt A leaked reservations: %d", got)
	}

	// Attempt A's terminal max_links stop must not stop attempt B.
	close(releaseB)
	select {
	case err := <-doneB:
		if err != nil {
			t.Fatalf("attempt B crawlWebFrontier: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("attempt B did not continue after attempt A reached max_links")
	}
	if got := ctxB.Status.TotalPages.Load(); got != 5 {
		t.Fatalf("attempt B TotalPages = %d, want 5", got)
	}
	diagB := ctxB.buildMaxLinksCompletionDiagnostics()
	if !diagB.MaxLinksReached || !diagB.TruncatedByMaxLinks || diagB.EligibleUnattemptedDestinations != 1 {
		t.Fatalf("attempt B diagnostics = %+v", diagB)
	}
	if got := ctxB.pageReservationCount(); got != 0 {
		t.Fatalf("attempt B leaked reservations: %d", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if processed[sourceB+"b1"] != 1 || processed[sourceB+"b5"] != 0 {
		t.Fatalf("attempt B processed map = %#v", processed)
	}
}

func TestMaxLinksPostCollectionRestorationFailureCommitsPageSlot(t *testing.T) {
	oldProcessJob := processJobForWorker
	t.Cleanup(func() { processJobForWorker = oldProcessJob })

	const sourceURL = "https://post-collection.example.test/"
	ctx := newMaxLinksTestContext(1301, sourceURL, 2, 1)
	ctx.Status.TotalPages.Store(1)
	ctx.markVisitedLink(sourceURL)
	initialLinks := []LinkItem{
		maxLinksLinkItem(sourceURL, "/p1", sourceURL+"p1"),
		maxLinksLinkItem(sourceURL, "/p2", sourceURL+"p2"),
	}
	processed := map[string]int{}
	processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
		processed[target]++
		if target == sourceURL+"p1" {
			return markPostCollectionError(errors.New("history restoration failed"))
		}
		return nil
	}
	if err := ctx.crawlWebFrontier(initialLinks, 1); err != nil {
		t.Fatalf("crawlWebFrontier: %v", err)
	}
	if got := ctx.Status.TotalPages.Load(); got != 2 {
		t.Fatalf("TotalPages = %d, want 2: indexed page was treated as unused capacity", got)
	}
	if processed[sourceURL+"p2"] != 0 {
		t.Fatalf("candidate p2 consumed a slot after post-collection restoration failure: %#v", processed)
	}
	if got := ctx.Status.TotalErrors.Load(); got != 1 {
		t.Fatalf("TotalErrors = %d, want 1 for restoration failure", got)
	}
	if got := ctx.pageReservationCount(); got != 0 {
		t.Fatalf("reservation leak: %d", got)
	}
	diag := ctx.buildMaxLinksCompletionDiagnostics()
	if !diag.MaxLinksReached || !diag.TruncatedByMaxLinks || diag.EligibleUnattemptedDestinations != 1 ||
		diag.StopReason != crawlStopReasonMaxLinksTruncated {
		t.Fatalf("diagnostics = %+v, want p2 reported as omitted", diag)
	}
}

func TestMaxLinksNoPagePhantomPathsDoNotCountSuccess(t *testing.T) {
	oldProcessJob := processJobForWorker
	t.Cleanup(func() { processJobForWorker = oldProcessJob })

	const sourceURL = "https://phantom.example.test/"
	ctx := newMaxLinksTestContext(1302, sourceURL, 10, 1)
	ctx.VDIReturned = true
	ctx.wd = nil
	ctx.config.Crawler.BrowsingMode = optBrowsingRecu

	jobs := make(chan LinkItem, 1)
	jobs <- maxLinksLinkItem(sourceURL, "/p1", sourceURL+"p1")
	close(jobs)
	if err := worker(ctx, 1, jobs); err != nil {
		t.Fatalf("worker: %v", err)
	}
	if got := ctx.Status.TotalPages.Load(); got != 0 {
		t.Fatalf("phantom path counted TotalPages = %d, want 0", got)
	}
	if got := ctx.Status.TotalSkipped.Load(); got != 1 {
		t.Fatalf("phantom path TotalSkipped = %d, want 1", got)
	}
	if got := ctx.Status.TotalErrors.Load(); got != 0 {
		t.Fatalf("phantom path TotalErrors = %d, want 0", got)
	}
	if ctx.isVisitedOrPendingLink(sourceURL + "p1") {
		t.Fatal("phantom path left the destination claimed or visited")
	}
	if got := ctx.pageReservationCount(); got != 0 {
		t.Fatalf("phantom path leaked reservation: %d", got)
	}

	if err := clickLink(ctx, "test", maxLinksLinkItem(sourceURL, "/p1", sourceURL+"p1")); !errors.Is(err, errNoPageCollected) {
		t.Fatalf("clickLink returned-VDI error = %v, want errNoPageCollected", err)
	}
	if err := rightClick(ctx, "test", maxLinksLinkItem(sourceURL, "/p1", sourceURL+"p1")); !errors.Is(err, errNoPageCollected) {
		t.Fatalf("rightClick returned-VDI error = %v, want errNoPageCollected", err)
	}
}

func TestMaxLinksReservationReleasedOnIndexingAndTerminalFailures(t *testing.T) {
	oldProcessJob := processJobForWorker
	t.Cleanup(func() { processJobForWorker = oldProcessJob })

	t.Run("legacy indexing failure releases slot for refill", func(t *testing.T) {
		const sourceURL = "https://index-failure.example.test/"
		ctx := newMaxLinksTestContext(1303, sourceURL, 2, 1)
		ctx.Status.TotalPages.Store(1)
		ctx.markVisitedLink(sourceURL)
		initialLinks := []LinkItem{
			maxLinksLinkItem(sourceURL, "/bad", sourceURL+"bad"),
			maxLinksLinkItem(sourceURL, "/good", sourceURL+"good"),
		}
		processed := map[string]int{}
		processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
			processed[target]++
			if target == sourceURL+"bad" {
				return fmt.Errorf("%w: database write failed", errIndexingFailure)
			}
			return nil
		}
		if err := ctx.crawlWebFrontier(initialLinks, 1); err != nil {
			t.Fatalf("crawlWebFrontier: %v", err)
		}
		if got := ctx.Status.TotalPages.Load(); got != 2 {
			t.Fatalf("TotalPages = %d, want 2 after refill", got)
		}
		if processed[sourceURL+"good"] != 1 || processed[sourceURL+"bad"] != 1 {
			t.Fatalf("processed = %#v, want both bad and good attempted", processed)
		}
		if got := ctx.Status.TotalErrors.Load(); got != 1 {
			t.Fatalf("TotalErrors = %d, want 1", got)
		}
		if got := ctx.pageReservationCount(); got != 0 {
			t.Fatalf("reservation leak: %d", got)
		}
	})

	t.Run("fenced indexing failure is terminal and releases reservation", func(t *testing.T) {
		const sourceURL = "https://fenced-failure.example.test/"
		ctx := newMaxLinksTestContext(1304, sourceURL, 2, 1)
		ctx.sourceCrawl = &fakeSourceCrawlCoordinator{
			sourceID: 1304, attemptID: "attempt-fenced-index", generation: 1,
			claimedAt: time.Now(), lease: time.Now().Add(time.Hour),
		}
		ctx.Status.TotalPages.Store(0)
		initialLinks := []LinkItem{
			maxLinksLinkItem(sourceURL, "/bad", sourceURL+"bad"),
			maxLinksLinkItem(sourceURL, "/later", sourceURL+"later"),
		}
		processed := 0
		processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
			processed++
			return fmt.Errorf("%w: fenced database write failed", errIndexingFailure)
		}
		err := ctx.crawlWebFrontier(initialLinks, 1)
		if err == nil || !errors.Is(err, errIndexingFailure) {
			t.Fatalf("crawlWebFrontier error = %v, want errIndexingFailure", err)
		}
		if processed != 1 {
			t.Fatalf("processed = %d, want 1 before terminal failure", processed)
		}
		if got := ctx.Status.TotalPages.Load(); got != 0 {
			t.Fatalf("TotalPages = %d, want 0", got)
		}
		if got := ctx.Status.TotalErrors.Load(); got != 2 {
			t.Fatalf("TotalErrors = %d, want 2 (worker + terminal fenced failure reporting)", got)
		}
		if got := ctx.pageReservationCount(); got != 0 {
			t.Fatalf("reservation leak: %d", got)
		}
		diag := ctx.buildMaxLinksCompletionDiagnostics()
		if diag.StopReason != crawlStopReasonTerminalFailure || diag.MaxLinksReached || diag.TruncatedByMaxLinks {
			t.Fatalf("diagnostics = %+v, want terminal_failure", diag)
		}
	})

	t.Run("critical failure releases reservation", func(t *testing.T) {
		const sourceURL = "https://critical-failure.example.test/"
		ctx := newMaxLinksTestContext(1305, sourceURL, 2, 1)
		ctx.Status.TotalPages.Store(0)
		initialLinks := []LinkItem{maxLinksLinkItem(sourceURL, "/bad", sourceURL+"bad")}
		processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
			return fmt.Errorf("%s browser session lost", errCriticalError)
		}
		err := ctx.crawlWebFrontier(initialLinks, 1)
		if err == nil || !strings.Contains(err.Error(), errCriticalError) {
			t.Fatalf("crawlWebFrontier error = %v, want critical failure", err)
		}
		if got := ctx.Status.TotalPages.Load(); got != 0 {
			t.Fatalf("TotalPages = %d, want 0", got)
		}
		if got := ctx.Status.TotalErrors.Load(); got != 2 {
			t.Fatalf("TotalErrors = %d, want 2 (worker + terminal critical failure reporting)", got)
		}
		if got := ctx.pageReservationCount(); got != 0 {
			t.Fatalf("reservation leak: %d", got)
		}
	})
}

func TestMaxLinksCancellationAndFenceLossAreNotSwallowedAtFrontierEnd(t *testing.T) {
	oldProcessJob := processJobForWorker
	t.Cleanup(func() { processJobForWorker = oldProcessJob })

	t.Run("cancellation during last successful job", func(t *testing.T) {
		const sourceURL = "https://cancel-last-success.example.test/"
		ctx := newMaxLinksTestContext(1401, sourceURL, 2, 1)
		ctx.Status.TotalPages.Store(1)
		ctx.markVisitedLink(sourceURL)
		crawlCtx, cancel := context.WithCancel(context.Background())
		ctx.crawlCtx = crawlCtx
		ctx.crawlCancel = cancel
		initialLinks := []LinkItem{maxLinksLinkItem(sourceURL, "/p1", sourceURL+"p1")}
		processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
			cancel()
			return nil
		}
		err := ctx.crawlWebFrontier(initialLinks, 1)
		if err == nil || !errors.Is(err, errCrawlAborted) {
			t.Fatalf("crawlWebFrontier error = %v, want errCrawlAborted", err)
		}
		if got := ctx.Status.TotalPages.Load(); got != 2 {
			t.Fatalf("TotalPages = %d, want 2 for the collected page", got)
		}
		if got := ctx.Status.TotalErrors.Load(); got != 1 {
			t.Fatalf("TotalErrors = %d, want 1", got)
		}
		if got := ctx.pageReservationCount(); got != 0 {
			t.Fatalf("reservation leak: %d", got)
		}
		diag := ctx.buildMaxLinksCompletionDiagnostics()
		if diag.StopReason != crawlStopReasonCancelled || diag.TruncatedByMaxLinks ||
			diag.EligibleUnattemptedDestinations != 0 {
			t.Fatalf("diagnostics = %+v, want cancelled without truncation", diag)
		}
	})

	t.Run("post-collection fence loss commits page and reports cancellation", func(t *testing.T) {
		const sourceURL = "https://post-collection-fence.example.test/"
		ctx := newMaxLinksTestContext(1402, sourceURL, 2, 1)
		ctx.Status.TotalPages.Store(1)
		ctx.markVisitedLink(sourceURL)
		crawlCtx, cancel := context.WithCancel(context.Background())
		ctx.crawlCtx = crawlCtx
		ctx.crawlCancel = cancel
		initialLinks := []LinkItem{maxLinksLinkItem(sourceURL, "/p1", sourceURL+"p1")}
		processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
			cancel()
			return markPostCollectionError(errCrawlFenced)
		}
		err := ctx.crawlWebFrontier(initialLinks, 1)
		if err == nil || !errors.Is(err, errCrawlFenced) {
			t.Fatalf("crawlWebFrontier error = %v, want errCrawlFenced", err)
		}
		if got := ctx.Status.TotalPages.Load(); got != 2 {
			t.Fatalf("TotalPages = %d, want 2 for the indexed page", got)
		}
		if got := ctx.Status.TotalErrors.Load(); got != 2 {
			t.Fatalf("TotalErrors = %d, want 2 (worker + terminal fence failure)", got)
		}
		if got := ctx.pageReservationCount(); got != 0 {
			t.Fatalf("reservation leak: %d", got)
		}
		diag := ctx.buildMaxLinksCompletionDiagnostics()
		if diag.StopReason != crawlStopReasonCancelled || diag.TruncatedByMaxLinks ||
			diag.EligibleUnattemptedDestinations != 0 {
			t.Fatalf("diagnostics = %+v, want cancelled without truncation", diag)
		}
	})

	t.Run("default fence failure on last job reports cancellation", func(t *testing.T) {
		const sourceURL = "https://default-fence.example.test/"
		ctx := newMaxLinksTestContext(1403, sourceURL, 2, 1)
		ctx.Status.TotalPages.Store(1)
		ctx.markVisitedLink(sourceURL)
		crawlCtx, cancel := context.WithCancel(context.Background())
		ctx.crawlCtx = crawlCtx
		ctx.crawlCancel = cancel
		initialLinks := []LinkItem{maxLinksLinkItem(sourceURL, "/p1", sourceURL+"p1")}
		processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
			cancel()
			return errCrawlFenced
		}
		err := ctx.crawlWebFrontier(initialLinks, 1)
		if err == nil || !errors.Is(err, errCrawlFenced) {
			t.Fatalf("crawlWebFrontier error = %v, want errCrawlFenced", err)
		}
		if got := ctx.Status.TotalPages.Load(); got != 1 {
			t.Fatalf("TotalPages = %d, want 1", got)
		}
		if got := ctx.pageReservationCount(); got != 0 {
			t.Fatalf("reservation leak: %d", got)
		}
		diag := ctx.buildMaxLinksCompletionDiagnostics()
		if diag.StopReason != crawlStopReasonCancelled || diag.TruncatedByMaxLinks {
			t.Fatalf("diagnostics = %+v, want cancelled", diag)
		}
	})

	t.Run("cancelled context with empty frontier returns cancelled", func(t *testing.T) {
		const sourceURL = "https://cancel-empty.example.test/"
		ctx := newMaxLinksTestContext(1404, sourceURL, 2, 1)
		ctx.Status.TotalPages.Store(1)
		crawlCtx, cancel := context.WithCancel(context.Background())
		ctx.crawlCtx = crawlCtx
		ctx.crawlCancel = cancel
		cancel()
		err := ctx.crawlWebFrontier(nil, 1)
		if err == nil || !errors.Is(err, errCrawlAborted) {
			t.Fatalf("crawlWebFrontier error = %v, want errCrawlAborted", err)
		}
		diag := ctx.buildMaxLinksCompletionDiagnostics()
		if diag.StopReason != crawlStopReasonCancelled || diag.TruncatedByMaxLinks {
			t.Fatalf("diagnostics = %+v, want cancelled", diag)
		}
	})
}

func TestMaxLinksNonPositiveWorkerCountStillCrawls(t *testing.T) {
	oldProcessJob := processJobForWorker
	t.Cleanup(func() { processJobForWorker = oldProcessJob })

	for _, workerCount := range []int{0, -1} {
		t.Run(fmt.Sprintf("workers_%d", workerCount), func(t *testing.T) {
			const sourceURL = "https://workers.example.test/"
			ctx := newMaxLinksTestContext(1501, sourceURL, 3, 1)
			ctx.Status.TotalPages.Store(1)
			ctx.markVisitedLink(sourceURL)
			initialLinks := []LinkItem{
				maxLinksLinkItem(sourceURL, "/p1", sourceURL+"p1"),
				maxLinksLinkItem(sourceURL, "/p2", sourceURL+"p2"),
			}
			processed := 0
			processJobForWorker = func(ctx *ProcessContext, id, target string, _ []LinkItem) error {
				processed++
				return nil
			}
			if err := ctx.crawlWebFrontier(initialLinks, workerCount); err != nil {
				t.Fatalf("crawlWebFrontier workers=%d: %v", workerCount, err)
			}
			if processed != 2 {
				t.Fatalf("processed = %d, want 2 despite workers=%d", processed, workerCount)
			}
			if got := ctx.Status.TotalPages.Load(); got != 3 {
				t.Fatalf("TotalPages = %d, want 3", got)
			}
			if got := ctx.pageReservationCount(); got != 0 {
				t.Fatalf("reservation leak: %d", got)
			}
		})
	}
}

type maxLinksReturnedDuringCollectDriver struct {
	*validationFlowDriver
	ctx             *ProcessContext
	pageSourceCalls int
	once            sync.Once
}

func (d *maxLinksReturnedDuringCollectDriver) FindElement(string, string) (vdi.WebElement, error) {
	return nil, errors.New("session returned during collection")
}

func (d *maxLinksReturnedDuringCollectDriver) PageSource() (string, error) {
	d.pageSourceCalls++
	if d.pageSourceCalls >= 2 {
		d.once.Do(func() { d.ctx.VDIReturned = true })
	}
	return d.validationFlowDriver.PageSource()
}

func TestMaxLinksRecursiveReturnedVDIAfterCollectionIsNoPage(t *testing.T) {
	ctx, baseDriver := validationFlowContext(0, "log_only")
	driver := &maxLinksReturnedDuringCollectDriver{validationFlowDriver: baseDriver, ctx: ctx}
	ctx.wd = driver
	ctx.Status = &Status{}
	ctx.Status.SetIdentity(0, 1601, "https://example.test/page")
	ctx.Status.PipelineRunning.Store(1)
	ctx.source.ID = 1601
	ctx.source.URL = "https://example.test/page"
	ctx.source.Restricted = 1
	ctx.config.Crawler.MaxLinks = 10
	ctx.config.Crawler.BrowsingMode = optBrowsingRecu
	ctx.config.Crawler.ResetCookiesPolicy = "never"
	ctx.crawlCtx = context.Background()
	ctx.visitedLinks = map[string]bool{}

	err := processJob(ctx, "test", "https://example.test/page", nil)
	if !errors.Is(err, errNoPageCollected) {
		t.Fatalf("processJob error = %v, want errNoPageCollected after returned VDI", err)
	}
	if !ctx.VDIReturned {
		t.Fatal("test did not toggle VDIReturned during collection")
	}
	if got := ctx.Status.TotalPages.Load(); got != 0 {
		t.Fatalf("TotalPages = %d, want 0 for returned-VDI collection", got)
	}
}
