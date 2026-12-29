package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	infoseeddiag "github.com/pzaino/thecrowler/v2/pkg/infoseed"
	mailconfig "github.com/pzaino/thecrowler/v2/pkg/mail/config"
	plg "github.com/pzaino/thecrowler/v2/pkg/plugin"
	search "github.com/pzaino/thecrowler/v2/pkg/search"
	"github.com/pzaino/thecrowler/v2/pkg/vdi"
)

const sourceConfigRedactionMarker = mailconfig.RedactedValue

var errAPIRequestBodyTooLarge = errors.New("API request body exceeds configured maximum size")

// readAPIRequestBody reads an inbound API-owned request body while enforcing
// the configured application limit. A zero limit deliberately preserves the
// historical unlimited behavior.
func readAPIRequestBody(r *http.Request) ([]byte, error) {
	if r == nil || r.Body == nil {
		return nil, nil
	}
	limit := config.API.MaxRequestBodySize
	if limit <= 0 {
		return io.ReadAll(r.Body)
	}
	if r.ContentLength > limit {
		return nil, errAPIRequestBodyTooLarge
	}

	readLimit := limit
	if limit < math.MaxInt64 {
		readLimit++
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, readLimit))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, errAPIRequestBodyTooLarge
	}
	return body, nil
}

// requireHTTPMethods rejects unsupported methods with 405 and an Allow header.
func requireHTTPMethods(w http.ResponseWriter, r *http.Request, methods ...string) bool {
	if r == nil {
		return false
	}
	for _, method := range methods {
		if strings.EqualFold(r.Method, method) {
			return true
		}
	}
	w.Header().Set("Allow", strings.Join(methods, ", "))
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	return false
}

func apiRequestBodyErrorStatus(err error) int {
	if errors.Is(err, errAPIRequestBodyTooLarge) {
		return http.StatusRequestEntityTooLarge
	}
	return http.StatusBadRequest
}

// marshalRedactedSourceConfig serializes a source configuration after replacing
// secret values and secret-store references in its email envelope. Email
// extensions are recursive because provider-specific settings can nest
// authentication material.
func marshalRedactedSourceConfig(sourceConfig cfg.SourceConfig) ([]byte, error) {
	encoded, err := json.Marshal(sourceConfig)
	if err != nil {
		return nil, err
	}

	var document map[string]any
	if err := json.Unmarshal(encoded, &document); err != nil {
		return nil, err
	}
	if email, ok := document["email"]; ok {
		document["email"] = mailconfig.RedactValue(email)
	}
	return json.Marshal(document)
}

func handleRequestWithDB(w http.ResponseWriter, r *http.Request, successCode int, action func(string, int, *cdb.Handler) (interface{}, error)) {
	if !acquireDBAdmission(w, false) {
		return
	}
	defer dbAdmission.Release()

	query, err := extractQueryOrBody(r)
	defer r.Body.Close() // nolint: errcheck // we don't care about this error code
	if err != nil {
		handleErrorAndRespond(w, err, nil, "Invalid query", apiRequestBodyErrorStatus(err), successCode)
		return
	}

	results, err := action(query, getQTypeFromName(r.Method), &dbHandler)
	status := http.StatusInternalServerError
	if err != nil {
		if code := informationSeedAccessErrorCode(err); code != http.StatusInternalServerError {
			status = code
		} else if code := sourceMutationErrorCode(err); code != http.StatusInternalServerError {
			status = code
		}
	}
	handleErrorAndRespond(w, err, results, "Error performing action: %v", status, successCode)

}

// handleErrorAndRespond encapsulates common error handling and JSON response logic.
func handleErrorAndRespond(w http.ResponseWriter, err error, results interface{}, errMsg string, errCode int, successCode int) {
	var response interface{}

	if successCode == 0 {
		successCode = http.StatusOK
	} else if successCode == 204 {
		successCode = http.StatusOK
	}

	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		if errors.Is(err, errAPIRequestBodyTooLarge) {
			errCode = http.StatusRequestEntityTooLarge
		}
		// Log redacted diagnostics, but never return raw internal errors or
		// database/plugin details for 5xx responses.
		redactedErr := mailconfig.RedactString(infoseeddiag.RedactDiagnosticString(err.Error()))
		cmn.DebugMsg(cmn.DbgLvlDebug3, errMsg, redactedErr)
		clientErr := redactedErr
		clientMsg := errMsg
		if errCode >= http.StatusInternalServerError {
			clientErr = http.StatusText(http.StatusInternalServerError)
			clientMsg = "An error occurred while processing your request."
		}
		response = cmn.StdAPIError{
			ErrCode: errCode,
			Err:     clientErr,
			Message: clientMsg,
		}
		w.WriteHeader(errCode) // Send the error code
	} else {
		// Prepare a success response
		if resp, ok := results.(ConsoleResponse); ok {
			if resp.Message == "" {
				resp.Message = "Success"
			}
			response = resp
		} else {
			response = results
		}
		w.WriteHeader(successCode) // Send the success code
	}

	// Encode the response as JSON (always include a body)
	if err := json.NewEncoder(w).Encode(response); err != nil {
		// Log the error and send a fallback error response
		cmn.DebugMsg(cmn.DbgLvlDebug3, "Error encoding JSON response: %v", err)
		cmn.DebugMsg(cmn.DbgLvlDebug4, "Original Results: %s", mailconfig.RedactString(fmt.Sprintf("%+v", results)))

		fallbackResponse := cmn.StdAPIError{
			ErrCode: http.StatusInternalServerError,
			Err:     "Internal Server Error",
			Message: "An error occurred while processing your request.",
		}
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(fallbackResponse)
	}
}

// extractSearchQueryOrBody separates the search selector from structured
// pagination parameters for legacy search handlers. GET q values are decoded
// exactly once by net/http and are never modified by appending pagination
// suffixes, so literal URLs (including their own limit/offset query
// parameters) are preserved. POST bodies are returned unchanged for each
// endpoint's structured JSON parser.
func extractSearchQueryOrBody(r *http.Request) (string, search.PageOverride, error) {
	if r.Method == http.MethodPost {
		bodyBytes, err := readAPIRequestBody(r)
		if err != nil {
			return "", search.PageOverride{}, err
		}
		r.Body = io.NopCloser(bytes.NewBuffer(bodyBytes))
		return string(bodyBytes), search.PageOverride{}, nil
	}

	values := r.URL.Query()
	query := values.Get("q")
	if query == "" {
		return "", search.PageOverride{}, fmt.Errorf("query parameter 'q' is required")
	}
	page, err := parsePaginationQueryValues(values)
	if err != nil {
		return "", search.PageOverride{}, err
	}
	return query, page, nil
}

// parsePaginationQueryValues parses structured GET limit/offset parameters
// strictly. Omitted values are reported as unset; explicit empty, malformed,
// negative, overflowing or non-representable values are rejected.
func parsePaginationQueryValues(values url.Values) (search.PageOverride, error) {
	var page search.PageOverride
	if values.Has("limit") {
		parsed, err := parsePaginationParamValue(values.Get("limit"), "limit")
		if err != nil {
			return search.PageOverride{}, err
		}
		page.Limit = parsed
		page.LimitSet = true
	}
	if values.Has("offset") {
		parsed, err := parsePaginationParamValue(values.Get("offset"), "offset")
		if err != nil {
			return search.PageOverride{}, err
		}
		page.Offset = parsed
		page.OffsetSet = true
	}
	if err := validatePageOverrideWindow(page); err != nil {
		return search.PageOverride{}, err
	}
	return page, nil
}

func parsePaginationParamValue(raw, name string) (int, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, fmt.Errorf("invalid %s value: must be an integer", name)
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("invalid %s value: must be an integer", name)
	}
	if parsed < 0 {
		return 0, fmt.Errorf("invalid %s value: must be non-negative", name)
	}
	return parsed, nil
}

// validatePageOverrideWindow verifies that explicitly supplied values can be
// represented together with the shared default page window. Final validation
// still occurs after embedded dorking modifiers are combined by the parser.
func validatePageOverrideWindow(page search.PageOverride) error {
	_, err := search.NormalizeObjectPageOptions(search.FunctionOptions{
		Limit:  page.Limit,
		Offset: page.Offset,
	})
	return err
}

// parsePaginationJSONFields reads limit/offset from a JSON object while
// preserving field presence and rejecting null, non-integer, negative and
// overflowing values.
func parsePaginationJSONFields(body []byte) (search.PageOverride, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return search.PageOverride{}, newSearchRequestBadRequest("invalid JSON request body: %v", err)
	}
	if fields == nil {
		return search.PageOverride{}, newSearchRequestBadRequest("invalid JSON request body: expected object")
	}
	var page search.PageOverride
	for _, entry := range []struct {
		name  string
		value *int
		set   *bool
	}{
		{name: "limit", value: &page.Limit, set: &page.LimitSet},
		{name: "offset", value: &page.Offset, set: &page.OffsetSet},
	} {
		raw, ok := fields[entry.name]
		if !ok {
			continue
		}
		trimmed := strings.TrimSpace(string(raw))
		if trimmed == "" || trimmed == "null" {
			return search.PageOverride{}, newSearchRequestBadRequest("invalid %s value: must be an integer", entry.name)
		}
		var parsed int
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return search.PageOverride{}, newSearchRequestBadRequest("invalid %s value: must be an integer", entry.name)
		}
		if parsed < 0 {
			return search.PageOverride{}, newSearchRequestBadRequest("invalid %s value: must be non-negative", entry.name)
		}
		*entry.value = parsed
		*entry.set = true
	}
	if err := validatePageOverrideWindow(page); err != nil {
		return search.PageOverride{}, newSearchRequestBadRequest("%v", err)
	}
	return page, nil
}

type searchRequestBadRequestError struct {
	err error
}

func (err searchRequestBadRequestError) Error() string {
	return err.err.Error()
}

func (err searchRequestBadRequestError) Unwrap() error {
	return err.err
}

func newSearchRequestBadRequest(format string, args ...interface{}) error {
	return searchRequestBadRequestError{err: fmt.Errorf(format, args...)}
}

func isSearchRequestBadRequest(err error) bool {
	var badRequest searchRequestBadRequestError
	return errors.As(err, &badRequest) || errors.Is(err, search.ErrInvalidPagination)
}

func searchRequestErrorStatus(err error) int {
	if isSearchRequestBadRequest(err) {
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}

// extractSourceAddQueryOrBody extracts the source URL for the add-source
// console endpoint. The GET value has already been decoded once by net/http;
// an authoritative source URL must not be decoded again or have search
// pagination parameters appended to it. POST keeps the shared body handling
// unchanged.
func extractSourceAddQueryOrBody(r *http.Request) (string, error) {
	if r.Method == http.MethodPost {
		return extractQueryOrBody(r)
	}

	query := r.URL.Query().Get("q")
	if query == "" {
		return "", fmt.Errorf("query parameter 'q' is required")
	}

	// Keep the historical validation errors for search-style pagination
	// parameters without appending them to the source URL.
	if offsetStr := r.URL.Query().Get("offset"); offsetStr != "" {
		offset, err := strconv.Atoi(offsetStr)
		if err != nil {
			return "", fmt.Errorf("invalid offset value: must be an integer")
		}
		if offset < 0 {
			return "", fmt.Errorf("invalid offset value: must be non-negative")
		}
	}
	if limitStr := r.URL.Query().Get("limit"); limitStr != "" {
		limit, err := strconv.Atoi(limitStr)
		if err != nil {
			return "", fmt.Errorf("invalid limit value: must be an integer")
		}
		if limit < 0 {
			return "", fmt.Errorf("invalid limit value: must be non-negative")
		}
	}
	return query, nil
}

// extractQueryOrBody extracts the query parameter for GET requests or the body for POST requests.
func extractQueryOrBody(r *http.Request) (string, error) {
	if r.Method == http.MethodPost {
		bodyBytes, err := readAPIRequestBody(r)
		if err != nil {
			return "", err
		}
		//defer r.Body.Close() // nolint:errcheck - we will close it in the caller after processing

		// Replace body so it can be read again later
		r.Body = io.NopCloser(bytes.NewBuffer(bodyBytes))

		return string(bodyBytes), nil
	}

	// Handle GET requests
	query := r.URL.Query().Get("q")
	if query == "" {
		return "", fmt.Errorf("query parameter 'q' is required")
	}

	// Decode in case 'q' itself contains encoded data
	if decodedQuery, err := url.QueryUnescape(query); err == nil {
		query = decodedQuery
	}

	params := []string{}

	// Validate and append 'offset'
	if offsetStr := r.URL.Query().Get("offset"); offsetStr != "" {
		offset, err := strconv.Atoi(offsetStr)
		if err != nil {
			return "", fmt.Errorf("invalid offset value: must be an integer")
		}
		if offset < 0 {
			return "", fmt.Errorf("invalid offset value: must be non-negative")
		}
		params = append(params, "offset:"+url.QueryEscape(offsetStr))
	}

	// Validate and append 'limit'
	if limitStr := r.URL.Query().Get("limit"); limitStr != "" {
		limit, err := strconv.Atoi(limitStr)
		if err != nil {
			return "", fmt.Errorf("invalid limit value: must be an integer")
		}
		if limit < 0 {
			return "", fmt.Errorf("invalid limit value: must be non-negative")
		}
		params = append(params, "limit:"+url.QueryEscape(limitStr))
	}

	// Append optional 'details'
	if details := r.URL.Query().Get("details"); details != "" {
		params = append(params, "details:"+url.QueryEscape(details))
	}

	// Combine query and validated params
	if len(params) > 0 {
		query = fmt.Sprintf("%s&%s", query, strings.Join(params, "&"))
	}

	return query, nil
}

func queryValuesToPluginJSON(values url.Values) map[string]interface{} {
	data := make(map[string]interface{}, len(values))
	for key, vals := range values {
		if len(vals) == 0 {
			data[key] = ""
			continue
		}
		if len(vals) == 1 {
			data[key] = vals[0]
			continue
		}
		copied := make([]string, len(vals))
		copy(copied, vals)
		data[key] = copied
	}
	return data
}

func apiPluginHTTPContext(r *http.Request) map[string]interface{} {
	return map[string]interface{}{
		"method": r.Method,
		"path":   r.URL.Path,
		"query":  r.URL.RawQuery,
		"header": r.Header,
	}
}

func attachHTTPContextToPluginData(data interface{}, httpCtx map[string]interface{}) interface{} {
	if object, ok := data.(map[string]interface{}); ok {
		object["http"] = httpCtx
		return object
	}
	return data
}

func extractAPIPluginData(r *http.Request) (interface{}, map[string]interface{}, error) {
	httpCtx := apiPluginHTTPContext(r)
	if r.Method == http.MethodGet {
		data := queryValuesToPluginJSON(r.URL.Query())
		data["http"] = httpCtx
		return data, httpCtx, nil
	}

	bodyBytes, err := readAPIRequestBody(r)
	if err != nil {
		return nil, httpCtx, err
	}
	r.Body = io.NopCloser(bytes.NewBuffer(bodyBytes))

	trimmed := strings.TrimSpace(string(bodyBytes))
	if trimmed == "" {
		data := map[string]interface{}{"http": httpCtx}
		return data, httpCtx, nil
	}

	var parsed interface{}
	if decoded, err := cmn.DecodeJSONUseNumber(bodyBytes); err == nil {
		parsed = pluginRuntimeJSONValue(decoded)
	} else {
		cmn.DebugMsg(cmn.DbgLvlDebug3, "Input is not valid JSON, treating as raw string")
		parsed = PrepareInput(trimmed)
	}

	return attachHTTPContextToPluginData(parsed, httpCtx), httpCtx, nil
}

// pluginRuntimeJSONValue turns safe normalized json.Number values into
// float64 for the JavaScript plugin runtime. Unsafe tokens have already been
// preserved as exact strings by pkg/common.
func pluginRuntimeJSONValue(value interface{}) interface{} {
	switch typed := value.(type) {
	case json.Number:
		if parsed, err := strconv.ParseFloat(typed.String(), 64); err == nil {
			return parsed
		}
		return typed.String()
	case map[string]interface{}:
		out := make(map[string]interface{}, len(typed))
		for key, item := range typed {
			out[key] = pluginRuntimeJSONValue(item)
		}
		return out
	case []interface{}:
		out := make([]interface{}, len(typed))
		for index, item := range typed {
			out[index] = pluginRuntimeJSONValue(item)
		}
		return out
	default:
		return value
	}
}

func getQTypeFromName(name string) int {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "post" {
		return postQuery
	}
	return getQuery
}

// PrepareInput prepares the input string by removing all \" and trimming external quotes and spaces.
func PrepareInput(input string) string {
	// Remove all \" from the input
	input = strings.ReplaceAll(input, "\\\"", "\"")
	// trim external quotes (if any)
	input = strings.Trim(input, "\"")
	// trim spaces
	input = strings.TrimSpace(input)
	return input
}

func makeAPIPluginHandler(plugin plg.JSPlugin) http.HandlerFunc {
	allowed := map[string]bool{}
	if plugin.API != nil {
		for _, m := range plugin.API.Methods {
			allowed[strings.ToUpper(m)] = true
		}
	}

	return func(w http.ResponseWriter, r *http.Request) {
		if !allowed[r.Method] {
			w.Header().Set("Allow", strings.Join(plugin.API.Methods, ", "))
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}

		cmn.DebugMsg(
			cmn.DbgLvlDebug2,
			"API PLUGIN HIT: %s %s (%s)",
			r.Method,
			r.URL.Path,
			plugin.Name,
		)

		// Streaming (SSE) mode
		if r.Header.Get("Accept") == "text/event-stream" {
			handleStreamingAPIPlugin(w, r, plugin)
			return
		}

		// Normal request-response mode
		handleNormalAPIPlugin(w, r, plugin)
	}
}

func handleNormalAPIPlugin(w http.ResponseWriter, r *http.Request, plugin plg.JSPlugin) {
	handleNormalAPIPluginWithExecutor(w, r, plugin, plugin.ExecuteContext)
}

// handleNormalAPIPluginWithExecutor keeps body admission ahead of execution and
// gives regression tests an observable boundary around plugin invocation.
func handleNormalAPIPluginWithExecutor(
	w http.ResponseWriter,
	r *http.Request,
	plugin plg.JSPlugin,
	execute func(context.Context, *vdi.WebDriver, *cdb.Handler, int, map[string]interface{}) (map[string]interface{}, error),
) {
	jsonData, httpCtx, err := extractAPIPluginData(r)
	defer r.Body.Close() // nolint: errcheck // we don't care about this error code
	if err != nil {
		handleErrorAndRespond(
			w,
			err,
			nil,
			"Invalid request",
			apiRequestBodyErrorStatus(err),
			0,
		)
		return
	}

	ctx := map[string]interface{}{
		"http":     httpCtx,
		"jsonData": jsonData,
	}

	result, err := execute(
		r.Context(),
		nil,
		&dbHandler,
		config.API.Plugins.Timeout,
		ctx,
	)

	if err != nil {
		handleErrorAndRespond(
			w,
			err,
			nil,
			"Plugin execution failed",
			http.StatusInternalServerError,
			0,
		)
		return
	}

	handleErrorAndRespond(
		w,
		nil,
		result,
		"",
		0,
		http.StatusOK,
	)
}

func setWriteDeadline(w http.ResponseWriter, d time.Duration) {
	if wd, ok := w.(interface {
		SetWriteDeadline(time.Time) error
	}); ok {
		_ = wd.SetWriteDeadline(time.Now().Add(d))
	}
}

func handleStreamingAPIPlugin(w http.ResponseWriter, r *http.Request, plugin plg.JSPlugin) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming not supported", http.StatusInternalServerError)
		return
	}

	jsonData, httpCtx, err := extractAPIPluginData(r)
	defer r.Body.Close() // nolint: errcheck // we don't care about this error code
	if err != nil {
		handleErrorAndRespond(w, err, nil, "Invalid request", apiRequestBodyErrorStatus(err), 0)
		return
	}

	_, err = io.Copy(io.Discard, r.Body)
	if (err != nil) && (err != io.EOF) {
		cmn.DebugMsg(cmn.DbgLvlError, "Error reading request body: %v", err)
	}
	err = r.Body.Close()
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Error closing request body: %v", err)
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no") // nginx
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.WriteHeader(http.StatusOK)

	setWriteDeadline(w, 5*time.Second)
	_, err = fmt.Fprintf(w, "event: status\ndata: started\n\n")
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Error writing to SSE: %v", err)
	}
	flusher.Flush()

	progressCh := make(chan map[string]interface{}, 16)
	resultCh := make(chan interface{}, 1)
	errCh := make(chan error, 1)

	pluginDone := make(chan struct{})

	go func() {
		defer close(pluginDone)

		ctx := map[string]interface{}{
			"http":     httpCtx,
			"jsonData": jsonData,
			"progress": func(msg map[string]interface{}) {
				select {
				case progressCh <- msg:
				default:
				}
			},
		}

		result, err := plugin.ExecuteContext(
			r.Context(),
			nil,
			&dbHandler,
			config.API.Plugins.Timeout,
			ctx,
		)
		if err != nil {
			errCh <- err
			return
		}

		resultCh <- result
	}()

	keepAlive := time.NewTicker(10 * time.Second)
	defer keepAlive.Stop()
	exitReason := "completed"

loop:
	for {
		select {
		case msg := <-progressCh:
			b, _ := json.Marshal(msg)
			setWriteDeadline(w, 5*time.Second)
			_, err = fmt.Fprintf(w, "event: progress\ndata: %s\n\n", b)
			if err != nil {
				cmn.DebugMsg(cmn.DbgLvlError, "Error writing to SSE: %v", err)
			}
			flusher.Flush()

		case result := <-resultCh:
			b, _ := json.Marshal(result)
			setWriteDeadline(w, 5*time.Second)
			_, err = fmt.Fprintf(w, "event: result\ndata: %s\n\n", b)
			if err != nil {
				cmn.DebugMsg(cmn.DbgLvlError, "Error writing to SSE: %v", err)
			}
			flusher.Flush()

			setWriteDeadline(w, 5*time.Second)
			_, err = fmt.Fprintf(w, "event: done\ndata: completed\n\n")
			if err != nil {
				cmn.DebugMsg(cmn.DbgLvlError, "Error writing to SSE: %v", err)
			}
			flusher.Flush()
			break loop

		case pluginErr := <-errCh:
			cmn.DebugMsg(cmn.DbgLvlDebug, "API plugin %s failed during SSE execution: %v", plugin.Name, pluginErr)
			setWriteDeadline(w, 5*time.Second)
			_, err = fmt.Fprintf(w, "event: error\ndata: %q\n\n", "plugin execution failed")
			if err != nil {
				cmn.DebugMsg(cmn.DbgLvlError, "Error writing to SSE: %v", err)
			}
			flusher.Flush()
			exitReason = "error"
			break loop

		case <-keepAlive.C:
			setWriteDeadline(w, 5*time.Second)
			_, err = fmt.Fprint(w, ": ping\n\n")
			if err != nil {
				cmn.DebugMsg(cmn.DbgLvlError, "Error writing to SSE: %v", err)
			}
			flusher.Flush()

		case <-r.Context().Done():
			cmn.DebugMsg(
				cmn.DbgLvlDebug2,
				"SSE client disconnected: %s (%s): %v",
				r.RemoteAddr,
				plugin.Name,
				r.Context().Err(),
			)
			exitReason = "client_disconnect"
			break loop
		}
	}

	<-pluginDone // 2. wait until plugin is 100% done

	cmn.DebugMsg(
		cmn.DbgLvlDebug2,
		"SSE handler exit (%s): %s",
		exitReason,
		plugin.Name,
	)
}
