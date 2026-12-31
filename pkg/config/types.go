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

// Package config contains the configuration file parsing logic.
package config

// File: /pkg/config/types.go

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// FileStorageAPI is a generic File Storage API configuration
type FileStorageAPI struct {
	Host    string `json:"host" yaml:"host"`       // Hostname of the API server
	Path    string `json:"path" yaml:"path"`       // Path to the storage (e.g., "/tmp/images" or Bucket name)
	Port    int    `json:"port" yaml:"port"`       // Port number of the API server
	Region  string `json:"region" yaml:"region"`   // Region of the storage (e.g., "us-east-1" when using S3 like services)
	Token   string `json:"token" yaml:"token"`     // Token for API authentication (e.g., API key or token, AWS access key ID)
	Secret  string `json:"secret" yaml:"secret"`   // Secret for API authentication (e.g., AWS secret access key)
	Timeout int    `json:"timeout" yaml:"timeout"` // Timeout for API requests (in seconds)
	Type    string `json:"type" yaml:"type"`       // Type of storage (e.g., "local", "http", "volume", "queue", "s3")
	SSLMode string `json:"sslmode" yaml:"sslmode"` // SSL mode for API connection (e.g., "disable")
}

// DefaultTransactionTimeoutSeconds is the default upper bound applied to
// long-lived database transactions (see Database.TransactionTimeout).
const DefaultTransactionTimeoutSeconds = 300

// Database represents the database configuration
type Database struct {
	Type         string `json:"type" yaml:"type"`                     // Type of database (e.g., "postgres", "mysql", "sqlite")
	Host         string `json:"host" yaml:"host"`                     // Hostname of the database server
	Port         int    `json:"port" yaml:"port"`                     // Port number of the database server
	User         string `json:"user" yaml:"user"`                     // Username for database authentication
	Password     string `json:"password" yaml:"password"`             // Password for database authentication
	DBName       string `json:"dbname" yaml:"dbname"`                 // Name of the database
	RetryTime    int    `json:"retry_time" yaml:"retry_time"`         // Time to wait before retrying to connect to the database (in seconds)
	PingTime     int    `json:"ping_time" yaml:"ping_time"`           // Time to wait before retrying to ping the database (in seconds)
	SSLMode      string `json:"sslmode" yaml:"sslmode"`               // SSL mode for database connection (e.g., "disable")
	OptimizeFor  string `json:"optimize_for" yaml:"optimize_for"`     // Optimize for the database connection (e.g., "read", "write")
	MaxConns     int    `json:"max_conns" yaml:"max_conns"`           // Maximum number of connections to the database
	MaxIdleConns int    `json:"max_idle_conns" yaml:"max_idle_conns"` // Maximum number of idle connections to the database
	// TransactionTimeout bounds how long any single application transaction
	// may stay open (in seconds). Transactions are started with a
	// context deadline derived from this value so an abandoned transaction
	// is cancelled instead of holding locks and its MVCC snapshot forever.
	TransactionTimeout int `json:"transaction_timeout" yaml:"transaction_timeout"` // Timeout for a single database transaction (in seconds)
}

// Browser setup policies control how often the generic browser-session setup
// (initial blank navigation, optional GPU patch and browser reinforcement) is
// performed for a WebDriver session.
const (
	// BrowserSetupPolicyAlways preserves the historical behaviour: generic
	// setup runs before every page navigation.
	BrowserSetupPolicyAlways = "always"
	// BrowserSetupPolicyOnSessionStart runs generic setup once for each live
	// WebDriver session. Page-specific preparation still runs on every page.
	BrowserSetupPolicyOnSessionStart = "on_session_start"
)

// Crawler represents the crawler configuration
type Crawler struct {
	QueryTimer            int             `json:"query_timer" yaml:"query_timer"`                   // Time to wait before querying the next source (in seconds)
	Workers               int             `json:"workers" yaml:"workers"`                           // Number of crawler workers
	IndexingConcurrency   int             `json:"indexing_concurrency" yaml:"indexing_concurrency"` // Maximum concurrent synchronous page indexing operations; 0 disables the limit
	Engine                []CustomEngine  `json:"engine" yaml:"engine"`                             // Crawler engine to use (e.g., "chromium", "firefox", "selenium")
	VDIName               string          // Name of the VDI to use (this is useful when using custom configurations per each source)
	SetVDIGPUPatch        bool            `json:"set_vdi_gpu_patch" yaml:"set_vdi_gpu_patch"` // Whether to set the VDI GPU patch or not (this can be useful when using GPU-less VDIs)
	ResolveVDIDNS         bool            `json:"resolve_vdi_dns" yaml:"resolve_vdi_dns"`     // Whether to pre-resolve VDI DNS name or not
	Schedule              *EngineSchedule // Optional schedule configuration for this engine
	SourcePriority        string          // Source priority (e.g., "high", "medium", "low" , "medium,low", "high,medium,low")
	Platform              string          `json:"platform" yaml:"platform"`                                                 // Platform to use (e.g., "desktop", "mobile")
	BrowserPlatform       string          `json:"browser_platform" yaml:"browser_platform"`                                 // Browser platform to use (e.g., "desktop", "mobile")
	Interval              string          `json:"interval" yaml:"interval"`                                                 // Interval between crawler requests (in seconds)
	Timeout               int             `json:"timeout" yaml:"timeout"`                                                   // Timeout for crawler requests (in seconds)
	Maintenance           int             `json:"maintenance" yaml:"maintenance"`                                           // Interval between crawler maintenance tasks (in seconds)
	SourceScreenshot      bool            `json:"source_screenshot" yaml:"source_screenshot"`                               // Whether to take a screenshot of the source page or not
	FullSiteScreenshot    bool            `json:"full_site_screenshot" yaml:"full_site_screenshot"`                         // Whether to take a screenshot of the full site or not
	ScreenshotMaxHeight   int             `json:"screenshot_max_height" yaml:"screenshot_max_height"`                       // Maximum height of the screenshot
	ScreenshotSectionWait int             `json:"screenshot_section_wait" yaml:"screenshot_section_wait"`                   // Time to wait before taking a screenshot of a section in seconds
	MaxDepth              int             `json:"max_depth" yaml:"max_depth"`                                               // Maximum depth to crawl
	MaxLinks              int             `json:"max_links" yaml:"max_links"`                                               // Maximum successfully collected pages per source crawl attempt, including the initial page (0 = unlimited)
	MaxSources            int             `json:"max_sources" yaml:"max_sources"`                                           // Maximum number of sources to crawl
	InitialRampUp         int             `json:"initial_ramp_up" yaml:"initial_ramp_up"`                                   // Initial ramp-up time for the crawler (in seconds) (to help proxies to warm up) 0 = no ramp-up, -1 = automatic ramp-up
	Delay                 string          `json:"delay" yaml:"delay"`                                                       // Delay between requests (in seconds)
	CDPDelay              int             `json:"cdp_delay" yaml:"cdp_delay"`                                               // Delay between CDP requests (in milliseconds)
	BrowsingMode          string          `json:"browsing_mode" yaml:"browsing_mode"`                                       // Browsing type (e.g., "recursive", "human", "fuzzing")
	MaxRetries            int             `json:"max_retries" yaml:"max_retries"`                                           // Maximum number of retries
	MaxRedirects          int             `json:"max_redirects" yaml:"max_redirects"`                                       // Maximum number of redirects
	MaxRequests           int             `json:"max_requests" yaml:"max_requests"`                                         // Maximum number of requests
	ChangeUserAgent       string          `json:"change_useragent" yaml:"change_useragent"`                                 // Change user agent for each request (e.g., "never", "always", "on_start")
	BrowserSetupPolicy    string          `json:"browser_setup_policy" yaml:"browser_setup_policy"`                         // Generic browser setup policy (e.g., "always", "on_session_start")
	ForceSFSSameOrigin    bool            `json:"force_sec_fetch_site_same_origin" yaml:"force_sec_fetch_site_same_origin"` // a technique to work around websites that requires sec-fetch-site same-origin for all pages but the home page
	ResetCookiesPolicy    string          `json:"reset_cookies_policy" yaml:"reset_cookies_policy"`                         // Cookies policy (e.g., "none", "on-request", "on-start", "when-done", "always")
	NoThirdPartyCookies   bool            `json:"no_third_party_cookies" yaml:"no_third_party_cookies"`                     // Whether to accept third-party cookies or not
	CrawlingInterval      string          `json:"crawling_interval" yaml:"crawling_interval"`                               // Time to wait before re-crawling a source
	CrawlingIfError       string          `json:"crawling_if_error" yaml:"crawling_if_error"`                               // Whether to re-crawl a source if an error occurs
	CrawlingIfOk          string          `json:"crawling_if_ok" yaml:"crawling_if_ok"`                                     // Whether to re-crawl a source if the crawling is successful
	ProcessingTimeout     string          `json:"processing_timeout" yaml:"processing_timeout"`                             // Timeout for processing the source
	// Incognito is the effective per-source private-browsing mode. It has no
	// global configuration key on purpose: `crawling_config.incognito` in the
	// source document is the only way to set it, so one source can never
	// change the process-wide default for another. nil keeps the historical
	// behaviour (private for Chrome/Chromium). See config.CombineConfigs.
	Incognito            *bool         `json:"-" yaml:"-"`
	RequestImages        bool          `json:"request_images" yaml:"request_images"`                 // Whether to request the images or not
	RequestCSS           bool          `json:"request_css" yaml:"request_css"`                       // Whether to request the CSS or not
	RequestScripts       bool          `json:"request_scripts" yaml:"request_scripts"`               // Whether to request the scripts or not
	RequestPlugins       bool          `json:"request_plugins" yaml:"request_plugins"`               // Whether to request the plugins or not
	RequestFrames        bool          `json:"request_frames" yaml:"request_frames"`                 // Whether to request the frames or not
	PreventDuplicateURLs bool          `json:"prevent_duplicate_urls" yaml:"prevent_duplicate_urls"` // Whether to prevent crawling of duplicate URLs or not
	RefreshContent       bool          `json:"refresh_content" yaml:"refresh_content"`               // Whether to refresh the content of the page or not
	CollectHTML          bool          `json:"collect_html" yaml:"collect_html"`                     // Whether to collect the HTML content or not
	CollectImages        bool          `json:"collect_images" yaml:"collect_images"`                 // Whether to collect the images or not
	CollectFiles         bool          `json:"collect_files" yaml:"collect_files"`                   // Whether to collect the files or not
	CollectContent       bool          `json:"collect_content" yaml:"collect_content"`               // Whether to collect the content or not
	CollectKeywords      bool          `json:"collect_keywords" yaml:"collect_keywords"`             // Whether to collect the keywords or not
	CollectMetaTags      bool          `json:"collect_metatags" yaml:"collect_metatags"`             // Whether to collect the metatags or not
	CollectPerfMetrics   bool          `json:"collect_performance" yaml:"collect_performance"`       // Whether to collect the performance metrics or not
	CollectPageEvents    bool          `json:"collect_events" yaml:"collect_events"`                 // Whether to collect the page events or not
	CollectXHR           bool          `json:"collect_xhr" yaml:"collect_xhr"`                       // Whether to collect the XHR requests or not
	FilterXHR            []string      `json:"filter_xhr" yaml:"filter_xhr"`                         // Filter XHR mime_types
	CollectLinks         bool          `json:"collect_links" yaml:"collect_links"`                   // Whether to collect the links or not
	ReportInterval       int           `json:"report_time" yaml:"report_time"`                       // Time to wait before sending the report (in minutes)
	CheckForRobots       bool          `json:"check_for_robots" yaml:"check_for_robots"`             // Whether to check for robots.txt or not
	CreateEventWhenDone  bool          `json:"create_event_when_done" yaml:"create_event_when_done"` // Whether to create an event when the crawling is done or not
	Control              ControlConfig `json:"control" yaml:"control"`                               // Control/COnsole internal API
}

// CustomEngine represents a custom engine configuration
type CustomEngine struct {
	Name           string          `json:"name" yaml:"name"`                             // Name of the custom engine (e.g., "chromium", "firefox", "selenium")
	QueryTimer     int             `json:"query_timer" yaml:"query_timer"`               // Time to wait before querying the next source (in seconds)
	SourcePriority []string        `json:"source_priority" yaml:"source_priority"`       // Source priority (e.g., "high", "medium", "low" , "medium,low", "high,medium,low")
	VDIName        []string        `json:"vdi_name" yaml:"vdi_name"`                     // Name of the VDI to use (this is useful when using custom configurations per each source)
	Schedule       *EngineSchedule `json:"schedule,omitempty" yaml:"schedule,omitempty"` // Optional schedule configuration
}

// EngineSchedule defines when a CROWler engine instance is allowed to operate
type EngineSchedule struct {
	ActiveDates *ActiveDateRange `json:"active_dates,omitempty" yaml:"active_dates,omitempty"` // Optional date range (ISO8601)
	Weekdays    []string         `json:"weekdays,omitempty" yaml:"weekdays,omitempty"`         // Optional list of active weekdays
	TimeRange   *TimeRange       `json:"time_range,omitempty" yaml:"time_range,omitempty"`     // Optional daily working hours
	Timezone    string           `json:"timezone,omitempty" yaml:"timezone,omitempty"`         // Optional IANA timezone (e.g. "Europe/London")
}

// ActiveDateRange represents a start and end datetime period
type ActiveDateRange struct {
	From string `json:"from" yaml:"from"` // Start date-time (RFC3339)
	To   string `json:"to" yaml:"to"`     // End date-time (RFC3339)
}

// TimeRange represents daily working hours (24-hour HH:MM)
type TimeRange struct {
	From string `json:"from" yaml:"from"` // Start time (HH:MM)
	To   string `json:"to" yaml:"to"`     // End time (HH:MM)
}

// IsActive determines whether the engine should be active at the given time.
// It respects the configured timezone, active date range, weekdays, and daily time range.
func (s *EngineSchedule) IsActive(now time.Time) bool {
	if s == nil {
		return true // No schedule → always active
	}

	// Load timezone (defaults to system)
	loc := time.Local
	if s.Timezone != "" {
		if tz, err := time.LoadLocation(s.Timezone); err == nil {
			loc = tz
		}
	}
	now = now.In(loc)

	// --- 1. Check active date range ---
	if s.ActiveDates != nil {
		start, err1 := time.ParseInLocation(time.RFC3339, s.ActiveDates.From, loc)
		end, err2 := time.ParseInLocation(time.RFC3339, s.ActiveDates.To, loc)
		if (err1 == nil) && (err2 == nil) {
			if now.Before(start) || now.After(end) {
				return false
			}
		}
	}

	// --- 2. Check weekday restriction ---
	if len(s.Weekdays) > 0 {
		currentDay := strings.ToLower(now.Weekday().String())
		if !containsIgnoreCase(s.Weekdays, currentDay) {
			return false
		}
	}

	// --- 3. Check daily time range ---
	if s.TimeRange != nil {
		layout := "15:04"
		start, err1 := time.ParseInLocation(layout, s.TimeRange.From, loc)
		end, err2 := time.ParseInLocation(layout, s.TimeRange.To, loc)
		if err1 == nil && err2 == nil {
			current, _ := time.ParseInLocation(layout, now.Format(layout), loc)
			if start.Before(end) || start.Equal(end) {
				// same-day window
				if current.Before(start) || current.After(end) {
					return false
				}
			} else {
				// overnight window
				if current.After(end) && current.Before(start) {
					return false
				}
			}
		}
	}

	return true
}

// containsIgnoreCase checks if a slice contains a string (case-insensitive)
func containsIgnoreCase(list []string, target string) bool {
	for _, item := range list {
		if strings.EqualFold(item, target) {
			return true
		}
	}
	return false
}

// ControlConfig represents the internal control API configuration
type ControlConfig struct {
	Host              string `json:"host" yaml:"host"`                             // IP address for the health check server
	Port              int    `json:"port" yaml:"port"`                             // Port number for the health check server
	Timeout           int    `json:"timeout" yaml:"timeout"`                       // Timeout for API requests (in seconds)
	SSLMode           string `json:"sslmode" yaml:"sslmode"`                       // SSL mode for API connection (e.g., "disable")
	CertFile          string `json:"cert_file" yaml:"cert_file"`                   // Path to the SSL certificate file
	KeyFile           string `json:"key_file" yaml:"key_file"`                     // Path to the SSL key file
	RateLimit         string `json:"rate_limit" yaml:"rate_limit"`                 // Rate limit values are tuples (for ex. "1,3") where 1 means allows 1 request per second with a burst of 3 requests
	ReadHeaderTimeout int    `json:"readheader_timeout" yaml:"readheader_timeout"` // ReadHeaderTimeout is the amount of time allowed to read request headers.
	ReadTimeout       int    `json:"read_timeout" yaml:"read_timeout"`             // ReadTimeout is the maximum duration for reading the entire request
	WriteTimeout      int    `json:"write_timeout" yaml:"write_timeout"`           // WriteTimeout
}

/////////////////////////////////////////////////
//// ----- HTTP Information Gathering ------ ////

// HTTPConfig represents the HTTP information gathering configuration
type HTTPConfig struct {
	Enabled         bool           `json:"enabled" yaml:"enabled"`
	Timeout         int            `json:"timeout" yaml:"timeout"`
	FollowRedirects bool           `json:"follow_redirects" yaml:"follow_redirects"`
	SSLDiscovery    SSLScoutConfig `json:"ssl_discovery" yaml:"ssl_discovery"`
	Proxies         []SOCKSProxy   `json:"proxies" yaml:"proxies"`
}

// SSLScoutConfig represents the SSL information gathering configuration
type SSLScoutConfig struct {
	Enabled     bool `json:"enabled" yaml:"enabled"`
	JARM        bool `json:"jarm" yaml:"jarm"`
	JA3         bool `json:"ja3" yaml:"ja3"`
	JA3S        bool `json:"ja3s" yaml:"ja3s"`
	JA4         bool `json:"ja4" yaml:"ja4"`
	JA4S        bool `json:"ja4s" yaml:"ja4s"`
	HASSH       bool `json:"hassh" yaml:"hassh"`
	HASSHServer bool `json:"hassh_server" yaml:"hassh_server"`
	TLSH        bool `json:"tlsh" yaml:"tlsh"`
	SimHash     bool `json:"simhash" yaml:"simhash"`
	MinHash     bool `json:"minhash" yaml:"minhash"`
	BLAKE2      bool `json:"blake2" yaml:"blake2"`
	SHA256      bool `json:"sha256" yaml:"sha256"`
	CityHash    bool `json:"cityhash" yaml:"cityhash"`
	MurmurHash  bool `json:"murmurhash" yaml:"murmurhash"`
	CustomTLS   bool `json:"custom_tls" yaml:"custom_tls"`
}

// SOCKSProxy represents a SOCKS proxy configuration
type SOCKSProxy struct {
	Address  string `json:"host" yaml:"host"`
	Port     int    `json:"port" yaml:"port"`
	Username string `json:"username" yaml:"username"`
	Password string `json:"password" yaml:"password"`
}

/////////////////////////////////////////////////
//// ----- Service Scout Configuration ----- ////

// ServiceScoutConfig represents a structured configuration for an Nmap scan.
// This is a simplified example and does not cover all possible Nmap options.
type ServiceScoutConfig struct {
	Enabled bool `json:"enabled" yaml:"enabled"` // Whether to enable the Nmap scan or not
	Timeout int  `json:"timeout" yaml:"timeout"` // Timeout for the Nmap scan (in seconds)

	// Basic scan types
	IdleScan         SSIdleScan `yaml:"idle_scan"`             // --ip-options (Use idle scan)
	PingScan         bool       `yaml:"ping_scan"`             // -sn (No port scan)
	ConnectScan      bool       `yaml:"connect_scan"`          // -sT (TCP connect scan)
	SynScan          bool       `yaml:"syn_scan"`              // -sS (TCP SYN scan)
	UDPScan          bool       `yaml:"udp_scan"`              // -sU (UDP scan)
	NoDNSResolution  bool       `yaml:"no_dns_resolution"`     // -n (No DNS resolution)
	ServiceDetection bool       `yaml:"service_detection"`     // -sV (Service version detection)
	ServiceDB        string     `yaml:"service_db"`            // --service-db (Service detection database)
	OSFingerprinting bool       `yaml:"os_finger_print"`       // -O (Enable OS detection)
	AggressiveScan   bool       `yaml:"aggressive_scan"`       // -A (Aggressive scan options)
	ScriptScan       []string   `yaml:"script_scan,omitempty"` // --script (Script scan)

	// Host discovery
	Targets      []string `yaml:"targets,omitempty"`        // Targets can be IPs or hostnames
	ExcludeHosts []string `yaml:"excluded_hosts,omitempty"` // --exclude (Hosts to exclude)

	// Timing and performance
	TimingTemplate string `yaml:"timing_template"` // -T<0-5> (Timing template)
	HostTimeout    string `yaml:"host_timeout"`    // --host-timeout (Give up on target after this long)
	MinRate        string `yaml:"min_rate"`        // --min-rate (Send packets no slower than this)
	MaxRetries     int    `yaml:"max_retries"`     // --max-retries (Caps the number of port scan probe retransmissions)
	MaxPortNumber  int    `yaml:"max_port_number"` // allows to specify the maximum port number to scan (default is 9000)

	// Output (TBD)
	/*
	   OutputAll         bool     `yaml:"output_all"` // -oA (Output in the three major formats at once)
	   OutputNormal      bool     `yaml:"output_normal"` // -oN (Output in normal format)
	   OutputXML         bool     `yaml:"output_"` // -oX (Output in XML format)
	   OutputGrepable    bool     // -oG (Output in grepable format)
	   OutputDirectory   string   // Directory to store the output files
	*/

	// Advanced options
	SourcePort     int      `yaml:"source_port"`     // --source-port (Use given port number)
	Interface      string   `yaml:"interface"`       // -e (Use specified interface)
	SpoofIP        string   `yaml:"spoof_ip"`        // -S (Spoof source address)
	RandomizeHosts bool     `yaml:"randomize_hosts"` // --randomize-hosts (Randomize target scan order)
	DataLength     int      `yaml:"data_length"`     // --data-length (Append random data to sent packets)
	ScanDelay      string   `yaml:"delay"`           // --scan-delay (Adjust delay between probes)
	MTUDiscovery   bool     `yaml:"mtu_discovery"`   // --mtu (Discover MTU size)
	ScanFlags      string   `yaml:"scan_flags"`      // --scanflags (Customize TCP scan flags)
	IPFragment     bool     `yaml:"ip_fragment"`     // --ip-fragment (Fragment IP packets)
	MaxParallelism int      `yaml:"max_parallelism"` // --min-parallelism (Maximum number of parallelism)
	DNSServers     []string `yaml:"dns_servers"`     // --dns-servers (Specify custom DNS servers)
	Proxies        []string `yaml:"proxies"`         // Proxies for the database connection
}

// SSIdleScan represents the idle scan configuration
type SSIdleScan struct {
	ZombieHost string `yaml:"zombie_host"` // --zombie-host (Use a zombie host)
	ZombiePort int    `yaml:"zombie_port"` // --zombie-port (Use a zombie port)
}

/////////////////////////////////////////////////
//// --- Network  Information  Gathering --- ////

// NetworkInfo represents the network information gathering configuration
type NetworkInfo struct {
	DNS          DNSConfig          `yaml:"dns"`
	WHOIS        WHOISConfig        `yaml:"whois"`
	NetLookup    NetLookupConfig    `yaml:"netlookup"`
	ServiceScout ServiceScoutConfig `yaml:"service_scout"`
	Geolocation  GeoLookupConfig    `yaml:"geolocation"`
	HostPlatform PlatformInfo       `yaml:"host_platform"`
}

// DNSConfig represents the DNS information gathering configuration
type DNSConfig struct {
	Enabled   bool   `json:"enabled" yaml:"enabled"`       // Whether to enable DNS information gathering or not
	Timeout   int    `json:"timeout" yaml:"timeout"`       // Timeout for DNS requests (in seconds)
	RateLimit string `json:"rate_limit" yaml:"rate_limit"` // Rate limit for DNS requests (in milliseconds)
}

// WHOISConfig represents the WHOIS information gathering configuration
type WHOISConfig struct {
	Enabled   bool   `json:"enabled" yaml:"enabled"`
	Timeout   int    `json:"timeout" yaml:"timeout"`
	RateLimit string `json:"rate_limit" yaml:"rate_limit"`
}

// NetLookupConfig represents the network information gathering configuration
type NetLookupConfig struct {
	Enabled   bool   `json:"enabled" yaml:"enabled"`
	Timeout   int    `json:"timeout" yaml:"timeout"`
	RateLimit string `json:"rate_limit" yaml:"rate_limit"`
}

// GeoLookupConfig represents the network information gathering configuration
type GeoLookupConfig struct {
	Enabled bool   `json:"enabled" yaml:"enabled"`
	Type    string `json:"type" yaml:"type"`       // "maxmind" or "ip2location"
	DBPath  string `json:"db_path" yaml:"db_path"` // Used for MaxMind
	APIKey  string `json:"api_key" yaml:"api_key"` // Used for IP2Location
	Timeout int    `json:"timeout" yaml:"timeout"`
	SSLMode string `json:"sslmode" yaml:"sslmode"`
}

/////////////////////////////////////////////////
//// ----- Host Platform Information ------- ////

// PlatformInfo represents the platform information
type PlatformInfo struct {
	OSName    string `yaml:"os_name"`
	OSVersion string `yaml:"os_version"`
	OSArch    string `yaml:"os_arch"`
}

/////////////////////////////////////////////////
//// ---------- API Configuration ---------- ////

// AuthConfig represents shared authentication and authorization settings for API services.
type AuthConfig struct {
	Enabled    bool               `json:"enabled" yaml:"enabled"`
	Mode       string             `json:"mode" yaml:"mode"`
	Issuer     string             `json:"issuer" yaml:"issuer"`
	Audience   string             `json:"audience" yaml:"audience"`
	HMACSecret string             `json:"hmac_secret" yaml:"hmac_secret"`
	TokenTTL   int                `json:"token_ttl" yaml:"token_ttl"`
	Local      LocalAuthConfig    `json:"local" yaml:"local"`
	External   ExternalAuthConfig `json:"external" yaml:"external"`
}

type LocalAuthConfig struct {
	Enabled bool `json:"enabled" yaml:"enabled"`
}

type ExternalAuthConfig struct {
	Enabled  bool   `json:"enabled" yaml:"enabled"`
	Issuer   string `json:"issuer" yaml:"issuer"`
	JWKSURL  string `json:"jwks_url" yaml:"jwks_url"`
	Audience string `json:"audience" yaml:"audience"`
}

// CORSConfig represents service-specific CORS configuration.
type CORSConfig struct {
	Enabled        bool     `json:"enabled" yaml:"enabled"`                 // Whether to enable CORS response headers.
	AllowedOrigins []string `json:"allowed_origins" yaml:"allowed_origins"` // Exact origins allowed by CORS; use ["*"] to allow any origin.
}

// WebSocketConfig represents optional WebSocket live update settings.
type WebSocketConfig struct {
	Enabled           bool     `json:"enabled" yaml:"enabled"`
	AllowedOrigins    []string `json:"allowed_origins" yaml:"allowed_origins"`
	HeartbeatInterval int      `json:"heartbeat_interval" yaml:"heartbeat_interval"`
	WriteQueueSize    int      `json:"write_queue_size" yaml:"write_queue_size"`
	WriteTimeout      int      `json:"write_timeout" yaml:"write_timeout"`
}

// API represents the API configuration
type API struct {
	URL                string          `yaml:"url"`                                                // Base URL for the API (e.g., "http://localhost:8080/api")
	Host               string          `yaml:"host"`                                               // Hostname of the API server
	Port               int             `yaml:"port"`                                               // Port number of the API server
	Timeout            int             `yaml:"timeout"`                                            // Timeout for API requests (in seconds)
	IdleTimeout        int             `yaml:"idle_timeout"`                                       // Idle timeout for API connections (in seconds)
	ContentSearch      bool            `yaml:"content_search"`                                     // Whether to search in the content too or not
	DisableDefault     bool            `yaml:"enable_default"`                                     // Whether to enable the default API endpoints or not
	EnableAPIDocs      bool            `json:"enable_api_docs" yaml:"enable_api_docs"`             // Whether to enable API documentation or not
	ReturnContent      bool            `yaml:"return_content"`                                     // Whether to return the content or not
	SSLMode            string          `yaml:"sslmode"`                                            // SSL mode for API connection (e.g., "disable")
	CertFile           string          `yaml:"cert_file"`                                          // Path to the SSL certificate file
	KeyFile            string          `yaml:"key_file"`                                           // Path to the SSL key file
	RateLimit          string          `yaml:"rate_limit"`                                         // Rate limit values are tuples (for ex. "1,3") where 1 means allows 1 request per second with a burst of 3 requests
	EnableConsole      bool            `yaml:"enable_console"`                                     // Whether to enable the console or not
	ReadHeaderTimeout  int             `yaml:"readheader_timeout"`                                 // ReadHeaderTimeout is the amount of time allowed to read request headers.
	ReadTimeout        int             `yaml:"read_timeout"`                                       // ReadTimeout is the maximum duration for reading the entire request
	WriteTimeout       int             `yaml:"write_timeout"`                                      // WriteTimeout
	MaxRequestBodySize int64           `json:"max_request_body_size" yaml:"max_request_body_size"` // Maximum accepted API request body size in bytes; 0 disables enforcement.
	Return404          bool            `yaml:"return_404"`                                         // Whether to return 404 for not found or not
	AllowedIPs         []string        `yaml:"allowed_ips"`                                        // Allowed IP addresses and CIDRs for API access
	CORS               CORSConfig      `json:"cors" yaml:"cors"`                                   // Allowed origins for CORS
	Plugins            APIPlugins      `yaml:"plugins"`                                            // API plugins configuration
	UseGoogleCloudRun  bool            `json:"use_google_cloud_run" yaml:"use_google_cloud_run"`   // Whether to use Google Cloud Run for the events handler or not
	WebSocket          WebSocketConfig `json:"websocket" yaml:"websocket"`                         // WebSocket live updates configuration
	Auth               AuthConfig      `json:"auth" yaml:"auth"`                                   // Authentication and authorization configuration
}

// APIPlugins represents the API plugins configuration
type APIPlugins struct {
	Enabled bool     `yaml:"enabled"` // Whether to enable the plugins or not
	Timeout int      `yaml:"timeout"` // Timeout for plugin execution (in seconds)
	Allowed []string `yaml:"allow"`   // Canonical API plugin allowlist; legacy "allowed" alias is handled by UnmarshalYAML
}

/////////////////////////////////////////////////
//// ---------- VDI Configuration ---------- ////

// Selenium represents the CROWler VDI configuration
type Selenium struct {
	Name        string `yaml:"name"`         // Name of the Selenium instance
	Location    string `yaml:"location"`     // Location of the Selenium executable
	Path        string `yaml:"path"`         // Path to the Selenium executable
	DriverPath  string `yaml:"driver_path"`  // Path to the Selenium driver executable
	Type        string `yaml:"type"`         // Type of Selenium driver
	ServiceType string `yaml:"service_type"` // Type of Selenium service (standalone, hub)
	Port        int    `yaml:"port"`         // Port number for Selenium server
	Host        string `yaml:"host"`         // Hostname of the Selenium server
	Headless    bool   `yaml:"headless"`     // Whether to run Selenium in headless mode
	UseService  bool   `yaml:"use_service"`  // Whether to use Selenium service as well or not
	SSLMode     string `yaml:"sslmode"`      // SSL mode for Selenium connection (e.g., "disable")
	ProxyURL    string `yaml:"proxy_url"`    // Proxy URL for Selenium connection
	/*
		ProxyUser   string       `yaml:"proxy_user"`   // Proxy username for Selenium connection
		ProxyPass   string       `yaml:"proxy_pass"`   // Proxy password for Selenium connection
		ProxyPort   int          `yaml:"proxy_port"`   // Proxy port for Selenium connection
	*/
	DownloadDir string       `yaml:"download_dir"` // Download directory for Selenium
	Language    string       `yaml:"language"`     // Language for Selenium
	SysMng      SysMngConfig `yaml:"sys_manager"`  // System management configuration

	// StickySession is this VDI's operator-configured microproxy sticky
	// profile. When the VDI's ordinary proxy_url selects ProxyURL, ordinary
	// browser-backed sources inherit sticky mode automatically. A different
	// ordinary listener makes this a standby profile that sources can select
	// with crawling_config.sticky_session or an approved custom profile.
	// Source documents may replace it only with a complete profile approved by
	// the operator for this VDI.
	StickySession StickySessionConfig `json:"sticky_session,omitempty" yaml:"sticky_session,omitempty"`

	// ApprovedStickyProfiles is the operator-only allowlist of additional
	// complete sticky profiles a source may select for this VDI. A source's
	// custom.vdi[].sticky_session must match this list or the StickySession
	// default exactly. It is never copied from a source document. It exists so
	// a source cannot choose an arbitrary token_env or exfiltrate a bearer
	// token to an attacker-controlled management origin.
	ApprovedStickyProfiles []StickySessionConfig `json:"approved_sticky_profiles,omitempty" yaml:"approved_sticky_profiles,omitempty"`
}

// StickySessionConfig describes one trusted microproxy sticky-session data
// plane. The browser connects to ProxyURL (the sticky downstream listener); the
// engine calls the data-plane API at APIURL to rotate the session. TokenEnv
// names an engine environment variable; it is never the token value. A source
// may reference an operator-approved profile, but never a raw token.
type StickySessionConfig struct {
	ProxyURL string `json:"proxy_url,omitempty" yaml:"proxy_url,omitempty"`
	APIURL   string `json:"api_url,omitempty" yaml:"api_url,omitempty"`
	// VDIAPIURL is the microproxy data-plane API origin as resolved from
	// inside the temporary Chromium browser on this VDI. It is used first for
	// CDP rotation; APIURL remains the engine-direct fallback.
	VDIAPIURL string `json:"vdi_api_url,omitempty" yaml:"vdi_api_url,omitempty"`
	TokenEnv  string `json:"token_env,omitempty" yaml:"token_env,omitempty"`
	Provider  string `json:"provider,omitempty" yaml:"provider,omitempty"`
}

// IsEmpty reports whether no sticky-session profile is configured.
func (s StickySessionConfig) IsEmpty() bool {
	return s.ProxyURL == "" && s.APIURL == "" && s.VDIAPIURL == "" && s.TokenEnv == "" && s.Provider == ""
}

// Configured reports whether the profile has the complete four-field contract.
func (s StickySessionConfig) Configured() bool {
	return s.ProxyURL != "" && s.APIURL != "" && s.TokenEnv != "" && s.Provider != ""
}

/////////////////////////////////////////////////
//// --- System Management Configuration --- ////

// SysMngConfig represents the system management configuration
type SysMngConfig struct {
	Port              int    `yaml:"port"`               // Port number of the system management server
	Timeout           int    `yaml:"timeout"`            // Timeout for system management requests (in seconds)
	SSLMode           string `yaml:"sslmode"`            // SSL mode for system management connection (e.g., "disable")
	CertFile          string `yaml:"cert_file"`          // Path to the SSL certificate file
	KeyFile           string `yaml:"key_file"`           // Path to the SSL key file
	RateLimit         string `yaml:"rate_limit"`         // Rate limit values are tuples (for ex. "1,3") where 1 means allows 1 request per second with a burst of 3 requests
	ReadHeaderTimeout int    `yaml:"readheader_timeout"` // ReadHeaderTimeout is the amount of time allowed to read request headers.
	ReadTimeout       int    `yaml:"read_timeout"`       // ReadTimeout is the maximum duration for reading the entire request
	WriteTimeout      int    `yaml:"write_timeout"`      // WriteTimeout
}

/////////////////////////////////////////////////
//// ---- Events Handler Configuration ----- ////

// EventsConfig represents the events handler service configuration
type EventsConfig struct {
	URL                      string          `json:"url" yaml:"url"`                                                 // Base URL for the events handler API (e.g., "http://localhost:8080/api/events")
	Host                     string          `json:"host" yaml:"host"`                                               // Hostname of the events handler server
	Port                     int             `json:"port" yaml:"port"`                                               // Port number of the events handler server
	Timeout                  int             `json:"timeout" yaml:"timeout"`                                         // Timeout for events handler requests (in seconds)
	IdleTimeout              int             `json:"idle_timeout" yaml:"idle_timeout"`                               // Idle timeout for events handler requests (in seconds)
	SSLMode                  string          `json:"sslmode" yaml:"sslmode"`                                         // SSL mode for events handler connection (e.g., "disable")
	CertFile                 string          `json:"cert_file" yaml:"cert_file"`                                     // Path to the SSL certificate file
	KeyFile                  string          `json:"key_file" yaml:"key_file"`                                       // Path to the SSL key file
	RateLimit                string          `json:"rate_limit" yaml:"rate_limit"`                                   // Rate limit values are tuples (for ex. "1,3") where 1 means allows 1 request per second with a burst of 3 requests
	ReadHeaderTimeout        int             `json:"readheader_timeout" yaml:"readheader_timeout"`                   // ReadHeaderTimeout is the amount of time allowed to read request headers.
	ReadTimeout              int             `json:"read_timeout" yaml:"read_timeout"`                               // ReadTimeout is the maximum duration for reading the entire request
	WriteTimeout             int             `json:"write_timeout" yaml:"write_timeout"`                             // WriteTimeout
	MasterEventsManager      string          `json:"master_events_manager" yaml:"master_events_manager"`             // Master events manager's name (e.g., "crowler-events-0", "crowler-events-10")
	EnableAPIDocs            bool            `json:"enable_api_docs" yaml:"enable_api_docs"`                         // Whether to enable API documentation or not
	EventRemoval             string          `json:"automatic_events_removal" yaml:"automatic_events_removal"`       // Automatic events removal from the database (always, fails, success, never or "")
	HeartbeatEnabled         bool            `json:"heartbeat_enabled" yaml:"heartbeat_enabled"`                     // Whether to enable heartbeat or not
	HeartbeatInterval        string          `json:"heartbeat_interval" yaml:"heartbeat_interval"`                   // Heartbeat interval (in seconds)
	HeartbeatTimeout         string          `json:"heartbeat_timeout" yaml:"heartbeat_timeout"`                     // Heartbeat timeout (in seconds)
	HeartbeatLog             bool            `json:"heartbeat_log" yaml:"heartbeat_log"`                             // Whether to log heartbeat or not
	SysDBMaintenance         string          `json:"sys_db_maintenance_schedule" yaml:"sys_db_maintenance_schedule"` // System database maintenance interval (in hours)
	SysDBWebObjectsRetention string          `json:"sys_db_webobjects_retention" yaml:"sys_db_webobjects_retention"` // System database web objects retention period (in hours/days/months/years)
	UseGoogleCloudRun        bool            `json:"use_google_cloud_run" yaml:"use_google_cloud_run"`               // Whether to use Google Cloud Run for the events handler or not
	CORS                     CORSConfig      `json:"cors" yaml:"cors"`                                               // CORS configuration for the Events Manager API
	WebSocket                WebSocketConfig `json:"websocket" yaml:"websocket"`                                     // WebSocket live updates configuration
	Auth                     AuthConfig      `json:"auth" yaml:"auth"`                                               // Authentication and authorization configuration

	// MCPAuditRetention controls durable MCP mutation audit retention.
	// Empty uses 90 days; values below 24 hours are raised to 24 hours.
	MCPAuditRetention string `json:"mcp_mutation_audit_retention" yaml:"mcp_mutation_audit_retention"`
}

/////////////////////////////////////////////////
//// -------- Remote Configuration --------- ////

// Remote represents a way to tell the CROWler to load a remote configuration
type Remote struct {
	Host    string `yaml:"host"`    // Hostname of the API server
	Path    string `yaml:"path"`    // Path to the storage (e.g., "/tmp/images" or Bucket name)
	Port    string `yaml:"port"`    // Port number of the API server (is typed string so users can use ENV)
	Region  string `yaml:"region"`  // Region of the storage (e.g., "us-east-1" when using S3 like services)
	Token   string `yaml:"token"`   // Token for API authentication (e.g., API key or token, AWS access key ID)
	Secret  string `yaml:"secret"`  // Secret for API authentication (e.g., AWS secret access key)
	Timeout int    `yaml:"timeout"` // Timeout for API requests (in seconds)
	Type    string `yaml:"type"`    // Type of storage (e.g., "local", "http", "volume", "queue", "s3")
	SSLMode string `yaml:"sslmode"` // SSL mode for API connection (e.g., "disable")
}

/////////////////////////////////////////////////
//// -------- Agents Configuration --------- ////

// AgentsConfig represents the configuration section to tell the CROWler where to find the agents definitions
type AgentsConfig struct {
	GlobalParameters map[string]interface{} `yaml:"global_parameters" json:"global_parameters"` // Global parameters to be used by the agents
	Path             []string               `yaml:"path" json:"path"`                           // Path to the agents definition files
	Host             string                 `yaml:"host" json:"host"`                           // Hostname of the API server
	Port             string                 `yaml:"port" json:"port"`                           // Port number of the API server
	Region           string                 `yaml:"region" json:"region"`                       // Region of the storage (e.g., "us-east-1" when using S3 like services)
	Token            string                 `yaml:"token" json:"token"`                         // Token for API authentication (e.g., API key or token, AWS access key ID)
	Secret           string                 `yaml:"secret" json:"secret"`                       // Secret for API authentication (e.g., AWS secret access key)
	Timeout          int                    `yaml:"timeout" json:"timeout"`                     // Timeout for API requests (in seconds)
	AgentsTimeout    int                    `yaml:"agents_timeout" json:"agents_timeout"`       // Timeout for agent execution (in seconds)
	PluginsTimeout   int                    `yaml:"plugins_timeout" json:"plugins_timeout"`     // Timeout for plugin execution (in seconds)
	Type             string                 `yaml:"type" json:"type"`                           // Type of storage (e.g., "local", "http", "volume", "queue", "s3")
	SSLMode          string                 `yaml:"sslmode" json:"sslmode"`                     // SSL mode for API connection (e.g., "disable")
	Refresh          int                    `yaml:"refresh" json:"refresh"`                     // Refresh interval for the ruleset (in seconds)
}

/////////////////////////////////////////////////
//// ----------- Rulesets Config ----------- ////

// RulesetConfig represents the top-level structure of the rules YAML file
type RulesetConfig struct {
	SchemaPath string   `yaml:"schema_path"` // Path to the JSON schema file
	Path       []string `yaml:"path"`        // Path to the ruleset files
	Host       string   `yaml:"host"`        // Hostname of the API server
	Port       string   `yaml:"port"`        // Port number of the API server
	Region     string   `yaml:"region"`      // Region of the storage (e.g., "us-east-1" when using S3 like services)
	Token      string   `yaml:"token"`       // Token for API authentication (e.g., API key or token, AWS access key ID)
	Secret     string   `yaml:"secret"`      // Secret for API authentication (e.g., AWS secret access key)
	Timeout    int      `yaml:"timeout"`     // Timeout for API requests (in seconds)
	Type       string   `yaml:"type"`        // Type of storage (e.g., "local", "http", "volume", "queue", "s3")
	SSLMode    string   `yaml:"sslmode"`     // SSL mode for API connection (e.g., "disable")
	Refresh    int      `yaml:"refresh"`     // Refresh interval for the ruleset (in seconds)
}

// Rules represents the rules configuration sources for the crawler and the scrapper
type Rules struct {
	// Rules set location
	Path []string `yaml:"path"`
	// URL to fetch the rules from (in case they are distributed by a web server)
	URL []string `yaml:"url"`
	// Rules set update interval (in seconds)
	Interval int `yaml:"interval"`
}

/////////////////////////////////////////////////
////  ------- Plugins Configuration -------- ////

// PluginConfig represents the top-level structure of the rules YAML file
type PluginConfig struct {
	GlobalParameters map[string]interface{} `yaml:"global_parameters"` // Global parameters to be used by the agents
	Path             []string               `yaml:"path"`              // Path to the ruleset files
	Host             string                 `yaml:"host"`              // Hostname of the API server
	Port             string                 `yaml:"port"`              // Port number of the API server
	Region           string                 `yaml:"region"`            // Region of the storage (e.g., "us-east-1" when using S3 like services)
	Token            string                 `yaml:"token"`             // Token for API authentication (e.g., API key or token, AWS access key ID)
	Secret           string                 `yaml:"secret"`            // Secret for API authentication (e.g., AWS secret access key)
	Timeout          int                    `yaml:"timeout"`           // Timeout for API requests (in seconds)
	Type             string                 `yaml:"type"`              // Type of storage (e.g., "local", "http", "volume", "queue", "s3")
	SSLMode          string                 `yaml:"sslmode"`           // SSL mode for API connection (e.g., "disable")
	Refresh          int                    `yaml:"refresh"`           // Refresh interval for the ruleset (in seconds)
}

/////////////////////////////////////////////////
//// ------- Information Seed Config ------- ////

// InformationSeedBrowserConfig contains the bounded, non-privileged settings
// used by an information seed provider that explicitly opts in to WebDriver.
type InformationSeedBrowserConfig struct {
	VDIAllowList             []string `json:"vdi_allow_list" yaml:"vdi_allow_list"`                                             // VDI names the provider may lease
	NavigationTimeout        int      `json:"navigation_timeout" yaml:"navigation_timeout"`                                     // Navigation timeout (in seconds)
	PageReadinessTimeout     int      `json:"page_readiness_timeout" yaml:"page_readiness_timeout"`                             // DOM readiness timeout (in seconds)
	HBSEnabled               bool     `json:"hbs_enabled" yaml:"hbs_enabled"`                                                   // Whether human-behavior simulation is enabled
	SeleniumFallback         bool     `json:"selenium_fallback" yaml:"selenium_fallback"`                                       // Whether Selenium actions may be used when HBS fails
	InitialActions           []string `json:"initial_actions" yaml:"initial_actions"`                                           // Action-rule references run after initial navigation
	ConsentActions           []string `json:"consent_actions" yaml:"consent_actions"`                                           // Action-rule references used for consent handling
	QueryActions             []string `json:"query_actions" yaml:"query_actions"`                                               // Action-rule references used to submit a query
	PaginationActions        []string `json:"pagination_actions" yaml:"pagination_actions"`                                     // Action-rule references used to paginate results
	ScrapingRules            []string `json:"scraping_rules" yaml:"scraping_rules"`                                             // Scraping-rule references used to extract candidates
	AllowedNavigationHosts   []string `json:"allowed_navigation_hosts" yaml:"allowed_navigation_hosts"`                         // Exact hosts or leading-wildcard host patterns allowed during navigation
	MaxPages                 int      `json:"max_pages" yaml:"max_pages"`                                                       // Maximum browser result pages per seed
	MaxRequests              int      `json:"max_requests" yaml:"max_requests"`                                                 // Maximum browser requests/actions consuming the request budget
	MaxCandidates            int      `json:"max_candidates" yaml:"max_candidates"`                                             // Maximum candidates returned by browser extraction
	ScreenshotOnError        bool     `json:"screenshot_on_error" yaml:"screenshot_on_error"`                                   // Whether a diagnostic screenshot may be captured on failure
	BrowserType              int      `json:"browser_type,omitempty" yaml:"browser_type,omitempty"`                             // Reserved privileged override; seed providers may not set it
	SetGPUPatch              bool     `json:"set_gpu_patch,omitempty" yaml:"set_gpu_patch,omitempty"`                           // Reserved privileged override; seed providers may not set it
	SetVDIGPUPatch           bool     `json:"set_vdi_gpu_patch,omitempty" yaml:"set_vdi_gpu_patch,omitempty"`                   // Reserved privileged override; seed providers may not set it
	ReinforceBrowserSettings bool     `json:"reinforce_browser_settings,omitempty" yaml:"reinforce_browser_settings,omitempty"` // Reserved privileged override; seed providers may not set it
}

// InformationSeedProviderConfig represents credentials and runtime settings for
// an information seed discovery provider.
type InformationSeedProviderConfig struct {
	Provider    string                       `json:"provider" yaml:"provider"`           // Provider identifier (for example, "google", "bing", "plugin")
	Transport   string                       `json:"transport" yaml:"transport"`         // Provider transport; WebDriver must be explicitly selected
	Browser     InformationSeedBrowserConfig `json:"browser" yaml:"browser"`             // Bounded browser settings used only by the WebDriver transport
	Host        string                       `json:"host" yaml:"host"`                   // Provider host or base URL
	Endpoint    string                       `json:"endpoint" yaml:"endpoint"`           // Provider endpoint path
	APIKeyLabel string                       `json:"api_key_label" yaml:"api_key_label"` // Header or query parameter name for API keys
	APIKey      string                       `json:"api_key" yaml:"api_key"`             // API key credential
	APIID       string                       `json:"api_id" yaml:"api_id"`               // API identifier credential
	APISecret   string                       `json:"api_secret" yaml:"api_secret"`       // API secret credential
	APIToken    string                       `json:"api_token" yaml:"api_token"`         // API token credential
	Token       string                       `json:"token" yaml:"token"`                 // Generic token credential
	Secret      string                       `json:"secret" yaml:"secret"`               // Generic secret credential
	Username    string                       `json:"username" yaml:"username"`           // Username credential
	Password    string                       `json:"password" yaml:"password"`           // Password credential
	Timeout     int                          `json:"timeout" yaml:"timeout"`             // Provider request timeout (in seconds)
	RateLimit   string                       `json:"rate_limit" yaml:"rate_limit"`       // Provider request rate limit expression
	MaxRequests int                          `json:"max_requests" yaml:"max_requests"`   // Maximum provider requests per seed
	Parameters  map[string]string            `json:"parameters" yaml:"parameters"`       // Additional query parameters sent to the provider
	Headers     map[string]string            `json:"headers" yaml:"headers"`             // Additional HTTP headers sent to the provider
	PageSize    int                          `json:"page_size" yaml:"page_size"`         // Maximum results requested per provider page
	MaxPages    int                          `json:"max_pages" yaml:"max_pages"`         // Maximum provider pages requested per seed
}

// InformationSeedPluginLimitsConfig represents bounded plugin execution limits
// used by information seed discovery.
type InformationSeedPluginLimitsConfig struct {
	Timeout            int `json:"timeout" yaml:"timeout"`                             // Plugin execution timeout (in seconds)
	MaxOutputSizeBytes int `json:"max_output_size_bytes" yaml:"max_output_size_bytes"` // Maximum plugin output size (in bytes)
}

// InformationSeedConfig represents bounded configuration for information seed discovery.
type InformationSeedRetentionConfig struct {
	Enabled       bool `json:"enabled" yaml:"enabled"`               // Opt-in deletion of terminal seed rows
	CompletedDays int  `json:"completed_days" yaml:"completed_days"` // Retain completed seeds for this many days
	DisabledDays  int  `json:"disabled_days" yaml:"disabled_days"`   // Retain legacy disabled-status seeds for this many days
	ExhaustedDays int  `json:"exhausted_days" yaml:"exhausted_days"` // Retain retry-exhausted seeds for this many days
	BatchSize     int  `json:"batch_size" yaml:"batch_size"`         // Maximum rows removed per maintenance pass
	DryRun        bool `json:"dry_run" yaml:"dry_run"`               // Report candidates without deleting
}

type InformationSeedConfig struct {
	Enabled              bool                                     `json:"enabled" yaml:"enabled"`                                 // Whether information seed discovery is enabled
	QueryTimer           int                                      `json:"query_timer" yaml:"query_timer"`                         // Time to wait between seed discovery cycles (in seconds)
	MaxConcurrentSeeds   int                                      `json:"max_concurrent_seeds" yaml:"max_concurrent_seeds"`       // Maximum seed discovery jobs to run concurrently
	MaxQueriesPerSeed    int                                      `json:"max_queries_per_seed" yaml:"max_queries_per_seed"`       // Maximum provider queries generated per seed
	MaxCandidatesPerSeed int                                      `json:"max_candidates_per_seed" yaml:"max_candidates_per_seed"` // Maximum candidate sources accepted per seed
	RetryInterval        int                                      `json:"retry_interval" yaml:"retry_interval"`                   // Base delay before retrying failed seed discovery (in seconds)
	RetryBackoffMax      int                                      `json:"retry_backoff_max" yaml:"retry_backoff_max"`             // Maximum exponential retry delay (in seconds)
	MaxAttempts          int                                      `json:"max_attempts" yaml:"max_attempts"`                       // Maximum automatic claim attempts; zero defaults to 5
	HeartbeatInterval    int                                      `json:"heartbeat_interval" yaml:"heartbeat_interval"`           // Claim lease heartbeat interval (in seconds)
	LeaseDuration        int                                      `json:"lease_duration" yaml:"lease_duration"`                   // Claim lease expiry after a lost heartbeat (in seconds)
	ProcessingTimeout    string                                   `json:"processing_timeout" yaml:"processing_timeout"`           // Maximum time to process one seed
	Providers            map[string]InformationSeedProviderConfig `json:"providers" yaml:"providers"`                             // Provider settings and credentials
	ProviderAllowList    []string                                 `json:"provider_allow_list" yaml:"provider_allow_list"`         // Providers allowed to run; empty disables provider execution
	PluginLimits         InformationSeedPluginLimitsConfig        `json:"plugin_limits" yaml:"plugin_limits"`                     // Plugin timeout and output-size limits
	Retention            InformationSeedRetentionConfig           `json:"retention" yaml:"retention"`                             // Opt-in terminal seed retention; disabled by default
}

/////////////////////////////////////////////////
////    ------- Prometheus Config --------   ////

// PrometheusConfig represents the Prometheus configuration
type PrometheusConfig struct {
	Enabled bool   `json:"enabled" yaml:"enabled"` // Whether to enable Prometheus or not
	Host    string `json:"host" yaml:"host"`       // Hostname of the Prometheus server
	Port    int    `json:"port" yaml:"port"`       // Port number of the Prometheus server
}

/////////////////////////////////////////////////
//// ----- Attributes Indexing Config ------ ////

// AttributeIndexingConfig represents the top-level configuration
// for attributes indexing across all artifact types.
type AttributeIndexingConfig struct {
	WebObject []AttributeDefinition `json:"webobject" yaml:"webobject"`
	NetInfo   []AttributeDefinition `json:"netinfo" yaml:"netinfo"`
	HTTPInfo  []AttributeDefinition `json:"httpinfo" yaml:"httpinfo"`
}

// AttributeDefinition represents a single attribute extraction rule.
type AttributeDefinition struct {
	Key         string   `json:"key" yaml:"key"`                 // Attribute key (e.g., "domain", "email")
	Path        string   `json:"path" yaml:"path"`               // JSON path (e.g., "details.scraped_data.url")
	IndexType   string   `json:"index_type" yaml:"index_type"`   // string, integer, boolean, float, date, array
	Normalizers []string `json:"normalizers" yaml:"normalizers"` // lowercase, trim, normalize_url, etc.
	Index       bool     `json:"index" yaml:"index"`             // Whether to index this attribute
	RunAlso     []string `json:"run_also" yaml:"run_also"`       // List of other attribute keys to run if this one is found
}

// supportedAttributeIndexTypes mirrors the index_type enum in the configuration
// schema. The runtime persists the value as the attribute_type column, so these
// are the types accepted at the configuration boundary.
var supportedAttributeIndexTypes = map[string]struct{}{
	"string":  {},
	"integer": {},
	"boolean": {},
	"float":   {},
	"date":    {},
	"array":   {},
}

// supportedAttributeNormalizers mirrors the normalizers implemented by
// pkg/crawler.ApplyNormalizers. Keep the two lists and the configuration schema
// normalizers enum in sync so configuration validation never rejects a
// normalizer the runtime supports.
var supportedAttributeNormalizers = map[string]struct{}{
	"":                   {},
	"lowercase":          {},
	"uppercase":          {},
	"trim":               {},
	"collapse_spaces":    {},
	"remove_punctuation": {},
	"normalize_url":      {},
	"normalize_email":    {},
	"fix_utf8":           {},
	"normalize_unicode":  {},
	"sanitize_string":    {},
	"unix_to_datetime":   {},
}

// IsCommandPath checks if the Path field is a command (e.g., "cmd(some_command)")
func (a *AttributeDefinition) IsCommandPath() bool {
	tmp := strings.ToLower(strings.TrimSpace(a.Path))
	return strings.HasPrefix(tmp, "cmd(") && strings.HasSuffix(tmp, ")")
}

// ParseCommand extracts the command from the Path field if it is a command path, otherwise returns an empty string.
func (a *AttributeDefinition) ParseCommand() string {
	if !a.IsCommandPath() {
		return ""
	}
	tmp := strings.TrimSpace(a.Path)
	tmp = strings.TrimPrefix(tmp, "cmd(")
	tmp = strings.TrimPrefix(tmp, "CMD(")
	tmp = strings.TrimSuffix(tmp, ")")
	return strings.TrimSpace(tmp)
}

// IsValid checks if the attribute definition is valid (e.g., has a key, path,
// supported index type, and supported normalizer names).
func (a *AttributeDefinition) IsValid() bool {
	return a.validationError() == nil
}

func (a *AttributeDefinition) normalize() {
	a.IndexType = strings.ToLower(strings.TrimSpace(a.IndexType))
	if len(a.Normalizers) == 0 {
		return
	}
	normalizers := make([]string, 0, len(a.Normalizers))
	for _, normalizer := range a.Normalizers {
		normalizers = append(normalizers, strings.ToLower(strings.TrimSpace(normalizer)))
	}
	a.Normalizers = normalizers
}

func (a *AttributeDefinition) validationError() error {
	if strings.TrimSpace(a.Key) == "" {
		return fmt.Errorf("key is required")
	}
	if strings.TrimSpace(a.Path) == "" {
		return fmt.Errorf("path is required")
	}
	indexType := strings.ToLower(strings.TrimSpace(a.IndexType))
	if _, ok := supportedAttributeIndexTypes[indexType]; !ok {
		return fmt.Errorf("unsupported index_type %q", a.IndexType)
	}
	for _, normalizer := range a.Normalizers {
		name := strings.ToLower(strings.TrimSpace(normalizer))
		if _, ok := supportedAttributeNormalizers[name]; !ok {
			return fmt.Errorf("unsupported normalizer %q", normalizer)
		}
	}
	return nil
}

// IsEmpty checks if the AttributeIndexingConfig has no attribute definitions.
func (c *AttributeIndexingConfig) IsEmpty() bool {
	return len(c.WebObject) == 0 && len(c.NetInfo) == 0 && len(c.HTTPInfo) == 0
}

// GetEnabled returns the list of enabled attributes for a given object type (webobject, netinfo, httpinfo)
func (c *AttributeIndexingConfig) GetEnabled(objectType string) []AttributeDefinition {
	var attrs []AttributeDefinition

	switch strings.ToLower(objectType) {
	case "webobject":
		attrs = c.WebObject
	case "netinfo":
		attrs = c.NetInfo
	case "httpinfo":
		attrs = c.HTTPInfo
	default:
		return nil
	}

	var result []AttributeDefinition
	for _, a := range attrs {
		if a.Index {
			result = append(result, a)
		}
	}

	return result
}

// Validate checks the validity of all attribute definitions in the configuration and returns a list of errors if any are found.
func (c *AttributeIndexingConfig) Validate() []error {
	var errs []error

	check := func(list []AttributeDefinition, group string) {
		for index := range list {
			attribute := &list[index]
			attribute.normalize()
			if err := attribute.validationError(); err != nil {
				key := strings.TrimSpace(attribute.Key)
				if key == "" {
					key = "<unnamed>"
				}
				errs = append(errs, fmt.Errorf("attributes_indexing.%s[%d] (%s): %w", group, index, key, err))
			}
		}
	}

	check(c.WebObject, "webobject")
	check(c.NetInfo, "netinfo")
	check(c.HTTPInfo, "httpinfo")

	return errs
}

//////////////////////////////////////////////////
////   ----------- Main Config ------------   ////

// Config represents the structure of the configuration file
type Config struct {
	// Remote configuration
	Remote Remote `json:"remote" yaml:"remote"`

	// Database configuration
	Database Database `json:"database" yaml:"database"`

	// Crawler configuration
	Crawler Crawler `json:"crawler" yaml:"crawler"`

	// Email crawling runtime configuration
	Email EmailConfig `json:"email" yaml:"email"`

	// Information seed discovery configuration
	InformationSeed InformationSeedConfig `json:"information_seed" yaml:"information_seed"`

	// Attributes indexing configuration
	AttributesIndexing AttributeIndexingConfig `json:"attributes_indexing" yaml:"attributes_indexing"` // Configuration for attributes indexing

	// Time-series metric extraction and retention configuration
	TimeSeries TimeSeriesConfig `json:"timeseries" yaml:"timeseries"`

	// API configuration
	API API `json:"api" yaml:"api"`

	// VDIConfig configuration
	Selenium []Selenium `json:"vdi" yaml:"vdi"`

	// Prometheus configuration
	Prometheus PrometheusConfig `json:"prometheus" yaml:"prometheus"`

	// Events configuration
	Events EventsConfig `json:"events" yaml:"events"`

	// Image storage API configuration (to store images on a separate server)
	ImageStorageAPI FileStorageAPI `json:"image_storage" yaml:"image_storage"`

	// File storage API configuration (to store files on a separate server)
	FileStorageAPI FileStorageAPI `json:"file_storage" yaml:"file_storage"`

	// HTTP Headers Info configuration
	HTTPHeaders HTTPConfig `json:"http_headers" yaml:"http_headers"`

	// NetworkInfo configuration
	NetworkInfo NetworkInfo `json:"network_info" yaml:"network_info"`

	// Rules configuration
	RulesetsSchemaPath string          `json:"rulesets_schema_path" yaml:"rulesets_schema_path"` // Path to the JSON schema file for rulesets
	Rulesets           []RulesetConfig `json:"rulesets" yaml:"rulesets"`

	// MCP operator-controlled server inventory
	MCP MCPConfig `json:"mcp" yaml:"mcp"`

	// Agents configuration
	Agents []AgentsConfig `json:"agents" yaml:"agents"`
	// Agent runtime rollout flags (compatibility guards for identity-enabled execution).
	Agent AgentRuntimeConfig `json:"agent" yaml:"agent"`

	Plugins PluginsConfig `json:"plugins" yaml:"plugins"` // Plugins configuration

	ExternalDetection ExternalDetectionConfig `json:"external_detection" yaml:"external_detection"`

	OS         string // Operating system name
	DebugLevel int    `json:"debug_level" yaml:"debug_level"` // Debug level for logging
}

// AgentRuntimeConfig stores rollout guards for agentic enforcement behavior.
// All flags default to false to preserve legacy behavior during migration.
type AgentRuntimeConfig struct {
	IdentityEnforcement bool `json:"identity_enforcement" yaml:"identity_enforcement"`
	ContractEnforcement bool `json:"contract_enforcement" yaml:"contract_enforcement"`
	MemoryRuntime       bool `json:"memory_runtime" yaml:"memory_runtime"`
}

// PluginsConfig represents the configuration for plugins
type PluginsConfig struct {
	PluginsTimeout int            `json:"plugins_timeout" yaml:"plugins_timeout"` // Timeout for plugin execution (in seconds)
	Plugins        []PluginConfig `json:"locations" yaml:"locations"`
}

// ExternalDetectionConfig represents the configuration for external detection providers
type ExternalDetectionConfig struct {
	Timeout            int                     `json:"timeout" yaml:"timeout"`           // Timeout for external detection (in seconds)
	MaxRequests        int                     `json:"max_requests" yaml:"max_requests"` // Maximum number of requests
	MaxRetries         int                     `json:"max_retries" yaml:"max_retries"`   // Maximum number of retries
	Delay              string                  `json:"delay" yaml:"delay"`               // Delay between requests (in seconds)
	AbuseIPDB          ExtDetectProviderConfig `json:"abuse_ipdb" yaml:"abuse_ipdb"`
	AlienVault         ExtDetectProviderConfig `json:"alien_vault" yaml:"alien_vault"`
	Censys             ExtDetectProviderConfig `json:"censys" yaml:"censys"`
	CiscoUmbrella      ExtDetectProviderConfig `json:"cisco_umbrella" yaml:"cisco_umbrella"`
	Cuckoo             ExtDetectProviderConfig `json:"cuckoo" yaml:"cuckoo"`
	GreyNoise          ExtDetectProviderConfig `json:"grey_noise" yaml:"grey_noise"`
	GoogleSafeBrowsing ExtDetectProviderConfig `json:"google_safe_browsing" yaml:"google_safe_browsing"`
	HybridAnalysis     ExtDetectProviderConfig `json:"hybrid_analysis" yaml:"hybrid_analysis"`
	IPQualityScore     ExtDetectProviderConfig `json:"ip_quality_score" yaml:"ip_quality_score"`
	IPVoid             ExtDetectProviderConfig `json:"ipvoid" yaml:"ipvoid"`
	OpenPhish          ExtDetectProviderConfig `json:"open_phish" yaml:"open_phish"`
	PhishTank          ExtDetectProviderConfig `json:"phish_tank" yaml:"phish_tank"`
	Shodan             ExtDetectProviderConfig `json:"shodan" yaml:"shodan"`
	VirusTotal         ExtDetectProviderConfig `json:"virus_total" yaml:"virus_total"`
	URLHaus            ExtDetectProviderConfig `json:"url_haus" yaml:"url_haus"`
}

// ExtDetectProviderConfig represents the configuration for an external detection provider
type ExtDetectProviderConfig struct {
	Provider    string `json:"provider" yaml:"provider" validate:"required"`
	Host        string `json:"host" yaml:"host"`
	APIKeyLabel string `json:"api_key_label" yaml:"api_key_label"`
	APIKey      string `json:"api_key" yaml:"api_key"`
	APIID       string `json:"api_id" yaml:"api_id"`
	APISecret   string `json:"api_secret" yaml:"api_secret"`
	APIToken    string `json:"api_token" yaml:"api_token"`
}

/////////////////////////////////////////////////
//// ----------- Source Config ------------ ////

// SourceConfig represents the source configuration
type SourceConfig struct {
	Version       string    `json:"version" yaml:"version" validate:"required,version_format"`               // Version of the source configuration
	FormatVersion string    `json:"format_version" yaml:"format_version" validate:"required,version_format"` // Regex for version format validation
	Author        string    `json:"author,omitempty" yaml:"author,omitempty"`
	CreatedAt     time.Time `json:"created_at,omitempty" yaml:"created_at,omitempty" validate:"datetime_format"` // Date-time formatted as string
	Description   string    `json:"description,omitempty" yaml:"description,omitempty"`
	SourceName    string    `json:"source_name" yaml:"source_name" validate:"required"`
	// ProxyURL is the historical root-level source proxy_url spelling. It is
	// retained for already-stored and plugin-generated documents and keeps its
	// lower precedence than crawling_config.proxy. New configurations must use
	// crawling_config.proxy.
	ProxyURL       string                 `json:"proxy_url,omitempty" yaml:"proxy_url,omitempty"`
	CrawlingConfig CrawlingConfig         `json:"crawling_config" yaml:"crawling_config" validate:"required"`
	ExecutionPlan  []ExecutionPlanItem    `json:"execution_plan,omitempty" yaml:"execution_plan,omitempty"`
	RuleParameters RuleParameters         `json:"rule_parameters,omitempty" yaml:"rule_parameters,omitempty"`
	Custom         map[string]interface{} `json:"custom,omitempty" yaml:"custom,omitempty"` // Flexible custom configuration
	Email          *EmailSourceConfig     `json:"email,omitempty" yaml:"email,omitempty"`
	MetaData       map[string]interface{} `json:"meta_data,omitempty" yaml:"meta_data,omitempty"`
}

// SourceTypeEmail identifies an email source while preserving the string-based source type API.
const SourceTypeEmail = "email"

// CrawlingConfig represents the crawling configuration for a source
type CrawlingConfig struct {
	// Site can be a URL (starting with http://, https://, ftp://, ftps://, null://) or a local file path (starting with maildir:/// or mbox:///)
	Site              string   `json:"site" yaml:"site" validate:"required,url|startswith=http://|startswith=https://|startswith=ftp://|startswith=ftps://|startswith=null://|startswith=maildir:///|startswith=mbox:///"`
	URLReferrer       string   `json:"url_referrer,omitempty" yaml:"url_referrer,omitempty"`               // URL referrer for the source
	AlternativeLinks  []string `json:"alternative_links,omitempty" yaml:"alternative_links,omitempty"`     // URLs to use if no links are found
	RetriesOnRedirect int      `json:"retries_on_redirect,omitempty" yaml:"retries_on_redirect,omitempty"` // Number of retries on redirect
	UnwantedURLs      []string `json:"unwanted_urls,omitempty" yaml:"unwanted_urls,omitempty"`             // Unwanted URLs patterns that trigger a redirect detection
	SourceType        string   `json:"source_type" yaml:"source_type"`                                     // Type of the source (website, api, file, db, email)
	// Incognito overrides the private-browsing default for this source only.
	// nil preserves the historical behaviour (private for Chrome/Chromium).
	// It is ignored by browsers that have no equivalent private mode flag.
	// A JSON null is rejected: only an omitted key means "inherit".
	Incognito *bool `json:"incognito,omitempty" yaml:"incognito,omitempty"`
	// FollowRedirects overrides http_headers.follow_redirects for this source
	// only. nil inherits the global value. A JSON null is rejected: only an
	// omitted key means "inherit".
	FollowRedirects *bool `json:"follow_redirects,omitempty" yaml:"follow_redirects,omitempty"`
	// EnforceFinalURLScope is an opt-in, source-only acceptance check. When
	// true, the final document URL after browser navigation, redirects,
	// alternative links and click/right-click must still satisfy the source's
	// restricted level, url_patterns and unwanted_urls before the page is
	// collected or indexed. The default false preserves the historical
	// redirect acceptance behaviour. A JSON null is rejected: only an omitted
	// key means "disabled".
	EnforceFinalURLScope *bool `json:"enforce_final_url_scope,omitempty" yaml:"enforce_final_url_scope,omitempty"`
	// CheckForRobots overrides crawler.check_for_robots for this source only.
	// nil inherits the global value (disabled by default). It is only
	// meaningful for HTTP(S) browser-backed sources; other source families
	// keep their existing behaviour. A JSON null is rejected: only an omitted
	// key means "inherit".
	CheckForRobots *bool `json:"check_for_robots,omitempty" yaml:"check_for_robots,omitempty"`
	// AcceptInsecureCerts opts this source into the standard WebDriver
	// acceptInsecureCerts capability for its browser session. It defaults to
	// false; omitted and explicit false both keep certificate enforcement on.
	// The capability is session-wide, so enabling it accepts untrusted TLS
	// certificates for every destination visited by that source's browser
	// session, not only for one hostname. A JSON null or any non-boolean value
	// is rejected.
	AcceptInsecureCerts *bool `json:"accept_insecure_certs,omitempty" yaml:"accept_insecure_certs,omitempty"`
	// Proxy selects the downstream browser proxy for this source. Non-empty
	// values are validated before browser launch and must be an absolute
	// http, https or socks5 listener URL with a host and port and no
	// credentials, or the exact lowercase sentinel no_proxy for an explicit
	// direct connection. A blank value inherits the next layer.
	Proxy string `json:"proxy,omitempty" yaml:"proxy,omitempty"`
	// ProxyURL is the deprecated nested compatibility alias for Proxy. It is
	// accepted on decoding, validated with the same rules and normalized into
	// Proxy; serialization emits only the canonical Proxy field.
	ProxyURL string `json:"proxy_url,omitempty" yaml:"proxy_url,omitempty"`
	// StickySession is an explicit source override of the effective VDI
	// decision. true requires sticky rotation using the effective selected
	// profile and fails closed if the profile is missing/incomplete or an
	// explicit source proxy contradicts it. false disables inherited sticky
	// mode; selecting a known sticky listener with false is a configuration
	// error. nil inherits the effective global or approved custom decision.
	// It is only meaningful for browser-backed sources; email and network-only
	// sources are rejected when it is true. A JSON null is rejected.
	StickySession *bool `json:"sticky_session,omitempty" yaml:"sticky_session,omitempty"`
	// LoadValidation is the source-scoped page-load validation policy. It is
	// intentionally typed here rather than left in the crawler's private
	// structs: the API, CLI and stored source document all share this contract,
	// and leaving it untyped silently dropped the field during API round trips.
	LoadValidation *LoadValidationConfig `json:"load_validation,omitempty" yaml:"load_validation,omitempty"`
}

// LoadValidationConfig is the source-scoped page-load validation document.
// Its shape mirrors the source configuration schema.
type LoadValidationConfig struct {
	Groups []LoadValidationGroup `json:"groups" yaml:"groups"`
}

// LoadValidationGroup selects the documents one validation policy applies to.
type LoadValidationGroup struct {
	URLPattern  string           `json:"url_pattern" yaml:"url_pattern"`
	Scope       string           `json:"scope,omitempty" yaml:"scope,omitempty"`
	Validations []LoadValidation `json:"validations" yaml:"validations"`
	// AnyValidationSatisfies controls OR/AND across validations. nil and true
	// preserve the historical OR behaviour; false requires every validation to
	// pass.
	AnyValidationSatisfies *bool  `json:"any_validation_satisfies,omitempty" yaml:"any_validation_satisfies,omitempty"`
	OnFail                 string `json:"on_fail,omitempty" yaml:"on_fail,omitempty"`
	MaxRetries             int    `json:"max_retries,omitempty" yaml:"max_retries,omitempty"`
}

// LoadValidation is one set of DOM checks within a group.
type LoadValidation struct {
	DOMChecks         []LoadValidationDOMCheck `json:"dom_checks" yaml:"dom_checks"`
	AllChecksMustPass bool                     `json:"all_checks_must_pass,omitempty" yaml:"all_checks_must_pass,omitempty"`
	OnFail            string                   `json:"on_fail,omitempty" yaml:"on_fail,omitempty"`
	MaxRetries        int                      `json:"max_retries,omitempty" yaml:"max_retries,omitempty"`
}

// LoadValidationDOMCheck selects elements and optionally applies conditions.
type LoadValidationDOMCheck struct {
	Selector   string                       `json:"selector" yaml:"selector"`
	Timeout    string                       `json:"timeout,omitempty" yaml:"timeout,omitempty"`
	Conditions []LoadValidationDOMCondition `json:"conditions,omitempty" yaml:"conditions,omitempty"`
}

// LoadValidationDOMCondition is one ANY-of condition over the selected nodes.
type LoadValidationDOMCondition struct {
	Type      string `json:"type" yaml:"type"`
	Attribute string `json:"attribute,omitempty" yaml:"attribute,omitempty"`
	Pattern   string `json:"pattern,omitempty" yaml:"pattern,omitempty"`
	MinCount  *int   `json:"min_count,omitempty" yaml:"min_count,omitempty"`
	MaxCount  *int   `json:"max_count,omitempty" yaml:"max_count,omitempty"`
}

// UnmarshalJSON decodes a crawling configuration and enforces the documented
// contract for the optional source-scoped booleans.
//
// The authoritative schema declares all five as `type: boolean` with
// `additionalProperties: false`. `encoding/json` would happily decode an
// explicit `null` into a nil pointer, silently turning "null" into "inherit".
// The release contract is stricter and identical on every path (API request,
// stored document reload, tests): the key may be omitted, or it may be `true` or
// `false`. An explicit `null`, a string, a number, an array or an object is a
// malformed document and is rejected, so a bad value can never silently change
// the browser mode, the redirect policy, the final-URL scope opt-in, the robots
// opt-in or the sticky-session opt-in.
func (c *CrawlingConfig) UnmarshalJSON(data []byte) error {
	type plain CrawlingConfig
	aux := struct {
		*plain
		Incognito            json.RawMessage `json:"incognito"`
		FollowRedirects      json.RawMessage `json:"follow_redirects"`
		EnforceFinalURLScope json.RawMessage `json:"enforce_final_url_scope"`
		CheckForRobots       json.RawMessage `json:"check_for_robots"`
		AcceptInsecureCerts  json.RawMessage `json:"accept_insecure_certs"`
		StickySession        json.RawMessage `json:"sticky_session"`
		LoadValidation       json.RawMessage `json:"load_validation"`
		Proxy                json.RawMessage `json:"proxy"`
		ProxyURL             json.RawMessage `json:"proxy_url"`
	}{plain: (*plain)(c)}

	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}

	incognito, err := parseOptionalStrictBool(aux.Incognito, "crawling_config.incognito")
	if err != nil {
		return err
	}
	followRedirects, err := parseOptionalStrictBool(aux.FollowRedirects, "crawling_config.follow_redirects")
	if err != nil {
		return err
	}
	enforceFinalURLScope, err := parseOptionalStrictBool(aux.EnforceFinalURLScope, "crawling_config.enforce_final_url_scope")
	if err != nil {
		return err
	}
	checkForRobots, err := parseOptionalStrictBool(aux.CheckForRobots, "crawling_config.check_for_robots")
	if err != nil {
		return err
	}
	acceptInsecureCerts, err := parseOptionalStrictBool(aux.AcceptInsecureCerts, "crawling_config.accept_insecure_certs")
	if err != nil {
		return err
	}
	stickySession, err := parseOptionalStrictBool(aux.StickySession, "crawling_config.sticky_session")
	if err != nil {
		return err
	}
	var loadValidation *LoadValidationConfig
	if len(aux.LoadValidation) > 0 {
		if strings.TrimSpace(string(aux.LoadValidation)) == "null" {
			return fmt.Errorf("crawling_config.load_validation must be an object; null is not accepted (omit the key to disable validation)")
		}
		var decoded LoadValidationConfig
		if err := json.Unmarshal(aux.LoadValidation, &decoded); err != nil {
			return fmt.Errorf("crawling_config.load_validation: %w", err)
		}
		loadValidation = &decoded
	}
	proxy, err := parseOptionalStrictString(aux.Proxy, "crawling_config.proxy")
	if err != nil {
		return err
	}
	proxyAlias, err := parseOptionalStrictString(aux.ProxyURL, "crawling_config.proxy_url")
	if err != nil {
		return err
	}
	proxyValue, err := canonicalSourceProxyAlias(proxy, proxyAlias)
	if err != nil {
		return err
	}
	// The embedded alias never receives these keys: the outer fields have the
	// same JSON names at a shallower depth and therefore win the decoder's
	// conflict resolution.
	c.Proxy = proxyValue
	c.ProxyURL = ""
	c.Incognito = incognito
	c.FollowRedirects = followRedirects
	c.EnforceFinalURLScope = enforceFinalURLScope
	c.CheckForRobots = checkForRobots
	c.AcceptInsecureCerts = acceptInsecureCerts
	c.StickySession = stickySession
	c.LoadValidation = loadValidation
	return nil
}

// MarshalJSON serializes the canonical crawling_config.proxy spelling and
// never duplicates the deprecated proxy_url alias in persisted documents.
func (c CrawlingConfig) MarshalJSON() ([]byte, error) {
	type plain CrawlingConfig
	normalized := c
	proxy, err := canonicalSourceProxyAlias(c.Proxy, c.ProxyURL)
	if err != nil {
		return nil, err
	}
	normalized.Proxy = proxy
	normalized.ProxyURL = ""
	return json.Marshal(plain(normalized))
}

// UnmarshalYAML accepts both the canonical proxy field and the deprecated
// proxy_url alias and normalizes them with the same rules as JSON decoding.
// The signature matches the compatibility unmarshaler accepted by yaml.v2 and
// yaml.v3.
func (c *CrawlingConfig) UnmarshalYAML(unmarshal func(interface{}) error) error {
	type plain CrawlingConfig
	var decoded plain
	if err := unmarshal(&decoded); err != nil {
		return err
	}
	// Inspect the raw mapping as well so an explicit YAML null or non-string
	// value is rejected instead of being coerced by the YAML decoder.
	var raw map[string]interface{}
	if err := unmarshal(&raw); err == nil {
		for _, field := range []struct {
			key   string
			value *string
		}{
			{"proxy", &decoded.Proxy},
			{"proxy_url", &decoded.ProxyURL},
		} {
			rawValue, present := raw[field.key]
			if !present {
				continue
			}
			if rawValue == nil {
				return fmt.Errorf("crawling_config.%s must be a string; null is not accepted", field.key)
			}
			if _, ok := rawValue.(string); !ok {
				return fmt.Errorf("crawling_config.%s must be a string", field.key)
			}
		}
		if rawValue, present := raw["accept_insecure_certs"]; present {
			value, ok := rawValue.(bool)
			if !ok {
				return fmt.Errorf("crawling_config.accept_insecure_certs must be a boolean; null and non-boolean values are not accepted")
			}
			decoded.AcceptInsecureCerts = &value
		}
	}
	proxy, err := canonicalSourceProxyAlias(decoded.Proxy, decoded.ProxyURL)
	if err != nil {
		return err
	}
	decoded.Proxy = proxy
	decoded.ProxyURL = ""
	*c = CrawlingConfig(decoded)
	return nil
}

// MarshalYAML serializes only the canonical nested proxy spelling.
func (c CrawlingConfig) MarshalYAML() (interface{}, error) {
	type plain CrawlingConfig
	normalized := c
	proxy, err := canonicalSourceProxyAlias(c.Proxy, c.ProxyURL)
	if err != nil {
		return nil, err
	}
	normalized.Proxy = proxy
	normalized.ProxyURL = ""
	return plain(normalized), nil
}

// parseOptionalStrictString decodes one optional strict string. An absent
// value yields ""; explicit JSON null and any non-string scalar or compound
// value is an error.
func parseOptionalStrictString(raw json.RawMessage, field string) (string, error) {
	if len(raw) == 0 {
		return "", nil
	}
	if strings.TrimSpace(string(raw)) == "null" {
		return "", fmt.Errorf("%s must be a string; null is not accepted", field)
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", fmt.Errorf("%s must be a string", field)
	}
	return value, nil
}

// parseOptionalStrictBool decodes one optional strict boolean. An absent value
// (empty raw message) yields nil; `null` and any non-boolean scalar or compound
// value is an error.
func parseOptionalStrictBool(raw json.RawMessage, field string) (*bool, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	value := strings.TrimSpace(string(raw))
	switch value {
	case "true":
		result := true
		return &result, nil
	case "false":
		result := false
		return &result, nil
	case "null":
		return nil, fmt.Errorf("%s must be a JSON boolean; null is not accepted (omit the key to inherit the default)", field)
	default:
		return nil, fmt.Errorf("%s must be a JSON boolean, got %.64s", field, value)
	}
}

// IsEmpty returns true if the CrawlingConfig is empty
func (c CrawlingConfig) IsEmpty() bool {
	return c.Site == "" && c.URLReferrer == "" && len(c.AlternativeLinks) == 0 &&
		c.RetriesOnRedirect == 0 && len(c.UnwantedURLs) == 0 && c.SourceType == "" &&
		c.Proxy == "" && c.ProxyURL == "" && c.EnforceFinalURLScope == nil && c.CheckForRobots == nil &&
		c.AcceptInsecureCerts == nil && c.StickySession == nil &&
		c.LoadValidation == nil
}

// RuleParameters contains Source-scoped parameters available to CROWler rules.
type RuleParameters struct {
	Action    map[string]interface{} `json:"action,omitempty" yaml:"action,omitempty"`
	Scraping  map[string]interface{} `json:"scraping,omitempty" yaml:"scraping,omitempty"`
	Detection map[string]interface{} `json:"detection,omitempty" yaml:"detection,omitempty"`
	Crawling  map[string]interface{} `json:"crawling,omitempty" yaml:"crawling,omitempty"`
}

// ExecutionPlanItem represents the execution plan item for a source
type ExecutionPlanItem struct {
	Label                string                 `json:"label" yaml:"label" validate:"required"`
	Conditions           Condition              `json:"conditions" yaml:"conditions" validate:"required"`
	Rulesets             []string               `json:"rulesets,omitempty" yaml:"rulesets,omitempty"`
	RuleGroups           []string               `json:"rule_groups,omitempty" yaml:"rule_groups,omitempty"`
	Rules                []string               `json:"rules,omitempty" yaml:"rules,omitempty"`
	AdditionalConditions map[string]interface{} `json:"additional_conditions,omitempty" yaml:"additional_conditions,omitempty"`
}

// Condition represents the conditions for a source
type Condition struct {
	URLPatterns      []string `json:"url_patterns" yaml:"url_patterns" validate:"required"`
	URLBlockPatterns []string `json:"url_block_patterns,omitempty" yaml:"url_block_patterns,omitempty"`
}

// FileReader is an interface to read files
type FileReader interface {
	ReadFile(filename string) ([]byte, error)
}

// IsEmpty returns true if the Crawler configuration is empty
func (c *Crawler) IsEmpty() bool {
	return c.MaxDepth == 0 && c.MaxLinks == 0 && c.MaxSources == 0 && c.Delay == "" && c.BrowsingMode == "" && c.MaxRetries == 0 && c.MaxRedirects == 0 && c.MaxRequests == 0 && c.ResetCookiesPolicy == "" && !c.NoThirdPartyCookies && c.CrawlingInterval == "" && c.CrawlingIfError == "" && c.CrawlingIfOk == "" && c.ProcessingTimeout == "" && !c.RequestImages && !c.RequestCSS && !c.RequestScripts && !c.RequestPlugins && !c.RequestFrames && !c.CollectHTML && !c.CollectImages && !c.CollectFiles && !c.CollectContent && !c.CollectKeywords && !c.CollectMetaTags && !c.CollectPerfMetrics && !c.CollectPageEvents && !c.CollectXHR && c.ReportInterval == 0 && !c.CheckForRobots && !c.CreateEventWhenDone && c.Control.IsEmpty()
}

// IsEmpty returns true if the ControlConfig is empty
func (c *ControlConfig) IsEmpty() bool {
	return c.Host == "" && c.Port == 0 && c.Timeout == 0 && c.SSLMode == "" && c.CertFile == "" && c.KeyFile == "" && c.RateLimit == "" && c.ReadHeaderTimeout == 0 && c.ReadTimeout == 0 && c.WriteTimeout == 0
}

// IsEmpty returns true if the SysMng is empty
func (s *SysMngConfig) IsEmpty() bool {
	return s.Port == 0 && s.Timeout == 0 && s.SSLMode == "" && s.CertFile == "" && s.KeyFile == "" && s.RateLimit == "" && s.ReadHeaderTimeout == 0 && s.ReadTimeout == 0 && s.WriteTimeout == 0
}

// IsEmpty returns true is the Selenium configuration is empty
func (s *Selenium) IsEmpty() bool {
	return s.Name == "" && s.Location == "" && s.Path == "" && s.DriverPath == "" && s.Type == "" && s.ServiceType == "" && s.Port == 0 && s.Host == "" && !s.Headless && !s.UseService && s.SSLMode == "" && s.ProxyURL == "" && s.DownloadDir == "" && s.Language == "" && s.SysMng.IsEmpty() && s.StickySession.IsEmpty() && len(s.ApprovedStickyProfiles) == 0
}
