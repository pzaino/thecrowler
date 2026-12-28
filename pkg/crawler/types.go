// Copyright 2023 Paolo Fabio Zaino
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package crawler implements the crawling logic of the application.
// It's responsible for crawling a website and extracting information from it.
package crawler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	detect "github.com/pzaino/thecrowler/v2/pkg/detection"
	httpi "github.com/pzaino/thecrowler/v2/pkg/httpinfo"
	mail "github.com/pzaino/thecrowler/v2/pkg/mail"
	neti "github.com/pzaino/thecrowler/v2/pkg/netinfo"
	rs "github.com/pzaino/thecrowler/v2/pkg/ruleset"
	rules "github.com/pzaino/thecrowler/v2/pkg/ruleset"
	vdi "github.com/pzaino/thecrowler/v2/pkg/vdi"
)

// Pars type to pass parameters to the goroutine.
type Pars struct {
	WG                 *sync.WaitGroup
	Context            context.Context
	SourceCrawl        SourceCrawlCoordinator
	DB                 cdb.Handler
	Src                cdb.Source
	Sel                *vdi.Pool //Sel     *chan vdi.SeleniumInstance
	SelIdx             int
	RE                 *rules.RuleEngine
	Sources            *[]cdb.Source
	Index              uint64
	Status             *Status
	Refresh            func()
	EmailConfig        *mail.SourceConfig
	EmailRunner        mail.SourceRunner
	EmailDependencies  *mail.PipelineDependencies
	EmailResultHandler EmailResultHandler
	WebCrawlQueue      WebCrawlQueue
	// VDILease is the exact pool lease owned by this crawl invocation.
	VDILease *vdi.Lease
	// Completion receives exactly one terminal result/disposition. Production
	// callers use a buffered channel so early returns and panic recovery cannot
	// lose the signal.
	Completion chan<- CrawlCompletion
}

// CrawlCompletion is the one-shot terminal result of one crawl invocation. It
// is delivered even when the VDI lease remains quarantined.
type CrawlCompletion struct {
	Err  error
	VDI  vdi.LeaseDisposition
	Time time.Time
}

// Pipeline execution stages reported separately from flow-control flags.
const (
	PipelineStageIdle int32 = iota
	PipelineStageWaitingForVDI
	PipelineStageBrowserStarting
	PipelineStageRunning
	PipelineStageFinalizing
	PipelineStageQuarantined
	PipelineStageCompleted
	PipelineStageFailed
)

// PipelineStageStr returns a stable display label for a pipeline stage.
func PipelineStageStr(stage int32) string {
	switch stage {
	case PipelineStageWaitingForVDI:
		return "Waiting for VDI"
	case PipelineStageBrowserStarting:
		return "Browser starting"
	case PipelineStageRunning:
		return "Running"
	case PipelineStageFinalizing:
		return "Finalizing"
	case PipelineStageQuarantined:
		return "Quarantined (VDI offline)"
	case PipelineStageCompleted:
		return "Completed"
	case PipelineStageFailed:
		return "Failed"
	default:
		return "Idle"
	}
}

// Status holds the status of the crawler
type Status struct {
	// mu guards the non-atomic fields below. Atomic counters remain safe for
	// direct concurrent use; plain fields are only read/written through the
	// snapshot and setter methods so reporting cannot race with a crawl.
	mu              sync.RWMutex
	PipelineID      uint64 // Pipeline ID
	SourceID        uint64 // Collection SOurce ID
	VDIID           string // VDI ID
	VDISID          string // VDI Session ID
	ContextID       string // Collection COntext ID
	Source          string // Collection SOurce details
	TotalPages      atomic.Int32
	TotalLinks      atomic.Int32
	TotalSkipped    atomic.Int32
	TotalDuplicates atomic.Int32
	TotalErrors     atomic.Int32
	TotalScraped    atomic.Int32
	TotalActions    atomic.Int32
	TotalFuzzing    atomic.Int32
	StartTime       time.Time
	EndTime         time.Time
	CurrentDepth    atomic.Int32
	LastRetry       atomic.Int32 // Last retry count
	LastWait        float64
	LastDelay       float64
	LastError       string
	EmailSummary    *mail.RunSummary
	// Flags values: 0 - Not started yet, 1 - Running, 2 - Completed, 3 - Error
	NetInfoRunning  atomic.Int32 // Flag to check if network info is already gathered
	HTTPInfoRunning atomic.Int32 // Flag to check if HTTP info is already gathered
	PipelineRunning atomic.Int32 // Flag to check if site info is already gathered
	CrawlingRunning atomic.Int32 // Flag to check if crawling is still running
	DetectedState   atomic.Int32 // field containing information about the detected state of the pipeline
	PipelineStage   atomic.Int32 // Stage-aware lifecycle state for reporting only
	Finalized       atomic.Bool  // Attempt reached a terminal state and status slot may be reused
	Quarantined     atomic.Bool  // Old worker may still own references to this status slot
}

// StatusSnapshot is a consistent point-in-time copy of a Status value. It
// contains no locks and may be shared with reporting, events and metrics code
// without copying atomic fields.
type StatusSnapshot struct {
	PipelineID      uint64
	SourceID        uint64
	VDIID           string
	VDISID          string
	ContextID       string
	Source          string
	TotalPages      int32
	TotalLinks      int32
	TotalSkipped    int32
	TotalDuplicates int32
	TotalErrors     int32
	TotalScraped    int32
	TotalActions    int32
	TotalFuzzing    int32
	StartTime       time.Time
	EndTime         time.Time
	CurrentDepth    int32
	LastRetry       int32
	LastWait        float64
	LastDelay       float64
	LastError       string
	EmailSummary    *mail.RunSummary
	NetInfoRunning  int32
	HTTPInfoRunning int32
	PipelineRunning int32
	CrawlingRunning int32
	DetectedState   int32
	PipelineStage   int32
	Finalized       bool
	Quarantined     bool
}

// Snapshot returns a race-free copy of the status. It is safe to call from
// reporting, metrics or completion-event code while a crawl is running.
func (s *Status) Snapshot() StatusSnapshot {
	if s == nil {
		return StatusSnapshot{}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return StatusSnapshot{
		PipelineID:      s.PipelineID,
		SourceID:        s.SourceID,
		VDIID:           s.VDIID,
		VDISID:          s.VDISID,
		ContextID:       s.ContextID,
		Source:          s.Source,
		TotalPages:      s.TotalPages.Load(),
		TotalLinks:      s.TotalLinks.Load(),
		TotalSkipped:    s.TotalSkipped.Load(),
		TotalDuplicates: s.TotalDuplicates.Load(),
		TotalErrors:     s.TotalErrors.Load(),
		TotalScraped:    s.TotalScraped.Load(),
		TotalActions:    s.TotalActions.Load(),
		TotalFuzzing:    s.TotalFuzzing.Load(),
		StartTime:       s.StartTime,
		EndTime:         s.EndTime,
		CurrentDepth:    s.CurrentDepth.Load(),
		LastRetry:       s.LastRetry.Load(),
		LastWait:        s.LastWait,
		LastDelay:       s.LastDelay,
		LastError:       s.LastError,
		EmailSummary:    s.EmailSummary,
		NetInfoRunning:  s.NetInfoRunning.Load(),
		HTTPInfoRunning: s.HTTPInfoRunning.Load(),
		PipelineRunning: s.PipelineRunning.Load(),
		CrawlingRunning: s.CrawlingRunning.Load(),
		DetectedState:   s.DetectedState.Load(),
		PipelineStage:   s.PipelineStage.Load(),
		Finalized:       s.Finalized.Load(),
		Quarantined:     s.Quarantined.Load(),
	}
}

// SetIdentity initializes the immutable attempt identity fields.
func (s *Status) SetIdentity(pipelineID, sourceID uint64, source string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.PipelineID = pipelineID
	s.SourceID = sourceID
	s.Source = source
	s.mu.Unlock()
}

// SetStartTime records when the attempt started.
func (s *Status) SetStartTime(t time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.StartTime = t
	s.mu.Unlock()
}

// SetEndTime records when the attempt reached a terminal/disposition state.
func (s *Status) SetEndTime(t time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.EndTime = t
	s.mu.Unlock()
}

// SetVDIID records the assigned VDI instance name.
func (s *Status) SetVDIID(vdiID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.VDIID = vdiID
	s.mu.Unlock()
}

// SetVDISID records the browser session ID.
func (s *Status) SetVDISID(sessionID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.VDISID = sessionID
	s.mu.Unlock()
}

// SetContextID records the crawl context ID.
func (s *Status) SetContextID(contextID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.ContextID = contextID
	s.mu.Unlock()
}

// SetLastError records the latest bounded error text for the attempt.
func (s *Status) SetLastError(message string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.LastError = message
	s.mu.Unlock()
}

// GetLastError returns the latest recorded error text.
func (s *Status) GetLastError() string {
	if s == nil {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.LastError
}

// SetLastWait records the last page wait duration.
func (s *Status) SetLastWait(seconds float64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.LastWait = seconds
	s.mu.Unlock()
}

// AddLastWait adds to the accumulated last page wait duration.
func (s *Status) AddLastWait(seconds float64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.LastWait += seconds
	s.mu.Unlock()
}

// SetLastDelay records the last page delay duration.
func (s *Status) SetLastDelay(seconds float64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.LastDelay = seconds
	s.mu.Unlock()
}

// SetEmailSummary stores the latest email-run summary.
func (s *Status) SetEmailSummary(summary *mail.RunSummary) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.EmailSummary = summary
	s.mu.Unlock()
}

// NonAtomicStatus holds the status of the crawler
type NonAtomicStatus struct {
	PipelineID      uint64
	SourceID        uint64
	VDIID           string
	Source          string
	TotalPages      int32
	TotalLinks      int32
	TotalSkipped    int32
	TotalDuplicates int32
	TotalErrors     int32
	TotalScraped    int32
	TotalActions    int32
	TotalFuzzing    int32
	StartTime       time.Time
	EndTime         time.Time
	CurrentDepth    int32
	LastWait        float64
	LastDelay       float64
	LastError       string
	EmailSummary    *mail.RunSummary
	// Flags values: 0 - Not started yet, 1 - Running, 2 - Completed, 3 - Error
	NetInfoRunning  int32 // Flag to check if network info is already gathered
	HTTPInfoRunning int32 // Flag to check if HTTP info is already gathered
	PipelineRunning int32 // Flag to check if site info is already gathered
	CrawlingRunning int32 // Flag to check if crawling is still running
	DetectedState   int32 // field containing information about the detected state of the pipeline
}

// MetaTag represents a single meta tag, including its name and content.
type MetaTag struct {
	Name    string
	Content string
}

// PageInfo represents the information of a web page.
type PageInfo struct {
	URL                     string                           `json:"URL"` // The URL of the web page.
	sourceID                uint64                           // The ID of the source.
	Title                   string                           `json:"title"`                      // The title of the web page.
	Summary                 string                           `json:"summary"`                    // A summary of the web page content.
	BodyText                string                           `json:"body_text"`                  // The main body text of the web page.
	HTML                    string                           `json:"html"`                       // The HTML content of the web page.
	MetaTags                []MetaTag                        `json:"meta_tags"`                  // The meta tags of the web page.
	Keywords                []string                         `json:"keywords"`                   // The keywords of the web page.
	DetectedType            string                           `json:"detected_type"`              // The detected document type of the web page.
	DetectedLang            string                           `json:"detected_lang"`              // The detected language of the web page.
	NetInfo                 *neti.NetInfo                    `json:"net_info"`                   // The network information of the web page.
	HTTPInfo                *httpi.HTTPDetails               `json:"http_info"`                  // The HTTP header information of the web page.
	ScrapedData             []ScrapedItem                    `json:"scraped_data"`               // The scraped data from the web page.
	Links                   []LinkItem                       `json:"links"`                      // The links found in the web page.
	PerfInfo                PerformanceLog                   `json:"performance"`                // The performance information of the web page.
	DocumentOutcome         *DocumentOutcome                 `json:"document_outcome,omitempty"` // The bounded main-document outcome for this navigation.
	DetectedTech            map[string]detect.DetectedEntity `json:"detected_tech"`              // The detected technologies of the web page.
	ExtDetectionResults     []map[string]interface{}         `json:"external_detection_results"` // The results of the external detection tools.
	CollectedSessionCookies map[string]interface{}           `json:"collected_session_cookies"`  // The session cookies collected from the web page.
	Config                  *cfg.Config                      `json:"config"`
	CrowlerMeta             CrowlerMeta                      `json:"crowler_meta"` // The configuration of the web page.
}

// WebObjectDetails represents the details of a web object.
type WebObjectDetails struct {
	ScrapedData     ScrapedItem                      `json:"scraped_data"`               // The scraped data from the web page.
	Links           []string                         `json:"links"`                      // The links found in the web page.
	PerfInfo        PerformanceLog                   `json:"performance"`                // The performance information of the web page.
	DocumentOutcome *DocumentOutcome                 `json:"document_outcome,omitempty"` // Main-document outcome, when known.
	DetectedTech    map[string]detect.DetectedEntity `json:"detected_tech"`              // The detected technologies of the web page.
}

// ScrapedItem represents a single scraped item.
type ScrapedItem map[string]interface{}

// DocumentOutcome is the bounded main-document outcome observed for one
// navigation. HTTPStatus is zero and HTTPStatusKnown false when telemetry did
// not prove a response status; unknown is never treated as HTTP 200.
type DocumentOutcome struct {
	RequestedURL     string `json:"requested_url"`
	EffectiveURL     string `json:"effective_url"`
	ObservedURL      string `json:"observed_url,omitempty"`
	DocumentURL      string `json:"document_url,omitempty"`
	HTTPStatus       int    `json:"http_status,omitempty"`
	HTTPStatusKnown  bool   `json:"http_status_known"`
	StatusText       string `json:"status_text,omitempty"`
	ContentType      string `json:"content_type,omitempty"`
	ServerHeader     string `json:"server_header,omitempty"`
	Redirects        int    `json:"redirects,omitempty"`
	TransportFailure string `json:"transport_failure,omitempty"`
	TransportError   string `json:"transport_error,omitempty"`
	SecurityState    string `json:"security_state,omitempty"`
	ErrorDocument    bool   `json:"error_document,omitempty"`
	Evidence         string `json:"evidence,omitempty"`
	Validation       string `json:"validation,omitempty"`
	ValidationReason string `json:"validation_reason,omitempty"`
}

// PerformanceLog represents the performance log of a web page.
type PerformanceLog struct {
	TCPConnection   float64               `json:"tcp_connection"`     // The time to establish a TCP connection.
	TimeToFirstByte float64               `json:"time_to_first_byte"` // The time to first byte.
	ContentLoad     float64               `json:"content_load"`       // The time to load the content.
	DNSLookup       float64               `json:"dns_lookup"`         // Number of DNS lookups.
	PageLoad        float64               `json:"page_load"`          // The time to load the page.
	LogEntries      []PerformanceLogEntry `json:"log_entries"`        // The log entries of the web page.
}

// PerformanceLogEntry represents a structure for performance log entries
type PerformanceLogEntry struct {
	Message LogMessage `json:"message"` // The log message.
	Webview string     `json:"webview"` // The webview.
}

// LogMessage represents a log message
type LogMessage struct {
	Method string    `json:"method"` // The method of the log message.
	Params LogParams `json:"params"` // The parameters of the log message.
}

// LogParams represents the parameters of a log message
type LogParams struct {
	RequestInfo   LogRequestInfo  `json:"request"`                 // The extra information of the request.
	ResponseInfo  LogResponseInfo `json:"response"`                // The extra information of the response.
	TimeStamp     float64         `json:"timestamp"`               // The timestamp of the log message.
	Type          string          `json:"type,omitempty"`          // The type of the log message.
	FrameID       string          `json:"frameId,omitempty"`       // The top-level/iframe frame identity.
	LoaderID      string          `json:"loaderId,omitempty"`      // The document loader identity.
	RequestID     string          `json:"requestId,omitempty"`     // The network request identity.
	ErrorText     string          `json:"errorText,omitempty"`     // Network.loadingFailed error category.
	BlockedReason string          `json:"blockedReason,omitempty"` // Network.loadingFailed block reason.
	Canceled      bool            `json:"canceled,omitempty"`      // Network.loadingFailed cancellation flag.
}

// LogResponseInfo represents additional information about a response in network logs.
//
// CDP Network.responseReceived events supply the numeric HTTP status in the
// browser-native `status` property. StatusCode keeps its historical Go name,
// while the custom JSON codec writes the canonical `status` property and the
// deprecated `statusCode` compatibility alias from the same field. Decoding
// accepts either spelling, with canonical `status` taking precedence when both
// are present.
type LogResponseInfo struct {
	BlockedCookies         []BlockedCookie    `json:"blockedCookies,omitempty"`         // The blocked cookies.
	Headers                map[string]string  `json:"headers,omitempty"`                // The headers of the response.
	RequestID              string             `json:"requestId"`                        // The ID of the request.
	ResourceIPAddressSpace string             `json:"resourceIPAddressSpace,omitempty"` // The IP address space of the resource.
	StatusCode             int                `json:"status"`                           // The HTTP status reported by the browser.
	StatusText             string             `json:"statusText"`                       // The status text of the response.
	MimeType               string             `json:"mimeType,omitempty"`               // The MIME type of the response.
	Protocol               string             `json:"protocol,omitempty"`               // The protocol of the response.
	RemoteIPAddress        string             `json:"remoteIPAddress,omitempty"`        // The remote IP address.
	RemotePort             int                `json:"remotePort,omitempty"`             // The remote port.
	ResponseTime           float64            `json:"responseTime,omitempty"`           // The response time.
	SecurityDetails        LogSecurityDetails `json:"securityDetails,omitempty"`        // Security details of the response.
	SecurityState          string             `json:"securityState,omitempty"`          // Security state of the response.
	Timing                 LogResponseTiming  `json:"timing,omitempty"`                 // Timing information.
	URL                    string             `json:"url"`                              // The URL of the response.
	Body                   string             `json:"body,omitempty"`                   // The body of the request.
}

// logResponseInfoAlias strips the custom codec methods while preserving the
// struct fields and tags for JSON encoding and decoding.
type logResponseInfoAlias LogResponseInfo

// UnmarshalJSON decodes a browser response record. Canonical `status` is used
// when present; historical `statusCode` input is accepted when it is absent.
// A missing, null or malformed status remains unknown (0) rather than
// defaulting to a fabricated status or discarding the rest of the response
// metadata.
func (r *LogResponseInfo) UnmarshalJSON(data []byte) error {
	if r == nil {
		return errors.New("crawler.LogResponseInfo: UnmarshalJSON on nil receiver")
	}
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}

	var decoded logResponseInfoAlias
	aux := struct {
		*logResponseInfoAlias
		CanonicalStatus json.RawMessage `json:"status"`
		LegacyStatus    json.RawMessage `json:"statusCode"`
	}{logResponseInfoAlias: &decoded}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}

	*r = LogResponseInfo(decoded)
	r.StatusCode = decodeLogResponseStatus(aux.CanonicalStatus, aux.LegacyStatus)
	return nil
}

// MarshalJSON writes the canonical browser-native `status` property and the
// deprecated `statusCode` compatibility alias. Both values are derived from
// the single StatusCode field so they cannot diverge.
func (r LogResponseInfo) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		logResponseInfoAlias
		LegacyStatusCode int `json:"statusCode"`
	}{
		logResponseInfoAlias: logResponseInfoAlias(r),
		LegacyStatusCode:     r.StatusCode,
	})
}

func decodeLogResponseStatus(canonical, legacy json.RawMessage) int {
	if status, present := parseLogResponseStatus(canonical); present {
		return status
	}
	if status, present := parseLogResponseStatus(legacy); present {
		return status
	}
	return 0
}

func parseLogResponseStatus(raw json.RawMessage) (int, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0, false
	}
	var status int
	if err := json.Unmarshal(trimmed, &status); err != nil {
		return 0, true
	}
	return status, true
}

// LogRequestInfo represents additional information about a request in network logs.
type LogRequestInfo struct {
	BlockedCookies         []BlockedCookie    `json:"blockedCookies,omitempty"`         // The blocked cookies.
	Headers                map[string]string  `json:"headers,omitempty"`                // The headers of the response.
	RequestID              string             `json:"requestId"`                        // The ID of the request.
	ResourceIPAddressSpace string             `json:"resourceIPAddressSpace,omitempty"` // The IP address space of the resource.
	StatusCode             int                `json:"statusCode"`                       // The status code of the response.
	StatusText             string             `json:"statusText"`                       // The status text of the response.
	MimeType               string             `json:"mimeType,omitempty"`               // The MIME type of the response.
	Protocol               string             `json:"protocol,omitempty"`               // The protocol of the response.
	RemoteIPAddress        string             `json:"remoteIPAddress,omitempty"`        // The remote IP address.
	RemotePort             int                `json:"remotePort,omitempty"`             // The remote port.
	ResponseTime           float64            `json:"responseTime,omitempty"`           // The response time.
	SecurityDetails        LogSecurityDetails `json:"securityDetails,omitempty"`        // Security details of the response.
	SecurityState          string             `json:"securityState,omitempty"`          // Security state of the response.
	Timing                 LogResponseTiming  `json:"timing,omitempty"`                 // Timing information.
	URL                    string             `json:"url"`                              // The URL of the response.
	Body                   string             `json:"body,omitempty"`                   // The body of the request.
}

// LogSecurityDetails holds detailed security information from the network logs.
type LogSecurityDetails struct {
	CertificateID                     int      `json:"certificateId"`
	CertificateTransparencyCompliance string   `json:"certificateTransparencyCompliance"`
	Cipher                            string   `json:"cipher"`
	EncryptedClientHello              bool     `json:"encryptedClientHello"`
	Issuer                            string   `json:"issuer"`
	KeyExchange                       string   `json:"keyExchange"`
	KeyExchangeGroup                  string   `json:"keyExchangeGroup"`
	Protocol                          string   `json:"protocol"`
	SANList                           []string `json:"sanList"`
	ServerSignatureAlgorithm          int      `json:"serverSignatureAlgorithm"`
	SubjectName                       string   `json:"subjectName"`
	ValidFrom                         float64  `json:"validFrom"`
	ValidTo                           float64  `json:"validTo"`
}

// LogResponseTiming holds timing information from the network logs.
type LogResponseTiming struct {
	ConnectEnd               float64 `json:"connectEnd"`
	ConnectStart             float64 `json:"connectStart"`
	DNSEnd                   float64 `json:"dnsEnd"`
	DNSStart                 float64 `json:"dnsStart"`
	ReceiveHeadersEnd        float64 `json:"receiveHeadersEnd"`
	RequestTime              float64 `json:"requestTime"`
	SendEnd                  float64 `json:"sendEnd"`
	SendStart                float64 `json:"sendStart"`
	SSLStart                 float64 `json:"sslStart"`
	SSLEnd                   float64 `json:"sslEnd"`
	WorkerStart              float64 `json:"workerStart"`
	WorkerFetchStart         float64 `json:"workerFetchStart"`
	WorkerReady              float64 `json:"workerReady"`
	WorkerRespondWithSettled float64 `json:"workerRespondWithSettled"`
}

// BlockedCookie represents a blocked cookie object
type BlockedCookie struct {
	BlockedReasons []string `json:"blockedReasons"` // The reasons why the cookie was blocked.
	Cookie         Cookie   `json:"cookie"`         // The cookie that was blocked.
	CookieLine     string   `json:"cookieLine"`     // The cookie line.
}

// Cookie represents a cookie object
type Cookie struct {
	Domain       string  `json:"domain"`       // The domain of the cookie.
	Expires      float64 `json:"expires"`      // The expiration time of the cookie.
	HTTPOnly     bool    `json:"httpOnly"`     // Whether the cookie is HTTP only.
	Name         string  `json:"name"`         // The name of the cookie.
	Path         string  `json:"path"`         // The path of the cookie.
	Priority     string  `json:"priority"`     // The priority of the cookie.
	SameParty    bool    `json:"sameParty"`    // Whether the cookie is from the same party.
	SameSite     string  `json:"sameSite"`     // The same site attribute of the cookie.
	Secure       bool    `json:"secure"`       // Whether the cookie is secure.
	Session      bool    `json:"session"`      // Whether the cookie is a session cookie.
	Size         int     `json:"size"`         // The size of the cookie.
	SourcePort   int     `json:"sourcePort"`   // The source port of the cookie.
	SourceScheme string  `json:"sourceScheme"` // The source scheme of the cookie.
	Value        string  `json:"value"`        // The value of the cookie.
}

// PageDetails represents the details of a collected web page
type PageDetails struct {
	URL      string           `json:"URL"`         // The URL of the web page.
	Title    string           `json:"title"`       // The title of the web page.
	PerfInfo []PerformanceLog `json:"performance"` // The performance information of the web page.
	Links    []string         `json:"links"`       // The links found in the web page.
}

// Screenshot represents the metadata of a webpage screenshot
type Screenshot struct {
	IndexID         uint64 `json:"index_id"`
	ScreenshotLink  string `json:"screenshot_link"`
	Height          int    `json:"height"`
	Width           int    `json:"width"`
	ByteSize        int    `json:"byte_size"`
	ThumbnailHeight int    `json:"thumbnail_height"`
	ThumbnailWidth  int    `json:"thumbnail_width"`
	ThumbnailLink   string `json:"thumbnail_link"`
	Format          string `json:"format"`
	ContentHash     string `json:"content_hash,omitempty"`
	LocationHash    string `json:"location_hash,omitempty"`
}

// ScraperRuleEngine extends RuleEngine from the ruleset package
type ScraperRuleEngine struct {
	*rs.RuleEngine // generic rule engine
}

// LinkItem represents a link item collected on a web page
type LinkItem struct {
	PageURL   string `json:"url"`
	PageLevel int    `json:"level"`
	Link      string `json:"link"`
	ElementID string `json:"element_id"`
	// ResolvedLink is the standards-resolved absolute destination used for
	// admission, navigation and duplicate checks. Link remains the raw href for
	// element lookup and discovery provenance.
	ResolvedLink string `json:"-"`
}

var (
	// docTypeMap maps the file extension to the document type.
	docTypeMap = map[string]string{
		".pdf":   "application/pdf",
		".html":  "text/html",
		".htm":   "text/htm",
		".docx":  "application/docx",
		".xlsx":  "application/xlsx",
		".pptx":  "application/pptx",
		".txt":   "application/txt",
		".csv":   "application/csv",
		".xml":   "application/xml",
		".json":  "application/json",
		".yaml":  "application/yaml",
		".yml":   "application/yaml",
		".tsv":   "application/tsv",
		".rtf":   "application/rtf",
		".doc":   "application/doc",
		".xls":   "application/xls",
		".ppt":   "application/ppt",
		".odt":   "application/odt",
		".ods":   "application/ods",
		".odp":   "application/odp",
		".odg":   "application/odg",
		".odf":   "application/odf",
		".sxw":   "application/sxw",
		".sxc":   "application/sxc",
		".sxi":   "application/sxi",
		".sxd":   "application/sxd",
		".jar":   "application/jar",
		".war":   "application/war",
		".ear":   "application/ear",
		".zip":   "application/zip",
		".tar":   "application/tar",
		".gz":    "application/gz",
		".bz2":   "application/bz2",
		".7z":    "application/7z",
		".rar":   "application/rar",
		".tgz":   "application/tgz",
		".tbz2":  "application/tbz2",
		".txz":   "application/txz",
		".lzma":  "application/lzma",
		".tlz":   "application/tlz",
		".apk":   "application/apk",
		".exe":   "application/exe",
		".dll":   "application/dll",
		".so":    "application/so",
		".rpm":   "application/rpm",
		".deb":   "application/deb",
		".iso":   "application/iso",
		".img":   "application/img",
		".swf":   "application/swf",
		".flv":   "application/FLV",
		".mpg":   "application/MPG",
		".mp2":   "application/MP2",
		".mp3":   "application/MP3",
		".mp4":   "application/MP4",
		".m4v":   "application/M4V",
		".mov":   "application/MOV",
		".3gp":   "application/3GP",
		".avi":   "application/AVI",
		".wmv":   "application/WMV",
		".ogg":   "application/OGG",
		".oga":   "application/OGA",
		".ogv":   "application/OGV",
		".ogx":   "application/OGX",
		".aac":   "application/AAC",
		".wav":   "application/WAV",
		".mpc":   "application/MPC",
		".mkv":   "application/MKV",
		".webm":  "application/WEBM",
		".woff":  "application/WOFF",
		".woff2": "application/WOFF2",
		".ttf":   "application/TTF",
		".eot":   "application/EOT",
		".flac":  "application/FLAC",
		".m4a":   "application/M4A",
		".mid":   "application/MID",
		".midi":  "application/MIDI",
		".mka":   "application/MKA",
		".opus":  "application/OPUS",
		".ra":    "application/RA",
		".svg":   "application/SVG",
		".svgz":  "application/SVGZ",
		".xcf":   "application/XCF",
		".xpi":   "application/XPI",
		".xhtml": "text/XHTML",
		".3g2":   "application/3G2",
		".3gp2":  "application/3GP2",
		".3gpp":  "application/3GPP",
		".3gpp2": "application/3GPP2",
	}

	// langMap maps the whatlanggo language code to the ISO 639-1 language code.
	langMap = map[string]string{
		"unknown":  "unknown",
		"afr":      "af",
		"sqi":      "sq",
		"amh":      "am",
		"ara":      "ar",
		"hye":      "hy",
		"asm":      "as",
		"aze":      "az",
		"aze_cyrl": "az",
		"bel":      "be",
		"ben":      "bn",
		"bod":      "bo",
		"bos":      "bs",
		"bul":      "bg",
		"cat":      "ca",
		"ceb":      "ceb",
		"ces":      "cs",
		"cha":      "ch",
		"cmn":      "zh",
		"cnr":      "ru",
		"cos":      "co",
		"cre":      "cr",
		"cym":      "cy",
		"dan":      "da",
		"deu":      "de",
		"div":      "dv",
		"ell":      "el",
		"eng":      "en",
		"rus":      "ru",
		"spa":      "es",
		"por":      "pt",
		"ita":      "it",
		"fra":      "fr",
		"ukr":      "uk",
		"pol":      "pl",
		"slv":      "sl",
		"nld":      "nl",
		"fin":      "fi",
		"tur":      "tr",
		"heb":      "he",
		"hin":      "hi",
		"jpn":      "ja",
		"kor":      "ko",
		"zho":      "zh",
		"vie":      "vi",
		"ind":      "id",
		"msa":      "ms",
		"tha":      "th",
		"kat":      "ka",
		"kat_old":  "ka",
		"hrv":      "hr",
		"ron":      "ro",
		"srp":      "sr",
		"srp_latn": "sr",
		"slk":      "sk",
		"slk_frak": "sk",
		"slk_old":  "sk",
		"slk_1929": "sk",
		"slk_1996": "sk",
		"slk_2006": "sk",
		"slk_2010": "sk",
		"slk_2018": "sk",
	}
)
