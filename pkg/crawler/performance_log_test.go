package crawler

import (
	"testing"
	"time"

	"github.com/go-auxiliaries/selenium"
	"github.com/go-auxiliaries/selenium/log"
)

type performanceLogDriver struct {
	selenium.WebDriver
	entries []log.Message
}

func (d *performanceLogDriver) Log(log.Type) ([]log.Message, error) {
	return append([]log.Message(nil), d.entries...), nil
}

func perfMessage(at time.Time, body string) log.Message {
	return log.Message{Timestamp: at, Level: log.Info, Message: body}
}

func TestPerformanceLogSnapshotIngestsFreshEntriesAndDeduplicates(t *testing.T) {
	start := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	driver := &performanceLogDriver{entries: []log.Message{
		perfMessage(start, `{"message":{"method":"Network.requestWillBeSent"}}`),
		perfMessage(start.Add(time.Second), `{"message":{"method":"Network.responseReceived"}}`),
	}}
	ctx := &ProcessContext{wd: driver}

	first, ok := ctx.performanceLogSnapshot()
	if !ok || len(first) != 2 {
		t.Fatalf("first snapshot = %d, %v", len(first), ok)
	}

	// A driver that returns cumulative logs must not duplicate entries on a
	// second ingestion.
	second, ok := ctx.performanceLogSnapshot()
	if !ok || len(second) != 2 {
		t.Fatalf("second snapshot = %d, %v", len(second), ok)
	}

	// New events are appended even though the buffer is non-empty.
	driver.entries = append(driver.entries, perfMessage(start.Add(2*time.Second), `{"message":{"method":"Network.loadingFinished"}}`))
	third, ok := ctx.performanceLogSnapshot()
	if !ok || len(third) != 3 {
		t.Fatalf("third snapshot = %d, %v", len(third), ok)
	}

	// A navigation boundary drops the local entries but retains the dedupe
	// set, so a cumulative driver cannot resegment the previous page.
	ctx.clearPerformanceLogs()
	afterClear, ok := ctx.performanceLogSnapshot()
	if !ok || len(afterClear) != 0 {
		if len(afterClear) != 0 {
			t.Fatalf("cumulative events leaked across navigation boundary: %d", len(afterClear))
		}
	}

	driver.entries = append(driver.entries, perfMessage(start.Add(3*time.Second), `{"message":{"method":"Network.responseReceived","params":{"type":"Document"}}}`))
	afterNew, ok := ctx.performanceLogSnapshot()
	if !ok || len(afterNew) != 1 {
		t.Fatalf("new-boundary snapshot = %d, %v; want only the new event", len(afterNew), ok)
	}
}

func TestPerformanceLogDeduplicationRetentionIsBounded(t *testing.T) {
	store := &performanceLogStore{}
	base := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	for i := 0; i < performanceLogSeenLimit+500; i++ {
		store.appendUnique([]log.Message{perfMessage(base.Add(time.Duration(i)*time.Nanosecond), `{"message":{"method":"Network.requestWillBeSent"}}`)})
	}
	if len(store.seen) > performanceLogSeenLimit {
		t.Fatalf("seen map = %d, limit %d", len(store.seen), performanceLogSeenLimit)
	}
	if len(store.seenOrder) > performanceLogSeenLimit {
		t.Fatalf("seen order = %d, limit %d", len(store.seenOrder), performanceLogSeenLimit)
	}
	for key := range store.seen {
		if len(key) != 64 {
			t.Fatalf("dedupe key is not a compact digest: %q", key)
		}
	}
}
