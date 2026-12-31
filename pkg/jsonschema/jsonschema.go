// Package jsonschema provides the Draft-07 JSON Schema validation used by
// CROWler.
//
// It wraps github.com/santhosh-tekuri/jsonschema/v6 and preserves the small
// validation surface historically provided by github.com/qri-io/jsonschema:
// compiling a schema from JSON, validating JSON documents into a slice of
// KeyError values, and the Must helper used by command-line tools.
package jsonschema

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	sjs "github.com/santhosh-tekuri/jsonschema/v6"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

const (
	schemaResourceURL      = "mem:///crowler/schema.json"
	maxKeywordErrStringLen = 20
)

var defaultPrinter = message.NewPrinter(language.English)

// KeyError describes one schema validation failure.
type KeyError struct {
	// PropertyPath is the JSON Pointer path to the invalid instance value.
	PropertyPath string `json:"propertyPath,omitempty"`
	// InvalidValue is the value that failed validation.
	InvalidValue interface{} `json:"invalidValue,omitempty"`
	// Message is a human-readable description of the failure.
	Message string `json:"message"`
}

// Error implements the error interface for KeyError.
func (v KeyError) Error() string {
	if v.PropertyPath != "" && v.InvalidValue != nil {
		return fmt.Sprintf("%s: %s %s", v.PropertyPath, invalidValueString(v.InvalidValue), v.Message)
	}
	if v.PropertyPath != "" {
		return fmt.Sprintf("%s: %s", v.PropertyPath, v.Message)
	}
	return v.Message
}

func invalidValueString(data interface{}) string {
	bt, err := json.Marshal(data)
	if err != nil {
		return ""
	}
	bt = bytes.Replace(bt, []byte{'\n', '\r'}, []byte{' '}, -1)
	if len(bt) > maxKeywordErrStringLen {
		bt = append(bt[:maxKeywordErrStringLen], []byte("...")...)
	}
	return string(bt)
}

// Schema is a compiled JSON Schema document.
//
// A Schema is safe for concurrent validation after compilation. Its zero value
// is an empty schema that must be populated with UnmarshalJSON before use.
type Schema struct {
	raw      []byte
	compiled *sjs.Schema
}

// UnmarshalJSON compiles a JSON Schema document.
//
// The default dialect is Draft-07 so property-only subschemas extracted from
// the repository's Draft-07 documents retain Draft-07 keyword semantics. Format
// assertions are enabled to preserve CROWler's established validation
// behaviour.
func (s *Schema) UnmarshalJSON(data []byte) error {
	if s == nil {
		return errors.New("jsonschema: UnmarshalJSON on nil Schema")
	}
	doc, err := sjs.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("error parsing JSON schema: %w", err)
	}
	compiler := sjs.NewCompiler()
	compiler.DefaultDraft(sjs.Draft7)
	compiler.AssertFormat()
	if err := compiler.AddResource(schemaResourceURL, doc); err != nil {
		return fmt.Errorf("error adding JSON schema resource: %w", err)
	}
	compiled, err := compiler.Compile(schemaResourceURL)
	if err != nil {
		return fmt.Errorf("error compiling JSON schema: %w", err)
	}
	s.raw = append([]byte(nil), data...)
	s.compiled = compiled
	return nil
}

// MarshalJSON returns the source JSON Schema document.
func (s Schema) MarshalJSON() ([]byte, error) {
	if len(s.raw) == 0 {
		return []byte("{}"), nil
	}
	return append([]byte(nil), s.raw...), nil
}

// ValidateBytes validates one JSON document against the compiled schema.
//
// Ordinary schema violations are returned as a non-empty KeyError slice with a
// nil error. Malformed instance JSON and operational validation failures are
// returned as errors.
func (s *Schema) ValidateBytes(ctx context.Context, data []byte) ([]KeyError, error) {
	if s == nil || s.compiled == nil {
		return nil, errors.New("jsonschema: schema is not compiled")
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	doc, err := sjs.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("error parsing JSON bytes: %w", err)
	}
	err = s.compiled.Validate(doc)
	if err == nil {
		return nil, nil
	}
	var validationErr *sjs.ValidationError
	if !errors.As(err, &validationErr) {
		return nil, err
	}
	return flattenValidationError(validationErr, doc), nil
}

// Must compiles a JSON Schema document and panics on failure.
func Must(schema string) *Schema {
	compiled := &Schema{}
	if err := compiled.UnmarshalJSON([]byte(schema)); err != nil {
		panic(fmt.Sprintf("jsonschema: Must: %v", err))
	}
	return compiled
}

func flattenValidationError(root *sjs.ValidationError, doc interface{}) []KeyError {
	issues := make([]KeyError, 0, 4)
	var walk func(err *sjs.ValidationError)
	walk = func(err *sjs.ValidationError) {
		if err == nil {
			return
		}
		if len(err.Causes) == 0 {
			issues = append(issues, keyErrorFromValidation(err, doc))
			return
		}
		for _, cause := range err.Causes {
			walk(cause)
		}
	}
	walk(root)
	if len(issues) == 0 {
		issues = append(issues, keyErrorFromValidation(root, doc))
	}
	return issues
}

func keyErrorFromValidation(err *sjs.ValidationError, doc interface{}) KeyError {
	keyErr := KeyError{PropertyPath: formatInstanceLocation(err.InstanceLocation)}
	if err.ErrorKind != nil {
		keyErr.Message = err.ErrorKind.LocalizedString(defaultPrinter)
	}
	if keyErr.Message == "" {
		keyErr.Message = "schema validation failed"
	}
	if len(err.InstanceLocation) == 0 {
		keyErr.InvalidValue = doc
	} else if value, ok := valueAtLocation(doc, err.InstanceLocation); ok {
		keyErr.InvalidValue = value
	}
	return keyErr
}

func formatInstanceLocation(tokens []string) string {
	if len(tokens) == 0 {
		return "/"
	}
	var builder strings.Builder
	for _, token := range tokens {
		builder.WriteByte('/')
		token = strings.ReplaceAll(token, "~", "~0")
		token = strings.ReplaceAll(token, "/", "~1")
		builder.WriteString(token)
	}
	return builder.String()
}

func valueAtLocation(doc interface{}, tokens []string) (interface{}, bool) {
	current := doc
	for _, token := range tokens {
		switch node := current.(type) {
		case map[string]interface{}:
			next, ok := node[token]
			if !ok {
				return nil, false
			}
			current = next
		case []interface{}:
			index, err := strconv.Atoi(token)
			if err != nil || index < 0 || index >= len(node) {
				return nil, false
			}
			current = node[index]
		default:
			return nil, false
		}
	}
	return current, true
}
