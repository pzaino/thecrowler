package crawler

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
)

func TestVisitedLinkAdmissionConcurrentClaims(t *testing.T) {
	ctx := &ProcessContext{}
	const workers = 16
	const perWorker = 32
	var claimed atomic.Int64
	var duplicates atomic.Int64
	var wg sync.WaitGroup
	start := make(chan struct{})
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := 0; i < perWorker; i++ {
				url := fmt.Sprintf("https://concurrent.example/page/%d", i)
				ok, duplicate := ctx.claimVisitedLink(url)
				if ok {
					claimed.Add(1)
					ctx.markVisitedLink(url)
				} else if duplicate {
					duplicates.Add(1)
				}
			}
		}()
	}
	close(start)
	wg.Wait()
	if got := claimed.Load(); got != perWorker {
		t.Fatalf("claimed = %d, want %d", got, perWorker)
	}
	if got := duplicates.Load(); got != int64((workers-1)*perWorker) {
		t.Fatalf("duplicates = %d, want %d", got, (workers-1)*perWorker)
	}
}

func TestVisitedLinkPendingRollbackAndNormalization(t *testing.T) {
	ctx := &ProcessContext{}
	if claimed, duplicate := ctx.claimVisitedLink("https://example.test/a"); !claimed || duplicate {
		t.Fatalf("first claim = (%v,%v)", claimed, duplicate)
	}
	if claimed, duplicate := ctx.claimVisitedLink("https://example.test/a/"); claimed || !duplicate {
		t.Fatalf("pending duplicate claim = (%v,%v)", claimed, duplicate)
	}
	if !ctx.hasVisitedLinkMatching("https://example.test/a") {
		t.Fatal("pending claim was not treated as in-flight duplicate")
	}
	ctx.rollbackVisitedClaim("https://example.test/a")
	if ctx.isVisitedLink("https://example.test/a") {
		t.Fatal("rollback marked URL visited")
	}
	if claimed, duplicate := ctx.claimVisitedLink("https://example.test/a"); !claimed || duplicate {
		t.Fatalf("claim after rollback = (%v,%v)", claimed, duplicate)
	}
	ctx.markVisitedLink("https://example.test/a")
	if !ctx.isVisitedLink("https://EXAMPLE.test/a/") {
		t.Fatal("marked URL was not normalized")
	}
	if !ctx.hasVisitedLinkMatching("https://example.test/a") {
		t.Fatal("visited matching did not see normalized URL")
	}
	if claimed, duplicate := ctx.claimVisitedLink("https://example.test/a"); claimed || !duplicate {
		t.Fatalf("visited duplicate claim = (%v,%v)", claimed, duplicate)
	}
	ctx.markVisitedLinks("https://example.test/b", "https://example.test/c")
	for _, u := range []string{"https://example.test/b", "https://example.test/c"} {
		if !ctx.isVisitedLink(u) {
			t.Fatalf("%s not marked visited", u)
		}
	}
	ctx.clearVisitedLinks()
	if ctx.isVisitedLink("https://example.test/a") {
		t.Fatal("clear did not reset visited links")
	}
}

func TestVisitedLinkConcurrentReadWrite(t *testing.T) {
	ctx := &ProcessContext{}
	const iterations = 100
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				u := fmt.Sprintf("https://race.example/%d/%d", worker, i%10)
				ctx.claimVisitedLink(u)
				_ = ctx.hasVisitedLinkMatching(u)
				_ = ctx.isVisitedLink(u)
				if i%3 == 0 {
					ctx.rollbackVisitedClaim(u)
				} else {
					ctx.markVisitedLink(u)
				}
			}
		}(worker)
	}
	wg.Wait()
	if ctx.visitedLinks == nil || len(ctx.visitedLinks) == 0 {
		t.Fatal("no visited links recorded")
	}
}
