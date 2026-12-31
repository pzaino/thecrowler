//go:build integration

package crawler

// Opt-in real-Selenium verification for browser navigation error detection,
// main-document transport classification and the per-source
// crawling_config.accept_insecure_certs policy.
//
//	THECROWLER_E2E_WEBDRIVER=1 \
//	THECROWLER_E2E_WEBDRIVER_URL=http://127.0.0.1:4444/wd/hub \
//	THECROWLER_E2E_FIXTURE_HOST=<address reachable from Selenium> \
//	go test -tags=integration ./pkg/crawler -run '^TestCertificatePolicyBrowserIntegration$' -count=1 -v
//
// The fixtures are local HTTP/HTTPS servers with generated certificates only.
// The optional trusted-certificate fixture uses a fixture-only Chrome SPKI pin
// so the local test CA does not require changing any system trust store.
// A skipped run is not a release pass.

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-auxiliaries/selenium"
	"github.com/go-auxiliaries/selenium/log"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	rules "github.com/pzaino/thecrowler/v2/pkg/ruleset"
	"github.com/pzaino/thecrowler/v2/pkg/vdi"
)

func integrationWebDriverEndpoint(t *testing.T) string {
	t.Helper()
	if strings.TrimSpace(os.Getenv("THECROWLER_E2E_WEBDRIVER")) != "1" {
		t.Skip("set THECROWLER_E2E_WEBDRIVER=1 and provide a reachable Selenium endpoint")
	}
	endpoint := strings.TrimSpace(os.Getenv("THECROWLER_E2E_WEBDRIVER_URL"))
	if endpoint == "" {
		endpoint = "http://127.0.0.1:4444/wd/hub"
	}
	return endpoint
}

func integrationBrowserType() string {
	browser := strings.TrimSpace(os.Getenv("THECROWLER_E2E_WEBDRIVER_BROWSER"))
	if browser == "" {
		browser = "chrome"
	}
	return browser
}

func generateTestCertificate(
	t *testing.T,
	commonName string,
	dnsNames []string,
	ipAddresses []net.IP,
	notBefore, notAfter time.Time,
) (tls.Certificate, *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		t.Fatalf("serial: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: commonName},
		DNSNames:              dnsNames,
		IPAddresses:           ipAddresses,
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	tlsCert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("key pair: %v", err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse certificate: %v", err)
	}
	return tlsCert, parsed
}

func generateCATrustedCertificate(
	t *testing.T,
	host string,
	dnsNames []string,
	ipAddresses []net.IP,
) (tls.Certificate, string) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("CA key: %v", err)
	}
	caSerial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	caTemplate := &x509.Certificate{
		SerialNumber:          caSerial,
		Subject:               pkix.Name{CommonName: "CROWler local test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create CA certificate: %v", err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatalf("parse CA certificate: %v", err)
	}

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("leaf key: %v", err)
	}
	leafSerial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	leafTemplate := &x509.Certificate{
		SerialNumber: leafSerial,
		Subject:      pkix.Name{CommonName: host},
		DNSNames:     dnsNames,
		IPAddresses:  ipAddresses,
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTemplate, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create leaf certificate: %v", err)
	}
	leafPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER})
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	leafKeyDER, err := x509.MarshalECPrivateKey(leafKey)
	if err != nil {
		t.Fatalf("marshal leaf key: %v", err)
	}
	leafKeyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: leafKeyDER})
	tlsCert, err := tls.X509KeyPair(append(leafPEM, caPEM...), leafKeyPEM)
	if err != nil {
		t.Fatalf("leaf key pair: %v", err)
	}
	leafCert, err := x509.ParseCertificate(leafDER)
	if err != nil {
		t.Fatalf("parse leaf certificate: %v", err)
	}
	spkiHash := sha256.Sum256(leafCert.RawSubjectPublicKeyInfo)
	return tlsCert, base64.StdEncoding.EncodeToString(spkiHash[:])
}

func integrationFixtureIPs(host string) []net.IP {
	ips := []net.IP{net.ParseIP("127.0.0.1")}
	if parsed := net.ParseIP(strings.Trim(host, "[]")); parsed != nil {
		ips = append(ips, parsed)
	}
	return ips
}

func startIntegrationTLSServer(t *testing.T, cert tls.Certificate, handler http.Handler) string {
	t.Helper()
	listener, err := tls.Listen("tcp", "0.0.0.0:0", &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{cert},
	})
	if err != nil {
		t.Fatalf("listen TLS fixture: %v", err)
	}
	server := &http.Server{Handler: handler}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	host := fixtureHost(t)
	port := listener.Addr().(*net.TCPAddr).Port
	return "https://" + net.JoinHostPort(host, fmt.Sprintf("%d", port))
}

func startIntegrationHTTPServer(t *testing.T, handler http.Handler) string {
	t.Helper()
	listener, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("listen HTTP fixture: %v", err)
	}
	server := &http.Server{Handler: handler}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	host := fixtureHost(t)
	port := listener.Addr().(*net.TCPAddr).Port
	return "http://" + net.JoinHostPort(host, fmt.Sprintf("%d", port))
}

type certificateFixturePage struct {
	marker string
	title  string
	body   string
}

func certificateFixtureHandler(pages map[string]certificateFixturePage, selfSignedBase string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, selfSignedBase+"/target", http.StatusFound)
			return
		case "/subresource":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = fmt.Fprintf(w, `<html><head><title>Subresource Page</title></head><body><h1>Subresource Page</h1><p>subresource-fixture-marker</p><img src="http://127.0.0.1:1/missing.png"></body></html>`)
			return
		case "/404":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`<html><head><title>Fixture Not Found</title></head><body>fixture-404-marker</body></html>`))
			return
		case "/503":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`<html><head><title>Fixture Unavailable</title></head><body>fixture-503-marker</body></html>`))
			return
		}
		page, ok := pages[r.URL.Path]
		if !ok {
			page = pages["/target"]
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<html><head><title>%s</title></head><body><h1>%s</h1><p>%s</p></body></html>`,
			page.title, page.title, page.marker)
	})
}

func newCertificateIntegrationContext(
	t *testing.T,
	endpoint, sourceURL string,
	acceptInsecure bool,
) *ProcessContext {
	t.Helper()
	parsedEndpoint, err := url.Parse(endpoint)
	if err != nil {
		t.Fatalf("parse Selenium endpoint: %v", err)
	}
	port := 4444
	if parsedPort := parsedEndpoint.Port(); parsedPort != "" {
		if _, scanErr := fmt.Sscanf(parsedPort, "%d", &port); scanErr != nil {
			t.Fatalf("parse Selenium port: %v", scanErr)
		}
	}
	sslMode := "disable"
	if strings.EqualFold(parsedEndpoint.Scheme, "https") {
		sslMode = "enable"
	}
	sel := cfg.Selenium{
		Name:    "cert-e2e-vdi",
		Type:    integrationBrowserType(),
		Host:    parsedEndpoint.Hostname(),
		Port:    port,
		SSLMode: sslMode,
	}
	rawSource := json.RawMessage(fmt.Sprintf(
		`{"version":"1.0","format_version":"1.0.0","source_name":"cert-e2e","crawling_config":{"site":%q,"source_type":"website","accept_insecure_certs":%t}}`,
		sourceURL, acceptInsecure))
	combined, err := cfg.CombineConfig(*cfg.NewConfig(), rawSource)
	if err != nil {
		t.Fatalf("combine source config: %v", err)
	}
	combined.Selenium = []cfg.Selenium{sel}
	combined.Crawler.Interval = "1"
	combined.Crawler.Delay = "0"
	combined.Crawler.Timeout = 30
	combined.Crawler.MaxRetries = 0
	combined.Crawler.ResetCookiesPolicy = "never"
	combined.Crawler.BrowsingMode = "recursive"
	combined.Crawler.CollectHTML = true
	combined.Crawler.CollectContent = true
	combined.Crawler.CollectMetaTags = true
	combined.HTTPHeaders.FollowRedirects = true

	ctx := &ProcessContext{
		config:              combined,
		source:              &cdb.Source{ID: 1, URL: sourceURL, Restricted: 4, Config: &rawSource},
		acceptInsecureCerts: acceptInsecure,
		SelID:               0,
		SelInstance:         vdi.SeleniumInstance{Config: sel},
		Status:              &Status{},
		srcCfg:              map[string]interface{}{"crawling_config": map[string]interface{}{"site": sourceURL, "accept_insecure_certs": acceptInsecure}},
		re:                  &rules.RuleEngine{},
		visitedLinks:        map[string]bool{},
	}
	driver, err := vdi.ConnectVDI(ctx, ctx.SelInstance, 1)
	if err != nil {
		t.Fatalf("ConnectVDI: %v", err)
	}
	ctx.wd = driver
	t.Cleanup(func() {
		_ = driver.Quit()
	})
	return ctx
}

func navigateCertificateFixture(t *testing.T, ctx *ProcessContext, target string) (*DocumentOutcome, error) {
	t.Helper()
	_, _, err := getURLContent(target, ctx.wd, 1, ctx, "cert-e2e", urlPurposePage)
	return ctx.currentDocumentOutcomeSnapshot(), err
}

func assertBrowserRejectsUntrustedCertificate(
	t *testing.T,
	ctx *ProcessContext,
	target string,
) *PageFailureError {
	t.Helper()
	outcome, err := navigateCertificateFixture(t, ctx, target)
	if err == nil {
		t.Fatalf("strict policy accepted untrusted certificate target %s", target)
	}
	var pageErr *PageFailureError
	if !errors.As(err, &pageErr) {
		t.Fatalf("strict navigation error type = %T (%v), want *PageFailureError", err, err)
	}
	if pageErr.DocumentOutcome == nil {
		t.Fatalf("strict navigation failure missing document_outcome: %v", err)
	}
	outcome = pageErr.DocumentOutcome
	if outcome.TransportFailure != "tls" {
		t.Fatalf("strict %s transport_failure = %q, want tls (outcome=%+v)", target, outcome.TransportFailure, outcome)
	}
	if outcome.HTTPStatusKnown {
		t.Fatalf("strict %s invented HTTP status: %+v", target, outcome)
	}
	if !outcome.ErrorDocument {
		t.Fatalf("strict %s did not record browser error document: %+v", target, outcome)
	}
	return pageErr
}

func assertBrowserCollectsTarget(
	t *testing.T,
	ctx *ProcessContext,
	target string,
	wantTitle, wantMarker string,
) *DocumentOutcome {
	t.Helper()
	_, _, err := getURLContent(target, ctx.wd, 1, ctx, "cert-e2e", urlPurposePage)
	if err != nil {
		t.Fatalf("navigation to %s failed: %v", target, err)
	}
	outcome := ctx.currentDocumentOutcomeSnapshot()
	if outcome == nil {
		t.Fatalf("navigation to %s produced no outcome", target)
	}
	if !outcome.HTTPStatusKnown || outcome.HTTPStatus != http.StatusOK {
		t.Fatalf("navigation to %s status = %+v, want known HTTP 200", target, outcome)
	}
	if outcome.TransportFailure != "" || outcome.ErrorDocument {
		t.Fatalf("successful navigation to %s marked failed: %+v", target, outcome)
	}
	pageInfo, currentURL, html, err := collectLoadedWebPage(ctx, ctx.wd, target, "text/html")
	if err != nil {
		t.Fatalf("collectLoadedWebPage(%s): %v", target, err)
	}
	if pageInfo == nil || !strings.Contains(pageInfo.Title, wantTitle) {
		t.Fatalf("collected title for %s = %v, want %q", target, pageInfo, wantTitle)
	}
	if !strings.Contains(html, wantMarker) {
		t.Fatalf("collected HTML for %s missing marker %q (current=%s len=%d)", target, wantMarker, currentURL, len(html))
	}
	if strings.Contains(html, "Privacy error") || strings.Contains(html, "chrome-error://") {
		t.Fatalf("collected browser-generated error content for %s", target)
	}
	return outcome
}

func TestCertificatePolicyBrowserIntegration(t *testing.T) {
	endpoint := integrationWebDriverEndpoint(t)
	logSeleniumGridVersions(t, endpoint)
	host := fixtureHost(t)
	t.Logf("browser=%s fixture_host=%s endpoint=%s", integrationBrowserType(), host, endpoint)

	now := time.Now()
	ips := integrationFixtureIPs(host)
	selfSignedCert, _ := generateTestCertificate(t, "self-signed", []string{"localhost", "cert-self-signed.test"}, ips, now.Add(-time.Hour), now.Add(time.Hour))
	expiredCert, _ := generateTestCertificate(t, "expired", []string{"localhost", "cert-expired.test"}, ips, now.Add(-48*time.Hour), now.Add(-24*time.Hour))
	mismatchCert, _ := generateTestCertificate(t, "wrong-host.example.test", []string{"wrong-host.example.test"}, nil, now.Add(-time.Hour), now.Add(time.Hour))

	selfSignedBase := startIntegrationTLSServer(t, selfSignedCert, certificateFixtureHandler(map[string]certificateFixturePage{
		"/target": {title: "Self-Signed Target", marker: "self-signed-target-marker"},
	}, ""))
	expiredBase := startIntegrationTLSServer(t, expiredCert, certificateFixtureHandler(map[string]certificateFixturePage{
		"/target": {title: "Expired Target", marker: "expired-target-marker"},
	}, ""))
	mismatchBase := startIntegrationTLSServer(t, mismatchCert, certificateFixtureHandler(map[string]certificateFixturePage{
		"/target": {title: "Mismatch Target", marker: "mismatch-target-marker"},
	}, ""))
	plainBase := startIntegrationHTTPServer(t, certificateFixtureHandler(nil, selfSignedBase))

	// Certificate acceptance enabled first: it must collect real content and
	// not affect the strict source created afterwards on the same VDI.
	t.Run("accept true self-signed collects target", func(t *testing.T) {
		ctx := newCertificateIntegrationContext(t, endpoint, selfSignedBase+"/target", true)
		outcome := assertBrowserCollectsTarget(t, ctx, selfSignedBase+"/target", "Self-Signed Target", "self-signed-target-marker")
		if outcome.SecurityState == "" {
			t.Logf("browser did not expose securityState for accepted self-signed certificate")
		} else {
			t.Logf("accepted self-signed securityState=%q", outcome.SecurityState)
		}
	})

	t.Run("strict self-signed rejects browser error document", func(t *testing.T) {
		ctx := newCertificateIntegrationContext(t, endpoint, selfSignedBase+"/target", false)
		pageErr := assertBrowserRejectsUntrustedCertificate(t, ctx, selfSignedBase+"/target")
		t.Logf("strict self-signed diagnostic: %v", pageErr)
	})

	t.Run("strict redirect to certificate error rejects", func(t *testing.T) {
		ctx := newCertificateIntegrationContext(t, endpoint, plainBase+"/redirect", false)
		assertBrowserRejectsUntrustedCertificate(t, ctx, plainBase+"/redirect")
	})

	t.Run("accept true redirect to self-signed collects target", func(t *testing.T) {
		ctx := newCertificateIntegrationContext(t, endpoint, plainBase+"/redirect", true)
		assertBrowserCollectsTarget(t, ctx, plainBase+"/redirect", "Self-Signed Target", "self-signed-target-marker")
	})

	t.Run("strict expired certificate rejects", func(t *testing.T) {
		ctx := newCertificateIntegrationContext(t, endpoint, expiredBase+"/target", false)
		assertBrowserRejectsUntrustedCertificate(t, ctx, expiredBase+"/target")
	})

	t.Run("accept true expired certificate policy", func(t *testing.T) {
		ctx := newCertificateIntegrationContext(t, endpoint, expiredBase+"/target", true)
		outcome, err := navigateCertificateFixture(t, ctx, expiredBase+"/target")
		if err != nil {
			// The browser may refuse an expired certificate even with the
			// capability; the error document must still never be indexed.
			var pageErr *PageFailureError
			if !errors.As(err, &pageErr) || pageErr.DocumentOutcome == nil {
				t.Fatalf("expired certificate navigation failed without diagnostic: %v", err)
			}
			if pageErr.DocumentOutcome.ErrorDocument || pageErr.DocumentOutcome.TransportFailure != "tls" {
				t.Fatalf("expired certificate failure outcome = %+v", pageErr.DocumentOutcome)
			}
			t.Logf("browser refused expired certificate even with acceptInsecureCerts=true: %v", err)
			return
		}
		if outcome == nil || !outcome.HTTPStatusKnown || outcome.HTTPStatus != http.StatusOK {
			t.Fatalf("accepted expired certificate outcome = %+v", outcome)
		}
	})

	t.Run("strict hostname mismatch rejects", func(t *testing.T) {
		ctx := newCertificateIntegrationContext(t, endpoint, mismatchBase+"/target", false)
		assertBrowserRejectsUntrustedCertificate(t, ctx, mismatchBase+"/target")
	})

	t.Run("accept true hostname mismatch policy", func(t *testing.T) {
		ctx := newCertificateIntegrationContext(t, endpoint, mismatchBase+"/target", true)
		_, err := navigateCertificateFixture(t, ctx, mismatchBase+"/target")
		if err != nil {
			var pageErr *PageFailureError
			if !errors.As(err, &pageErr) || pageErr.DocumentOutcome == nil ||
				pageErr.DocumentOutcome.TransportFailure != "tls" || !pageErr.DocumentOutcome.ErrorDocument {
				t.Fatalf("hostname mismatch failure diagnostic = %T %v", err, err)
			}
			t.Logf("browser refused hostname mismatch even with acceptInsecureCerts=true: %v", err)
		}
	})

	t.Run("genuine HTTP errors are preserved", func(t *testing.T) {
		for _, policy := range []bool{false, true} {
			for _, tc := range []struct {
				path   string
				status int
			}{
				{"/404", http.StatusNotFound},
				{"/503", http.StatusServiceUnavailable},
			} {
				ctx := newCertificateIntegrationContext(t, endpoint, plainBase+tc.path, policy)
				outcome, err := navigateCertificateFixture(t, ctx, plainBase+tc.path)
				if err != nil {
					t.Fatalf("policy=%v HTTP %d was rejected as transport failure: %v", policy, tc.status, err)
				}
				if outcome == nil || !outcome.HTTPStatusKnown || outcome.HTTPStatus != tc.status || outcome.TransportFailure != "" {
					t.Fatalf("policy=%v HTTP %d outcome = %+v", policy, tc.status, outcome)
				}
			}
		}
	})

	t.Run("unreachable destination is a navigation failure", func(t *testing.T) {
		listener, err := net.Listen("tcp", "0.0.0.0:0")
		if err != nil {
			t.Fatalf("allocate closed port: %v", err)
		}
		closedPort := listener.Addr().(*net.TCPAddr).Port
		_ = listener.Close()
		unreachable := "http://" + net.JoinHostPort(host, fmt.Sprintf("%d", closedPort)) + "/unreachable"
		for _, policy := range []bool{false, true} {
			ctx := newCertificateIntegrationContext(t, endpoint, unreachable, policy)
			outcome, err := navigateCertificateFixture(t, ctx, unreachable)
			if err == nil {
				t.Fatalf("policy=%v unreachable destination accepted: %+v", policy, outcome)
			}
			var pageErr *PageFailureError
			if !errors.As(err, &pageErr) || pageErr.DocumentOutcome == nil {
				t.Fatalf("policy=%v unreachable diagnostic = %T %v", policy, err, err)
			}
			if pageErr.DocumentOutcome.HTTPStatusKnown {
				t.Fatalf("policy=%v unreachable destination invented HTTP status: %+v", policy, pageErr.DocumentOutcome)
			}
			if pageErr.DocumentOutcome.TransportFailure != "connection" {
				t.Fatalf("policy=%v unreachable transport_failure = %q, want connection (outcome=%+v)",
					policy, pageErr.DocumentOutcome.TransportFailure, pageErr.DocumentOutcome)
			}
		}
	})

	t.Run("failed subresource does not reject legitimate page", func(t *testing.T) {
		for _, policy := range []bool{false, true} {
			ctx := newCertificateIntegrationContext(t, endpoint, plainBase+"/subresource", policy)
			outcome, err := navigateCertificateFixture(t, ctx, plainBase+"/subresource")
			if err != nil {
				t.Fatalf("policy=%v legitimate page with failed subresource rejected: %v", policy, err)
			}
			if outcome == nil || !outcome.HTTPStatusKnown || outcome.HTTPStatus != http.StatusOK || outcome.TransportFailure != "" {
				t.Fatalf("policy=%v subresource page outcome = %+v", policy, outcome)
			}
		}
	})
}

func TestTrustedCertificateFixtureBrowserIntegration(t *testing.T) {
	endpoint := integrationWebDriverEndpoint(t)
	if !strings.EqualFold(integrationBrowserType(), "chrome") {
		t.Skip("fixture-only SPKI trust pin is implemented for Chrome in this test")
	}
	host := fixtureHost(t)
	ips := integrationFixtureIPs(host)
	cert, spkiPin := generateCATrustedCertificate(t, host, []string{"localhost", "cert-trusted.test"}, ips)
	base := startIntegrationTLSServer(t, cert, certificateFixtureHandler(map[string]certificateFixturePage{
		"/target": {title: "Trusted Target", marker: "trusted-target-marker"},
	}, ""))

	for _, acceptInsecure := range []bool{false, true} {
		t.Run(fmt.Sprintf("trusted_cert_accept_%t", acceptInsecure), func(t *testing.T) {
			args := []string{
				"--no-sandbox",
				"--disable-dev-shm-usage",
				"--headless=new",
				"--no-proxy-server",
				"--ignore-certificate-errors-spki-list=" + spkiPin,
			}
			caps := selenium.Capabilities{
				"browserName":         "chrome",
				"acceptInsecureCerts": acceptInsecure,
				"goog:chromeOptions":  map[string]interface{}{"args": args},
			}
			caps.AddLogging(log.Capabilities{"performance": "ALL", "browser": "ALL"})
			driver, err := selenium.NewRemote(caps, endpoint)
			if err != nil {
				t.Fatalf("create pinned Chrome session: %v", err)
			}
			t.Cleanup(func() { _ = driver.Quit() })

			ctx := newCertificateIntegrationContextWithDriver(t, driver, base+"/target", acceptInsecure)
			assertBrowserCollectsTarget(t, ctx, base+"/target", "Trusted Target", "trusted-target-marker")
		})
	}
}

func newCertificateIntegrationContextWithDriver(
	t *testing.T,
	driver vdi.WebDriver,
	sourceURL string,
	acceptInsecure bool,
) *ProcessContext {
	t.Helper()
	rawSource := json.RawMessage(fmt.Sprintf(
		`{"version":"1.0","format_version":"1.0.0","source_name":"trusted-cert-e2e","crawling_config":{"site":%q,"source_type":"website","accept_insecure_certs":%t}}`,
		sourceURL, acceptInsecure))
	combined, err := cfg.CombineConfig(*cfg.NewConfig(), rawSource)
	if err != nil {
		t.Fatalf("combine source config: %v", err)
	}
	combined.Crawler.Interval = "1"
	combined.Crawler.Delay = "0"
	combined.Crawler.Timeout = 30
	combined.Crawler.MaxRetries = 0
	combined.Crawler.ResetCookiesPolicy = "never"
	combined.Crawler.BrowsingMode = "recursive"
	combined.Crawler.CollectHTML = true
	combined.Crawler.CollectContent = true
	combined.Crawler.CollectMetaTags = true
	combined.HTTPHeaders.FollowRedirects = true
	ctx := &ProcessContext{
		config:              combined,
		source:              &cdb.Source{ID: 2, URL: sourceURL, Restricted: 4, Config: &rawSource},
		acceptInsecureCerts: acceptInsecure,
		Status:              &Status{},
		srcCfg:              map[string]interface{}{"crawling_config": map[string]interface{}{"site": sourceURL, "accept_insecure_certs": acceptInsecure}},
		re:                  &rules.RuleEngine{},
		visitedLinks:        map[string]bool{},
	}
	ctx.wd = driver
	return ctx
}
