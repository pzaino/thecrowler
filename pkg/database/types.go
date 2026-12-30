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

// Package database is responsible for handling the database
// setup, configuration and abstraction.
package database

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
)

const (
	// DBPostgresStr represents the PostgreSQL label
	DBPostgresStr = "postgres"
	// DBSQLiteStr represents the SQLite label
	DBSQLiteStr = "sqlite3"
	// DBMySQLStr represents the MySQL label
	DBMySQLStr = "mysql"
)

// TxHandler is a wrapper around the sql.Tx type.
type TxHandler struct {
	sql.Tx
}

// Source represents the structure of the Sources table
// for a record we have decided we need to crawl.
// Id represents the unique identifier of the source.
// URL represents the URL of the source.
// Restricted indicates whether the crawling has to be restricted to the source domain or not.
// Flags represents additional flags associated with the source.
type Source struct {
	// ID is the unique identifier of the source.
	ID uint64
	// UID is the SHA-256 identifier derived from the normalized source name and URL.
	UID string
	// Priority (optional) is the priority of the source, used for scheduling.
	Priority string
	// Category (optional) is the category of the source.
	CategoryID uint64
	// Name (optional) is the name of the source.
	Name string
	// UsrID (optional) is the user identifier of the source.
	UsrID uint64
	// URL is the URL of the source.
	URL string
	// Restricted indicates whether the crawling has to be restricted to the source domain or not.
	Restricted uint
	// Flags represents additional flags associated with the source.
	Flags uint
	// Config is a JSON object containing the configuration for the source.
	Config *json.RawMessage // we use json.RawMessage to avoid unmarshalling the JSON object
	// Enabled/Disabled indicates whether the source is enabled or disabled.
	Disabled bool

	// The following fields are not stored in the database but are used internally.
	Status int

	// SubPriority controls ordering within a priority group.
	// Higher values are claimed before lower values.
	SubPriority int
}

// GetConfigMap unmarshals the raw JSON Config into a map for flexible lookup.
func (s *Source) GetConfigMap() (map[string]interface{}, error) {
	if s.Config == nil {
		return nil, fmt.Errorf("source config is nil")
	}

	var cfg map[string]interface{}
	if err := json.Unmarshal(*s.Config, &cfg); err != nil {
		return nil, fmt.Errorf("failed to unmarshal source config: %w", err)
	}
	return cfg, nil
}

const (
	website = "website"
)

// GetSourceType returns the source type ("website", "api", "file", "db") from Config.
// If missing or invalid, defaults to "website" for backward compatibility.
func (s *Source) GetSourceType() string {
	cfg, err := s.GetConfigMap()
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "GetSourceType: %v", err)
		return website
	}

	crawlingCfgRaw, ok := cfg["crawling_config"]
	if !ok {
		return website
	}
	crawlingCfg, ok := crawlingCfgRaw.(map[string]interface{})
	if !ok {
		return website
	}

	st, ok := crawlingCfg["source_type"].(string)
	if !ok || st == "" {
		return website
	}

	return strings.ToLower(strings.TrimSpace(st))
}

// GetSourceName safely extracts the source_name field from the config if present.
func (s *Source) GetSourceName() string {
	cfg, err := s.GetConfigMap()
	if err != nil {
		return ""
	}
	if name, ok := cfg["source_name"].(string); ok {
		return name
	}
	return ""
}

// IsAPI tells whether the source type is 'api' or general 'data'.
func (s *Source) IsAPI() bool {
	st := s.GetSourceType()
	return st == "api" || st == "data"
}

// Event represents the structure of the Events table
type Event struct {
	// Action is FOR event handling (internal use only!)
	Action string
	// ID is the unique identifier of the event.
	ID string `json:"event_sha256" yaml:"event_sha256"` // sha256 hash
	// CreatedAt is the creation timestamp of the event.
	CreatedAt string `json:"event_created_at" yaml:"event_created_at"`
	// LastUpdatedAt is the last update timestamp of the event.
	LastUpdatedAt string `json:"event_last_updated_at" yaml:"event_last_updated_at"`
	// SourceID is the unique identifier of the source.
	SourceID uint64 `json:"source_id" yaml:"source_id"`
	// Type is the type of the event.
	Type string `json:"event_type" yaml:"event_type"`
	// Severity is the severity of the event.
	Severity string `json:"event_severity" yaml:"event_severity"`
	// Timestamp is the timestamp of the event.
	Timestamp string `json:"event_timestamp" yaml:"event_timestamp"`
	// ExpiresAt is the expiration timestamp of the event.
	ExpiresAt string `json:"event_expires_at" yaml:"event_expires_at"`
	// Details is the details of the event.
	Details map[string]interface{} `json:"details" yaml:"details"`
}

// UnmarshalJSON decodes an event envelope while preserving the established
// typed field types and applying the shared numerical compatibility policy to
// the arbitrary Details map. Ordinary compatible numbers remain float64 for
// existing event consumers; unsafe identifiers and storage-incompatible tokens
// are preserved as their exact original strings.
func (e *Event) UnmarshalJSON(data []byte) error {
	if e == nil {
		return fmt.Errorf("cannot unmarshal event into nil receiver")
	}
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		*e = Event{}
		return nil
	}
	type eventEnvelope struct {
		Action        string          `json:"Action"`
		ID            string          `json:"event_sha256"`
		CreatedAt     string          `json:"event_created_at"`
		LastUpdatedAt string          `json:"event_last_updated_at"`
		SourceID      uint64          `json:"source_id"`
		Type          string          `json:"event_type"`
		Severity      string          `json:"event_severity"`
		Timestamp     string          `json:"event_timestamp"`
		ExpiresAt     string          `json:"event_expires_at"`
		Details       json.RawMessage `json:"details"`
	}
	var envelope eventEnvelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		return err
	}
	details, err := decodeEventDetailsJSON(envelope.Details)
	if err != nil {
		return err
	}
	*e = Event{
		Action:        envelope.Action,
		ID:            envelope.ID,
		CreatedAt:     envelope.CreatedAt,
		LastUpdatedAt: envelope.LastUpdatedAt,
		SourceID:      envelope.SourceID,
		Type:          envelope.Type,
		Severity:      envelope.Severity,
		Timestamp:     envelope.Timestamp,
		ExpiresAt:     envelope.ExpiresAt,
		Details:       details,
	}
	return nil
}

func decodeEventDetailsJSON(raw json.RawMessage) (map[string]interface{}, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	decoded, err := cmn.DecodeJSONUseNumber(trimmed)
	if err != nil {
		return nil, fmt.Errorf("failed to decode event details: %w", err)
	}
	object, ok := decoded.(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("event details must be a JSON object")
	}
	converted, _ := normalizeEventDetailsForConsumers(object).(map[string]interface{})
	return converted, nil
}

func normalizeEventDetailsForConsumers(value interface{}) interface{} {
	switch typed := value.(type) {
	case json.Number:
		if parsed, err := cmn.JSONNumberFloat64(typed); err == nil {
			return parsed
		}
		return typed.String()
	case map[string]interface{}:
		for key, item := range typed {
			typed[key] = normalizeEventDetailsForConsumers(item)
		}
		return typed
	case []interface{}:
		for index, item := range typed {
			typed[index] = normalizeEventDetailsForConsumers(item)
		}
		return typed
	default:
		return value
	}
}

// DefaultSourceCfgJSON is the default configuration for a source in JSON format.
var DefaultSourceCfgJSON = []byte(`{"config":"default"}`)

// DefaultSourceCfgRaw is the default configuration for a source.
var DefaultSourceCfgRaw = json.RawMessage(DefaultSourceCfgJSON)
