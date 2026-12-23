package browser

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-auxiliaries/selenium"
)

type blockingNavigateDriver struct {
	selenium.WebDriver
	started chan struct{}
	release chan struct{}
	result  error
	gets    atomic.Int32
}

func (d *blockingNavigateDriver) Get(string) error {
	d.gets.Add(1)
	close(d.started)
	<-d.release
	return d.result
}

func TestNavigateUncertainPreservesCompletionHandleUntilRemoteReturns(t *testing.T) {
	driver := &blockingNavigateDriver{
		started: make(chan struct{}),
		release: make(chan struct{}),
		result:  errors.New("late remote failure"),
	}
	err := Navigate(context.Background(), driver, "https://example.test/slow", 20*time.Millisecond)
	if !errors.Is(err, ErrNavigationUncertain) {
		t.Fatalf("error = %v, want ErrNavigationUncertain", err)
	}
	var uncertain *UncertainNavigationError
	if !errors.As(err, &uncertain) {
		t.Fatalf("error type = %T, want *UncertainNavigationError", err)
	}
	if uncertain.Done() == nil || !uncertain.TimedOut || uncertain.Cause != nil {
		t.Fatalf("uncertain error = %+v", uncertain)
	}
	select {
	case <-uncertain.Done():
		t.Fatal("completion handle closed before wd.Get returned")
	default:
	}
	if _, ok := uncertain.RemoteError(); ok {
		t.Fatal("remote error available before wd.Get returned")
	}

	close(driver.release)
	select {
	case <-uncertain.Done():
	case <-time.After(time.Second):
		t.Fatal("completion handle did not close after wd.Get returned")
	}
	remoteErr, ok := uncertain.RemoteError()
	if !ok || remoteErr == nil || !strings.Contains(remoteErr.Error(), "late remote failure") {
		t.Fatalf("remote error = %v ok=%v, want late failure", remoteErr, ok)
	}
	if got := driver.gets.Load(); got != 1 {
		t.Fatalf("Get calls = %d, want 1", got)
	}
}

func TestNavigateCanceledUncertainPreservesCauseAndCompletion(t *testing.T) {
	driver := &blockingNavigateDriver{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		result <- Navigate(ctx, driver, "https://example.test/slow", time.Second)
	}()
	select {
	case <-driver.started:
	case <-time.After(time.Second):
		t.Fatal("navigation did not start")
	}
	cancel()
	var err error
	select {
	case err = <-result:
	case <-time.After(time.Second):
		t.Fatal("Navigate did not return on cancellation")
	}
	if !errors.Is(err, ErrNavigationUncertain) || !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want ErrNavigationUncertain + context.Canceled", err)
	}
	var uncertain *UncertainNavigationError
	if !errors.As(err, &uncertain) || uncertain.Done() == nil {
		t.Fatalf("error missing completion handle: %v", err)
	}
	close(driver.release)
	select {
	case <-uncertain.Done():
	case <-time.After(time.Second):
		t.Fatal("completion handle did not close after release")
	}
}
