// Package vdi is an abstraction layer for the Virtual Desktop Infrastructure (VDI) used by the Crowler.
package vdi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	selenium "github.com/go-auxiliaries/selenium"
	"github.com/go-auxiliaries/selenium/chrome"
	"github.com/go-auxiliaries/selenium/firefox"
	"github.com/go-auxiliaries/selenium/log"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
)

const (
	browserGpuDefault        = "--disable-gpu"
	browserJSDefault         = "--enable-javascript"
	browserStartMaxDefault   = "--start-maximized"
	browserWindowSizeDefault = "--window-size=1920,1080"
	browserExtensionsDefault = "--disable-extensions"
	browserSandboxDefault    = "--no-sandbox"
	browserInfoBarsDefault   = "--disable-infobars"
	browserPopupsDefault     = "--disable-popup-blocking"
	browserShmDefault        = "--disable-dev-shm-usage"

	// BrowserChrome represents the Chrome browser
	BrowserChrome = "chrome"
	// BrowserFirefox represents the Firefox browser
	BrowserFirefox = "firefox"
	// BrowserChromium represents the Chromium browser
	BrowserChromium = "chromium"

	// Error messages

	// VDIConnError is the error message for a connection error to the VDI
	VDIConnError = "connecting to the VDI: %v, retrying in %d seconds...\n"
)

var (
	browserSettingsMap = map[string]map[string]string{
		BrowserChrome: {
			"browserName":   BrowserChrome,
			"windowSize":    browserWindowSizeDefault, // Set the window size to 1920x1080
			"initialWindow": browserStartMaxDefault,   // (--start-maximized) Start with a maximized window
			"sandbox":       browserSandboxDefault,    // Bypass OS security model, necessary in some environments
			"infoBars":      browserInfoBarsDefault,   // Disables the "Chrome is being controlled by automated test software" infobar
			"extensions":    browserExtensionsDefault, // Disables extensions to get a cleaner browsing experience
			"popups":        browserPopupsDefault,     // Disable pop-up blocking (--disable-popup-blocking)
			"gpu":           browserGpuDefault,        // (--disable-gpu) Disable GPU hardware acceleration, if necessary
			"javascript":    browserJSDefault,         // (--enable-javascript) Enable JavaScript, which is typically enabled in real user browsers
			"headless":      "",                       // Run in headless mode (--headless)
			"incognito":     "",                       // Run in incognito mode
			"disableDevShm": browserShmDefault,        // Disable /dev/shm use
		},
		BrowserFirefox: {
			"browserName":   BrowserFirefox,
			"initialWindow": browserStartMaxDefault, // Start with a maximized window
			//"sandbox":       browserSandboxDefault,    // Bypass OS security model, necessary in some environments
			//"infoBars":      browserInfoBarsDefault,   // Disables the "Chrome is being controlled by automated test software" infobar
			"extensions": browserExtensionsDefault, // Disables extensions to get a cleaner browsing experience
			"popups":     browserPopupsDefault,     // Disable pop-up blocking
			//"gpu":           browserGpuDefault,        // Disable GPU hardware acceleration, if necessary
			"javascript": browserJSDefault, // Enable JavaScript, which is typically enabled in real user browsers
		},
		BrowserChromium: {
			"browserName":   BrowserChromium,
			"windowSize":    browserWindowSizeDefault, // Set the window size to 1920x1080
			"initialWindow": browserStartMaxDefault,   // Start with a maximized window
			"sandbox":       browserSandboxDefault,    // Bypass OS security model, necessary in some environments
			"infoBars":      browserInfoBarsDefault,   // Disables the "Chrome is being controlled by automated test software" infobar
			"extensions":    browserExtensionsDefault, // Disables extensions to get a cleaner browsing experience
			"popups":        browserPopupsDefault,     // Disable pop-up blocking
			"gpu":           browserGpuDefault,        // Disable GPU hardware acceleration, if necessary
			"javascript":    browserJSDefault,         // Enable JavaScript, which is typically enabled in real user browsers
			"headless":      "",                       // Run in headless mode
			"incognito":     "",                       // Run in incognito mode
			"disableDevShm": browserShmDefault,        // Disable /dev/shm use
		},
	}
)

// ByCSSSelector Abstract type for a ByCSSSelector
const ByCSSSelector = selenium.ByCSSSelector

// ByID Abstract type for a ByID
const ByID = selenium.ByID

// ByName Abstract type for a ByName
const ByName = selenium.ByName

// ByLinkText Abstract type for a ByLinkText
const ByLinkText = selenium.ByLinkText

// ByPartialLinkText Abstract type for a ByPartialLinkText
const ByPartialLinkText = selenium.ByPartialLinkText

// ByTagName Abstract type for a ByTagName
const ByTagName = selenium.ByTagName

// ByClassName Abstract type for a ByClassName
const ByClassName = selenium.ByClassName

// ByXPATH Abstract type for a ByXPATH
const ByXPATH = selenium.ByXPATH

// Condition is an Alias used to pass a function as a parameter
type Condition func(wd WebDriver) (bool, error)

// Status represents the status of the WebDriver
type Status = selenium.Status

// Capabilities represents the capabilities of the WebDriver
type Capabilities map[string]interface{}

// SameSite represents the SameSite attribute of a cookie
type SameSite string

// Cookie represents a cookie
type Cookie = selenium.Cookie

// KeyAction represents a key action
type KeyAction map[string]interface{}

// PointerType represents the type of pointer
type PointerType string

// PointerAction represents a pointer action
type PointerAction map[string]interface{}

// PrintArgs represents the arguments for the Print method
type PrintArgs = selenium.PrintArgs

// WebDriver Abstract type for a WebDriver
type WebDriver = selenium.WebDriver

// WebElement Abstract type for a WebElement
type WebElement = selenium.WebElement

// Service Abstract type for a Service
type Service = selenium.Service

// Pool is a pool of VDI instances
type Pool struct {
	mu     sync.Mutex
	slot   []SeleniumInstance
	busy   map[int]bool // or status flags
	leases map[int]*Lease
	wakeup chan struct{}
}

// Lease represents exclusive ownership of one VDI pool slot.
//
// Index and VDIName identify the acquired slot. Call Release when the VDI is no
// longer needed; repeated calls are safe.
type Lease struct {
	Index   int
	VDIName string

	pool        *Pool
	index       int
	vdiName     string
	releaseOnce sync.Once
	releaseErr  error
}

// Init initializes the VDI pool
func (p *Pool) Init(size int) {
	p.mu.Lock()
	defer p.mu.Unlock()

	//p.slot = make([]SeleniumInstance, size)
	p.busy = make(map[int]bool, size)
	p.leases = make(map[int]*Lease, size)
	p.wakeup = make(chan struct{})
	for i := 0; i < size; i++ {
		p.busy[i] = false
	}
	cmn.DebugMsg(cmn.DbgLvlInfo, "VDI pool initialized with %d instances", size)
}

// NewPool creates a new pool of VDI instances
func NewPool(size int) *Pool {
	p := &Pool{}
	p.Init(size)
	return p
}

// Add adds a new VDI instance to the pool
func (p *Pool) Add(instance SeleniumInstance) error {
	if p == nil {
		return fmt.Errorf("pool is nil")
	}
	if instance.Config.Host == "" {
		return fmt.Errorf("VDI instance host is empty")
	}
	if instance.Config.Port == 0 {
		return fmt.Errorf("VDI instance port is empty")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ensureStateLocked()
	p.slot = append(p.slot, instance)
	p.busy[len(p.slot)-1] = false
	p.signalLocked()
	return nil
}

// Remove removes a VDI instance from the pool
func (p *Pool) Remove(index int) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if index >= 0 && index < len(p.slot) {
		p.slot = append(p.slot[:index], p.slot[index+1:]...)
		delete(p.busy, index)
		cmn.DebugMsg(cmn.DbgLvlDebug2, "VDI instance removed from the pool")
	} else {
		cmn.DebugMsg(cmn.DbgLvlError, "Invalid index for VDI instance removal: %d", index)
	}
}

// Get returns a a reference to a VDI instance in the pool
func (p *Pool) Get(index int) (*SeleniumInstance, error) {
	if p == nil {
		return nil, fmt.Errorf("pool is nil")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if index >= 0 && index < len(p.slot) {
		return &p.slot[index], nil
	}
	return nil, fmt.Errorf("invalid index for VDI instance: %d", index)
}

// Stop will stop the specified VDI instance
func (p *Pool) Stop(index int) error {
	if p == nil {
		return fmt.Errorf("pool is nil")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if index >= 0 && index < len(p.slot) {
		if p.slot[index].Service != nil {
			err := p.slot[index].Service.Stop()
			if err != nil {
				cmn.DebugMsg(cmn.DbgLvlError, "stopping Selenium: %v", err)
			}
			cmn.DebugMsg(cmn.DbgLvlInfo, "Selenium stopped successfully.")
		}
	}
	return nil
}

// StopAll will stop all VDI instances in the pool
func (p *Pool) StopAll() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.slot {
		if p.slot[i].Service != nil {
			err := p.slot[i].Service.Stop()
			if err != nil {
				cmn.DebugMsg(cmn.DbgLvlError, "stopping Selenium: %v", err)
			}
			cmn.DebugMsg(cmn.DbgLvlInfo, "Selenium stopped successfully.")
		}
	}
	cmn.DebugMsg(cmn.DbgLvlInfo, "All Selenium instances stopped successfully.")
}

// Size returns the size of the pool
func (p *Pool) Size() int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.slot)
}

// AcquireContext acquires a VDI instance from the pool based on the provided
// comma-separated list of allowed VDI names. An empty list allows any valid
// instance. If every matching instance is busy, AcquireContext waits until the
// context is canceled or a matching instance is released.
func (p *Pool) AcquireContext(ctx context.Context, allowedNames string) (*Lease, SeleniumInstance, error) {
	if p == nil {
		return nil, SeleniumInstance{}, fmt.Errorf("acquire failed, pool is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, SeleniumInstance{}, err
	}

	allowedNames = strings.TrimSpace(allowedNames)
	allowed := splitAllowedNames(allowedNames)
	cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-VDI-Acquire] Trying to acquire VDI: %s", allowedNames)

	for {
		p.mu.Lock()
		p.ensureStateLocked()

		if err := ctx.Err(); err != nil {
			p.mu.Unlock()
			return nil, SeleniumInstance{}, err
		}

		matchingInstance := false
		for i := range p.slot {
			instance := p.slot[i]
			if instance.Config.Host == "" || instance.Config.Port == 0 {
				cmn.DebugMsg(cmn.DbgLvlError, "VDI instance %d is not initialized", i)
				continue
			}
			if !nameAllowed(instance.Config.Name, allowed) {
				continue
			}

			matchingInstance = true
			if p.busy[i] {
				continue
			}

			lease := &Lease{
				Index:   i,
				VDIName: instance.Config.Name,
				pool:    p,
				index:   i,
				vdiName: instance.Config.Name,
			}
			p.busy[i] = true
			p.leases[i] = lease
			p.mu.Unlock()
			return lease, instance, nil
		}

		if !matchingInstance {
			p.mu.Unlock()
			return nil, SeleniumInstance{}, fmt.Errorf("acquire failed, no matching VDI available out of %d slots", len(p.slot))
		}

		wakeup := p.wakeup
		p.mu.Unlock()
		cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-Acquire] No matching VDI instances available in the pool, waiting...")

		select {
		case <-ctx.Done():
			return nil, SeleniumInstance{}, ctx.Err()
		case <-wakeup:
		}
	}
}

// Acquire acquires a VDI instance using a background context. It is retained
// for compatibility with callers that release instances by index and name.
func (p *Pool) Acquire(allowedNames string) (int, SeleniumInstance, error) {
	lease, instance, err := p.AcquireContext(context.Background(), allowedNames)
	if err != nil {
		return -1, SeleniumInstance{}, err
	}
	return lease.Index, instance, nil
}

// Release relinquishes this lease. It is safe to call Release more than once.
// A stale or altered lease cannot release a slot owned by another acquisition.
func (l *Lease) Release() error {
	if l == nil || l.pool == nil {
		return nil
	}

	l.releaseOnce.Do(func() {
		l.releaseErr = l.release()
	})
	return l.releaseErr
}

func (l *Lease) release() error {
	p := l.pool
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ensureStateLocked()

	if l.Index != l.index || !strings.EqualFold(strings.TrimSpace(l.VDIName), strings.TrimSpace(l.vdiName)) {
		return fmt.Errorf("release failed, lease identity was modified")
	}
	if l.index < 0 || l.index >= len(p.slot) {
		return fmt.Errorf("release failed, invalid VDI index: %d", l.index)
	}
	if !strings.EqualFold(strings.TrimSpace(l.vdiName), strings.TrimSpace(p.slot[l.index].Config.Name)) {
		return fmt.Errorf("release failed, VDI name %q does not match slot %d", l.vdiName, l.index)
	}

	active, ok := p.leases[l.index]
	if !ok {
		return nil
	}
	if active != l {
		return fmt.Errorf("release failed, VDI slot %d is owned by another lease", l.index)
	}

	p.releaseLocked(l.index)
	return nil
}

// Release releases a VDI instance acquired through the compatibility Acquire
// method. The supplied name may be the acquired name or the original allowed
// name list, but Release never redirects the request to another pool index.
func (p *Pool) Release(index int, vdiName string) {
	if p == nil {
		return
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	p.ensureStateLocked()

	cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-Release] Received request to release VDI instance with index %d and name '%s' back to pool", index, vdiName)
	if index < 0 || index >= len(p.slot) {
		return
	}
	if strings.TrimSpace(vdiName) != "" && !nameAllowed(p.slot[index].Config.Name, splitAllowedNames(vdiName)) {
		return
	}
	if _, ok := p.leases[index]; !ok {
		return
	}

	p.releaseLocked(index)
}

func (p *Pool) ensureStateLocked() {
	if p.busy == nil {
		p.busy = make(map[int]bool, len(p.slot))
	}
	if p.leases == nil {
		p.leases = make(map[int]*Lease, len(p.slot))
	}
	if p.wakeup == nil {
		p.wakeup = make(chan struct{})
	}
}

func (p *Pool) releaseLocked(index int) {
	cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-Release] Releasing VDI instance '%s' with index %d back to pool", p.slot[index].Config.Name, index)
	delete(p.leases, index)
	p.busy[index] = false
	p.signalLocked()
}

func (p *Pool) signalLocked() {
	close(p.wakeup)
	p.wakeup = make(chan struct{})
}

func splitAllowedNames(allowedNames string) []string {
	if strings.TrimSpace(allowedNames) == "" {
		return nil
	}

	names := strings.Split(allowedNames, ",")
	for i := range names {
		names[i] = strings.TrimSpace(names[i])
	}
	return names
}

func nameAllowed(name string, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	name = strings.TrimSpace(name)
	for _, allowedName := range allowed {
		if strings.EqualFold(allowedName, name) {
			return true
		}
	}
	return false
}

// This is a special implementation for internal use-only
func checkAvailable(p *Pool) int {
	if p == nil {
		return -1
	}

	available := 0
	for _, busy := range p.busy {
		if !busy {
			available++
		}
	}
	return available
}

// Available returns the number of available VDI instances in the pool
func (p *Pool) Available() int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	return checkAvailable(p)
}

// SeleniumInstance holds a Selenium service and its configuration
type SeleniumInstance struct {
	Service *Service
	Config  cfg.Selenium
	//Mutex   *sync.Mutex
}

// ProcessContextInterface abstracts the necessary methods required by ConnectVDI.
type ProcessContextInterface interface {
	GetWebDriver() *WebDriver
	GetConfig() *cfg.Config // Assuming Config is a struct used inside ProcessContext
	GetSource() *cdb.Source // Assuming Source is a struct used inside ProcessContext
	GetVDIClosedFlag() *bool
	SetVDIClosedFlag(bool)
	GetVDIOperationMutex() *sync.Mutex
	GetVDIReturnedFlag() *bool
	SetVDIReturnedFlag(bool)
	GetVDIInstance() *SeleniumInstance
	GetVDIAbortError() error
}

// EffectiveProxyProvider is an optional narrow interface implemented by the
// crawler's per-source ProcessContext. When the source-start hook has already
// resolved and validated a proxy, ConnectVDI must use that exact value rather
// than resolving a second time.
type EffectiveProxyProvider interface {
	GetEffectiveProxy() (string, bool)
	GetEffectiveProxySource() string
}

// WebDriverToSeleniumWebDriver converts a VDI WebDriver to a Selenium WebDriver
func WebDriverToSeleniumWebDriver(wd WebDriver) selenium.WebDriver {
	return wd
}

// SeleniumWebDriverToVDIWebDriver converts a Selenium WebDriver to a VDI WebDriver
func SeleniumWebDriverToVDIWebDriver(wd selenium.WebDriver) WebDriver {
	return wd
}

// WebElementToSeleniumWebElement converts a VDI WebElement to a Selenium WebElement
func WebElementToSeleniumWebElement(we WebElement) selenium.WebElement {
	return we
}

// SeleniumWebElementToVDIWebElement converts a Selenium WebElement to a VDI WebElement
func SeleniumWebElementToVDIWebElement(we selenium.WebElement) WebElement {
	return we
}

// NewVDIService is responsible for initializing Selenium Driver
// The commented out code could be used to initialize a local Selenium server
// instead of using only a container based one. However, I found that the container
// based Selenium server is more stable and reliable than the local one.
// and it's obviously easier to setup and more secure.
func NewVDIService(c cfg.Selenium) (*Service, error) {
	cmn.DebugMsg(cmn.DbgLvlInfo, "Configuring Selenium...")
	var service *Service

	if strings.TrimSpace(c.Host) == "" {
		c.Host = "selenium"
	}

	protocol := cfg.SeleniumEndpointScheme(c.SSLMode)

	var err error
	var retries int
	if c.UseService {
		for {
			service, err = selenium.NewSeleniumService(fmt.Sprintf(protocol+"://"+c.Host+":%d/wd/hub", c.Port), c.Port)
			if err == nil {
				cmn.DebugMsg(cmn.DbgLvlInfo, "Selenium service started successfully.")
				break
			}
			cmn.DebugMsg(cmn.DbgLvlError, "starting Selenium service: %v", err)
			cmn.DebugMsg(cmn.DbgLvlDebug, "Check if Selenium is running on host '%s' at port '%d' and if that host is reachable from the system that is running thecrowler engine.", c.Host, c.Port)
			cmn.DebugMsg(cmn.DbgLvlInfo, "Retrying in 5 seconds...")
			retries++
			if retries > 5 {
				cmn.DebugMsg(cmn.DbgLvlError, "Exceeded maximum retries. Exiting...")
				break
			}
			time.Sleep(5 * time.Second)
		}
	}

	if err == nil {
		cmn.DebugMsg(cmn.DbgLvlInfo, "Selenium server started successfully.")
	}
	return service, err
}

// StopSelenium Stops the Selenium server instance (if local)
func StopSelenium(sel *selenium.Service) error {
	if sel == nil {
		return errors.New("selenium service is not running")
	}
	// Stop the Selenium vdi.WebDriver server instance
	err := sel.Stop()
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "stopping Selenium: %v", err)
	} else {
		cmn.DebugMsg(cmn.DbgLvlInfo, "Selenium stopped successfully.")
	}
	return err
}

// ResetVDI resets the Selenium WebDriver and reinitializes the session with a fresh instance
// ResetVDI restarts the Selenium session for the current VDI instance only
func ResetVDI(ctx ProcessContextInterface, browserType int) error {
	if ctx == nil {
		return fmt.Errorf("ProcessContext is nil")
	}

	ctx.GetVDIOperationMutex().Lock()
	defer ctx.GetVDIOperationMutex().Unlock()

	// get current session
	vdi := ctx.GetWebDriver()

	if vdi != nil && *vdi != nil {
		// Drop the tracked identity-script registration for the outgoing
		// session (bookkeeping only; the session itself is ending).
		forgetIdentityScript((*vdi).SessionID())
		// Quit current session
		_ = (*vdi).Close()
		_ = (*vdi).Quit()
	}

	instance := ctx.GetVDIInstance()

	if instance == nil {
		return fmt.Errorf("ResetVDI: SeleniumInstance is nil")
	}

	// Stop the current service
	/*
		if instance.Service != nil {
			err := instance.Service.Stop()
			if err != nil {
				cmn.DebugMsg(cmn.DbgLvlError, "ResetVDI: failed to stop Selenium service: %v", err)
			}
		}

		// Start new Selenium service
		service, err := NewVDIService(instance.Config)
		if err != nil {
			return fmt.Errorf("ResetVDI: failed to start Selenium service: %v", err)
		}
		instance.Service = service
	*/

	// Reconnect WebDriver
	wd, err := ConnectVDI(ctx, *instance, browserType)
	if err != nil {
		return fmt.Errorf("ResetVDI: failed to reconnect to VDI: %v", err)
	}

	*ctx.GetWebDriver() = wd
	ctx.SetVDIClosedFlag(false)
	ctx.SetVDIReturnedFlag(false)

	return nil
}

type ProxySettings struct {
	ProxyURL  string
	ProxyUser string
	ProxyPass string
}

var seleniumHTTPClientOnce sync.Once

func configureSeleniumHTTPClient(sessionCreationTimeout time.Duration) {
	seleniumHTTPClientOnce.Do(func() {
		client := selenium.HTTPClient
		if client == nil {
			client = http.DefaultClient
		}

		baseTransport := client.Transport
		if baseTransport == nil {
			baseTransport = http.DefaultTransport
		}

		clonedClient := *client
		clonedClient.Transport = &seleniumTransport{
			base:                   baseTransport,
			sessionCreationTimeout: sessionCreationTimeout,
		}

		selenium.HTTPClient = &clonedClient
	})
}

func waitForVDIRetry(ctx ProcessContextInterface, delay time.Duration) error {
	if abortErr := ctx.GetVDIAbortError(); abortErr != nil {
		return abortErr
	}

	timer := time.NewTimer(delay)
	ticker := time.NewTicker(250 * time.Millisecond)

	defer timer.Stop()
	defer ticker.Stop()

	for {
		select {
		case <-timer.C:
			return nil

		case <-ticker.C:
			if abortErr := ctx.GetVDIAbortError(); abortErr != nil {
				return abortErr
			}
		}
	}
}

// baseBrowserArgs returns the launch arguments derived from
// browserSettingsMap for the given Selenium browser type.
//
// Preservation note: the map key is lowercase "windowSize".
// The previous lookup used "WindowSize", which never matched, so
// --window-size=1920,1080 was silently dropped for Chrome/Chromium. Only the
// key spelling is corrected; the map contents and selection semantics are
// unchanged.
func baseBrowserArgs(selType string) []string {
	var args []string
	keys := []string{"windowSize", "initialWindow", "gpu", "headless", "javascript", "incognito"}
	for _, key := range keys {
		if value, ok := browserSettingsMap[selType][key]; ok && value != "" {
			args = append(args, value)
		}
	}
	return args
}

// chromeDisabledFeaturesValue returns the single comma-joined value for the
// Chromium --disable-features switch, preserving every feature the
// configuration intends to disable.
//
// Preservation note: the previous code appended up to four
// separate --disable-features flags (UserAgentClientHint, Battery,
// IsolateOrigins/site-per-process, SameSiteByDefaultCookies). Chromium honors
// a single value per switch, so only the last flag took effect and the rest
// were silently lost. The union of intended features is unchanged; only the
// encoding is corrected to one flag.
func chromeDisabledFeaturesValue(resetCookiesPolicy string, noThirdPartyCookies bool) string {
	features := []string{"UserAgentClientHint", "Battery"}
	if resetCookiesPolicy != "" && resetCookiesPolicy != "none" {
		features = append(features, "IsolateOrigins", "site-per-process")
		if noThirdPartyCookies {
			features = append(features, "SameSiteByDefaultCookies")
		}
	}
	return strings.Join(features, ",")
}

// chromeBlinkSettingsValue returns the single comma-joined value for the
// Chromium --blink-settings switch, preserving all four resource policies.
//
// Preservation note: the previous code appended four separate
// --blink-settings flags, so only the last one (PluginsEnabled) took effect.
// Key spellings are kept exactly as configured; validity of individual keys
// against the pinned Chromium is covered by real-browser integration
// validation, not asserted here.
func chromeBlinkSettingsValue(requestImages, requestCSS, requestScripts, requestPlugins bool) string {
	return fmt.Sprintf("imagesEnabled=%t,CSSImagesEnabled=%t,JavaScriptEnabled=%t,PluginsEnabled=%t",
		requestImages, requestCSS, requestScripts, requestPlugins)
}

// resolveEffectiveProxyURL applies the existing source-vs-VDI proxy
// precedence without changing its semantics: an absent source key (ok=false,
// including source-JSON unmarshal failure at the caller) or an empty source
// value inherits the VDI default; the exact sentinel "no_proxy" forces a
// direct connection; otherwise the trimmed source value wins.
func resolveEffectiveProxyURL(sourceProxy string, ok bool, vdiProxy string) string {
	if !ok {
		return vdiProxy
	}
	trimmed := strings.TrimSpace(sourceProxy)
	if trimmed == "" {
		return vdiProxy
	}
	if trimmed == "no_proxy" {
		return ""
	}
	return trimmed
}

// proxyBypassList returns the hosts that bypass the proxy: always
// localhost, plus the detected local network when available. Shared by the
// Chromium CLI bypass flag and the Firefox proxy capability so both agree.
func proxyBypassList() []string {
	bypass := []string{"localhost"}
	if localNet, err := cmn.DetectLocalNetwork(); err == nil && strings.TrimSpace(localNet) != "" {
		bypass = append(bypass, localNet)
	}
	return bypass
}

// firefoxProxyCapability converts a downstream proxy listener URL into
// the W3C WebDriver proxy capability expected by Firefox/geckodriver.
//
// MicroProxy handles upstream authentication and routing. The browser
// connects only to the configured downstream listener.
//
// A nil capability means direct browsing; invalid proxy configurations
// return an error instead of silently falling back to a direct connection.
func firefoxProxyCapability(effectiveProxy string) (*selenium.Proxy, error) {
	effectiveProxy = strings.TrimSpace(effectiveProxy)
	if effectiveProxy == "" {
		return nil, nil
	}

	parsed, err := url.Parse(effectiveProxy)
	if err != nil {
		return nil, fmt.Errorf("invalid Firefox proxy URL")
	}

	// No browser-side proxy authentication.
	if parsed.User != nil {
		return nil, fmt.Errorf("Firefox proxy listener must not require authentication")
	}

	// The proxy configuration must identify a listener, not an HTTP resource.
	if parsed.Hostname() == "" ||
		parsed.Path != "" ||
		parsed.RawQuery != "" ||
		parsed.Fragment != "" {
		return nil, fmt.Errorf("invalid Firefox proxy listener endpoint")
	}

	port, err := strconv.Atoi(parsed.Port())
	if err != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("invalid Firefox proxy listener port")
	}

	// W3C WebDriver expects host:port, not scheme://host:port.
	// JoinHostPort also handles IPv6 addresses correctly.
	address := net.JoinHostPort(parsed.Hostname(), strconv.Itoa(port))

	proxy := &selenium.Proxy{
		Type:    selenium.Manual,
		NoProxy: proxyBypassList(),
	}

	switch strings.ToLower(parsed.Scheme) {
	case "http":
		// An HTTP forward proxy can handle both HTTP requests
		// and HTTPS destinations through CONNECT.
		proxy.HTTP = address
		proxy.SSL = address

	case "socks5":
		proxy.SOCKS = address
		proxy.SOCKSVersion = 5

	default:
		return nil, fmt.Errorf(
			"unsupported Firefox proxy listener scheme %q",
			parsed.Scheme,
		)
	}

	return proxy, nil
}

// customSeleniumProxyURL returns the per-source proxy override merged from
// custom.vdi for the VDI with the given name, or "" when absent.
// The merge is positional, so the leased instance is matched by name against
// the current process configuration; a missing name (or empty process list)
// safely yields no override. Callers treat "" as "no override".
func customSeleniumProxyURL(processCfg cfg.Config, vdiName string) string {
	vdiName = strings.TrimSpace(vdiName)
	if vdiName == "" {
		return ""
	}
	for _, sel := range processCfg.Selenium {
		if strings.TrimSpace(sel.Name) == vdiName {
			return strings.TrimSpace(sel.ProxyURL)
		}
	}
	return ""
}

// effectiveSessionProxy composes the three legacy proxy layers without
// changing their individual semantics: the top-level source proxy_url wins
// when present (value or no_proxy sentinel); otherwise the merged custom.vdi
// override applies; otherwise the VDI default. An unparseable source document
// behaves like an absent top-level key.
//
// It is a compatibility wrapper around the single shared resolver in
// pkg/config; the source-start sticky hook and ConnectVDI use the same
// precedence code.
func effectiveSessionProxy(sourceProxy string, sourceOK bool, customProxy, vdiProxy string) string {
	customProxy = strings.TrimSpace(customProxy)
	resolution, err := cfg.ResolveEffectiveProxy(cfg.EffectiveProxyInput{
		LegacyProxy:        sourceProxy,
		LegacyProxyPresent: sourceOK,
		CustomProxy:        customProxy,
		CustomProxyPresent: customProxy != "",
		VDIProxy:           vdiProxy,
	})
	if err != nil {
		return ""
	}
	return resolution.URL
}

// redactProxyURL removes authentication secrets from a proxy URL for
// diagnostics: "http://user:pass@host:port" becomes
// "http://***@host:port". Scheme, host, port, and path are preserved so logs
// stay useful, including for misconfigured values (an operator must see a
// malformed value to fix it). Only userinfo-shaped credentials are scrubbed;
// values with "@" but no usable host yield a fixed placeholder (never the
// secret).
func redactProxyURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if at := strings.LastIndex(trimmed, "@"); at >= 0 {
		host := trimmed[at+1:]
		if host == "" || strings.ContainsAny(host, " \t") {
			return "redacted-invalid-proxy"
		}
		if scheme := strings.Index(trimmed, "://"); scheme >= 0 && scheme < at {
			return trimmed[:scheme+3] + "***@" + host
		}
		return "***@" + host
	}
	return trimmed
}

// redactProxyArgs copies args with --proxy-server values redacted.
func redactProxyArgs(args []string) []string {
	if args == nil {
		return nil
	}
	const prefix = "--proxy-server="
	out := make([]string, len(args))
	for i, a := range args {
		if strings.HasPrefix(a, prefix) {
			out[i] = prefix + redactProxyURL(strings.TrimPrefix(a, prefix))
		} else {
			out[i] = a
		}
	}
	return out
}

// redactedCapabilities returns a copy of caps with proxy credentials
// scrubbed from browser arguments, for debug logging. The input
// map and nested option structs are never mutated.
func redactedCapabilities(caps selenium.Capabilities) selenium.Capabilities {
	if caps == nil {
		return nil
	}
	out := make(selenium.Capabilities, len(caps))
	for k, v := range caps {
		out[k] = v
	}
	if cc, ok := out[chrome.CapabilitiesKey].(chrome.Capabilities); ok {
		cc.Args = redactProxyArgs(cc.Args)
		out[chrome.CapabilitiesKey] = cc
	}
	if cc, ok := out[chrome.DeprecatedCapabilitiesKey].(chrome.Capabilities); ok {
		cc.Args = redactProxyArgs(cc.Args)
		out[chrome.DeprecatedCapabilitiesKey] = cc
	}
	if fc, ok := out[firefox.CapabilitiesKey].(firefox.Capabilities); ok {
		fc.Args = redactProxyArgs(fc.Args)
		out[firefox.CapabilitiesKey] = fc
	}
	return out
}

// buildChromeCapabilities assembles goog:chromeOptions with ExcludeSwitches
// at the capability level, where ChromeDriver reads it.
//
// Preservation note: "excludeSwitches" was previously placed
// inside the prefs dictionary, where ChromeDriver ignores it, so
// --enable-automation was never excluded. "useAutomationExtension" has no
// supported equivalent in this Selenium binding (go-auxiliaries/selenium
// v0.9.10 chrome.Capabilities exposes only ExcludeSwitches) or in modern
// ChromeDriver, so it is dropped from prefs where it was inert. The
// automation-hiding intent is preserved through ExcludeSwitches together
// with the existing --disable-blink-features=AutomationControlled flag.
func buildChromeCapabilities(args []string, prefs map[string]interface{}) chrome.Capabilities {
	return chrome.Capabilities{
		Args:            args,
		ExcludeSwitches: []string{"enable-automation"},
		W3C:             true,
		Prefs:           prefs,
	}
}

// buildLaunchArgs assembles the browser command-line arguments for a VDI
// session. It is a pure function of its inputs (apart from the local-network
// probe used for the proxy bypass list) so launch-argument defects can be
// covered by unit tests without a live Selenium server.
//
// Preservation notes: every previously emitted
// capability is still emitted. Changed encodings only:
//   - window size now resolves via baseBrowserArgs (case fix);
//   - one --disable-features flag (union preserved);
//   - one --blink-settings flag (all four policies preserved);
//   - the --proxy-server flag uses the resolved effective proxy;
//   - exact-duplicate flags (--disable-webrtc, --disable-plugins,
//     --disable-extensions) appear once;
//   - the two --host-resolver-rules flags are removed (MAP * <ip> rewrites
//     every hostname to a fixed destination instead of selecting a resolver,
//     and the second entry was malformed); --dns-prefetch-disable is retained
//     and proxy egress still carries DNS when configured.
func buildLaunchArgs(browser, selType, userAgent string, crawler cfg.Crawler, effectiveProxy string) []string {
	var args []string

	// Base map entries (window size, maximized, gpu, headless, javascript,
	// incognito).
	args = append(args, baseBrowserArgs(selType)...)

	// User agent.
	args = append(args, "--user-agent="+userAgent)

	if browser == BrowserChrome || browser == BrowserChromium {
		// Private browsing is the historical default and stays opt-out per
		// source through crawling_config.incognito. The flag is Chrome/
		// Chromium-only; Firefox never receives it.
		if crawler.EffectiveIncognito() {
			args = append(args, "--incognito") // Run in incognito mode
		}
		args = append(args, "--disable-client-side-phishing-detection") // Disable client-side phishing detection
		args = append(args, "--disable-component-update")               // Disable component updates
		args = append(args, "--no-first-run")
	}

	// Proxy settings use the resolved effective proxy (the previous code
	// resolved the per-source value but then emitted the VDI-global string
	// in the flag). Chromium-family browsers take it as
	// CLI flags; Firefox has no --proxy-server switch, so it receives the
	// standard W3C proxy capability instead (see the firefox branch and
	// firefoxProxyCapability).
	if effectiveProxy != "" && browser != BrowserFirefox {
		args = append(args, "--proxy-server="+effectiveProxy)
		args = append(args, "--force-proxy-for-all")
		args = append(args, "--proxy-bypass-list="+strings.Join(proxyBypassList(), ","))
	}

	// General settings
	if browser == BrowserChrome || browser == BrowserChromium {
		args = append(args, "--disable-software-rasterizer")
		args = append(args, "--use-fake-ui-for-media-stream")
	}

	// Avoid funny localizations/detections
	if browser == BrowserChrome || browser == BrowserChromium {
		// DNS privacy: prefetch disabling is retained. The previous pair of
		// --host-resolver-rules flags is intentionally not emitted (see the
		// function documentation). Proxy egress carries DNS when a proxy is
		// configured, system DNS otherwise.
		args = append(args, "--dns-prefetch-disable")

		// Reduce geolocation leaks
		args = append(args, "--disable-geolocation")
		args = append(args, "--disable-notifications")
		args = append(args, "--disable-quic")
		args = append(args, "--disable-blink-features=AutomationControlled")

		// Reduce Hardware fingerprinting
		args = append(args, "--override-hardware-concurrency=4")
		args = append(args, "--override-device-memory=4")

		// Reduce Browser fingerprinting
		args = append(args, "--disable-infobars")
		args = append(args, "--disable-extensions")
		args = append(args, "--disable-plugins")
		args = append(args, "--disable-plugins-discovery")
		args = append(args, "--disable-peer-to-peer")

		// Disable WebRTC
		args = append(args, "--disable-rtc-smoothness-algorithm")
		args = append(args, "--disable-webrtc")
		args = append(args, "--force-webrtc-ip-handling-policy=disable_non_proxied_udp")
		args = append(args, "--webrtc-ip-handling-policy=default_public_interface_only")
		args = append(args, "--webrtc-max-cpu-consumption-percentage=1")
		args = append(args, "--disable-webrtc-multiple-routes")
		args = append(args, "--disable-webrtc-hw-encoding")
		args = append(args, "--disable-webrtc-hw-decoding")
		args = append(args, "--disable-webrtc-encryption")

		// Disable WebUSB
		args = append(args, "--disable-webusb")

		// Disable WebBluetooth
		args = append(args, "--disable-web-bluetooth")

		args = append(args, "--disable-popup-blocking")

		// Ensure Screen Resolution is correct
		args = append(args, "--force-device-scale-factor=1")

		// Enable/Disable JavaScript, Images, CSS, and Plugins requests
		// based on user's configuration (single flag; all four preserved).
		args = append(args, "--blink-settings="+chromeBlinkSettingsValue(
			crawler.RequestImages, crawler.RequestCSS, crawler.RequestScripts, crawler.RequestPlugins))

		// Reduce Cookie based tracking
		if crawler.ResetCookiesPolicy != "" && crawler.ResetCookiesPolicy != "none" {
			args = append(args, "--disable-site-isolation-trials")
		}
		// Single --disable-features flag (union of intended disables).
		args = append(args, "--disable-features="+chromeDisabledFeaturesValue(
			crawler.ResetCookiesPolicy, crawler.NoThirdPartyCookies))

		// Disable video auto-play:
		//args = append(args, "--autoplay-policy=user-required") // this option does't work and cause chrome/chromium to crash
	}

	// Append logging settings if available
	args = append(args, "--enable-logging")
	args = append(args, "--v=1")

	return args
}

// webdriverBrowserName normalizes the browserName WebDriver capability for
// session registration (follow-up finding 2, P1).
//
// ChromeDriver serves Chromium under browserName "chrome", and the pinned
// Selenium binding (go-auxiliaries/selenium v0.9.10) records wd.browser from
// the requested browserName and gates ExecuteChromeDPCommand — the transport
// for every CDP call in this package — on exactly "chrome". Registering a
// Chromium VDI as "chromium" therefore disables the entire CDP layer,
// including the identity-script replacement mechanism. Normalizing here
// restores CDP for Chromium VDIs. Product identity, UA selection, launch
// arguments, and camouflage selection keep using the configured "chromium"
// type and are unchanged by this transport-level normalization.
func webdriverBrowserName(browser string) string {
	if browser == BrowserChromium {
		return BrowserChrome
	}
	return browser
}

// resolveSessionProxy returns the one effective browser proxy for this
// source/VDI session and its diagnostic provenance. A decision stored by the
// source-start hook is authoritative; other callers keep the historical
// fallback resolution. The helper performs no network I/O and does not rotate
// anything, so ResetVDI and reconnect paths reuse the pinned proxy.
func resolveSessionProxy(ctx ProcessContextInterface, pConfig *cfg.Config, sel SeleniumInstance) (string, string, error) {
	if ctx == nil {
		return "", "", fmt.Errorf("resolving browser proxy: process context is nil")
	}
	if pConfig == nil {
		return "", "", fmt.Errorf("resolving browser proxy: process configuration is nil")
	}
	effectiveProxy := ""
	proxyProvenance := ""
	if provider, ok := ctx.(EffectiveProxyProvider); ok {
		if resolved, set := provider.GetEffectiveProxy(); set {
			effectiveProxy, proxyProvenance = resolved, provider.GetEffectiveProxySource()
		}
	}
	if proxyProvenance == "" {
		if ctx.GetSource() == nil {
			// Application-owned browser sessions (for example Information Seed
			// browser providers) are not Source crawls and have no source-start
			// rotation boundary. Preserve their historical VDI-default proxy
			// behavior.
			effectiveProxy = sel.Config.ProxyURL
			if effectiveProxy == "" {
				proxyProvenance = string(cfg.ProxySourceDirect)
			} else {
				proxyProvenance = string(cfg.ProxySourceVDI)
			}
		} else {
			var sourceCfg cfg.SourceConfig
			var rawSourceDoc json.RawMessage
			if rawSource := ctx.GetSource(); rawSource.Config != nil && len(bytes.TrimSpace(*rawSource.Config)) != 0 {
				rawSourceDoc = *rawSource.Config
				sessionCfg, sessionErr := cfg.DecodeSourceSessionConfig(rawSourceDoc)
				if sessionErr != nil {
					return "", "", fmt.Errorf("decoding source configuration before browser launch: %w", sessionErr)
				}
				sourceCfg.CrawlingConfig = sessionCfg.CrawlingConfig
				sourceCfg.Custom = sessionCfg.Custom
			}
			// Defense in depth: a sticky selection must not reach browser
			// creation through a caller that skipped the source-start rotation
			// boundary. This resolves the same effective VDI/profile/proxy
			// decision, so a global sticky default, a standby opt-in or an
			// approved custom profile cannot be silently browsed without
			// rotation.
			selection, selectionErr := cfg.ResolveEffectiveVDI(cfg.EffectiveVDIInput{
				Leased:      sel.Config,
				LeasedIndex: -1,
				Merged:      pConfig.Selenium,
				Source:      sourceCfg,
				Raw:         rawSourceDoc,
			})
			if selectionErr != nil {
				return "", "", fmt.Errorf("resolving effective VDI before browser launch: %w", selectionErr)
			}
			if selection.Sticky {
				return "", "", fmt.Errorf("sticky_session source requires the source-start rotation boundary")
			}
			effectiveProxy = selection.Proxy.URL
			proxyProvenance = string(selection.Proxy.Source)
		}
	}
	if err := cfg.ValidateBrowserProxyCompatibility(sel.Config.Type, effectiveProxy); err != nil {
		return "", "", err
	}
	return effectiveProxy, proxyProvenance, nil
}

// ConnectVDI is responsible for connecting to the Selenium server instance
func ConnectVDI(ctx ProcessContextInterface, sel SeleniumInstance, browseType int) (WebDriver, error) {
	if ctx == nil {
		return nil, errors.New("context is nil")
	}

	// Validate the VDI configuration
	if sel.Config.Host == "" {
		return nil, errors.New("VDI instance host is empty")
	}
	if sel.Config.Port == 0 {
		return nil, errors.New("VDI instance port is empty")
	}

	var err error

	// Get the required browser
	browser := strings.ToLower(strings.TrimSpace(sel.Config.Type))
	if browser == "" {
		browser = BrowserChrome
	}

	// If it's not being initialized yet, initialize the UserAgentsDB
	if cmn.UADB.IsEmpty() {
		err := cmn.UADB.InitUserAgentsDB()
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "failed to initialize UserAgentsDB: %v", err)
		}
	}

	// Connect to the WebDriver instance running locally.
	// The capability carries the normalized name (chromium registers as
	// chrome); selection and camouflage keep the configured browser type.
	caps := selenium.Capabilities{"browserName": webdriverBrowserName(browser)}

	// Get process configuration
	pConfig := ctx.GetConfig()

	VDIHost := sel.Config.Host
	if pConfig.Crawler.ResolveVDIDNS {
		// Pre-resolve the VDI DNS if required
		cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-ConnectVDI] Pre-resolving VDI DNS for host '%s'...", sel.Config.Host)
		VDIHost, err = cmn.ResolveDNS(sel.Config.Host)
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "failed to pre-resolve VDI DNS for host '%s': %v", sel.Config.Host, err)
		} else {
			cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-ConnectVDI] VDI DNS for host '%s' resolved successfully.", sel.Config.Host)
		}
	}

	// Select the User-Agent for this session event: shared mechanic for
	// connection-time and request-time paths. Family
	// mapping (chromium shares chrome's group), template expansion, product
	// resolution, and identity-aware fallback are centralized in common;
	// rotation policy (when selection runs) is unchanged. The returned
	// selection carries the single advertised-OS key and product every
	// surface in this event derives from.
	selection := cmn.UADB.SelectUserAgent(
		pConfig.Crawler.Platform, pConfig.Crawler.BrowserPlatform, browser, browseType == 1, rand.IntN)
	userAgent := selection.UserAgent
	if note := cmn.UserAgentCompatibilityNote(selection); note != "" {
		cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-ConnectVDI] User-Agent note on '%s': %s", sel.Config.Name, note)
	}
	ident := MapAdvertisedOSIdentity(selection.ResolvedOS, browseType == 1)
	chromeMajor, _ := ChromeMajorVersion(userAgent)
	productMajor := cmn.ProductMajorVersion(userAgent, selection.Product)
	brands := ClientHintBrandsFor(selection.Product, chromeMajor, productMajor)
	details := NewClientHintsDetails(userAgent, selection.Product, ident)

	// The source-start hook resolves the effective proxy once, before any
	// browser session exists. Reuse that exact decision so the engine and the
	// browser can never disagree about which listener was validated and
	// rotated. Contexts without the optional provider keep the historical
	// resolution path unchanged.
	effectiveProxy, proxyProvenance, err := resolveSessionProxy(ctx, pConfig, sel)
	if err != nil {
		return nil, err
	}

	// Assemble the browser launch arguments with the shared builder so
	// multi-value switches stay coherent (single --disable-features and
	// --blink-settings values) and every fix is unit-testable without a live
	// Selenium server. (before I used sel.Config.Type for the 2nd parameter here, but I think using browser is a better idea)
	args := buildLaunchArgs(browser, browser, userAgent, pConfig.Crawler, effectiveProxy)

	// CDP Config for Chrome/Chromium
	var cdpActive bool
	if browser == BrowserChrome || browser == BrowserChromium {
		cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-ConnectVDI] Setting up Chrome DevTools Protocol (CDP) for '%s'...", sel.Config.Name)
		// Set the CDP port
		//args = append(args, "--remote-debugging-port=9222")
		// Set the CDP host
		//args = append(args, "--remote-debugging-address=0.0.0.0")
		// Ensure that the CDP is active
		//args = append(args, "--auto-open-devtools-for-tabs")
		cdpActive = true
	}

	// Proxy observability for the resolved effective value (same shape as before).
	if effectiveProxy != "" {
		cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-ConnectVDI] Setting up Proxy for '%s'...", sel.Config.Name)
		// Get local network:
		localNet, err := cmn.DetectLocalNetwork()
		if err == nil {
			cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-ConnectVDI] Proxy settings: URL '%s' (source '%s'), Exclusions: '%s' for '%s'", redactProxyURL(effectiveProxy), proxyProvenance, "localhost,"+localNet, sel.Config.Name)
		} else {
			cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-ConnectVDI] Proxy settings: URL '%s' (source '%s'), Exclusions: '%s' for '%s'", redactProxyURL(effectiveProxy), proxyProvenance, "localhost", sel.Config.Name)
		}

		/*
			proxyURL, err := url.Parse(sel.Config.ProxyURL)
			if err != nil {
				return nil, err
			}

			// extract port number if available
			if sel.Config.ProxyPort == 0 {
				proxyPort, _ := strconv.Atoi(proxyURL.Port())
				sel.Config.ProxyPort = proxyPort
			}
			proxyFQDN := proxyURL.Hostname()
			// add port if any available in the original proxy URL
			if proxyURL.Port() != "" {
				proxyFQDN = fmt.Sprintf("%s:%s", proxyFQDN, proxyURL.Port())
			}

			// convert proxy URL to socks5h:// format
			proxyURL.Scheme = "socks5h"
			ProxySocksURL := "socks5h://" + proxyURL.Hostname()

			// Set NoProxy []string to local host and networks
			NoProxy := []string{cmn.LoalhostStr}
			NoProxy = append(NoProxy, getLocalNetworks()...)

			// Proxy settings
			selProxy := selenium.Proxy{
				Type:          "manual",
				HTTP:          "http://" + proxyFQDN,
				SSL:           "https://" + proxyFQDN,
				SOCKS:         ProxySocksURL,
				SOCKSVersion:  5,
				SOCKSUsername: sel.Config.ProxyUser,
				SOCKSPassword: sel.Config.ProxyPass,
				SocksPort:     sel.Config.ProxyPort,
				NoProxy:       NoProxy,
			}
			caps.AddProxy(selProxy)
			cmn.DebugMsg(cmn.DbgLvlDebug, "Proxy settings: %v\n", selProxy)
		*/
	} else {
		cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-ConnectVDI] No proxy settings for '%s'", sel.Config.Name)
	}

	// Configure the download directory
	downloadDir := strings.TrimSpace(sel.Config.DownloadDir)
	if downloadDir == "" {
		downloadDir = "/tmp"
		sel.Config.DownloadDir = downloadDir
	}

	// Configure the browser preferences
	if browser == BrowserChrome || browser == BrowserChromium {
		chromePrefs := map[string]interface{}{
			"download.default_directory":               downloadDir,
			"download.prompt_for_download":             false, // Disable download prompt
			"profile.default_content_settings.popups":  0,     // Suppress popups
			"safebrowsing.enabled":                     true,  // Enable Safe Browsing
			"safebrowsing.disable_download_protection": false,
			"safebrowsing.disable_extension_blacklist": false,
			"safebrowsing.disable_automatic_downloads": false,
		}

		// Configure user content capabilities:
		if !pConfig.Crawler.RequestImages {
			// Disable images
			chromePrefs["profile.managed_default_content_settings.images"] = 2
		} else {
			// Allow images (default behavior)
			chromePrefs["profile.managed_default_content_settings.images"] = 1
		}
		if !pConfig.Crawler.RequestCSS {
			// Disable images and CSS
			chromePrefs["profile.managed_default_content_settings.stylesheets"] = 2
		} else {
			// Allow images and CSS (default behavior)
			chromePrefs["profile.managed_default_content_settings.stylesheets"] = 1
		}
		if !pConfig.Crawler.RequestScripts {
			// Disable scripts
			chromePrefs["profile.managed_default_content_settings.javascript"] = 2
		} else {
			// Allow scripts (default behavior)
			chromePrefs["profile.managed_default_content_settings.javascript"] = 1
		}
		if !pConfig.Crawler.RequestPlugins {
			// Disable plugins
			chromePrefs["profile.managed_default_content_settings.plugins"] = 2
		} else {
			// Allow plugins (default behavior)
			chromePrefs["profile.managed_default_content_settings.plugins"] = 1
		}

		// Finalize the capabilities (ExcludeSwitches lives at the
		// goog:chromeOptions level via buildChromeCapabilities, where
		// ChromeDriver reads it, not inside prefs).
		caps.AddChrome(buildChromeCapabilities(args, chromePrefs))
		cmn.DebugMsg(cmn.DbgLvlDebug5, "[DEBUG-ConnectVDI] Chrome capabilities: %v\n", redactedCapabilities(caps))
	} else if browser == "firefox" {
		firefoxCaps := map[string]interface{}{
			"browser.download.folderList":               2,
			"browser.download.dir":                      downloadDir,
			"browser.helperApps.neverAsk.saveToDisk":    "application/zip",
			"browser.download.manager.showWhenStarting": false,
		}

		// Configure user content capabilities:
		if !pConfig.Crawler.RequestImages {
			// Disable images
			firefoxCaps["permissions.default.image"] = 2
		} else {
			// Allow images (default behavior)
			firefoxCaps["permissions.default.image"] = 1
		}
		if !pConfig.Crawler.RequestCSS {
			// Disable images and CSS
			firefoxCaps["permissions.default.stylesheet"] = 2
		} else {
			// Allow images and CSS (default behavior)
			firefoxCaps["permissions.default.stylesheet"] = 1
		}
		if !pConfig.Crawler.RequestScripts {
			// Disable scripts
			firefoxCaps["permissions.default.script"] = 2
		} else {
			// Allow scripts (default behavior)
			firefoxCaps["permissions.default.script"] = 1
		}
		if !pConfig.Crawler.RequestPlugins {
			// Disable plugins
			firefoxCaps["permissions.default.object"] = 2
		} else {
			// Allow plugins (default behavior)
			firefoxCaps["permissions.default.object"] = 1
		}

		// Finalize the capabilities
		// Proxying for Firefox goes through the standard W3C proxy capability
		// (geckodriver translates it into network.proxy.* preferences); the
		// binary has no --proxy-server switch. A nil capability preserves
		// existing direct behavior.
		proxyCaps, proxyErr := firefoxProxyCapability(effectiveProxy)
		if proxyErr != nil {
			return nil, fmt.Errorf(
				"configuring Firefox proxy for VDI %q: %w",
				sel.Config.Name,
				proxyErr,
			)
		}
		if proxyCaps != nil {
			caps.AddProxy(*proxyCaps)
		}
		caps.AddFirefox(firefox.Capabilities{
			Args:  args,
			Prefs: firefoxCaps,
		})
		cmn.DebugMsg(cmn.DbgLvlDebug5, "[DEBUG-ConnectVDI] Firefox capabilities: %v\n", redactedCapabilities(caps))
	}

	// Enable logging
	logSel := log.Capabilities{}
	const all = "ALL"
	logSel["performance"] = all
	logSel["browser"] = all
	caps.AddLogging(logSel)

	protocol := cfg.SeleniumEndpointScheme(sel.Config.SSLMode)

	if strings.TrimSpace(sel.Config.Host) == "" {
		sel.Config.Host = "crowler-vdi-1"
	}

	// Connect to the WebDriver instance running remotely.
	var wd WebDriver
	maxRetry := 500

	// Install the Selenium transport once before entering the retry loop.
	// Only session creation requests are bounded by this timeout.
	configureSeleniumHTTPClient(60 * time.Second)
	for i := 0; i < maxRetry; i++ {
		// The crawler monitor may already have decided that this pipeline
		// must terminate.
		if abortErr := ctx.GetVDIAbortError(); abortErr != nil {
			return nil, abortErr
		}

		urlType := "wd/hub"

		wd, err = selenium.NewRemote(caps, fmt.Sprintf(protocol+"://"+VDIHost+":%d/"+urlType, sel.Config.Port))
		// The stale state may have been raised while NewRemote was waiting
		// for the Selenium server.
		if abortErr := ctx.GetVDIAbortError(); abortErr != nil {
			// NewRemote may have succeeded at approximately the same time
			// that the crawler declared the pipeline stale. Do not leak
			// that newly-created session.
			if wd != nil {
				_ = wd.Quit()
			}
			return nil, abortErr
		}

		if err == nil {
			break
		}

		if (i == 0) || ((i % maxRetry) == 0) {
			cmn.DebugMsg(cmn.DbgLvlError, VDIConnError, err, 5)
		}

		if retryErr := waitForVDIRetry(ctx, 5*time.Second); retryErr != nil {
			return nil, retryErr
		}
	}
	// err may still be non-nil here (for example when we failed all the attempts), but we will return it to the caller for handling.
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "to connect to the VDI: %v, no more retries left, setting crawling as failed for '%s'", err, sel.Config.Name)
		return nil, err
	}
	// Sleep a few milliseconds to give time for the session to be fully established before we start sending commands to it
	time.Sleep(500 * time.Millisecond)

	if browseType != 1 { // Desktop mode
		if err := wd.ResizeWindow("", 1920, 1080); err != nil {
			abortFailedSession(wd)
			return nil, fmt.Errorf("resizing VDI window: %w", err)
		}
	}

	// Inject anti-detection patch for the identity selected for this event.
	// ident/brands/details derive from the same selection so UA, Client
	// Hints, and navigator surfaces agree; rotation-time replacement is
	// owned by ReplaceIdentityScript (review finding 2).
	err = InjectAntiDetectionPatches(wd, userAgent, ident, brands, details)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-ConnectVDI] Patch injection failed on '%s': %v", sel.Config.Name, err)
		// Check if we have lost the session
		if strings.Contains(strings.ToLower(err.Error()), "invalid session id") {
			// We lost the session (this is a Selenium bug sometimes)
			abortFailedSession(wd)
			return nil, err
		}
		// Identity-script registration is critical on CDP-capable browsers:
		// a session without it would navigate with a partially configured
		// identity, so establishment fails here and the caller retries via
		// the existing session-recovery paths. Firefox has no CDP bridge,
		// so injection stays best-effort there (unchanged behavior).
		if browser == BrowserChrome || browser == BrowserChromium {
			abortFailedSession(wd)
			return nil, fmt.Errorf("injecting identity patches on '%s': %w", sel.Config.Name, err)
		}
	}

	// Apply the selected identity to the network layer before the first
	// navigation: launch arguments cover the
	// User-Agent header, but without this override Sec-CH-UA* would carry
	// native runtime values on every document until a request-level UA
	// change happens — which default policies never trigger. Firefox has no
	// CDP bridge and keeps the previous best-effort behavior (skipped).
	if cdpActive {
		if err := establishInitialIdentity(wd, ctx.GetConfig().Crawler.CDPDelay, userAgent, ident, brands, details); err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "establishing initial browser identity on '%s': %v", sel.Config.Name, err)
			abortFailedSession(wd)
			if strings.Contains(strings.ToLower(err.Error()), "invalid session id") {
				return nil, err
			}
			return nil, fmt.Errorf("establishing initial browser identity on '%s': %w", sel.Config.Name, err)
		}
	}

	// Post-connection settings
	if !(*ctx.GetVDIReturnedFlag()) {
		setNavigatorProperties(wd, sel.Config.Language, userAgent, ident)
	}

	// Retrieve Browser Configuration and display it for debugging purposes:
	result, err2 := getBrowserConfiguration(wd)
	if err2 != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Error executing script: %v\n", err)
		// Check if the error contains: "invalid session id"
		if strings.Contains(err2.Error(), "invalid session id") {
			return nil, fmt.Errorf("VDI session is invalid, something closed it, cannot continue")
		}
	} else {
		cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-ConnectVDI] Browser Configuration on '%s': %v\n", sel.Config.Name, result)
	}

	// Emit the redacted, read-only presentation report and run the
	// profile-aware consistency checks at the most-verbose level. This is a
	// no-op below debug level five and reuses the single observation above. The
	// additive PR7 inputs (the launch argv, the proxy-provenance layers and the
	// User-Agent rotation policy) are all already computed in this function, so
	// threading them in adds no observation or call.
	emitVDIPresentationReport(
		pConfig, sel.Config, selection, userAgent, ident, brands, details,
		cdpActive, effectiveProxy, proxyProvenance, result, err2 == nil,
		args, pConfig.Crawler.ChangeUserAgent)

	err2 = addLoadListener(wd)
	if err2 != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "adding Load Listener to the VDI session: %v", err)
		// Check if the error contains: "invalid session id"
		if strings.Contains(err2.Error(), "invalid session id") {
			return nil, fmt.Errorf("VDI session is invalid, something closed it, cannot continue")
		}
	}

	// Configure CDP
	if cdpActive {
		/*
			blockVideo := `chrome.debugger.attach({tabId: chrome.devtools.inspectedWindow.tabId}, "1.0", () => {
				chrome.debugger.sendCommand({tabId: chrome.devtools.inspectedWindow.tabId}, "Network.enable");
				chrome.debugger.onEvent.addListener((source, message) => {
					if (message.method === "Network.requestIntercepted" && message.params.request.url.includes(".mp4")) {
						chrome.debugger.sendCommand({tabId: source.tabId}, "Network.continueInterceptedRequest", {
							interceptionId: message.params.interceptionId,
							errorReason: "BlockedByClient"
						});
					}
				});
			});`

			_, err2 := wd.ExecuteScript(blockVideo, nil)
			if err2 != nil {
				cmn.DebugMsg(cmn.DbgLvlError, "Failed to configure browser to block video content: %v", err2)
			}
		*/
		err2 := EnableNetwork(wd, ctx.GetConfig().Crawler.CDPDelay, nil)
		if err2 != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "failed to enable CDP Network domain: %v", err2)
			// Check if the error contains: "invalid session id"
			if strings.Contains(err2.Error(), "invalid session id") {
				return nil, fmt.Errorf("VDI session is invalid, something closed it, cannot continue")
			}
		} else {
			err2 = SetBlockedURLs(wd, ctx.GetConfig().Crawler.CDPDelay, []string{"*.mp4"})
			if err2 != nil {
				cmn.DebugMsg(cmn.DbgLvlError, "failed to block .mp4 URLs: %v", err2)
			}
		}
	}

	ctx.SetVDIClosedFlag(false)
	ctx.SetVDIReturnedFlag(false)
	return wd, err
}

func addLoadListener(wd WebDriver) error {
	script := loadListenerScript()

	_, err := wd.ExecuteScript(script, nil)
	if err != nil {
		return fmt.Errorf("adding load listener: %v", err)
	}

	return nil
}

// GPUPatch sets default GPU for session. The patch itself is optional and
// gated by crawler.set_vdi_gpu_patch at the call site; this function only
// applies it. (A long dead commented-out alternative was removed here.)
func GPUPatch(wd WebDriver) error {
	script := gpuPatchScript()

	_, err := wd.ExecuteScript(script, nil)
	if err != nil {
		return fmt.Errorf("error reinforcing browser GPU settings: %v", err)
	}

	return nil
}

// ReinforceBrowserSettings applies additional settings to the WebDriver instance.
// One-shot scope: it runs on the current (blank) document and does not
// survive navigation; persistence belongs to the new-document registration.
// See reinforceScript for the repaired stages.
func ReinforceBrowserSettings(wd WebDriver) error {
	if wd == nil {
		return fmt.Errorf("WebDriver is nil")
	}

	_, err := wd.ExecuteScript(reinforceScript(), nil)
	if err != nil {
		return fmt.Errorf("error reinforcing browser settings: %v", err)
	}

	return nil
}

func getBrowserConfiguration(wd WebDriver) (map[string]interface{}, error) {
	script := `
		return {
			// WebRTC settings
			RTCDataChannel: typeof RTCDataChannel,
			RTCPeerConnection: typeof RTCPeerConnection,
			getUserMedia: typeof navigator.mediaDevices?.getUserMedia,

			// Navigator properties
			userAgent: navigator.userAgent,
			languages: navigator.languages,
			deviceMemory: navigator.deviceMemory,
			hardwareConcurrency: navigator.hardwareConcurrency,
			webdriver: navigator.webdriver,
			platform: navigator.platform,
			plugins: navigator.plugins.length,
			// Low-entropy userAgentData surfaces, read natively and never fabricated.
			userAgentData: (function(){
				try {
					var u = navigator.userAgentData;
					if (!u) return null;
					return {
						platform: u.platform,
						mobile: !!u.mobile,
						highEntropy: typeof u.getHighEntropyValues === "function",
						brands: (u.brands || []).map(function(x){ return { brand: x.brand, version: x.version }; })
					};
				} catch (e) {
					return null;
				}
			})(),

			// Screen dimensions
			screenWidth: window.screen.width,
			screenHeight: window.screen.height,
			innerWidth: window.innerWidth,
			innerHeight: window.innerHeight,
			outerWidth: window.outerWidth,
			outerHeight: window.outerHeight
		};
	`

	// Execute the script and get the result
	result, err := wd.ExecuteScript(script, nil)
	if err != nil {
		return nil, fmt.Errorf("error executing browser configuration script: %v", err)
	}

	// Convert result to a Go map and return
	config, ok := result.(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("unexpected result format: %v", result)
	}

	return config, nil
}

// unavailableDiagnosticNotes are the v2.1 diagnostic facts the connection-time
// VDI emit cannot yet derive. Each is a stable "key: reason" string so a gap
// is explicit and documented rather than fabricated or silently dropped. They
// are constant: the process re-reads configuration on SIGHUP without a
// generation counter, and the resolution path composes a value without
// recording which layer supplied each non-proxy setting.
var unavailableDiagnosticNotes = []string{
	"config_generation: untracked — no monotonic generation counter is maintained on SIGHUP reload, so no reload generation is reported",
	"setting_ownership: unrecorded for non-proxy settings — the composition path resolves a value without recording the winning layer (only the proxy layer is attributable, see proxy_provenance)",
	"lifecycle_state: unobserved at connection time — rotation count, pool index and session lifecycle are not tracked on the User-Agent selection",
}

// emitVDIPresentationReport builds the redacted, read-only presentation report
// and runs the pure, profile-aware consistency checks, logging both at the most
// verbose debug level. It is a no-op below debug level five, so an ordinary
// session pays no diagnostic cost: the build and serialization are gated. It
// reuses the single getBrowserConfiguration observation (passed in) and issues
// no additional browser or CDP call.
//
// The additive PR7 inputs (launchArgs, the resolved proxy provenance, and the
// User-Agent rotation policy) are likewise pure, in-scope values the session
// already computed; surfacing them adds no observation and no call.
func emitVDIPresentationReport(
	pConfig *cfg.Config,
	vd cfg.Selenium,
	selection cmn.UASelection,
	userAgent string,
	ident OSIdentity,
	brands []ClientHintBrand,
	details ClientHintsDetails,
	cdpActive bool,
	effectiveProxy string,
	proxyProvenance string,
	observation map[string]interface{},
	observedOK bool,
	launchArgs []string,
	uaChangePolicy string,
) {
	if cmn.GetDebugLevel() < cmn.DbgLvlDebug5 {
		return
	}

	uaOverride, identityScript := ActionNotRequested(), ActionNotRequested()
	if cdpActive {
		// When CDP is active, the initial identity override and the new-document
		// script have been applied without error (the call site returns before
		// emitting on any such error), so they report as applied. On engines
		// without a CDP bridge (native Firefox) there is nothing to apply.
		uaOverride, identityScript = ActionApplied(), ActionApplied()
	}

	// The registration scope of an applied new-document identity script is a
	// structural fact about the mechanism, not an observation: when CDP is active
	// the script is registered per-session via addScriptToEvaluateOnNewDocument,
	// and on engines without a CDP bridge nothing is registered. It is never
	// inferred from the configured behavior.
	identityScriptScope := "not_applied"
	if cdpActive {
		identityScriptScope = "new_document_session"
	}

	// Proxy provenance comes from the single resolver, so canonical,
	// custom.vdi, legacy, VDI and sticky listeners are attributed accurately.

	obsStatus := StatusNotObserved
	if observedOK {
		obsStatus = StatusKnown
	}

	rep := BuildPresentationReport(PresentationInput{
		BrowserType:       vd.Type,
		UserAgent:         userAgent,
		Product:           selection.Product,
		Family:            selection.Family,
		ResolvedOS:        selection.ResolvedOS,
		DeviceClass:       pConfig.Crawler.Platform,
		AdvertisedOS:      pConfig.Crawler.BrowserPlatform,
		Language:          vd.Language,
		Identity:          ident,
		Brands:            brands,
		Details:           details,
		Proxy:             effectiveProxy,
		ProxyRequested:    effectiveProxy != "",
		GPUPatchRequested: pConfig.Crawler.SetVDIGPUPatch,
		FallbackUsed:      selection.FallbackUsed,
		DegradedProduct:   selection.DegradedProduct,
		UserAgentOverride: uaOverride,
		IdentityScript:    identityScript,
		// The GPU patch is applied in a later setup phase, so its outcome is not
		// recorded here; an empty status is reported as not_observed, never a
		// false "applied".
		Observation:         observation,
		ObservedStatus:      obsStatus,
		LaunchOptions:       launchArgs,
		UAChangePolicy:      uaChangePolicy,
		IdentityScriptScope: identityScriptScope,
		ProxyProvenance:     proxyProvenance,
		DiagnosticGapNotes:  unavailableDiagnosticNotes,
	})

	assess := EvaluatePresentationConsistency(rep)
	if b, err := json.Marshal(rep); err == nil {
		cmn.DebugMsg(cmn.DbgLvlDebug5, "[PRESENTATION] effective browser presentation on '%s': %s", vd.Name, b)
	}
	if assess.HasFault() {
		if b, err := json.Marshal(assess.Failures()); err == nil {
			cmn.DebugMsg(cmn.DbgLvlWarn, "[PRESENTATION-FAULT] on '%s': %s", vd.Name, b)
		}
	} else {
		cmn.DebugMsg(cmn.DbgLvlDebug5, "[PRESENTATION-CHECK] on '%s': %d checks, no faults", vd.Name, len(assess.Results))
	}
}

func setNavigatorProperties(wd WebDriver, lang, userAgent string, ident OSIdentity) {
	for _, script := range navigatorPropertyScripts(lang, userAgent, ident) {
		_, err := wd.ExecuteScript(script, nil)
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "setting navigator properties: %v", err)
		}
	}
}

// InjectAntiDetectionPatches injects JavaScript anti-fingerprinting logic
// for one selection event. ident, brands, and details must derive from the
// same User-Agent selection (see ConnectVDI) so navigator, Client Hints,
// and CDP surfaces agree. The script body is built by antiDetectionScript:
// identity derivation, safe string encoding, and removal of the debug trace
// changed; WebGL, Audio, plugin, MIME, and marker behavior is preserved.
//
// Registration replaces any previous identity script for the session
// (ReplaceIdentityScript), so rotation never stacks stale identities.
// Custom (including synthetic) identities are preserved: values are derived
// from the selection, never forced to host-native ones.
func InjectAntiDetectionPatches(driver WebDriver, uaString string, ident OSIdentity, brands []ClientHintBrand, details ClientHintsDetails) error {
	if err := ReplaceIdentityScript(
		driver, 0,
		sessionCamouflageScript(driver, uaString, ident, brands, details),
	); err != nil {
		return fmt.Errorf("failed to inject stealth patches: %w", err)
	}

	return nil
}

// Refresh Session
// Refresh is responsible for refreshing the Selenium server instance
func Refresh(ctx ProcessContextInterface) error {
	if ctx == nil || ctx.GetWebDriver() == nil {
		return fmt.Errorf("invalid parameters: ProcessContext or SeleniumInstance is nil")
	}

	wd := *ctx.GetWebDriver()
	if wd == nil {
		return fmt.Errorf("invalid parameters: WebDriver is nil")
	}

	// Check if we have a SessionID
	sessionID := wd.SessionID()
	if strings.TrimSpace(sessionID) == "" {
		return fmt.Errorf("invalid parameters: WebDriver SessionID is empty, unable to find session with id")
	}
	cmn.DebugMsg(cmn.DbgLvlDebug5, "[DEBUG-Refresh] Refreshing session with ID '%s'...", sessionID)

	// get the page title
	title, err := wd.Title()
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "failed to get page title during session refresh: %v", err)
		return err
	}
	cmn.DebugMsg(cmn.DbgLvlDebug5, "[DEBUG-Refresh] Sent 'Keep Session Alive' command for page '%s'", title)

	return nil
}

// ReturnVDIInstance is responsible for returning the Selenium server instance
func ReturnVDIInstance(_ *sync.WaitGroup, pCtx ProcessContextInterface, sel *SeleniumInstance, releaseVDI chan<- SeleniumInstance) {
	if pCtx == nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Invalid parameters: ProcessContext is nil")
		return
	}
	// Get Process VDI Operation Mutex
	pVDIMutex := pCtx.GetVDIOperationMutex()
	pVDIMutex.Lock()
	defer pVDIMutex.Unlock()

	// Get process VDIReturned flag
	pVDIReturned := pCtx.GetVDIReturnedFlag()

	// Prevent multiple return attempts
	if *pVDIReturned {
		cmn.DebugMsg(cmn.DbgLvlDebug, "VDI session already returned, skipping duplicate return.")
		return
	}
	*pVDIReturned = true

	cmn.DebugMsg(cmn.DbgLvlDebug2, "Returning VDI object instance...")

	if sel == nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Invalid parameters: VDIInstance is nil")
		return
	}

	// Quit Selenium WebDriver session BEFORE returning it to the pool.
	cmn.DebugMsg(cmn.DbgLvlDebug, "Quitting VDI session before returning instance...")
	if !QuitSeleniumVerified(pCtx) {
		reason := "webdriver termination could not be verified"
		if quarantiner, ok := pCtx.(interface{ QuarantineUnsettledSession(string) }); ok {
			quarantiner.QuarantineUnsettledSession(reason)
		} else if quarantiner, ok := pCtx.(interface{ QuarantineSession(string) }); ok {
			quarantiner.QuarantineSession(reason)
		}
		cmn.DebugMsg(cmn.DbgLvlError,
			"withholding VDI instance from the available pool: %s", reason)
		return
	}

	// Get the process Selenium instance
	pSel := pCtx.GetVDIInstance() // ctx.Sel

	// Ensure it is returned to the correct queue
	if pSel != nil {
		releaseVDI <- (*sel) // no need to return sel, it's returned by the caller of CrawlWebsite
		cmn.DebugMsg(cmn.DbgLvlDebug2, "VDI object instance successfully returned.")
		time.Sleep(1 * time.Second)
	} else {
		cmn.DebugMsg(cmn.DbgLvlError, "Attempted to return a nil VDI instance!")
	}
}

// QuitSelenium is responsible for quitting the Selenium server instance.
func QuitSelenium(ctx ProcessContextInterface) {
	_ = QuitSeleniumVerified(ctx)
}

// QuitSeleniumVerified attempts session termination and reports whether the
// remote session is proven gone. A returned false means the VDI slot must not
// be reused without operator/pool quarantine handling.
func QuitSeleniumVerified(ctx ProcessContextInterface) bool {
	if ctx == nil {
		return false
	}
	tracker, _ := ctx.(interface {
		VDITerminationVerified() bool
		MarkVDITerminationVerified()
	})
	if tracker != nil && tracker.VDITerminationVerified() {
		return true
	}
	// Get process VDI Close flag
	pVDIClosed := ctx.GetVDIClosedFlag() // ctx.SelClosed

	if *pVDIClosed {
		// A previous attempt is not proof of termination. Returning true here
		// would turn an ambiguous cleanup into a successful one.
		return false
	}
	*pVDIClosed = true

	// Get the process WebDriver instance
	wd := ctx.GetWebDriver()

	if wd == nil || *wd == nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Attempted to quit nil WebDriver session!")
		if tracker != nil {
			tracker.MarkVDITerminationVerified()
		}
		return true
	}
	cmn.DebugMsg(cmn.DbgLvlDebug, "Checking WebDriver session before quitting...")

	// A failed CurrentURL probe does not prove the browser process is gone.
	// Always attempt Close and Quit so a surviving browser cannot keep a
	// microproxy tunnel or profile alive after the VDI slot is released.
	verified := quitWebDriverSessionOutcome(*wd, time.Sleep)
	if verified && tracker != nil {
		tracker.MarkVDITerminationVerified()
	}

	// Drop the tracked identity-script registration for the ended session.
	// Best-effort bookkeeping; it changes nothing about the quit path.
	forgetIdentityScript((*wd).SessionID())
	return verified
}

// webDriverQuitter is the narrow subset used by the shutdown path so cleanup
// can be tested without a live Selenium server.
type webDriverQuitter interface {
	CurrentURL() (string, error)
	Close() error
	Quit() error
}

// quitWebDriverSession closes and quits a browser session. Both operations are
// attempted even when an earlier probe or Close reports an error: a browser
// that survives VDI release can otherwise keep using the prior proxy session.
func quitWebDriverSession(wd webDriverQuitter, settle func(time.Duration)) {
	_ = quitWebDriverSessionOutcome(wd, settle)
}

// quitWebDriverSessionOutcome reports whether termination or an already-ended
// session was proven. A Close failure is acceptable when Quit succeeds; an
// ambiguous transport failure from both operations is not proof of termination.
func quitWebDriverSessionOutcome(wd webDriverQuitter, settle func(time.Duration)) bool {
	if wd == nil {
		return true
	}
	if _, err := wd.CurrentURL(); err != nil {
		cmn.DebugMsg(cmn.DbgLvlDebug1, "WebDriver session already invalid: %v", err)
	}

	cmn.DebugMsg(cmn.DbgLvlDebug, "Quitting WebDriver session now...")
	closeErr := wd.Close()
	if closeErr != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "failed to close WebDriver: %v", closeErr)
	} else {
		cmn.DebugMsg(cmn.DbgLvlInfo, "WebDriver closed successfully.")
		if settle != nil {
			settle(1 * time.Second)
		}
	}
	quitErr := wd.Quit()
	if quitErr == nil {
		cmn.DebugMsg(cmn.DbgLvlInfo, "WebDriver quitted successfully.")
		return true
	}
	cmn.DebugMsg(cmn.DbgLvlError, "Failed to quit WebDriver: %v", quitErr)
	if sessionAlreadyEnded(quitErr) {
		cmn.DebugMsg(cmn.DbgLvlDebug, "WebDriver session was already ended.")
		return true
	}
	return false
}

func sessionAlreadyEnded(err error) bool {
	if err == nil {
		return true
	}
	var seleniumErr *selenium.Error
	if errors.As(err, &seleniumErr) {
		switch strings.ToLower(strings.TrimSpace(seleniumErr.Err)) {
		case "invalid session id", "no such session", "session deleted", "session not created":
			return true
		}
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "invalid session id") ||
		strings.Contains(message, "no such session") ||
		strings.Contains(message, "session deleted")
}
