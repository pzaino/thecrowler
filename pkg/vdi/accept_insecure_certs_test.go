package vdi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
)

type certPolicyMockServer struct {
	mu              sync.Mutex
	sessionRequests []map[string]interface{}
	sessionCaps     map[string]map[string]interface{}
	sessionPolicy   map[string]bool
	cdpCommands     []string
	deleted         []string
	sessionCounter  int
	rejectPolicy    bool
}

func newCertPolicyMockServer(t *testing.T) (*httptest.Server, *certPolicyMockServer) {
	t.Helper()
	mock := &certPolicyMockServer{
		sessionCaps:   make(map[string]map[string]interface{}),
		sessionPolicy: make(map[string]bool),
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		path := r.URL.Path
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/session"):
			body, _ := io.ReadAll(r.Body)
			var request map[string]interface{}
			_ = json.Unmarshal(body, &request)
			if mock.rejectPolicy {
				if value, ok := requestedCapabilityValue(request, "acceptInsecureCerts"); ok && value == true {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"value":{"error":"invalid argument","message":"acceptInsecureCerts is not supported"},"status":400}`))
					return
				}
			}
			mock.mu.Lock()
			mock.sessionRequests = append(mock.sessionRequests, request)
			mock.sessionCounter++
			sessionID := fmt.Sprintf("cert-sess-%d", mock.sessionCounter)
			requested, _ := requestedCapabilityValue(request, "acceptInsecureCerts")
			acceptInsecure, _ := requested.(bool)
			browserName, _ := requestedCapabilityValue(request, "browserName")
			if browserName == nil {
				browserName = "chrome"
			}
			caps := map[string]interface{}{"browserName": browserName}
			caps["acceptInsecureCerts"] = acceptInsecure
			mock.sessionCaps[sessionID] = caps
			mock.sessionPolicy[sessionID] = acceptInsecure
			mock.mu.Unlock()
			payload := map[string]interface{}{
				"value": map[string]interface{}{
					"sessionId":    sessionID,
					"capabilities": caps,
				},
				"sessionId": sessionID,
				"status":    0,
			}
			_ = json.NewEncoder(w).Encode(payload)
		case r.Method == http.MethodDelete && strings.Contains(path, "/session/"):
			id := path[strings.LastIndex(path, "/")+1:]
			mock.mu.Lock()
			mock.deleted = append(mock.deleted, id)
			mock.mu.Unlock()
			_, _ = w.Write([]byte(`{"value":null,"status":0}`))
		case strings.Contains(path, "/goog/cdp/execute"):
			body, _ := io.ReadAll(r.Body)
			var payload struct {
				Cmd string `json:"cmd"`
			}
			_ = json.Unmarshal(body, &payload)
			if payload.Cmd != "" {
				mock.mu.Lock()
				mock.cdpCommands = append(mock.cdpCommands, payload.Cmd)
				mock.mu.Unlock()
			}
			_, _ = w.Write([]byte(`{"value":{"identifier":"script-1"},"status":0}`))
		case strings.HasSuffix(path, "/window/rect"):
			_, _ = w.Write([]byte(`{"value":{"x":0,"y":0,"width":1920,"height":1080},"status":0}`))
		case strings.HasSuffix(path, "/url") && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"value":"about:blank","status":0}`))
		case strings.HasSuffix(path, "/title"):
			_, _ = w.Write([]byte(`{"value":"fixture","status":0}`))
		case strings.HasSuffix(path, "/log"):
			_, _ = w.Write([]byte(`{"value":[],"status":0}`))
		case strings.HasSuffix(path, "/window/handles"):
			_, _ = w.Write([]byte(`{"value":["window-1"],"status":0}`))
		case strings.HasSuffix(path, "/execute/sync") || strings.HasSuffix(path, "/execute/async") || strings.HasSuffix(path, "/execute"):
			_, _ = w.Write([]byte(`{"value":{},"status":0}`))
		case r.Method == http.MethodGet && isSessionCapabilitiesPath(path):
			id := path[strings.LastIndex(path, "/")+1:]
			mock.mu.Lock()
			caps := mock.sessionCaps[id]
			mock.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"value": caps, "status": 0})
		default:
			_, _ = w.Write([]byte(`{"value":null,"status":0}`))
		}
	}))
	t.Cleanup(server.Close)
	return server, mock
}

func isSessionCapabilitiesPath(path string) bool {
	index := strings.Index(path, "/session/")
	if index < 0 {
		return false
	}
	rest := path[index+len("/session/"):]
	return rest != "" && !strings.Contains(rest, "/")
}

func requestedCapabilityValue(request map[string]interface{}, key string) (interface{}, bool) {
	if desired, ok := request["desiredCapabilities"].(map[string]interface{}); ok {
		if value, present := desired[key]; present {
			return value, true
		}
	}
	if capabilities, ok := request["capabilities"].(map[string]interface{}); ok {
		if always, ok := capabilities["alwaysMatch"].(map[string]interface{}); ok {
			if value, present := always[key]; present {
				return value, true
			}
		}
		if desired, ok := capabilities["desiredCapabilities"].(map[string]interface{}); ok {
			if value, present := desired[key]; present {
				return value, true
			}
		}
	}
	return nil, false
}

func (m *certPolicyMockServer) requests() []map[string]interface{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]map[string]interface{}, len(m.sessionRequests))
	copy(out, m.sessionRequests)
	return out
}

func (m *certPolicyMockServer) deletedSessions() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.deleted...)
}

func (m *certPolicyMockServer) policyForSession(sessionID string) (bool, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	policy, ok := m.sessionPolicy[sessionID]
	return policy, ok
}

func (m *certPolicyMockServer) commands() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.cdpCommands...)
}

func (m *certPolicyMockServer) acceptInsecureValueForRequest(t *testing.T, index int) bool {
	t.Helper()
	requests := m.requests()
	if index >= len(requests) {
		t.Fatalf("session request %d missing; requests=%d", index, len(requests))
	}
	value, present := requestedCapabilityValue(requests[index], "acceptInsecureCerts")
	if !present {
		t.Fatalf("session request %d did not carry acceptInsecureCerts: %#v", index, requests[index])
	}
	boolean, ok := value.(bool)
	if !ok {
		t.Fatalf("acceptInsecureCerts capability type = %T, want bool", value)
	}
	return boolean
}

type certPolicyContext struct {
	mu            sync.Mutex
	config        *cfg.Config
	instance      SeleniumInstance
	wd            WebDriver
	closed        bool
	returned      bool
	opMu          sync.Mutex
	policy        bool
	trackedID     string
	trackedPolicy bool
	quarantined   bool
}

func (c *certPolicyContext) GetWebDriver() *WebDriver          { return &c.wd }
func (c *certPolicyContext) GetConfig() *cfg.Config            { return c.config }
func (c *certPolicyContext) GetSource() *cdb.Source            { return nil }
func (c *certPolicyContext) GetVDIClosedFlag() *bool           { return &c.closed }
func (c *certPolicyContext) SetVDIClosedFlag(value bool)       { c.closed = value }
func (c *certPolicyContext) GetVDIOperationMutex() *sync.Mutex { return &c.opMu }
func (c *certPolicyContext) GetVDIReturnedFlag() *bool         { return &c.returned }
func (c *certPolicyContext) SetVDIReturnedFlag(value bool)     { c.returned = value }
func (c *certPolicyContext) GetVDIInstance() *SeleniumInstance { return &c.instance }
func (c *certPolicyContext) GetVDIAbortError() error           { return nil }
func (c *certPolicyContext) AcceptInsecureCerts() bool         { return c.policy }
func (c *certPolicyContext) SessionCertificatePolicy(sessionID string) (bool, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.trackedID == "" || c.trackedID != sessionID {
		return false, false
	}
	return c.trackedPolicy, true
}
func (c *certPolicyContext) RecordSessionCertificatePolicy(sessionID string, acceptInsecure bool) {
	c.mu.Lock()
	c.trackedID = sessionID
	c.trackedPolicy = acceptInsecure
	c.mu.Unlock()
}
func (c *certPolicyContext) QuarantineSession(string)          { c.quarantined = true }
func (c *certPolicyContext) QuarantineUnsettledSession(string) { c.quarantined = true }
func (c *certPolicyContext) ConnectReplacementVDI(sel SeleniumInstance, browserType int) (WebDriver, error) {
	return ConnectVDI(c, sel, browserType)
}

func newCertPolicyContext(sel SeleniumInstance, policy bool) *certPolicyContext {
	return &certPolicyContext{
		config:   &cfg.Config{Selenium: []cfg.Selenium{sel.Config}},
		instance: sel,
		policy:   policy,
	}
}

func newCertPolicyInstance(t *testing.T, server *httptest.Server, browser string) SeleniumInstance {
	t.Helper()
	host, portText, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	port := 0
	if _, err := fmt.Sscanf(portText, "%d", &port); err != nil {
		t.Fatal(err)
	}
	return SeleniumInstance{Config: cfg.Selenium{
		Name: "vdi-cert", Type: browser, Host: host, Port: port,
	}}
}

func TestConnectVDIConstructsAcceptInsecureCertsCapability(t *testing.T) {
	for _, browser := range []string{BrowserChrome, BrowserChromium, BrowserFirefox} {
		for _, policy := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s_%t", browser, policy), func(t *testing.T) {
				server, mock := newCertPolicyMockServer(t)
				sel := newCertPolicyInstance(t, server, browser)
				ctx := newCertPolicyContext(sel, policy)
				wd, err := ConnectVDI(ctx, sel, 1)
				if err != nil {
					t.Fatalf("ConnectVDI: %v", err)
				}
				if wd == nil {
					t.Fatal("ConnectVDI returned nil driver")
				}
				if got := mock.acceptInsecureValueForRequest(t, 0); got != policy {
					t.Fatalf("session acceptInsecureCerts = %v, want %v", got, policy)
				}
				recorded, known := ctx.SessionCertificatePolicy(wd.SessionID())
				if !known || recorded != policy {
					t.Fatalf("recorded session policy = (%v,%v), want (%v,true)", recorded, known, policy)
				}
				_ = wd.Quit()
			})
		}
	}
}

func TestConnectVDIRejectsUnsupportedAcceptInsecureCertsBrowser(t *testing.T) {
	server, mock := newCertPolicyMockServer(t)
	sel := newCertPolicyInstance(t, server, "safari")
	ctx := newCertPolicyContext(sel, true)
	_, err := ConnectVDI(ctx, sel, 1)
	if err == nil {
		t.Fatal("unsupported browser accepted accept_insecure_certs")
	}
	if !strings.Contains(err.Error(), "accept_insecure_certs") || !strings.Contains(err.Error(), "safari") {
		t.Fatalf("diagnostic = %v, want explicit unsupported-browser message", err)
	}
	if got := len(mock.requests()); got != 0 {
		t.Fatalf("session creation was attempted for unsupported browser: %d", got)
	}
}

func TestSessionCreationPolicyErrorClassifiesCapabilityRejection(t *testing.T) {
	for _, err := range []error{
		errors.New("invalid argument: acceptInsecureCerts is not supported"),
		errors.New("session not created: accept insecure certs not supported"),
	} {
		got := sessionCreationPolicyError(err, true, "vdi-cert")
		if got == nil || !strings.Contains(got.Error(), "rejected acceptInsecureCerts") {
			t.Fatalf("sessionCreationPolicyError(%v) = %v, want clear capability diagnostic", err, got)
		}
	}
	if got := sessionCreationPolicyError(errors.New("connection reset by peer"), true, "vdi-cert"); got != nil {
		t.Fatalf("transient connection error was classified as capability rejection: %v", got)
	}
	if got := sessionCreationPolicyError(errors.New("invalid argument"), false, "vdi-cert"); got != nil {
		t.Fatalf("capability error without requested policy was classified: %v", got)
	}
}

func TestConnectVDIDriverRejectsAcceptInsecureCertsImmediately(t *testing.T) {
	server, mock := newCertPolicyMockServer(t)
	mock.rejectPolicy = true
	sel := newCertPolicyInstance(t, server, BrowserFirefox)
	ctx := newCertPolicyContext(sel, true)
	_, err := ConnectVDI(ctx, sel, 1)
	if err == nil || !strings.Contains(err.Error(), "rejected acceptInsecureCerts") {
		t.Fatalf("ConnectVDI error = %v, want clear rejection", err)
	}
	if got := len(mock.requests()); got != 0 {
		t.Fatalf("rejected capability should not be retried into session creation: %d", got)
	}
}

func TestConnectVDITerminatesSessionWhenCertificatePolicyChanges(t *testing.T) {
	server, mock := newCertPolicyMockServer(t)
	sel := newCertPolicyInstance(t, server, BrowserChrome)

	permissive := newCertPolicyContext(sel, true)
	first, err := ConnectVDI(permissive, sel, 1)
	if err != nil {
		t.Fatalf("first ConnectVDI: %v", err)
	}
	firstSessionID := first.SessionID()
	// Simulate the caller storing the driver on the context before a later
	// reconnect for a source that requires certificate enforcement.
	permissive.wd = first
	permissive.policy = false
	second, err := ConnectVDI(permissive, sel, 1)
	if err != nil {
		t.Fatalf("second ConnectVDI: %v", err)
	}
	if firstSessionID == second.SessionID() {
		t.Fatal("session was reused across conflicting certificate policies")
	}
	if got := mock.acceptInsecureValueForRequest(t, 0); !got {
		t.Fatalf("first session acceptInsecureCerts = %v, want true", got)
	}
	if got := mock.acceptInsecureValueForRequest(t, 1); got {
		t.Fatalf("second session acceptInsecureCerts = %v, want false", got)
	}
	deleted := mock.deletedSessions()
	found := false
	for _, id := range deleted {
		if id == firstSessionID {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("permissive session %q was not terminated before strict replacement; deleted=%v",
			firstSessionID, deleted)
	}
	_ = second.Quit()

	// A separate source context on the same VDI starts with the secure default
	// and never inherits the earlier permissive decision.
	strict := newCertPolicyContext(sel, false)
	third, err := ConnectVDI(strict, sel, 1)
	if err != nil {
		t.Fatalf("third ConnectVDI: %v", err)
	}
	if got := mock.acceptInsecureValueForRequest(t, 2); got {
		t.Fatalf("strict source session acceptInsecureCerts = %v, want false", got)
	}
	_ = third.Quit()
}

func TestResetVDIReappliesCertificatePolicy(t *testing.T) {
	server, mock := newCertPolicyMockServer(t)
	sel := newCertPolicyInstance(t, server, BrowserChrome)
	ctx := newCertPolicyContext(sel, true)

	first, err := ConnectVDI(ctx, sel, 1)
	if err != nil {
		t.Fatalf("initial ConnectVDI: %v", err)
	}
	firstSessionID := first.SessionID()
	ctx.wd = first
	if err := ResetVDI(ctx, 1); err != nil {
		t.Fatalf("ResetVDI: %v", err)
	}
	if ctx.wd == nil || ctx.wd.SessionID() == firstSessionID {
		t.Fatal("ResetVDI did not install a fresh session")
	}
	if got := mock.acceptInsecureValueForRequest(t, 1); !got {
		t.Fatalf("reset session acceptInsecureCerts = %v, want true", got)
	}
	recorded, known := ctx.SessionCertificatePolicy(ctx.wd.SessionID())
	if !known || !recorded {
		t.Fatalf("reset session policy not recorded: (%v,%v)", recorded, known)
	}

	ctx.policy = false
	if err := ResetVDI(ctx, 1); err != nil {
		t.Fatalf("second ResetVDI: %v", err)
	}
	if got := mock.acceptInsecureValueForRequest(t, 2); got {
		t.Fatalf("strict reset session acceptInsecureCerts = %v, want false", got)
	}
	if len(mock.deletedSessions()) < 2 {
		t.Fatalf("old sessions were not terminated on reset: %v", mock.deletedSessions())
	}
}

func TestConnectVDIEnablesPageDomainWithDefaultConfig(t *testing.T) {
	server, mock := newCertPolicyMockServer(t)
	sel := newCertPolicyInstance(t, server, BrowserChrome)
	ctx := newCertPolicyContext(sel, false)
	if ctx.config.Crawler.CollectXHR {
		t.Fatal("fixture must exercise the default CollectXHR=false configuration")
	}
	wd, err := ConnectVDI(ctx, sel, 1)
	if err != nil {
		t.Fatalf("ConnectVDI: %v", err)
	}
	defer func() { _ = wd.Quit() }()
	commands := mock.commands()
	pageEnabled := false
	for _, command := range commands {
		if command == "Page.enable" {
			pageEnabled = true
			break
		}
	}
	if !pageEnabled {
		t.Fatalf("ConnectVDI did not enable the CDP Page domain; commands=%v", commands)
	}
}

func TestConnectVDICompatibleConcurrentSourcesKeepCertificatePoliciesIsolated(t *testing.T) {
	server, mock := newCertPolicyMockServer(t)
	sel := newCertPolicyInstance(t, server, BrowserChrome)
	const sourceCount = 4
	contexts := make([]*certPolicyContext, sourceCount)
	drivers := make([]WebDriver, sourceCount)
	for i := range contexts {
		contexts[i] = newCertPolicyContext(sel, i%2 == 1)
	}

	connectAll := func(phase string, current []WebDriver) {
		t.Helper()
		errCh := make(chan error, sourceCount)
		var wg sync.WaitGroup
		for i := range contexts {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				if current != nil {
					contexts[i].wd = current[i]
				}
				wd, err := ConnectVDI(contexts[i], sel, 1)
				if err != nil {
					errCh <- fmt.Errorf("%s source %d: %w", phase, i, err)
					return
				}
				drivers[i] = wd
			}(i)
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Error(err)
		}
		if t.Failed() {
			t.FailNow()
		}
	}

	connectAll("initial", nil)
	initialSessions := make([]string, sourceCount)
	for i, wd := range drivers {
		sessionID := wd.SessionID()
		initialSessions[i] = sessionID
		want := i%2 == 1
		got, ok := mock.policyForSession(sessionID)
		if !ok || got != want {
			t.Fatalf("source %d session %q requested acceptInsecureCerts=%v (known=%v), want %v",
				i, sessionID, got, ok, want)
		}
		recorded, known := contexts[i].SessionCertificatePolicy(sessionID)
		if !known || recorded != want {
			t.Fatalf("source %d tracked policy = (%v,%v), want (%v,true)",
				i, recorded, known, want)
		}
		for j, other := range initialSessions {
			if i == j || other == "" {
				continue
			}
			if _, known := contexts[i].SessionCertificatePolicy(other); known {
				t.Fatalf("source %d tracker accepted source %d session %q", i, j, other)
			}
		}
	}

	// Flip every source policy and reconnect concurrently. Each conflicting
	// session must be terminated and replaced without affecting its peers.
	for i := range contexts {
		contexts[i].policy = !contexts[i].policy
	}
	connectAll("reconnect", drivers)
	for i, wd := range drivers {
		sessionID := wd.SessionID()
		if sessionID == initialSessions[i] {
			t.Fatalf("source %d reused session %q after policy change", i, sessionID)
		}
		want := i%2 == 0
		got, ok := mock.policyForSession(sessionID)
		if !ok || got != want {
			t.Fatalf("source %d replacement session %q requested acceptInsecureCerts=%v (known=%v), want %v",
				i, sessionID, got, ok, want)
		}
		recorded, known := contexts[i].SessionCertificatePolicy(sessionID)
		if !known || recorded != want {
			t.Fatalf("source %d replacement tracked policy = (%v,%v), want (%v,true)",
				i, recorded, known, want)
		}
	}
	deleted := make(map[string]bool)
	for _, id := range mock.deletedSessions() {
		deleted[id] = true
	}
	for i, id := range initialSessions {
		if !deleted[id] {
			t.Fatalf("source %d old session %q was not terminated on reconnect", i, id)
		}
	}
	for _, wd := range drivers {
		_ = wd.Quit()
	}
}
