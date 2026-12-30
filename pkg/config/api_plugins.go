// Copyright 2026 Paolo Fabio Zaino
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

package config

import cmn "github.com/pzaino/thecrowler/v2/pkg/common"

// UnmarshalYAML decodes the canonical api.plugins.allow property and retains
// backward compatibility with the historical api.plugins.allowed property.
// When both are present, the legacy property takes precedence exactly as the
// previous runtime did, including an explicit empty list, and the two lists
// are never merged. A warning records the conflicting configuration.
func (p *APIPlugins) UnmarshalYAML(unmarshal func(interface{}) error) error {
	type plain APIPlugins
	decoded := plain(*p)
	if err := unmarshal(&decoded); err != nil {
		return err
	}
	var raw map[string]interface{}
	if err := unmarshal(&raw); err != nil {
		return err
	}
	_, hasAllow := raw["allow"]
	_, hasAllowed := raw["allowed"]
	if hasAllowed {
		var legacy struct {
			Allowed []string `yaml:"allowed"`
		}
		if err := unmarshal(&legacy); err != nil {
			return err
		}
		if hasAllow {
			cmn.DebugMsg(cmn.DbgLvlWarn,
				"api.plugins: warning: conflicting \"allow\" and legacy \"allowed\" configuration; legacy \"allowed\" takes precedence and the lists are not merged")
		}
		decoded.Allowed = legacy.Allowed
	}
	*p = APIPlugins(decoded)
	return nil
}
