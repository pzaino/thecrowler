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

package crawler

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	rs "github.com/pzaino/thecrowler/v2/pkg/ruleset"
)

// processCustomJS executes a configured JavaScript plugin for scraper post-processing.
func processCustomJS(ctx *ProcessContext, step *rs.PostProcessingStep, data *[]byte) error {
	var err error

	// Safely retrieve the JS plugin
	pluginNameRaw, exists := step.Details["plugin_name"]
	if !exists {
		return fmt.Errorf("plugin_name not specified in step details")
	}

	pluginName, isString := pluginNameRaw.(string)
	if !isString {
		return fmt.Errorf("plugin_name is not a valid string")
	}

	plugin, exists := ctx.re.JSPlugins.GetPlugin(pluginName)
	if !exists {
		return fmt.Errorf("plugin '%s' not found", pluginName)
	}

	// Convert the jsonData byte slice to a map without losing numeric tokens.
	jsonData := *data
	jsonDataMap, err := decodeJSONObject(jsonData)
	if err != nil {
		return fmt.Errorf("error unmarshalling jsonData for plugin `%s`: %v", pluginName, err)
	}

	// Prepare script parameters. Safe json.Number values are converted to
	// float64 for the JavaScript runtime; unsafe identifiers were already
	// preserved as exact strings by the shared numerical policy.
	params := make(map[string]interface{})
	params["json_data"] = scriptReadyJSONValue(jsonDataMap)

	// Check if we have a valid webdriver
	params["currentURL"] = ""
	if ctx.wd != nil {
		// Get the current URL
		cmn.DebugMsg(cmn.DbgLvlDebug3, "Getting current URL for plugin `%s`", pluginName)
		params["currentURL"], err = ctx.wd.CurrentURL()
		if err != nil {
			params["currentURL"] = ""
		}
	}

	// Get JSON object "meta_data" from ctx.source.Config raw JSON object (*json.RawMessage)
	var metaData map[string]interface{}
	if ctx != nil && ctx.source != nil && ctx.source.Config != nil {
		if configMap, decodeErr := decodeJSONObject(*ctx.source.Config); decodeErr != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "Error unmarshalling config for plugin `%s`: %v", pluginName, decodeErr)
		} else if configMap["meta_data"] != nil {
			cmn.DebugMsg(cmn.DbgLvlDebug3, "Processing meta_data for plugin `%s`: %v", pluginName, configMap["meta_data"])
			metaData, _ = configMap["meta_data"].(map[string]interface{})
		}
	}
	params["meta_data"] = scriptReadyJSONValue(metaData)
	if ctx.crowlerMeta == nil {
		ctx.crowlerMeta = NewCrowlerMetaFromSource(ctx.source, ctx.srcCfg)
	}
	ctx.crowlerMeta.EnsureSourceUID(ctx.source)
	params["crowler_meta"] = ctx.crowlerMeta

	// Safely extract and add "parameters" from Details map
	if step.Details != nil {
		if step.Details["parameters"] != nil {
			parametersRaw := step.Details["parameters"] // Extract parameters from Details
			// transform parametersRaw to a map[string]interface{}
			parametersMap := cmn.ConvertInfToMap(parametersRaw)
			if parametersMap != nil {
				cmn.DebugMsg(cmn.DbgLvlDebug4, "Processing parameters for plugin `%s`: %v", pluginName, step.Details["parameters"])
				for k, v := range parametersMap {
					// Check if v is a string first:
					if str, ok := v.(string); ok {
						str = strings.TrimSpace(str)
						// Check if the value is a request to the KVStore (aka check if the value is between {{ and }})
						if strings.HasPrefix(str, "{{") && strings.HasSuffix(str, "}}") {
							// Extract the key from the value
							key := str[2 : len(str)-2]
							key = strings.TrimSpace(key)
							// Get the value from the KVStore
							v, _, err = cmn.KVStore.Get(key, ctx.GetContextID())
							if err != nil {
								if cmn.KVSErrorIsKeyNotFound(err) {
									cmn.DebugMsg(cmn.DbgLvlDebug2, "Plugin `%s` required key not found in KVStore, did you create it? %v", pluginName, err)
									v = ""
								} else {
									cmn.DebugMsg(cmn.DbgLvlError, "getting value from KVStore for plugin `%s`: %v", pluginName, err)
								}
							} else {
								cmn.DebugMsg(cmn.DbgLvlDebug5, "Value from KVStore for plugin `%s` and key '%s': %v", pluginName, k, v)
							}
						} else if strings.HasPrefix(str, "${") && strings.HasSuffix(str, "}") {
							// We need to interpolate the value (it's an ENV variable)
							key := str[2 : len(str)-1]
							key = strings.TrimSpace(key)
							// Get the value of the ENV variable
							v = os.Getenv(key)
							if v == "" {
								cmn.DebugMsg(cmn.DbgLvlError, "ENV variable for plugin `%s` '%s' not found", pluginName, key)
							} else {
								cmn.DebugMsg(cmn.DbgLvlDebug5, "Value from ENV for plugin `%s` and key '%s': %v", pluginName, k, v)
							}
						}
					}
					if k != "" {
						params[k] = v
					}
				}
			}
		}
	}

	// Execute the plugin
	var value interface{}
	value, err = plugin.Execute(&ctx.wd, ctx.db, ctx.config.Plugins.PluginsTimeout, params)
	if err != nil {
		return fmt.Errorf("error executing plugin `%s`: %v", pluginName, err)
	}

	// Validate the plugin result
	switch v := value.(type) {
	case map[string]interface{}:
		if len(v) == 0 {
			return nil
		}
		normalized, normalizeErr := cmn.NormalizeJSONValue(v)
		if normalizeErr != nil {
			return fmt.Errorf("marshalling plugin `%s` output to JSON: %v", pluginName, normalizeErr)
		}
		jsonResult, err := json.Marshal(normalized)
		if err != nil {
			return fmt.Errorf("marshalling plugin `%s` output to JSON: %v", pluginName, err)
		}
		if jsonResult != nil && !isEmptyPluginJSONDocument(jsonResult) {
			*data = jsonResult
		}

	case string:
		// Validate if the string is JSON
		jsonResult, normalizeErr := cmn.NormalizeJSONDocumentString(strings.TrimSpace(v))
		if normalizeErr != nil {
			return fmt.Errorf("plugin `%s` returned an invalid JSON string", pluginName)
		}
		if !isEmptyPluginJSONDocument([]byte(jsonResult)) {
			*data = []byte(jsonResult)
		}

	default:
		return fmt.Errorf("plugin `%s` returned an unsupported type: %T", pluginName, v)
	}

	//cmn.DebugMsg(cmn.DbgLvlDebug3, "Received data from custom JS plugin: %s", string(*data))
	return nil
}

func isEmptyPluginJSONDocument(data []byte) bool {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		return true
	}
	document, err := decodeJSONObject([]byte(trimmed))
	return err == nil && len(document) == 0
}

// scriptReadyJSONValue converts normalized json.Number values to float64 for
// the embedded JavaScript runtime. Only exactly representable tokens remain
// json.Number after normalization, so this cannot round a preserved identifier;
// unsafe tokens are already strings.
func scriptReadyJSONValue(value interface{}) interface{} {
	switch typed := value.(type) {
	case json.Number:
		if parsed, err := strconv.ParseFloat(typed.String(), 64); err == nil {
			return parsed
		}
		return typed.String()
	case map[string]interface{}:
		out := make(map[string]interface{}, len(typed))
		for key, item := range typed {
			out[key] = scriptReadyJSONValue(item)
		}
		return out
	case []interface{}:
		out := make([]interface{}, len(typed))
		for index, item := range typed {
			out[index] = scriptReadyJSONValue(item)
		}
		return out
	default:
		return value
	}
}
