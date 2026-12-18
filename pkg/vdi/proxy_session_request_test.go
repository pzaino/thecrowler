package vdi

import (
	"encoding/json"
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

type capturedSessionRequest struct {
	body []byte
}

func newMockWebDriverServer(t *testing.T) (*httptest.Server, *capturedSessionRequest, func()) {
	t.Helper()
	captured := &capturedSessionRequest{}
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		body, _ := io.ReadAll(r.Body)
		path := r.URL.Path
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/session"):
			mu.Lock()
			captured.body = append([]byte(nil), body...)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"value":{"sessionId":"sess-1","capabilities":{"browserName":"firefox"}},"sessionId":"sess-1","status":0}`))
		case r.Method == http.MethodDelete && strings.Contains(path, "/session/"):
			_, _ = w.Write([]byte(`{"value":null,"status":0}`))
		case strings.Contains(path, "/goog/cdp/execute"):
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
		default:
			_, _ = w.Write([]byte(`{"value":null,"status":0}`))
		}
	}))
	host, portText, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		server.Close()
		t.Fatalf("split httptest address: %v", err)
	}
	var port int
	if _, err := fmt.Sscanf(portText, "%d", &port); err != nil {
		server.Close()
		t.Fatalf("parse httptest port: %v", err)
	}
	if host != "127.0.0.1" {
		server.Close()
		t.Fatalf("unexpected httptest host %q", host)
	}
	return server, captured, nil
}

func TestConnectVDISendsExplicitDirectProxyCapabilityOnSessionRequest(t *testing.T) {
	server, captured, _ := newMockWebDriverServer(t)
	defer server.Close()

	host, portText, _ := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	port := 0
	_, _ = fmt.Sscanf(portText, "%d", &port)
	sel := SeleniumInstance{Config: cfg.Selenium{
		Name: "vdi-1", Type: "firefox", Host: host, Port: port,
		ProxyURL: "http://vdi-default:8080",
	}}
	ctx := newFakeProxyContext("", sel)
	ctx.source = &cdb.Source{ID: 1}
	ctx.effective = ""
	ctx.effectiveSet = true
	ctx.effectiveSrc = string(cfg.ProxySourceNoProxy)

	wd, err := ConnectVDI(ctx, sel, 1)
	if err != nil {
		t.Fatalf("ConnectVDI explicit direct: %v", err)
	}
	if wd != nil {
		_ = wd.Quit()
	}
	if len(captured.body) == 0 {
		t.Fatal("session creation request was not captured")
	}
	var request map[string]interface{}
	if err := json.Unmarshal(captured.body, &request); err != nil {
		t.Fatalf("decode session request: %v", err)
	}
	if !requestContainsDirectProxy(request) {
		t.Fatalf("session request did not carry W3C direct proxy capability: %s", captured.body)
	}
}

func TestConnectVDISendsManualProxyCapabilityOnSessionRequest(t *testing.T) {
	server, captured, _ := newMockWebDriverServer(t)
	defer server.Close()
	host, portText, _ := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	port := 0
	_, _ = fmt.Sscanf(portText, "%d", &port)
	sel := SeleniumInstance{Config: cfg.Selenium{
		Name: "vdi-1", Type: "firefox", Host: host, Port: port,
		ProxyURL: "http://vdi-default:8080",
	}}
	ctx := newFakeProxyContext("", sel)
	ctx.source = &cdb.Source{ID: 1}
	ctx.effective = "http://source-proxy:3128"
	ctx.effectiveSet = true
	ctx.effectiveSrc = string(cfg.ProxySourceCanonical)

	wd, err := ConnectVDI(ctx, sel, 1)
	if err != nil {
		t.Fatalf("ConnectVDI manual proxy: %v", err)
	}
	if wd != nil {
		_ = wd.Quit()
	}
	var request map[string]interface{}
	if err := json.Unmarshal(captured.body, &request); err != nil {
		t.Fatalf("decode session request: %v", err)
	}
	if !requestContainsProxyType(request, "manual") || !strings.Contains(string(captured.body), "source-proxy:3128") {
		t.Fatalf("session request did not carry manual proxy capability: %s", captured.body)
	}
}

func requestContainsDirectProxy(request map[string]interface{}) bool {
	return requestContainsProxyType(request, "direct")
}

func requestContainsProxyType(request map[string]interface{}, proxyType string) bool {
	check := func(value interface{}) bool {
		proxy, ok := value.(map[string]interface{})
		if !ok {
			return false
		}
		return proxy["proxyType"] == proxyType
	}
	if desired, ok := request["desiredCapabilities"].(map[string]interface{}); ok && check(desired["proxy"]) {
		return true
	}
	if capabilities, ok := request["capabilities"].(map[string]interface{}); ok {
		if always, ok := capabilities["alwaysMatch"].(map[string]interface{}); ok && check(always["proxy"]) {
			return true
		}
		if desired, ok := capabilities["desiredCapabilities"].(map[string]interface{}); ok && check(desired["proxy"]) {
			return true
		}
	}
	return false
}

func TestConnectVDISendsChromiumDirectLaunchArgsOnSessionRequest(t *testing.T) {
	for _, browserType := range []string{BrowserChrome, BrowserChromium} {
		t.Run(browserType, func(t *testing.T) {
			server, captured, _ := newMockWebDriverServer(t)
			defer server.Close()
			host, portText, _ := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
			port := 0
			_, _ = fmt.Sscanf(portText, "%d", &port)
			sel := SeleniumInstance{Config: cfg.Selenium{
				Name: "vdi-1", Type: browserType, Host: host, Port: port,
				ProxyURL: "http://vdi-default:8080",
			}}
			ctx := newFakeProxyContext("", sel)
			ctx.source = &cdb.Source{ID: 1}
			ctx.effective = ""
			ctx.effectiveSet = true
			ctx.effectiveSrc = string(cfg.ProxySourceNoProxy)

			wd, err := ConnectVDI(ctx, sel, 1)
			if err != nil {
				t.Fatalf("ConnectVDI %s explicit direct: %v", browserType, err)
			}
			if wd != nil {
				_ = wd.Quit()
			}
			serialized := string(captured.body)
			if !strings.Contains(serialized, "--no-proxy-server") {
				t.Fatalf("session request missing --no-proxy-server: %s", serialized)
			}
			for _, forbidden := range []string{"--proxy-server=", "--force-proxy-for-all"} {
				if strings.Contains(serialized, forbidden) {
					t.Fatalf("session request contains conflicting %q: %s", forbidden, serialized)
				}
			}
		})
	}
}
