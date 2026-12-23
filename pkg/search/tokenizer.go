// Package search implements the search functionality for TheCrowler.
package search

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
)

// ParsedQuery represents the result of a processed search query.
// (Please note: NOT the result of the search itself)
type ParsedQuery struct {
	sqlQuery  string
	sqlParams []any
	limit     int
	offset    int
	details   Details
	lookAhead bool
}

// SQL returns the generated SQL statement.
func (p ParsedQuery) SQL() string { return p.sqlQuery }

// Params returns a copy of the generated SQL parameters.
func (p ParsedQuery) Params() []any { return append([]any(nil), p.sqlParams...) }

// Limit returns the requested result limit.
func (p ParsedQuery) Limit() int { return p.limit }

// Offset returns the requested result offset.
func (p ParsedQuery) Offset() int { return p.offset }

// tokens is a slice of tokens
type tokens []token

// token represents a single token in the query
type token struct {
	tValue string
	tType  string
}

// Details represents the details of the query
type Details struct {
	Path  []string
	Value string
}

// tokenize splits the input string into tokens.
// following the "dorking" query language's rules.
func tokenize(input string) tokens {
	var tokens tokens
	var currentToken strings.Builder

	inQuotes := false
	inEscape := false
	specType := 0          // 0: none, 1: JSON specifier, 2: Dorcking specifier
	runes := []rune(input) // Convert input to runes for indexed access
	for i := 0; i < len(runes); i++ {
		r := runes[i]

		switch {
		case r == '\\':
			inEscape = true
		case r == '"':
			if !inEscape {
				inQuotes = toggleQuotes(inQuotes, &tokens, &currentToken)
			} else {
				currentToken.WriteRune(r)
				inEscape = false
			}
		case (r == '@') && (!inQuotes && !inEscape):
			// beginning of a JSON field specifier
			handleRemainingToken(&tokens, &currentToken, specType)
			specType = 1 // JSON field specifier
			currentToken.WriteRune(r)
		case (r == ':' || r == '=') && (!inQuotes && !inEscape):
			if isValidSpecifier(currentToken.String()) {
				// end of a Dorcking field specifier
				completeFieldSpecifier(&tokens, &currentToken, specType)
			} else {
				currentToken.WriteRune(r)
			}
			specType = 0
		case unicode.IsSpace(r) && !inQuotes:
			handleSpace(&tokens, &currentToken, specType)
			specType = 0
		case r == '|' && (!inQuotes && !inEscape):
			handlePipeAnd(&tokens, &currentToken, r, specType, runes, &i)
			specType = 0
		case r == '&' && (!inQuotes && !inEscape):
			// Peek next rune to decide whether this is logic AND or control specifier
			next := rune(0)
			if i+1 < len(runes) {
				next = runes[i+1]
			}

			// Handle "&&" as logical AND
			if next == '&' {
				handlePipeAnd(&tokens, &currentToken, r, specType, runes, &i)
				specType = 0
				continue
			}

			// Handle standalone "&" surrounded by spaces (logic AND)
			if (i > 0 && unicode.IsSpace(runes[i-1])) && (i+1 < len(runes) && unicode.IsSpace(next)) {
				handlePipeAnd(&tokens, &currentToken, r, specType, runes, &i)
				specType = 0
				continue
			}

			// Only reserved search modifiers start a control token. Other
			// ampersands commonly occur in URL query strings and must remain
			// part of the search value. A token that already contains a '?'
			// is a literal URL (or similar query string); its query
			// parameters named limit/offset belong to that value, not to
			// CROWler pagination controls.
			remainder := string(runes[i:])
			if !hasControlModifierPrefix(remainder) || looksLikeLiteralURLToken(currentToken.String()) {
				currentToken.WriteRune(r)
				continue
			}

			// Treat reserved modifiers as control specifiers (e.g. &limit:10).
			handleRemainingToken(&tokens, &currentToken, specType)
			currentToken.Reset()
			currentToken.WriteRune(r)

			// Capture modifier until next space or operator
			if i+1 < len(runes) {
				j := i + 1
				for ; j < len(runes); j++ {
					if unicode.IsSpace(runes[j]) || runes[j] == '&' || runes[j] == '|' {
						break
					}
					currentToken.WriteRune(runes[j])
				}
				tokens = append(tokens, token{tValue: currentToken.String(), tType: strconv.Itoa(specType)})
				currentToken.Reset()
				i = j - 1
				specType = 0
				continue
			}
		case (r == ';' || r == '+') && (!inQuotes && !inEscape) && !looksLikeLiteralURLToken(currentToken.String()):
			handleLogicalAnd(&tokens, &currentToken, specType)
			specType = 0
		default:
			currentToken.WriteRune(r)
		}
	}
	handleRemainingToken(&tokens, &currentToken, specType)

	return tokens
}

// looksLikeLiteralURLToken reports whether the in-progress token is part of a
// literal URL. Reserved characters and query parameters inside such a token
// must remain search text rather than becoming CROWler controls or logical
// operators. A control modifier separated by whitespace starts a fresh token
// and is therefore still recognized.
func looksLikeLiteralURLToken(token string) bool {
	return strings.Contains(token, "?") || strings.Contains(token, "://")
}

func hasControlModifierPrefix(value string) bool {
	for _, name := range []string{"limit", "offset", "details"} {
		if strings.HasPrefix(value, "&"+name+":") || strings.HasPrefix(value, "&"+name+"=") {
			return true
		}
	}
	return false
}

// toggleQuotes toggles the inQuotes flag and appends the current token to the tokens slice.
func toggleQuotes(inQuotes bool, tokens *tokens, currentToken *strings.Builder) bool {
	inQuotes = !inQuotes
	if !inQuotes {
		*tokens = append(*tokens, token{tValue: currentToken.String(), tType: "0"})
		currentToken.Reset()
	}
	return inQuotes
}

// handleLogicalAnd appends the current token to the tokens slice and adds the logical AND (";") operator.
func handleLogicalAnd(tokens *tokens, currentToken *strings.Builder, specType int) {
	var tok string
	if currentToken.String() == "+" || currentToken.String() == ";" {
		tok = "&"
	} else {
		tok = currentToken.String()
	}
	if currentToken.Len() > 0 {
		*tokens = append(*tokens, token{tValue: tok, tType: "0"})
		currentToken.Reset()
	}
	*tokens = append(*tokens, token{tValue: ";", tType: strconv.Itoa(specType)})
}

// completeFieldSpecifier appends the current token to the tokens slice and adds a colon.
func completeFieldSpecifier(tokens *tokens, currentToken *strings.Builder, _ int) {
	if currentToken.Len() > 0 {
		*tokens = append(*tokens, token{tValue: currentToken.String() + ":", tType: "2"})
		currentToken.Reset()
	}
}

func isValidSpecifier(spec string) bool {
	cmn.DebugMsg(cmn.DbgLvlDebug5, "Checking specifier: '%s'", spec)
	if strings.HasPrefix(spec, "@") {
		return true
	}
	// nolint:goconst // no need to go ballistic on constants here
	return spec == "title" || spec == "summary" || spec == "content" || spec == "details" || spec == "&details" || spec == "offset" || spec == "&offset" || spec == "limit" || spec == "&limit" || spec == "file_type"
}

// handleSpace appends the current token to the tokens slice.
func handleSpace(tokens *tokens, currentToken *strings.Builder, specType int) {
	if currentToken.Len() > 0 {
		*tokens = append(*tokens, token{tValue: currentToken.String(), tType: strconv.Itoa(specType)})
		currentToken.Reset()
	}
}

// handlePipeAnd appends the current token to the tokens slice and adds the logical OR (||) or AND (&&) operator if detected.
func handlePipeAnd(tokens *tokens, currentToken *strings.Builder, r rune, specType int, input []rune, i *int) {
	// Check if the next character is the same, to detect || or &&
	if *i+1 < len(input) && input[*i+1] == r {
		// Handle || or &&
		if currentToken.Len() > 0 {
			*tokens = append(*tokens, token{tValue: currentToken.String(), tType: "0"})
			currentToken.Reset()
		}
		currentToken.WriteRune(r)
		currentToken.WriteRune(r)
		*tokens = append(*tokens, token{tValue: currentToken.String(), tType: strconv.Itoa(specType)})
		currentToken.Reset()
		*i++ // Skip the next character as we've processed it
	} else {
		// Treat single | or & as part of the current token
		currentToken.WriteRune(r)
	}
}

// handleRemainingToken appends the current token to the tokens slice.
func handleRemainingToken(tokens *tokens, currentToken *strings.Builder, specType int) {
	if currentToken.Len() > 0 {
		*tokens = append(*tokens, token{tValue: currentToken.String(), tType: strconv.Itoa(specType)})
	}
}

// PrepareInput removes leading and trailing spaces from the input string.
func (s *Searcher) isFieldSpecifier(input string) bool {
	if strings.TrimSpace(input) == "" {
		return false
	}

	// Define allowed fields
	// TODO: I need to create a single source of truth for the allowed fields
	var allowedFields = map[string]bool{
		"title":   true,
		"summary": true,
		"content": s.Config.API.ContentSearch,
	}

	// Split the input string at the colon
	parts := strings.SplitN(input, ":", 2)
	if len(parts) != 2 {
		return false
	}

	field := strings.ToLower(strings.TrimSpace(parts[0]))
	if field == "" {
		return false
	}
	cmn.DebugMsg(cmn.DbgLvlDebug5, "Field specifier: '%s'", field)

	// Check if the extracted field is a valid field
	_, ok := allowedFields[field]
	return ok
}

/*
func isQuotedString(input string) bool {
	matched, err := regexp.MatchString(`^".*"$`, input)
	if err != nil {
		return false
	}
	return matched
}
*/

func (s *Searcher) getDefaultFields() []string {
	var defaultFields []string
	if s.Config.API.ContentSearch {
		defaultFields = []string{"page_url", "title", "summary", "content"}
	} else {
		defaultFields = []string{"page_url", "title", "summary"}
	}
	return defaultFields
}

// ParseAdvancedQuery interpret the "dorcking" query language and returns the SQL query and its parameters.
// queryBody represent the SQL query body, while input is the "raw" dorking input.
func (s *Searcher) ParseAdvancedQuery(queryBody string, input string, parsingType string) (ParsedQuery, error) {
	return s.ParseAdvancedQueryWithPage(queryBody, input, parsingType, PageOverride{})
}

// ParseAdvancedQueryWithPage parses a dorking query and applies explicit API
// pagination overrides after embedded modifiers have been parsed. Explicit
// parameters always take precedence over embedded modifiers and parser
// defaults.
func (s *Searcher) ParseAdvancedQueryWithPage(queryBody string, input string, parsingType string, page PageOverride) (ParsedQuery, error) {
	defaultFields := s.getDefaultFields()
	tokensData := tokenize(input)
	var SQLQuery ParsedQuery
	cmn.DebugMsg(cmn.DbgLvlDebug3, "Query Body: %v", input)

	// Parse the tokens and generate the query parts and query params:
	var queryParts [][]string
	var queryParams []interface{}
	var queryEqParams []interface{}
	var generalParamCounter = 1 // For general fields like example
	const jObjAccOp = "->"
	const jObjTxtAccOp = "->>"
	var currentField string
	queryGroup := -1
	limit := 10
	offset := 0
	skipNextToken := false
	var details Details
	isJSONField := false // Track whether we are handling a JSON field

	for i := 0; i < len(tokensData); i++ {
		tokenData := &tokensData[i]
		cmn.DebugMsg(cmn.DbgLvlDebug5, "Fetched token: %s, n: %d", tokenData.tValue, i)
		if skipNextToken {
			skipNextToken = false
			continue
		}

		// Extract control modifiers before treating the remainder as search
		// text. The tokenizer emits both spaced ("term &offset:2") and
		// attached ("term&offset=2") forms as a token containing the complete
		// modifier. A literal URL query parameter must remain search text.
		var err error
		tokenData.tValue, limit, err = extractControlModifier(tokenData.tValue, "limit", limit)
		if err != nil {
			return ParsedQuery{}, err
		}
		tokenData.tValue, offset, err = extractControlModifier(tokenData.tValue, "offset", offset)
		if err != nil {
			return ParsedQuery{}, err
		}

		// Process the token
		switch {
		case tokenData.tValue == "":
			// Skip empty tokens
			continue

		case tokenData.tValue == ";":
			// Move to the next group
			queryGroup++
			queryParts = append(queryParts, []string{})

		case strings.HasPrefix(tokenData.tValue, "@"):
			// Handling the JSON field (@test_field:)
			isJSONField = true
			jsonPath := strings.TrimSuffix(strings.TrimPrefix(tokenData.tValue, "@"), ":")
			jsonPath = strings.Trim(jsonPath, " ")

			// Split the JSON path into components
			// Split the JSON path into components, handling both '->' and '->>'
			pathComponents := []string{}
			currentPath := jsonPath

			// Split the path into parts and identify the operators
			for strings.Contains(currentPath, jObjTxtAccOp) || strings.Contains(currentPath, jObjAccOp) {
				if strings.Contains(currentPath, jObjTxtAccOp) {
					// Split by '->>' operator
					parts := strings.SplitN(currentPath, jObjTxtAccOp, 2)
					pathComponents = append(pathComponents, parts[0])
					pathComponents = append(pathComponents, jObjTxtAccOp)
					currentPath = parts[1]
				} else {
					// Split by '->' operator
					parts := strings.SplitN(currentPath, jObjAccOp, 2)
					pathComponents = append(pathComponents, parts[0])
					pathComponents = append(pathComponents, jObjAccOp)
					currentPath = parts[1]
				}
			}
			// Add the last part of the path
			if currentPath != "" {
				pathComponents = append(pathComponents, currentPath)
			}

			// Build the JSON path query (e.g., details->'json_field'->>'nested_field')
			jsonFieldQuery := "details"
			if len(pathComponents) > 1 {
				jsonFieldQuery += jObjAccOp
			} else {
				jsonFieldQuery += jObjTxtAccOp
			}
			// Iterate over components and place operators and fields correctly
			for i := 0; i < len(pathComponents); i++ {
				component := pathComponents[i]

				// Append the operators directly, outside of quotes
				if component == jObjAccOp || component == "->>" {
					jsonFieldQuery += component
				} else {
					// Append field names inside quotes
					jsonFieldQuery += fmt.Sprintf("'%s'", component)
				}
			}

			currentField = jsonFieldQuery // Set the JSON field as the current field

		case tokenData.tValue == "&offset:" || tokenData.tValue == "&offset=":
			if len(tokensData) > i+1 {
				nextVal := tokensData[i+1].tValue
				if strings.Contains(nextVal, "&") {
					parts := strings.SplitN(nextVal, "&", 2)
					if len(parts) > 0 {
						n, err := parseControlModifierValue("offset", parts[0])
						if err != nil {
							return ParsedQuery{}, err
						}
						offset = n
					}
					if len(parts) == 2 {
						tokensData[i+1].tValue = "&" + parts[1]
					} else {
						tokensData[i+1].tValue = ""
					}
					skipNextToken = false
				} else {
					n, err := parseControlModifierValue("offset", nextVal)
					if err != nil {
						return ParsedQuery{}, err
					}
					offset = n
					tokensData[i+1].tValue = ""
					skipNextToken = true
				}
			}
			continue

		case tokenData.tValue == "&limit:" || tokenData.tValue == "&limit=":
			if len(tokensData) > i+1 {
				nextVal := tokensData[i+1].tValue
				if strings.Contains(nextVal, "&") {
					parts := strings.SplitN(nextVal, "&", 2)
					if len(parts) > 0 {
						n, err := parseControlModifierValue("limit", parts[0])
						if err != nil {
							return ParsedQuery{}, err
						}
						limit = n
					}
					if len(parts) == 2 {
						tokensData[i+1].tValue = "&" + parts[1]
					} else {
						tokensData[i+1].tValue = ""
					}
					skipNextToken = false
				} else {
					n, err := parseControlModifierValue("limit", nextVal)
					if err != nil {
						return ParsedQuery{}, err
					}
					limit = n
					tokensData[i+1].tValue = ""
					skipNextToken = true
				}
			}
			continue

		case strings.HasPrefix(tokenData.tValue, "&details.") || tokenData.tValue == "&details:":
			// Check if the next token is a number
			if len(tokensData) > i+1 {
				details.Value = tokensData[i+1].tValue
			}
			// Extract the path
			path := strings.Split(tokenData.tValue, ".")
			details.Path = path[0:]
			skipNextToken = true
			continue

		case s.isFieldSpecifier(tokenData.tValue):
			// Handle general fields (e.g., title:)
			currentField = strings.TrimSuffix(tokenData.tValue, ":")
			queryGroup++
			queryParts = append(queryParts, []string{}) // Initialize the new group
			isJSONField = false                         // Reset the JSON field flag

		case tokenData.tValue == "&", tokenData.tValue == "|", tokenData.tValue == "&&", tokenData.tValue == "||":
			// Handle logical operators AND/OR
			if queryGroup == -1 {
				queryGroup = 0
				queryParts = append(queryParts, []string{})
			}
			if tokenData.tValue == "&&" {
				queryParts[queryGroup] = append(queryParts[queryGroup], "AND")
			} else {
				queryParts[queryGroup] = append(queryParts[queryGroup], "OR")

			}

		default:
			// Handle field values (either for general fields or JSON fields)
			addCondition := func(condition string) {
				if queryGroup == -1 {
					queryGroup = 0
					queryParts = append(queryParts, []string{condition})
				} else {
					group := queryParts[queryGroup]
					if len(group) > 0 && !isLogicalOperator(group[len(group)-1]) {
						queryParts[queryGroup] = append(group, "AND")
					}
					queryParts[queryGroup] = append(queryParts[queryGroup], condition)
				}
			}

			if isJSONField {
				// Handle JSON field value (use a separate jsonParamCounter)
				condition := fmt.Sprintf("%s LIKE $%d", currentField, generalParamCounter)
				addCondition(condition)
				normalized := strings.ToLower(norm.NFC.String(tokenData.tValue))
				queryParams = append(queryParams, "%"+normalized+"%")
				queryEqParams = append(queryEqParams, normalized)
				generalParamCounter++ // Increase the JSON parameter counter
			} else {
				// Handle non-JSON field value
				var conditions []string
				for _, field := range defaultFields {
					condition := fmt.Sprintf("LOWER(%s) LIKE $%d", field, generalParamCounter)
					conditions = append(conditions, condition)
				}
				combinedCondition := "(" + strings.Join(conditions, " OR ") + ")"
				addCondition(combinedCondition)
				normalized := strings.ToLower(norm.NFC.String(tokenData.tValue))
				queryParams = append(queryParams, "%"+normalized+"%")
				queryEqParams = append(queryEqParams, normalized)
				generalParamCounter++ // Increase the parameter counter for general fields
			}
		}
	}

	// Add a separate group for keyword conditions (only use the first parameter set for keywords)
	var keywordConditions []string
	for i := 1; i < generalParamCounter; i++ {
		queryParams = append(queryParams, queryEqParams[i-1])
		keywordCondition := fmt.Sprintf("k.keyword = $%d", len(queryParams))
		keywordConditions = append(keywordConditions, keywordCondition)
	}

	// Append the keyword group at the end
	if len(keywordConditions) > 0 {
		keywordGroup := "(" + strings.Join(keywordConditions, " OR ") + ")"
		queryParts = append(queryParts, []string{keywordGroup})
	}
	if len(queryParts) == 0 {
		return ParsedQuery{}, errors.New("no valid query provided")
	}

	// Build the combined query
	var combinedQuery string
	switch strings.ToLower(strings.TrimSpace(parsingType)) {
	case "self-contained":
		combinedQuery = queryBody
	case "combined":
		combinedQuery = buildCombinedQuery(queryBody, queryParts)
	default:
		// Default to "combined" behavior
		combinedQuery = buildCombinedQuery(queryBody, queryParts)
	}

	// Explicit API pagination parameters take precedence over embedded
	// modifiers and parser defaults. Normalize the effective page window before
	// adding the bound SQL parameters.
	var err error
	limit, offset, err = ApplyPageOverride(limit, offset, page)
	if err != nil {
		return ParsedQuery{}, err
	}

	// Add the limit and offset to the list of parameters:
	queryParams = append(queryParams, limit, offset)

	SQLQuery.sqlQuery = combinedQuery
	SQLQuery.sqlParams = queryParams
	SQLQuery.limit = limit
	SQLQuery.offset = offset
	SQLQuery.details = details
	SQLQuery.lookAhead = page.LookAhead

	return SQLQuery, nil
}

func extractControlModifier(value, name string, current int) (string, int, error) {
	for _, separator := range []string{":", "="} {
		marker := "&" + name + separator
		if index := strings.Index(value, marker); index >= 0 {
			// A marker inside a literal URL query string or URL token belongs
			// to that URL, not to CROWler pagination controls.
			if looksLikeLiteralURLToken(value[:index]) {
				break
			}
			modifierValue := value[index+len(marker):]
			if modifierValue == "" {
				// Spaced forms (&limit: 25) are handled by the dedicated
				// token branch below.
				break
			}
			parsed, err := parseControlModifierValue(name, modifierValue)
			if err != nil {
				return value, current, err
			}
			return value[:index], parsed, nil
		}
	}
	return value, current, nil
}

func parseControlModifierValue(name, raw string) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, invalidPagination("%s modifier requires an integer value", name)
	}
	parsed, err := strconv.Atoi(raw)
	if err != nil {
		return 0, invalidPagination("%s modifier must be an integer", name)
	}
	if parsed < 0 {
		return 0, invalidPagination("%s modifier must be non-negative", name)
	}
	return parsed, nil
}

func buildCombinedQuery(queryBody string, queryParts [][]string) string {
	var combinedQuery string
	combinedQuery += queryBody
	for i, group := range queryParts {
		if len(group) == 0 {
			continue
		}

		if i > 0 {
			// Use 'OR' before the keyword group
			if i == len(queryParts)-1 {
				combinedQuery += " OR "
			} else {
				combinedQuery += " AND "
			}
		}
		// Clean up possible AND or OR at the end of the group
		if isLogicalOperator(group[len(group)-1]) {
			group = group[:len(group)-1]
		}
		combinedQuery += "(" + strings.Join(group, " ") + ")"
	}
	return combinedQuery
}

// Helper function to determine if a string is a logical operator
func isLogicalOperator(op string) bool {
	return op == "AND" || op == "OR"
}
