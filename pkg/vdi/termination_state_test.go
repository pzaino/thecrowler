package vdi

import (
	"errors"
	"sync"
	"testing"

	"github.com/go-auxiliaries/selenium"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
)

type terminationDriver struct {
	selenium.WebDriver
	currentErr error
	closeErr   error
	quitErr    error
}

func (d *terminationDriver) CurrentURL() (string, error) { return "", d.currentErr }
func (d *terminationDriver) Close() error                { return d.closeErr }
func (d *terminationDriver) Quit() error                 { return d.quitErr }
func (d *terminationDriver) SessionID() string           { return "termination-test" }

type terminationContext struct {
	mu         sync.Mutex
	wd         WebDriver
	closed     bool
	returned   bool
	verified   bool
	unsettled  bool
	quarantine string
	instance   SeleniumInstance
}

func (c *terminationContext) GetWebDriver() *WebDriver { return &c.wd }
func (c *terminationContext) GetConfig() *cfg.Config   { return &cfg.Config{} }
func (c *terminationContext) GetSource() *cdb.Source   { return &cdb.Source{ID: 1} }
func (c *terminationContext) GetVDIClosedFlag() *bool  { return &c.closed }
func (c *terminationContext) SetVDIClosedFlag(v bool)  { c.closed = v }
func (c *terminationContext) GetVDIOperationMutex() *sync.Mutex {
	return &c.mu
}
func (c *terminationContext) GetVDIReturnedFlag() *bool { return &c.returned }
func (c *terminationContext) SetVDIReturnedFlag(v bool) { c.returned = v }
func (c *terminationContext) GetVDIInstance() *SeleniumInstance {
	return &c.instance
}
func (c *terminationContext) GetVDIAbortError() error      { return nil }
func (c *terminationContext) VDITerminationVerified() bool { return c.verified }
func (c *terminationContext) MarkVDITerminationVerified()  { c.verified = true }
func (c *terminationContext) QuarantineSession(reason string) {
	c.quarantine = reason
}
func (c *terminationContext) QuarantineUnsettledSession(reason string) {
	c.unsettled = true
	c.quarantine = reason
}

func TestQuitSeleniumVerifiedDoesNotConvertAttemptIntoSuccess(t *testing.T) {
	driver := &terminationDriver{quitErr: errors.New("transport reset")}
	ctx := &terminationContext{wd: driver}
	if QuitSeleniumVerified(ctx) {
		t.Fatal("ambiguous quit was verified")
	}
	if QuitSeleniumVerified(ctx) {
		t.Fatal("second call treated a previously attempted cleanup as verified")
	}
}

func TestQuitSeleniumVerifiedMarksProvenTermination(t *testing.T) {
	driver := &terminationDriver{}
	ctx := &terminationContext{wd: driver}
	if !QuitSeleniumVerified(ctx) {
		t.Fatal("successful quit was not verified")
	}
	if !ctx.verified {
		t.Fatal("proven termination was not recorded")
	}
	if !QuitSeleniumVerified(ctx) {
		t.Fatal("idempotent verification after proven termination failed")
	}
}

func TestReturnVDIInstanceWithholdsUnverifiedTermination(t *testing.T) {
	driver := &terminationDriver{quitErr: errors.New("transport reset")}
	ctx := &terminationContext{wd: driver, instance: SeleniumInstance{Config: cfg.Selenium{Name: "vdi-1"}}}
	release := make(chan SeleniumInstance, 1)
	ReturnVDIInstance(nil, ctx, &ctx.instance, release)
	if len(release) != 0 {
		t.Fatal("unverified VDI was returned to the available pool")
	}
	if !ctx.unsettled || ctx.quarantine == "" {
		t.Fatalf("unverified termination was not quarantined: %+v", ctx)
	}
}

func TestReturnVDIInstanceReleasesExactlyOnceAfterVerification(t *testing.T) {
	driver := &terminationDriver{}
	ctx := &terminationContext{wd: driver, instance: SeleniumInstance{Config: cfg.Selenium{Name: "vdi-1"}}}
	release := make(chan SeleniumInstance, 2)
	ReturnVDIInstance(nil, ctx, &ctx.instance, release)
	ReturnVDIInstance(nil, ctx, &ctx.instance, release)
	if len(release) != 1 {
		t.Fatalf("released %d VDI instances, want 1", len(release))
	}
}
