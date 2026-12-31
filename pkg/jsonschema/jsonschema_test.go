package jsonschema

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func compileTestSchema(t *testing.T, raw string) *Schema {
	t.Helper()
	schema := &Schema{}
	if err := schema.UnmarshalJSON([]byte(raw)); err != nil {
		t.Fatalf("compile schema: %v", err)
	}
	return schema
}

func TestAdditionalPropertiesDoesNotAcceptNestedPropertyNames(t *testing.T) {
	schema := compileTestSchema(t, `{
		"$schema": "http://json-schema.org/draft-07/schema#",
		"type": "object",
		"properties": {
			"a": {
				"type": "object",
				"properties": {
					"b": {"type": "number"}
				}
			}
		},
		"additionalProperties": false
	}`)

	valid := []byte(`{"a":{"b":1}}`)
	if issues, err := schema.ValidateBytes(context.Background(), valid); err != nil || len(issues) != 0 {
		t.Fatalf("valid nested object rejected: issues=%v err=%v", issues, err)
	}

	// GO-2026-6941: the nested "b" must not mark the root "b" as evaluated.
	invalid := []byte(`{"a":{"b":1},"b":1}`)
	issues, err := schema.ValidateBytes(context.Background(), invalid)
	if err != nil {
		t.Fatalf("validate invalid document: %v", err)
	}
	if len(issues) == 0 {
		t.Fatal("root additional property sharing a nested property name was accepted")
	}
	foundPath := false
	for _, issue := range issues {
		if issue.PropertyPath == "/" && strings.Contains(issue.Message, "b") {
			foundPath = true
		}
	}
	if !foundPath {
		t.Fatalf("additionalProperties failure missing root path/message: %v", issues)
	}
}

func TestDraft07KeywordCompatibility(t *testing.T) {
	schema := compileTestSchema(t, `{
		"$schema": "http://json-schema.org/draft-07/schema#",
		"type": "object",
		"definitions": {
			"endpoint": {"type": "string", "format": "uri"}
		},
		"properties": {
			"url": {"$ref": "#/definitions/endpoint"},
			"kind": {"type": "string", "enum": ["one", "two"]},
			"mode": {
				"type": "object",
				"properties": {"enabled": {"type": "boolean"}},
				"if": {"properties": {"enabled": {"const": true}}, "required": ["enabled"]},
				"then": {"required": ["target"]},
				"else": {"not": {"required": ["target"]}}
			},
			"legacy": {"type": "string"},
			"modern": {"type": "string"},
			"items": {
				"type": "array",
				"items": [{"type": "string"}, {"type": "integer"}],
				"additionalItems": false,
				"contains": {"type": "integer"}
			}
		},
		"dependencies": {
			"legacy": ["modern"]
		},
		"additionalProperties": false
	}`)

	valid := []byte(`{
		"url": "https://example.test/path",
		"kind": "one",
		"mode": {"enabled": true, "target": "x"},
		"legacy": "old",
		"modern": "new",
		"items": ["a", 2]
	}`)
	if issues, err := schema.ValidateBytes(context.Background(), valid); err != nil || len(issues) != 0 {
		t.Fatalf("valid Draft-07 document rejected: issues=%v err=%v", issues, err)
	}

	invalidDocuments := map[string]string{
		"invalid uri format":  `{"url":"not a uri"}`,
		"conditional then":    `{"mode":{"enabled":true}}`,
		"conditional else":    `{"mode":{"enabled":false,"target":"x"}}`,
		"dependency":          `{"legacy":"old"}`,
		"tuple items":         `{"items":["a",2,3]}`,
		"contains":            `{"items":["a","b"]}`,
		"additional property": `{"unknown":true}`,
	}
	for name, document := range invalidDocuments {
		t.Run(name, func(t *testing.T) {
			issues, err := schema.ValidateBytes(context.Background(), []byte(document))
			if err != nil {
				t.Fatalf("validate %s: %v", name, err)
			}
			if len(issues) == 0 {
				t.Fatalf("invalid document accepted: %s", document)
			}
		})
	}
}

func TestValidateBytesReportsJSONPointerPathAndError(t *testing.T) {
	schema := compileTestSchema(t, `{
		"type": "object",
		"properties": {
			"jobs": {
				"type": "array",
				"items": {
					"type": "object",
					"properties": {"name": {"type": "string"}},
					"required": ["name"]
				}
			}
		}
	}`)
	issues, err := schema.ValidateBytes(context.Background(), []byte(`{"jobs":[{"name":7}]}`))
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	if len(issues) != 1 {
		t.Fatalf("issues = %#v, want one", issues)
	}
	issue := issues[0]
	if issue.PropertyPath != "/jobs/0/name" {
		t.Fatalf("PropertyPath = %q, want /jobs/0/name", issue.PropertyPath)
	}
	if issue.Message == "" {
		t.Fatal("Message is empty")
	}
	if !strings.Contains(issue.Error(), "/jobs/0/name") {
		t.Fatalf("KeyError.Error() = %q, want property path", issue.Error())
	}
}

func TestValidateBytesMalformedJSONAndCancellation(t *testing.T) {
	schema := compileTestSchema(t, `{"type":"object"}`)

	if _, err := schema.ValidateBytes(context.Background(), []byte(`{"unterminated":`)); err == nil ||
		!strings.Contains(err.Error(), "error parsing JSON bytes") {
		t.Fatalf("malformed JSON error = %v", err)
	}
	if _, err := schema.ValidateBytes(context.Background(), []byte(`{} {}`)); err == nil {
		t.Fatal("trailing JSON document was accepted")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := schema.ValidateBytes(ctx, []byte(`{}`)); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled context error = %v, want context.Canceled", err)
	}
}

func TestSchemaCompilationAndRoundTrip(t *testing.T) {
	raw := `{"$schema":"http://json-schema.org/draft-07/schema#","type":"object","required":["name"]}`
	schema := compileTestSchema(t, raw)
	encoded, err := schema.MarshalJSON()
	if err != nil {
		t.Fatalf("marshal schema: %v", err)
	}
	reloaded := &Schema{}
	if err := reloaded.UnmarshalJSON(encoded); err != nil {
		t.Fatalf("reload schema: %v", err)
	}
	if issues, err := reloaded.ValidateBytes(context.Background(), []byte(`{"name":"ok"}`)); err != nil || len(issues) != 0 {
		t.Fatalf("reloaded schema rejected valid document: issues=%v err=%v", issues, err)
	}

	if err := (&Schema{}).UnmarshalJSON([]byte(`{"type":"not-a-type"}`)); err == nil {
		t.Fatal("invalid schema type was accepted")
	}
	if err := (&Schema{}).UnmarshalJSON([]byte(`{"type":"string","pattern":"("}`)); err == nil {
		t.Fatal("invalid schema regex was accepted")
	}
	if _, err := (&Schema{}).ValidateBytes(context.Background(), []byte(`{}`)); err == nil {
		t.Fatal("uncompiled schema accepted validation")
	}
}

func TestMustPanicsOnInvalidSchema(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("Must did not panic on invalid schema")
		}
	}()
	Must(`{"type":`)
}
