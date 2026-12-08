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

// Package detection implements the detection library for the Crowler.
package detection

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	neturl "net/url"
	"strings"
	"sync"
	"time"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
)

const (
	errDecJSON        = "Error decoding JSON response: %v"
	contentType       = "application/json"
	contentTypeHeader = "Content-Type"
	bearerPrefix      = "Bearer "
)

// --------------- Generic Methods ---------------

type trdPRequest struct {
	Provider    string
	Method      string
	URL         string
	APIKeyLabel string
	APIKey      string
	APIID       string
	APISecret   string
	APIToken    string
	Body        map[string]interface{}
	UserAgent   string
}

func trdPRequestInfo(reqInfo *trdPRequest) (map[string]interface{}, error) {
	if reqInfo.Method == "" {
		reqInfo.Method = "GET"
	}
	if reqInfo.URL == "" {
		cmn.DebugMsg(cmn.DbgLvlError, "Error scanning with %s: URL is required", reqInfo.Provider)
		return nil, nil
	}

	// Prepare client and request
	client := &http.Client{}

	// A nil io.Reader for requests without a body: a typed nil *bytes.Buffer made http.NewRequest panic on every GET
	var reqReader io.Reader
	if reqInfo.Method == "POST" {
		reqBody, err := json.Marshal(reqInfo.Body)
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "Error encoding the request body for %s: %v", reqInfo.Provider, err)
			return nil, err
		}
		reqReader = bytes.NewReader(reqBody)
	}
	req, err := http.NewRequest(reqInfo.Method, reqInfo.URL, reqReader)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Error creating the request for %s: %v", reqInfo.Provider, err)
		return nil, err
	}

	if reqInfo.APIID != "" {
		req.SetBasicAuth(reqInfo.APIID, reqInfo.APISecret)
	}
	if reqInfo.APIToken != "" {
		req.Header.Set("Authorization", bearerPrefix+reqInfo.APIToken)
	}
	if reqInfo.APIKey != "" {
		req.Header.Set(reqInfo.APIKeyLabel, reqInfo.APIKey)
	}
	if reqInfo.UserAgent != "" {
		req.Header.Set("User-Agent", reqInfo.UserAgent)
	}
	req.Header.Set(contentTypeHeader, contentType)

	resp, err := client.Do(req)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Error scanning with %s: %v", reqInfo.Provider, err)
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // Don't lint for error not checked, this is a defer statement

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Error reading response body for %s: %v", reqInfo.Provider, err)
		return nil, err
	}

	var result map[string]interface{}
	err = json.Unmarshal(body, &result)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, errDecJSON, err)
		return nil, err
	}

	return result, nil
}

func requestInfo(reqInfo *trdPRequest) map[string]interface{} {
	result, err := trdPRequestInfo(reqInfo)
	if err != nil {
		return nil
	}
	return result
}

// ----------------- IP Scanners -----------------

// ScanWithAbuseIPDB scans an IP address with AbuseIPDB.
func ScanWithAbuseIPDB(apiKey, ip string) map[string]interface{} {
	reqInfo := &trdPRequest{
		Provider:    "AbuseIPDB",
		Method:      "GET",
		URL:         "https://api.abuseipdb.com/api/v2/check?ipAddress=" + ip,
		APIKeyLabel: "Key",
		APIKey:      apiKey,
	}
	return requestInfo(reqInfo)
}

// ScanWithIPVoid scans an IP address with IPVoid.
func ScanWithIPVoid(apiKey, ip string) map[string]interface{} {
	reqInfo := &trdPRequest{
		Provider:    "IPVoid",
		Method:      "GET",
		URL:         "https://www.ipvoid.com/api/ip/" + ip + "/",
		APIKeyLabel: "Key",
		APIKey:      apiKey,
	}
	return requestInfo(reqInfo)
}

// ScanWithCensys scans an IP address with Censys.
func ScanWithCensys(apiID, apiSecret, ip string) map[string]interface{} {
	reqInfo := &trdPRequest{
		Provider:  "Censys",
		Method:    "GET",
		URL:       "https://censys.io/ipv4/" + ip,
		APIID:     apiID,
		APISecret: apiSecret,
	}
	return requestInfo(reqInfo)
}

// ----------------- URL Scanners -----------------

// ScanWithSSLLabs scans a URL with SSL Labs.
func ScanWithSSLLabs(url string) map[string]interface{} {
	reqInfo := &trdPRequest{
		Provider: "SSLLabs",
		Method:   "GET",
		URL:      "https://api.ssllabs.com/api/v3/analyze?host=" + url,
	}
	return requestInfo(reqInfo)
}

// ScanWithURLHaus scans a URL with URLHaus.
func ScanWithURLHaus(apiKey, url string) map[string]interface{} {
	reqBody := map[string]interface{}{"url": url}
	reqInfo := &trdPRequest{
		Provider:    "URLHaus",
		Method:      "POST",
		APIKeyLabel: "Auth-Key",
		APIKey:      apiKey,
		URL:         "https://urlhaus-api.abuse.ch/v1/url/",
		Body:        reqBody,
	}
	return requestInfo(reqInfo)
}

// netAPICompromisedCheckURL is the NetAPI compromised-check endpoint (a variable so tests can point it elsewhere).
var netAPICompromisedCheckURL = "https://netapi.com/api-json/?method=compromised-check&value="

const (
	// netAPICacheTTL is how long an answer for a host is reused: a crawl asks for the same host on every page,
	// and the lists change hourly. Without a token the method allows 30 requests a minute.
	netAPICacheTTL = time.Hour
	// netAPICacheMaxEntries bounds the cache, it is emptied when it grows past this size
	netAPICacheMaxEntries = 10000
)

type netAPICacheEntry struct {
	result  map[string]interface{}
	expires time.Time
}

var (
	netAPICacheMu sync.Mutex
	netAPICache   = make(map[string]netAPICacheEntry)
)

// ScanWithNetAPI checks the host of a URL (or an IP address) against the NetAPI
// compromised domain and IP lists. No API key is needed. Answers are cached per host
// for netAPICacheTTL, and error answers (such as a rate limit) are not returned.
func ScanWithNetAPI(url string) map[string]interface{} {
	host := cmn.URLToHost(url)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.Trim(host, "[]"))
	if host == "" {
		return nil
	}

	now := time.Now()
	netAPICacheMu.Lock()
	if entry, ok := netAPICache[host]; ok && now.Before(entry.expires) {
		netAPICacheMu.Unlock()
		return entry.result
	}
	netAPICacheMu.Unlock()

	reqInfo := &trdPRequest{
		Provider: "NetAPI",
		Method:   "GET",
		URL:      netAPICompromisedCheckURL + neturl.QueryEscape(host),
	}
	result := requestInfo(reqInfo)
	if _, ok := result["listed_now"]; !ok {
		// no answer or an error answer ({"error": ...}, e.g. rate_limited): nothing to report, nothing to cache
		if result != nil {
			cmn.DebugMsg(cmn.DbgLvlWarn, "NetAPI did not answer for %s: %v", host, result["error"])
		}
		return nil
	}

	netAPICacheMu.Lock()
	if len(netAPICache) >= netAPICacheMaxEntries {
		netAPICache = make(map[string]netAPICacheEntry)
	}
	netAPICache[host] = netAPICacheEntry{result: result, expires: now.Add(netAPICacheTTL)}
	netAPICacheMu.Unlock()
	return result
}

// ScanWithCuckoo scans a URL with Cuckoo.
func ScanWithCuckoo(cuckooHost, url string) map[string]interface{} {
	reqBody := map[string]interface{}{"url": url}
	reqInfo := &trdPRequest{
		Provider: "Cuckoo",
		Method:   "POST",
		URL:      cuckooHost + "/tasks/create/url",
		Body:     reqBody,
	}
	return requestInfo(reqInfo)
}

// ScanWithVirusTotal scans a URL with VirusTotal.
func ScanWithVirusTotal(apiKey, url string) map[string]interface{} {
	reqBody := map[string]interface{}{"url": url}
	reqInfo := &trdPRequest{
		Provider:    "VirusTotal",
		Method:      "POST",
		URL:         "https://www.virustotal.com/vtapi/v2/url/scan",
		APIKeyLabel: "x-apikey",
		APIKey:      apiKey,
		Body:        reqBody,
	}
	return requestInfo(reqInfo)
}

// ScanWithPhishTank scans a URL with PhishTank.
func ScanWithPhishTank(apiKey, url string) map[string]interface{} {
	reqBody := map[string]interface{}{"url": url, "format": "json", "app_key": apiKey}
	reqInfo := &trdPRequest{
		Provider: "PhishTank",
		Method:   "POST",
		URL:      "https://checkurl.phishtank.com/checkurl/",
		Body:     reqBody,
	}
	return requestInfo(reqInfo)
}

// ScanWithGoogleSafeBrowsing scans a URL with Google Safe Browsing.
func ScanWithGoogleSafeBrowsing(apiKey, url string) map[string]interface{} {
	reqBody := map[string]interface{}{
		"client": map[string]string{
			"clientId":      "yourcompany",
			"clientVersion": "1.5.2",
		},
		"threatInfo": map[string]interface{}{
			"threatTypes":      []string{"MALWARE", "SOCIAL_ENGINEERING"},
			"platformTypes":    []string{"WINDOWS"},
			"threatEntryTypes": []string{"URL"},
			"threatEntries": []map[string]string{
				{"url": url},
			},
		},
	}
	reqInfo := &trdPRequest{
		Provider: "GoogleSafeBrowsing",
		Method:   "POST",
		URL:      "https://safebrowsing.googleapis.com/v4/threatMatches:find?key=" + apiKey,
		Body:     reqBody,
	}
	return requestInfo(reqInfo)
}

// ScanWithOpenPhish scans a URL with OpenPhish.
func ScanWithOpenPhish(apiKey, url string) map[string]interface{} {
	reqBody := map[string]interface{}{"url": url}
	reqInfo := &trdPRequest{
		Provider:    "OpenPhish",
		Method:      "POST",
		URL:         "https://openphish.com/check",
		APIKeyLabel: "Authorization",
		APIKey:      bearerPrefix + apiKey,
		Body:        reqBody,
	}
	return requestInfo(reqInfo)
}

// ScanWithHybridAnalysis scans a URL with Hybrid Analysis.
func ScanWithHybridAnalysis(apiKey, url string) map[string]interface{} {
	reqBody := map[string]interface{}{"url": url}
	reqInfo := &trdPRequest{
		Provider:    "HybridAnalysis",
		Method:      "POST",
		URL:         "https://www.hybrid-analysis.com/api/v2/quick-scan/url",
		APIKeyLabel: "api-key",
		APIKey:      apiKey,
		Body:        reqBody,
		UserAgent:   "Falcon Sandbox",
	}
	return requestInfo(reqInfo)
}

// ScanWithCiscoUmbrella scans a URL with Cisco Umbrella.
func ScanWithCiscoUmbrella(apiKey, url string) map[string]interface{} {
	reqBody := map[string]interface{}{"domain": url}
	reqInfo := &trdPRequest{
		Provider:    "CiscoUmbrella",
		Method:      "POST",
		URL:         "https://investigate.api.umbrella.com/dnsdb/name/a/" + url + ".json",
		APIKeyLabel: "Authorization",
		APIKey:      bearerPrefix + apiKey,
		Body:        reqBody,
	}
	return requestInfo(reqInfo)
}

// ScanWithAlienVault scans a URL with AlienVault.
func ScanWithAlienVault(apiKey, url string) map[string]interface{} {
	reqBody := map[string]interface{}{"url": url}
	reqInfo := &trdPRequest{
		Provider:    "AlienVault",
		Method:      "POST",
		URL:         "https://otx.alienvault.com/api/v1/indicators/url/" + url + "/",
		APIKeyLabel: "X-OTX-API-KEY",
		APIKey:      apiKey,
		Body:        reqBody,
	}
	return requestInfo(reqInfo)
}

// ScanWithShodan scans an IP address with Shodan.
func ScanWithShodan(apiKey, ip string) map[string]interface{} {
	reqInfo := &trdPRequest{
		Provider:    "Shodan",
		Method:      "GET",
		URL:         "https://api.shodan.io/shodan/host/" + ip,
		APIKeyLabel: "Authorization",
		APIKey:      bearerPrefix + apiKey,
	}
	return requestInfo(reqInfo)
}

// ----------------- File Scanners -----------------

// ScanWithVirusTotalFile scans a file with VirusTotal.
func ScanWithVirusTotalFile(apiKey, file string) map[string]interface{} {
	reqBody := map[string]interface{}{"file": file}
	reqInfo := &trdPRequest{
		Provider:    "VirusTotal",
		Method:      "POST",
		URL:         "https://www.virustotal.com/vtapi/v2/file/scan",
		APIKeyLabel: "x-apikey",
		APIKey:      apiKey,
		Body:        reqBody,
	}
	return requestInfo(reqInfo)
}

// ScanWithHybridAnalysisFile scans a file with Hybrid Analysis.
func ScanWithHybridAnalysisFile(apiKey, file string) map[string]interface{} {
	reqBody := map[string]interface{}{"file": file}
	reqInfo := &trdPRequest{
		Provider:    "HybridAnalysis",
		Method:      "POST",
		URL:         "https://www.hybrid-analysis.com/api/v2/quick-scan/file",
		APIKeyLabel: "api-key",
		APIKey:      apiKey,
		Body:        reqBody,
		UserAgent:   "Falcon Sandbox",
	}
	return requestInfo(reqInfo)
}

// ScanWithCuckooFile scans a file with Cuckoo.
func ScanWithCuckooFile(cuckooHost, file string) map[string]interface{} {
	reqBody := map[string]interface{}{"file": file}
	reqInfo := &trdPRequest{
		Provider: "Cuckoo",
		Method:   "POST",
		URL:      cuckooHost + "/tasks/create/file",
		Body:     reqBody,
	}
	return requestInfo(reqInfo)
}
