package scraper

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"golang.org/x/net/html"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	rs "github.com/pzaino/thecrowler/v2/pkg/ruleset"
	vdi "github.com/pzaino/thecrowler/v2/pkg/vdi"
)

// ExecuteRule runs the complete scraping-rule lifecycle and returns the legacy
// JSON object fragment consumed by crawler document assembly.
func ExecuteRule(ctx context.Context, runtime *Runtime, rule *rs.ScrapingRule, webPage *vdi.WebDriver) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if rule == nil {
		return "", fmt.Errorf("scraping rule is required")
	}
	rt := runtimeOrZero(runtime)
	if rt.BeforeRule != nil {
		if err := rt.BeforeRule(ctx, rule); err != nil {
			return "", err
		}
	}
	for _, condition := range rule.WaitConditions {
		if rt.WaitCondition == nil {
			return "", fmt.Errorf("executing wait conditions: wait condition runtime capability is unavailable")
		}
		if err := rt.WaitCondition(ctx, condition); err != nil {
			return "", fmt.Errorf("executing wait conditions: executing wait condition: %v", err)
		}
	}

	shouldExecute := true
	if rule.Conditions.Element != "" || rule.Conditions.Language != "" || rule.Conditions.Env != nil {
		if rt.MatchConditions == nil {
			shouldExecute = false
		} else {
			matches, err := rt.MatchConditions(ctx, rule.Conditions)
			shouldExecute = err == nil && matches
		}
	}
	if !shouldExecute {
		return "", nil
	}
	if rt.BeforeApply != nil {
		if err := rt.BeforeApply(ctx, rule); err != nil {
			return "", err
		}
	}

	var errs []error
	extracted, err := ApplyRule(ctx, &rt, rule, webPage)
	if err != nil {
		errs = append(errs, err)
	}
	if err == nil && rt.AugmentResult != nil {
		extracted = rt.AugmentResult(ctx, rule, extracted)
	}
	if err == nil {
		extracted, err = renameOutputFields(extracted, rule.JSONFieldMappings)
		if err != nil {
			errs = append(errs, err)
		}
	}
	// Raw extracted text (strings from DOM/page selectors) keeps the legacy
	// JSON-in-string expansion pass. Once rule post-processing has decoded a
	// structured JSON document, its strings are already final values and must
	// not be reinterpreted as numbers, booleans or null.
	processed := extracted
	if len(rule.PostProcessing) == 0 || err != nil {
		processed = processExtractedData(extracted)
	}
	cleaned := cleanJSONDocument(processed)
	jsonData, err := json.Marshal(cmn.PrepareJSONValueForEncoding(cleaned))
	if err != nil {
		errs = append(errs, fmt.Errorf("marshalling JSON: '%v', for JSON: %v", err, cleaned))
	}
	/* No longer needed, we execute rule post-processing steps in the ApplyRule function.
	for i := range rule.PostProcessing {
		updated, stepErr := ApplyPostProcessingStep(ctx, &rt, "", 0, &rule.PostProcessing[i], jsonData)
		if stepErr == nil {
			jsonData = updated
		}
	}
	*/

	fragment := strings.TrimSpace(string(jsonData))
	if strings.HasPrefix(fragment, "{") && strings.HasSuffix(fragment, "}") {
		fragment = fragment[1 : len(fragment)-1]
	}
	if len(errs) == 0 {
		return fragment, nil
	}
	var message strings.Builder
	for _, execErr := range errs {
		message.WriteString(execErr.Error())
		message.WriteByte('\n')
	}
	return fragment, fmt.Errorf("executing scraping rule: %v", message.String())
}

func renameOutputFields(data map[string]interface{}, mappings map[string]string) (map[string]interface{}, error) {
	for source, destination := range mappings {
		source, destination = strings.TrimSpace(source), strings.TrimSpace(destination)
		if source == "" || destination == "" {
			return data, fmt.Errorf("json field mappings require non-empty source and destination")
		}
		value, exists := data[source]
		if !exists || source == destination {
			continue
		}
		if _, collision := data[destination]; collision {
			return data, fmt.Errorf("renaming JSON field %q to %q would overwrite an output field", source, destination)
		}
		data[destination] = value
		delete(data, source)
	}
	return data, nil
}

// cleanJSONDocument normalizes supported JSON values (strings, booleans, null,
// empty arrays, nested arrays/objects, json.Number and native Go numbers)
// while applying the shared numerical compatibility policy. Unsupported
// non-JSON values are omitted rather than poisoning the final document.
func cleanJSONDocument(doc map[string]interface{}) map[string]interface{} {
	normalized, err := cmn.NormalizeJSONValue(doc)
	if err == nil {
		if cleaned, ok := normalized.(map[string]interface{}); ok {
			return cleaned
		}
	}
	cleaned := make(map[string]interface{}, len(doc))
	for key, value := range doc {
		if clean, ok := cleanJSONValue(value); ok {
			cleaned[key] = clean
		}
	}
	return cleaned
}

func cleanJSONValue(value interface{}) (interface{}, bool) {
	if normalized, err := cmn.NormalizeJSONValue(value); err == nil {
		return normalized, true
	}
	switch typed := value.(type) {
	case nil, bool, string, json.Number:
		return typed, true
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, uintptr:
		return typed, true
	case float32:
		return typed, true
	case float64:
		return typed, true
	case map[string]interface{}:
		return cleanJSONDocument(typed), true
	case []interface{}:
		cleaned := make([]interface{}, 0, len(typed))
		for _, item := range typed {
			if clean, ok := cleanJSONValue(item); ok {
				cleaned = append(cleaned, clean)
			}
		}
		return cleaned, true
	default:
		return nil, false
	}
}

func processExtractedData(extracted map[string]interface{}) map[string]interface{} {
	processed := make(map[string]interface{}, len(extracted))
	for key, data := range extracted {
		if key == "false" || key == "true" {
			continue
		}
		if key == "" {
			return extracted
		}
		processed[key] = processExtractedValue(data)
	}
	return processed
}

func processExtractedValue(data interface{}) interface{} {
	switch value := data.(type) {
	case string:
		if json.Valid([]byte(value)) {
			if decoded, err := cmn.DecodeJSONStringUseNumber(value); err == nil {
				return decoded
			}
		}
		entity := value
		if stringIsHTML(value) {
			if converted, err := processHTMLToJSON(value); err == nil {
				entity = converted
			}
		}
		return entity
	case map[string]interface{}:
		return processExtractedData(value)
	case []interface{}:
		return processExtractedArray(value)
	default:
		if normalized, err := cmn.NormalizeJSONValue(value); err == nil {
			return normalized
		}
		return value
	}
}

// processExtractedArray handles already-structured array values (for example
// arrays returned by HTTP transformations or plugin/agent post-processing).
// Scalar strings inside a structured array must stay explicit strings rather
// than being reparsed as numbers, booleans or null. Nested maps retain the
// legacy processExtractedData handling, and nested arrays recurse here.
func processExtractedArray(values []interface{}) []interface{} {
	items := make([]interface{}, len(values))
	for index, item := range values {
		switch typed := item.(type) {
		case string:
			trimmed := strings.TrimSpace(typed)
			if len(trimmed) >= 2 &&
				((trimmed[0] == '{' && trimmed[len(trimmed)-1] == '}') ||
					(trimmed[0] == '[' && trimmed[len(trimmed)-1] == ']')) {
				if decoded, err := cmn.DecodeJSONStringUseNumber(trimmed); err == nil {
					items[index] = decoded
					continue
				}
			}
			items[index] = typed
		case map[string]interface{}:
			items[index] = processExtractedData(typed)
		case []interface{}:
			items[index] = processExtractedArray(typed)
		default:
			if normalized, err := cmn.NormalizeJSONValue(typed); err == nil {
				items[index] = normalized
			} else {
				items[index] = typed
			}
		}
	}
	return items
}

func stringIsHTML(value string) bool {
	if !strings.Contains(value, "<") && !strings.Contains(value, ">") {
		return false
	}
	doc, err := html.Parse(strings.NewReader(value))
	if err != nil {
		return false
	}
	var found bool
	var visit func(*html.Node)
	visit = func(node *html.Node) {
		if node.Type == html.ElementNode && node.Data != "html" && node.Data != "head" && node.Data != "body" {
			found = true
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			visit(child)
		}
	}
	visit(doc)
	return found
}

func processHTMLToJSON(value string) (string, error) {
	doc, err := html.Parse(strings.NewReader(value))
	if err != nil {
		return "", err
	}
	var items []map[string]interface{}
	parseLegacyNode(doc, nil, &items)
	data, err := json.MarshalIndent(items, "", "    ")
	return string(data), err
}

func parseLegacyNode(node *html.Node, current map[string]interface{}, items *[]map[string]interface{}) {
	if node.Type == html.ElementNode {
		next := make(map[string]interface{})
		for _, attr := range node.Attr {
			next[attr.Key] = attr.Val
		}
		if node.FirstChild != nil && node.FirstChild.Type == html.TextNode {
			next["text"] = strings.TrimSpace(node.FirstChild.Data)
		}
		if len(next) > 0 {
			if current == nil {
				*items = append(*items, next)
			} else {
				if _, exists := current["children"]; !exists {
					current["children"] = []map[string]interface{}{}
				}
				current["children"] = append(current["children"].([]map[string]interface{}), next)
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			parseLegacyNode(child, next, items)
		}
	} else if node.Type == html.TextNode && strings.TrimSpace(node.Data) != "" && current != nil && len(current) == 0 {
		current["text"] = strings.TrimSpace(node.Data)
	}
}
