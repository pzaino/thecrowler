package vdi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/go-auxiliaries/selenium"
	"github.com/go-auxiliaries/selenium/chrome"
	"github.com/go-auxiliaries/selenium/firefox"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
)

func mustResolveProxy(t testing.TB, in cfg.EffectiveProxyInput) cfg.ProxyResolution {
	t.Helper()
	resolution, err := cfg.ResolveEffectiveProxy(in)
	if err != nil {
		t.Fatalf("ResolveEffectiveProxy(%+v): %v", in, err)
	}
	return resolution
}

func TestVDSessionSharedProxyResolverPrecedence(t *testing.T) {
	const vdiProxy = "http://vdi-proxy:8080"
	const customProxy = "http://custom-proxy:3128"
	const topProxy = "http://source-proxy:8888"
	tests := []struct {
		name       string
		in         cfg.EffectiveProxyInput
		want       string
		wantSource cfg.ProxySource
		explicit   bool
	}{
		{
			name:       "all absent inherits VDI",
			in:         cfg.EffectiveProxyInput{VDIProxy: vdiProxy},
			want:       vdiProxy,
			wantSource: cfg.ProxySourceVDI,
		},
		{
			name:       "custom fills absent top",
			in:         cfg.EffectiveProxyInput{CustomProxy: customProxy, CustomProxyPresent: true, VDIProxy: vdiProxy},
			want:       customProxy,
			wantSource: cfg.ProxySourceCustomVDI,
		},
		{
			name:       "custom no_proxy disables",
			in:         cfg.EffectiveProxyInput{CustomProxy: "no_proxy", CustomProxyPresent: true, VDIProxy: vdiProxy},
			want:       "",
			wantSource: cfg.ProxySourceNoProxy,
			explicit:   true,
		},
		{
			name:       "top wins over custom",
			in:         cfg.EffectiveProxyInput{LegacyProxy: topProxy, LegacyProxyPresent: true, CustomProxy: customProxy, CustomProxyPresent: true, VDIProxy: vdiProxy},
			want:       topProxy,
			wantSource: cfg.ProxySourceLegacy,
		},
		{
			name:       "top no_proxy wins over custom",
			in:         cfg.EffectiveProxyInput{LegacyProxy: "no_proxy", LegacyProxyPresent: true, CustomProxy: customProxy, CustomProxyPresent: true, VDIProxy: vdiProxy},
			want:       "",
			wantSource: cfg.ProxySourceNoProxy,
			explicit:   true,
		},
		{
			name:       "canonical no_proxy wins over all",
			in:         cfg.EffectiveProxyInput{SourceProxy: "  no_proxy  ", LegacyProxy: topProxy, LegacyProxyPresent: true, CustomProxy: customProxy, CustomProxyPresent: true, VDIProxy: vdiProxy},
			want:       "",
			wantSource: cfg.ProxySourceNoProxy,
			explicit:   true,
		},
		{
			name:       "top empty falls to custom",
			in:         cfg.EffectiveProxyInput{LegacyProxy: "", LegacyProxyPresent: true, CustomProxy: customProxy, CustomProxyPresent: true, VDIProxy: vdiProxy},
			want:       customProxy,
			wantSource: cfg.ProxySourceCustomVDI,
		},
		{
			name:       "no proxy anywhere stays direct",
			in:         cfg.EffectiveProxyInput{},
			want:       "",
			wantSource: cfg.ProxySourceDirect,
		},
		{
			name:       "legacy uppercase sentinel is a value",
			in:         cfg.EffectiveProxyInput{LegacyProxy: "NO_PROXY", LegacyProxyPresent: true, VDIProxy: vdiProxy},
			want:       "NO_PROXY",
			wantSource: cfg.ProxySourceLegacy,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := mustResolveProxy(t, tc.in)
			if got.URL != tc.want || got.Source != tc.wantSource || got.ExplicitDirect != tc.explicit {
				t.Errorf("resolution = %+v, want URL %q source %q explicit %t", got, tc.want, tc.wantSource, tc.explicit)
			}
		})
	}
}

func TestCustomVDIProxyResolutionUsesPositionalSourceLayer(t *testing.T) {
	leased := cfg.Selenium{Name: "vdi-1", Type: "chrome", Host: "selenium-1", Port: 4444, ProxyURL: "http://global:1"}
	source := cfg.SourceConfig{Custom: map[string]interface{}{
		"vdi": []interface{}{map[string]interface{}{"proxy_url": "http://custom-1:3128"}},
	}}
	resolution, err := cfg.ResolveSourceProxy(cfg.EffectiveVDIInput{
		Leased: leased, LeasedIndex: 0, Merged: []cfg.Selenium{leased}, Source: source,
	})
	if err != nil {
		t.Fatal(err)
	}
	if resolution.URL != "http://custom-1:3128" || resolution.Source != cfg.ProxySourceCustomVDI {
		t.Fatalf("custom resolution = %+v", resolution)
	}
	// A higher-precedence legacy top-level override still wins.
	resolution, err = cfg.ResolveSourceProxy(cfg.EffectiveVDIInput{
		Leased: leased, LeasedIndex: 0, Merged: []cfg.Selenium{leased}, Source: source,
		Raw: json.RawMessage(`{"proxy_url":"http://top:9"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if resolution.URL != "http://top:9" || resolution.Source != cfg.ProxySourceLegacy {
		t.Fatalf("legacy precedence resolution = %+v", resolution)
	}
}

func TestProxyBypassList(t *testing.T) {
	bypass := proxyBypassList()
	if len(bypass) == 0 || bypass[0] != "localhost" {
		t.Errorf("bypass = %v, want localhost first", bypass)
	}
}

func TestFirefoxProxyCapability(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		wantHTTP  string
		wantSSL   string
		wantSOCKS string
		wantVer   int
		wantErr   bool
	}{
		{
			name:  "direct",
			input: "",
		},
		{
			name:  "whitespace",
			input: "   ",
		},
		{
			name:     "HTTP MicroProxy",
			input:    "http://127.0.0.1:8082",
			wantHTTP: "127.0.0.1:8082",
			wantSSL:  "127.0.0.1:8082",
		},
		{
			name:      "SOCKS5 MicroProxy",
			input:     "socks5://127.0.0.1:1080",
			wantSOCKS: "127.0.0.1:1080",
			wantVer:   5,
		},
		{
			name:     "IPv6 listener",
			input:    "http://[::1]:8082",
			wantHTTP: "[::1]:8082",
			wantSSL:  "[::1]:8082",
		},
		{
			name:    "invalid port",
			input:   "http://127.0.0.1:99999",
			wantErr: true,
		},
		{
			name:    "missing port",
			input:   "http://127.0.0.1",
			wantErr: true,
		},
		{
			name:    "browser authentication prohibited",
			input:   "http://user:password@127.0.0.1:8082",
			wantErr: true,
		},
		{
			name:    "HTTPS downstream unsupported",
			input:   "https://127.0.0.1:8443",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := firefoxProxyCapability(tc.input)

			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, wantErr = %t", err, tc.wantErr)
			}
			if tc.wantErr {
				return
			}

			if tc.wantHTTP == "" && tc.wantSOCKS == "" {
				if got != nil {
					t.Fatalf("expected nil proxy, got %+v", got)
				}
				return
			}

			if got == nil {
				t.Fatal("expected proxy capability")
			}

			if got.Type != selenium.Manual {
				t.Errorf("type = %q, want manual", got.Type)
			}
			if got.HTTP != tc.wantHTTP || got.SSL != tc.wantSSL {
				t.Errorf("HTTP/SSL = %q/%q, want %q/%q",
					got.HTTP, got.SSL, tc.wantHTTP, tc.wantSSL)
			}
			if got.SOCKS != tc.wantSOCKS ||
				got.SOCKSVersion != tc.wantVer {
				t.Errorf("SOCKS/version = %q/%d, want %q/%d",
					got.SOCKS, got.SOCKSVersion,
					tc.wantSOCKS, tc.wantVer)
			}
		})
	}
}

func proxyTestCrawler() cfg.Crawler {
	return cfg.Crawler{
		RequestImages:  true,
		RequestCSS:     true,
		RequestScripts: true,
		RequestPlugins: true,
	}
}

func hasFlag(args []string, prefix string) (string, bool) {
	for _, a := range args {
		if strings.HasPrefix(a, prefix) {
			return a, true
		}
	}
	return "", false
}

func TestBuildLaunchArgsProxySurfaces(t *testing.T) {
	const proxy = "http://proxy:8080"
	chromeArgs := buildLaunchArgs(BrowserChrome, BrowserChrome, "ua", proxyTestCrawler(), proxy)
	if got, ok := hasFlag(chromeArgs, "--proxy-server="); !ok || got != "--proxy-server="+proxy {
		t.Errorf("chrome proxy flag = %q, %t", got, ok)
	}

	// Firefox must not receive binary-unknown proxy switches; its proxy
	// travels via the W3C capability instead.
	firefoxArgs := buildLaunchArgs(BrowserFirefox, BrowserFirefox, "ua", proxyTestCrawler(), proxy)
	for _, prefix := range []string{"--proxy-server=", "--force-proxy-for-all", "--proxy-bypass-list="} {
		if got, ok := hasFlag(firefoxArgs, prefix); ok {
			t.Errorf("firefox args must not contain %q (got %q)", prefix, got)
		}
	}
	if _, ok := hasFlag(firefoxArgs, "--user-agent=ua"); !ok {
		t.Error("firefox args lost the user-agent flag")
	}
}

func TestRedactProxyURL(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"http://user:s3cr3t@proxy:8080", "http://***@proxy:8080"},
		{"http://user@proxy:8080", "http://***@proxy:8080"},
		{"http://proxy:8080", "http://proxy:8080"},
		{"http://proxy:8080/some/path?q=1", "http://proxy:8080/some/path?q=1"},
		{"socks5://u:p@h:1080", "socks5://***@h:1080"},
		{"", ""},
		{"   ", ""},
		{"http://[::1", "http://[::1"}, // malformed but secret-free: stays visible for diagnosis
		{"justastring", "justastring"}, // no userinfo shape: nothing to scrub
		{"user:pass@host:9", "***@host:9"},
		{"user@", "redacted-invalid-proxy"},
		{"u@ho st", "redacted-invalid-proxy"},
	}
	for _, tc := range tests {
		if got := redactProxyURL(tc.in); got != tc.want {
			t.Errorf("redactProxyURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRedactedCapabilities(t *testing.T) {
	const secret = "http://user:s3cr3t@proxy:8080"
	args := []string{"--incognito", "--proxy-server=" + secret, "--v=1"}
	caps := selenium.Capabilities{"browserName": "chrome"}
	caps.AddChrome(chrome.Capabilities{Args: args, W3C: true, Prefs: map[string]interface{}{"k": "v"}})

	redacted := redactedCapabilities(caps)
	cc, ok := redacted[chrome.CapabilitiesKey].(chrome.Capabilities)
	if !ok {
		t.Fatalf("redacted caps missing chrome options: %v", redacted)
	}
	joined := strings.Join(cc.Args, " ")
	if strings.Contains(joined, "s3cr3t") || strings.Contains(joined, "user@") {
		t.Errorf("redacted args leak credentials: %v", cc.Args)
	}
	if !strings.Contains(joined, "--proxy-server=http://***@proxy:8080") {
		t.Errorf("redacted args lost host/port context: %v", cc.Args)
	}
	// Original must be unmutated.
	orig := caps[chrome.CapabilitiesKey].(chrome.Capabilities)
	if strings.Join(orig.Args, " ") != strings.Join(args, " ") {
		t.Errorf("original caps mutated: %v", orig.Args)
	}
	// Firefox branch redacts too; nil and proxy-free caps pass through.
	fcaps := selenium.Capabilities{"browserName": "firefox"}
	fcaps.AddFirefox(firefox.Capabilities{Args: args})
	if got := redactedCapabilities(fcaps)[firefox.CapabilitiesKey].(firefox.Capabilities); strings.Contains(strings.Join(got.Args, " "), "s3cr3t") {
		t.Errorf("firefox redaction leaks: %v", got.Args)
	}
	if redactedCapabilities(nil) != nil {
		t.Error("nil caps must stay nil")
	}
	plain := selenium.Capabilities{"browserName": "chrome"}
	if _, ok := redactedCapabilities(plain)["browserName"]; !ok {
		t.Error("proxy-free caps altered")
	}
}

func TestCustomVDIMergeFeedsSessionResolution(t *testing.T) {
	// End-to-end across the merge/resolve seam using the documented source
	// shape {"custom": {"vdi": [{"proxy_url": ...}]}}: the merged process
	// config carries the custom VDI proxy, and the shared resolver reproduces
	// the per-source precedence.
	base := cfg.Config{Selenium: []cfg.Selenium{
		{Name: "vdi-1", Type: "chrome", Host: "h1", Port: 4444, ProxyURL: "http://global:1"},
	}}
	source := cfg.SourceConfig{Custom: map[string]interface{}{
		"vdi": []interface{}{map[string]interface{}{"proxy_url": "http://127.0.0.1:8082"}},
	}}
	merged := cfg.CombineConfigs(base, source)
	if merged.Selenium[0].ProxyURL != "http://127.0.0.1:8082" {
		t.Fatalf("merged proxy = %q", merged.Selenium[0].ProxyURL)
	}
	resolution, err := cfg.ResolveSourceProxy(cfg.EffectiveVDIInput{
		Leased: base.Selenium[0], LeasedIndex: 0, Merged: merged.Selenium, Source: source,
	})
	if err != nil {
		t.Fatal(err)
	}
	if resolution.URL != "http://127.0.0.1:8082" || resolution.Source != cfg.ProxySourceCustomVDI {
		t.Fatalf("resolved custom = %+v", resolution)
	}
	// The top-level source key still wins over custom.vdi.
	resolution, err = cfg.ResolveSourceProxy(cfg.EffectiveVDIInput{
		Leased: base.Selenium[0], LeasedIndex: 0, Merged: merged.Selenium, Source: source,
		Raw: json.RawMessage(`{"proxy_url":"http://top:9"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if resolution.URL != "http://top:9" || resolution.Source != cfg.ProxySourceLegacy {
		t.Fatalf("resolved legacy = %+v", resolution)
	}
}

func TestPoolProxyIsolation(t *testing.T) {
	pool := NewPool(2)
	for _, tc := range []struct {
		name, proxy string
		port        int
	}{
		{"vdi-a", "http://proxy-a:1111", 4444},
		{"vdi-b", "http://proxy-b:2222", 4445},
	} {
		if err := pool.Add(SeleniumInstance{Config: cfg.Selenium{
			Name: tc.name, Host: "localhost", Port: tc.port, Type: "chrome", ProxyURL: tc.proxy,
		}}); err != nil {
			t.Fatalf("add %s: %v", tc.name, err)
		}
	}

	// Two sources with different top-level proxies resolve independently.
	sourceA := `{"proxy_url": "http://source-a:9001"}`
	sourceB := `{"proxy_url": "http://source-b:9002"}`
	seen := map[string]int{}
	for slot, src := range []string{sourceA, sourceB} {
		lease, instance, err := pool.AcquireContext(context.Background(), "")
		if err != nil {
			t.Fatalf("acquire: %v", err)
		}
		var sourceConfig map[string]interface{}
		if err := json.Unmarshal([]byte(src), &sourceConfig); err != nil {
			t.Fatal(err)
		}
		val, _ := sourceConfig["proxy_url"].(string)
		effective := mustResolveProxy(t, cfg.EffectiveProxyInput{
			LegacyProxy: val, LegacyProxyPresent: true, VDIProxy: instance.Config.ProxyURL,
		}).URL
		args := buildLaunchArgs("chrome", "chrome", "ua", proxyTestCrawler(), effective)
		flag, ok := hasFlag(args, "--proxy-server=")
		if !ok {
			t.Fatalf("slot %d: no proxy flag in %v", slot, args)
		}
		seen[flag]++
		if err := lease.Release(); err != nil {
			t.Fatalf("release: %v", err)
		}
	}
	if len(seen) != 2 || seen["--proxy-server=http://source-a:9001"] != 1 || seen["--proxy-server=http://source-b:9002"] != 1 {
		t.Errorf("proxy isolation broken, flags seen: %v", seen)
	}
	if got := pool.Available(); got != 2 {
		t.Errorf("available = %d, want 2", got)
	}

	// Re-acquiring the same slot for a third source must resolve afresh
	// (never serve the previous source's proxy from slot state).
	lease, instance, err := pool.AcquireContext(context.Background(), "")
	if err != nil {
		t.Fatalf("re-acquire: %v", err)
	}
	defer func() {
		if err := lease.Release(); err != nil {
			t.Errorf("release: %v", err)
		}
	}()
	effective := mustResolveProxy(t, cfg.EffectiveProxyInput{
		LegacyProxy: "http://source-c:9003", LegacyProxyPresent: true, VDIProxy: instance.Config.ProxyURL,
	}).URL
	args := buildLaunchArgs("chrome", "chrome", "ua", proxyTestCrawler(), effective)
	if flag, ok := hasFlag(args, "--proxy-server="); !ok || flag != "--proxy-server=http://source-c:9003" {
		t.Errorf("re-acquired slot flag = %q, %t (stale proxy leakage)", flag, ok)
	}
}

func TestPoolReloadPicksNewProxy(t *testing.T) {
	// SIGHUP-analog at pool level: a rebuilt pool carries the reloaded VDI
	// defaults, so future sessions resolve them; nothing is cached.
	oldPool := NewPool(1)
	if err := oldPool.Add(SeleniumInstance{Config: cfg.Selenium{
		Name: "vdi-1", Host: "localhost", Port: 4444, Type: "chrome", ProxyURL: "http://old:1",
	}}); err != nil {
		t.Fatal(err)
	}
	newPool := NewPool(1)
	if err := newPool.Add(SeleniumInstance{Config: cfg.Selenium{
		Name: "vdi-1", Host: "localhost", Port: 4444, Type: "chrome", ProxyURL: "http://new:2",
	}}); err != nil {
		t.Fatal(err)
	}
	_, oldInstance, err := oldPool.AcquireContext(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	_, newInstance, err := newPool.AcquireContext(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if got := mustResolveProxy(t, cfg.EffectiveProxyInput{VDIProxy: oldInstance.Config.ProxyURL}).URL; got != "http://old:1" {
		t.Errorf("old pool resolves %q", got)
	}
	if got := mustResolveProxy(t, cfg.EffectiveProxyInput{VDIProxy: newInstance.Config.ProxyURL}).URL; got != "http://new:2" {
		t.Errorf("reloaded pool resolves %q", got)
	}
}

func TestProxyResolutionIsStateless(t *testing.T) {
	// SIGHUP-analog: the same source JSON resolved against a reloaded VDI
	// default picks up the new value; the old snapshot is untouched because
	// resolution is a pure function of its inputs (no globals).
	const sourceProxy = "http://source:9000"
	if got := mustResolveProxy(t, cfg.EffectiveProxyInput{LegacyProxy: sourceProxy, LegacyProxyPresent: true, VDIProxy: "http://old-vdi:1"}).URL; got != sourceProxy {
		t.Errorf("before reload = %q", got)
	}
	if got := mustResolveProxy(t, cfg.EffectiveProxyInput{VDIProxy: "http://new-vdi:2"}).URL; got != "http://new-vdi:2" {
		t.Errorf("after reload (inherited) = %q", got)
	}
	// Direct sentinel survives reload on both layers.
	if got := mustResolveProxy(t, cfg.EffectiveProxyInput{
		LegacyProxy: "no_proxy", LegacyProxyPresent: true, CustomProxy: "http://custom:3", CustomProxyPresent: true, VDIProxy: "http://new-vdi:2",
	}); got.URL != "" || got.Source != cfg.ProxySourceNoProxy || !got.ExplicitDirect {
		t.Errorf("no_proxy after reload = %+v, want explicit direct", got)
	}
}

func TestFirefoxProxyCapabilityForDecision(t *testing.T) {
	t.Run("explicit direct uses W3C direct capability", func(t *testing.T) {
		proxy, err := firefoxProxyCapabilityForDecision("", true)
		if err != nil {
			t.Fatal(err)
		}
		if proxy == nil || proxy.Type != selenium.Direct {
			t.Fatalf("proxy = %+v, want W3C direct capability", proxy)
		}
		caps := selenium.Capabilities{"browserName": "firefox"}
		caps.AddProxy(*proxy)
		raw, err := json.Marshal(caps)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"proxy":{"proxyType":"direct"}`) {
			t.Fatalf("serialized capabilities = %s", raw)
		}
	})

	t.Run("unspecified direct keeps historical nil capability", func(t *testing.T) {
		proxy, err := firefoxProxyCapabilityForDecision("", false)
		if err != nil || proxy != nil {
			t.Fatalf("proxy = %+v err=%v, want nil historical direct capability", proxy, err)
		}
	})

	t.Run("ordinary manual proxy preserved", func(t *testing.T) {
		proxy, err := firefoxProxyCapabilityForDecision("socks5://127.0.0.1:1080", false)
		if err != nil || proxy == nil || proxy.Type != selenium.Manual || proxy.SOCKS != "127.0.0.1:1080" {
			t.Fatalf("proxy = %+v err=%v", proxy, err)
		}
	})

	t.Run("explicit direct with non-empty URL rejected", func(t *testing.T) {
		if _, err := firefoxProxyCapabilityForDecision("http://proxy:8080", true); err == nil {
			t.Fatal("explicit direct with a proxy URL was accepted")
		}
	})
}
