package config

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/pzaino/thecrowler/v2/pkg/jsonschema"
)

func validateMaxLinksSchemaValue(t *testing.T, schemaPath, section, field string, value int) bool {
	t.Helper()
	schemaData, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatal(err)
	}
	var schemaDocument struct {
		Properties map[string]struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(schemaData, &schemaDocument); err != nil {
		t.Fatal(err)
	}
	raw := schemaDocument.Properties[section].Properties[field]
	if len(raw) == 0 {
		t.Fatalf("schema %s %s.%s not found", schemaPath, section, field)
	}
	schema := &jsonschema.Schema{}
	if err := schema.UnmarshalJSON(raw); err != nil {
		t.Fatal(err)
	}
	issues, err := schema.ValidateBytes(context.Background(), []byte(fmt.Sprintf(`%d`, value)))
	if err != nil {
		t.Fatalf("schema validation error: %v", err)
	}
	return len(issues) == 0
}

func TestMaxLinksSchemaAllowsZeroUnlimited(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value int
		want  bool
	}{
		{name: "zero unlimited", value: 0, want: true},
		{name: "positive limit", value: 5, want: true},
		{name: "negative rejected", value: -1, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := validateMaxLinksSchemaValue(t, "../../schemas/crowler-config-schema.json", "crawler", "max_links", tc.value); got != tc.want {
				t.Fatalf("global max_links schema accepted %d = %v, want %v", tc.value, got, tc.want)
			}
		})
	}
}

func TestSourceCustomCrawlerMaxLinksSchemaAllowsZero(t *testing.T) {
	schemaData, err := os.ReadFile("../../schemas/crowler-source-config-schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schemaDocument struct {
		Properties map[string]struct {
			Properties map[string]struct {
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"properties"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(schemaData, &schemaDocument); err != nil {
		t.Fatal(err)
	}
	raw := schemaDocument.Properties["custom"].Properties["crawler"].Properties["max_links"]
	if len(raw) == 0 {
		t.Fatal("source schema custom.crawler.max_links not found")
	}
	schema := &jsonschema.Schema{}
	if err := schema.UnmarshalJSON(raw); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		value int
		want  bool
	}{{0, true}, {3, true}, {-1, false}} {
		issues, err := schema.ValidateBytes(context.Background(), []byte(fmt.Sprintf(`%d`, tc.value)))
		if err != nil {
			t.Fatal(err)
		}
		if got := len(issues) == 0; got != tc.want {
			t.Fatalf("source custom.crawler.max_links schema accepted %d = %v, want %v", tc.value, got, tc.want)
		}
	}
}

func TestMaxLinksSourceOverrideRetainsInheritAndZero(t *testing.T) {
	base := NewConfig()
	base.Crawler.MaxLinks = 10

	for _, tc := range []struct {
		name string
		raw  string
		want int
	}{
		{name: "inherit omitted", raw: `{"custom":{"crawler":{"workers":2}}}`, want: 10},
		{name: "explicit zero disables cap", raw: `{"custom":{"crawler":{"max_links":0}}}`, want: 0},
		{name: "positive override", raw: `{"custom":{"crawler":{"max_links":7}}}`, want: 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := CombineConfig(*base, json.RawMessage(tc.raw))
			if err != nil {
				t.Fatalf("CombineConfig: %v", err)
			}
			if got.Crawler.MaxLinks != tc.want {
				t.Fatalf("merged max_links = %d, want %d", got.Crawler.MaxLinks, tc.want)
			}
			if base.Crawler.MaxLinks != 10 {
				t.Fatalf("base max_links mutated to %d", base.Crawler.MaxLinks)
			}
		})
	}
}
