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
	"errors"
	"strings"

	"github.com/go-auxiliaries/selenium"
)

// isWebDriverSessionUnavailable classifies a session that cannot be used for
// further commands. The structured W3C error code is preferred; text matching
// is retained only as a narrow fallback for older/legacy drivers.
func isWebDriverSessionUnavailable(err error) bool {
	if err == nil {
		return false
	}
	var seleniumErr *selenium.Error
	if errors.As(err, &seleniumErr) {
		switch strings.ToLower(strings.TrimSpace(seleniumErr.Err)) {
		case "invalid session id", "no such session", "session deleted", "session not created":
			return true
		}
	}
	message := strings.ToLower(strings.TrimSpace(err.Error()))
	return strings.Contains(message, "invalid session id") ||
		strings.Contains(message, "unable to find session with id") ||
		strings.Contains(message, "no such session") ||
		strings.Contains(message, "session deleted")
}
