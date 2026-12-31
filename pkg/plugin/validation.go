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

package plugin

import (
	"fmt"
	"strings"

	"github.com/robertkrimen/otto"
)

// MaxPluginSourceBytes is the maximum accepted JavaScript plugin source size.
const MaxPluginSourceBytes = 1 << 20

// ValidatePluginScript performs syntax and metadata validation without
// executing the uploaded script. It is intended for untrusted upload
// boundaries where evaluating top-level code would be unsafe.
func ValidatePluginScript(script string) error {
	if len(script) == 0 {
		return fmt.Errorf("plugin source is empty")
	}
	if len(script) > MaxPluginSourceBytes {
		return fmt.Errorf("plugin source is too large")
	}
	if strings.ContainsRune(script, '\x00') {
		return fmt.Errorf("plugin source contains invalid bytes")
	}
	vm := otto.New()
	if _, err := vm.Compile("uploaded-plugin.js", script); err != nil {
		return fmt.Errorf("invalid JavaScript syntax: %w", err)
	}
	metadataType := ""
	for _, line := range extractMetadataCommentLines(script) {
		key, value, ok := parseMetadataKV(strings.TrimSpace(line))
		if !ok || key != "type" {
			continue
		}
		metadataType = strings.ToLower(strings.TrimSpace(value))
		switch metadataType {
		case vdiPlugin, enginePlugin, eventPlugin, apiPlugin, libPlugin, testPlugin:
		default:
			return fmt.Errorf("plugin metadata type is invalid")
		}
	}
	plugin := NewJSPlugin(script)
	if strings.TrimSpace(plugin.Name) == "" {
		return fmt.Errorf("plugin metadata name is required")
	}
	if plugin.API != nil && plugin.API.EndPoint != "" &&
		!strings.HasPrefix(plugin.API.EndPoint, "/") {
		return fmt.Errorf("API plugin endpoint must start with '/'")
	}
	if metadataType == apiPlugin {
		if plugin.API == nil || strings.TrimSpace(plugin.API.EndPoint) == "" ||
			len(plugin.API.Methods) == 0 {
			return fmt.Errorf("API plugin requires api_endpoint and api_methods")
		}
	}
	return nil
}
