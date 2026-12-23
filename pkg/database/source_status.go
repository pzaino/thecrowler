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

package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
)

// SourceStatusRow represents the source status fields exposed by status lookups.
type SourceStatusRow struct {
	SourceID      uint64
	SourceUID     string
	URL           sql.NullString
	Status        sql.NullString
	Priority      sql.NullString
	SubPriority   int
	Engine        sql.NullString
	CreatedAt     sql.NullString
	LastUpdatedAt sql.NullString
	LastCrawledAt sql.NullString
	LastError     sql.NullString
	LastErrorAt   sql.NullString
	Restricted    int
	Disabled      bool
	Flags         int
	Config        cfg.SourceConfig
	EmailStatus   *SourceEmailStatusRow
}

// SourceEmailStatusRow is a source-level, privacy-safe summary of durable email
// ingestion state. Cursor values, mailbox identifiers, raw errors, message
// content, and credentials are deliberately excluded.
type SourceEmailStatusRow struct {
	ListenerStatus        string
	LastSynchronizedAt    sql.NullString
	MailboxCount          uint64
	CheckpointedMailboxes uint64
	HasTokenCursor        bool
	HasHistoryCursor      bool
	HasUIDCursor          bool
	ProcessedCount        uint64
	FailedCount           uint64
	LastErrorCategory     string
}

// SourceStatusPage is one bounded page of source status rows. HasMore is
// determined from a single lightweight look-ahead row before email-status
// enrichment runs for the selected page only.
type SourceStatusPage struct {
	Rows    []SourceStatusRow
	HasMore bool
}

const sourceStatusSelect = `
	SELECT source_id,
	       source_uid,
	       url,
	       status,
	       priority,
		   sub_priority,
	       engine,
	       created_at,
	       last_updated_at,
	       last_crawled_at,
	       last_error,
	       last_error_at,
	       restricted,
	       disabled,
	       flags,
	       config
	FROM Sources`

// GetSourceStatusByUID retrieves the source status row matching sourceUID.
func GetSourceStatusByUID(db *Handler, sourceUID string) ([]SourceStatusRow, error) {
	return GetSourceStatusByUIDContext(context.Background(), db, sourceUID)
}

// GetSourceStatusByUIDContext retrieves the source status using ctx.
func GetSourceStatusByUIDContext(ctx context.Context, db *Handler, sourceUID string) ([]SourceStatusRow, error) {
	if db == nil || *db == nil {
		return nil, fmt.Errorf("database handler is nil")
	}

	query := sourceStatusSelect + "\n\tWHERE source_uid = " + sourceStatusPlaceholder(db)
	rows, err := (*db).QueryContext(ctx, query, sourceUID)
	if err != nil {
		return nil, fmt.Errorf("failed to retrieve source status by UID: %w", err)
	}
	defer rows.Close() //nolint:errcheck // We can't check return value on defer

	statuses, err := scanSourceStatusRows(rows)
	if err != nil {
		return nil, err
	}
	if err := attachSourceEmailStatuses(ctx, db, statuses); err != nil {
		return nil, err
	}
	return statuses, nil
}

// GetSourceStatusByURL retrieves source status rows matching sourceURL.
// The helper owns URL normalization so callers may pass raw user input.
func GetSourceStatusByURL(db *Handler, sourceURL string) ([]SourceStatusRow, error) {
	return GetSourceStatusByURLContext(context.Background(), db, sourceURL)
}

// GetSourceStatusByURLContext retrieves source status rows using ctx.
func GetSourceStatusByURLContext(ctx context.Context, db *Handler, sourceURL string) ([]SourceStatusRow, error) {
	_, query, args, err := sourceStatusByURLQuery(db, sourceURL)
	if err != nil {
		return nil, err
	}
	return queryUnboundedSourceStatuses(ctx, db, query, args, "retrieve source status by URL")
}

func sourceStatusByURLQuery(db *Handler, sourceURL string) (string, string, []any, error) {
	if db == nil || *db == nil {
		return "", "", nil, fmt.Errorf("database handler is nil")
	}
	normalizedURL := cmn.NormalizeURL(sourceURL)
	cmn.DebugMsg(cmn.DbgLvlDebug5, "Source URL: %s", normalizedURL)
	args := []any{"%" + normalizedURL + "%"}
	query := sourceStatusSelect + "\n\tWHERE url LIKE " + sourceStatusPlaceholderAt(db, len(args)) + "\n\tORDER BY source_id ASC"
	return normalizedURL, query, args, nil
}

// GetSourceStatusByURLPageContext returns one bounded page ordered by source_id.
// Pagination is applied in SQL before email enrichment and only selected rows
// are enriched.
func GetSourceStatusByURLPageContext(ctx context.Context, db *Handler, sourceURL string, limit, offset int) (SourceStatusPage, error) {
	_, query, args, err := sourceStatusByURLQuery(db, sourceURL)
	if err != nil {
		return SourceStatusPage{}, err
	}
	return querySourceStatusPage(ctx, db, query, args, limit, offset, "retrieve source status by URL")
}

// ListSourceStatusesByURLFilter retrieves source status rows whose URL contains urlFilter.
// The filter is applied directly as a SQL LIKE contains match.
func ListSourceStatusesByURLFilter(db *Handler, urlFilter string) ([]SourceStatusRow, error) {
	return ListSourceStatusesByURLFilterContext(context.Background(), db, urlFilter)
}

// ListSourceStatusesByURLFilterContext lists filtered source statuses using ctx.
func ListSourceStatusesByURLFilterContext(ctx context.Context, db *Handler, urlFilter string) ([]SourceStatusRow, error) {
	query, args, err := sourceStatusByURLFilterQuery(db, urlFilter)
	if err != nil {
		return nil, err
	}
	return queryUnboundedSourceStatuses(ctx, db, query, args, "list source statuses by URL filter")
}

func sourceStatusByURLFilterQuery(db *Handler, urlFilter string) (string, []any, error) {
	if db == nil || *db == nil {
		return "", nil, fmt.Errorf("database handler is nil")
	}
	filter := strings.TrimSpace(urlFilter)
	args := []any{"%" + filter + "%"}
	query := sourceStatusSelect + "\n\tWHERE url LIKE " + sourceStatusPlaceholderAt(db, len(args)) + "\n\tORDER BY source_id ASC"
	return query, args, nil
}

// ListSourceStatusesByURLFilterPageContext returns one bounded filtered page.
// Pagination is applied in SQL before email enrichment.
func ListSourceStatusesByURLFilterPageContext(ctx context.Context, db *Handler, urlFilter string, limit, offset int) (SourceStatusPage, error) {
	query, args, err := sourceStatusByURLFilterQuery(db, urlFilter)
	if err != nil {
		return SourceStatusPage{}, err
	}
	return querySourceStatusPage(ctx, db, query, args, limit, offset, "list source statuses by URL filter")
}

// ListSourceStatuses retrieves all source status rows.
func ListSourceStatuses(db *Handler) ([]SourceStatusRow, error) {
	return ListSourceStatusesContext(context.Background(), db)
}

// ListSourceStatusesContext lists all source statuses using ctx.
func ListSourceStatusesContext(ctx context.Context, db *Handler) ([]SourceStatusRow, error) {
	if db == nil || *db == nil {
		return nil, fmt.Errorf("database handler is nil")
	}
	query := sourceStatusSelect + "\n\tORDER BY source_id ASC"
	return queryUnboundedSourceStatuses(ctx, db, query, []any{}, "list source statuses")
}

// ListSourceStatusesPageContext returns one bounded page of all source statuses
// ordered by source_id. Pagination is applied before email enrichment.
func ListSourceStatusesPageContext(ctx context.Context, db *Handler, limit, offset int) (SourceStatusPage, error) {
	if db == nil || *db == nil {
		return SourceStatusPage{}, fmt.Errorf("database handler is nil")
	}
	query := sourceStatusSelect + "\n\tORDER BY source_id ASC"
	return querySourceStatusPage(ctx, db, query, []any{}, limit, offset, "list source statuses")
}

func queryUnboundedSourceStatuses(ctx context.Context, db *Handler, query string, args []any, operation string) ([]SourceStatusRow, error) {
	rows, err := (*db).QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to %s: %w", operation, err)
	}
	statuses, err := scanSourceStatusRows(rows)
	if closeErr := rows.Close(); closeErr != nil && err == nil {
		err = fmt.Errorf("failed to close source status rows: %w", closeErr)
	}
	if err != nil {
		return nil, err
	}
	if err := attachSourceEmailStatuses(ctx, db, statuses); err != nil {
		return nil, err
	}
	return statuses, nil
}

func querySourceStatusPage(ctx context.Context, db *Handler, query string, args []any, limit, offset int, operation string) (SourceStatusPage, error) {
	if limit <= 0 {
		return SourceStatusPage{}, fmt.Errorf("limit must be positive")
	}
	if offset < 0 {
		return SourceStatusPage{}, fmt.Errorf("offset must be non-negative")
	}
	if limit > math.MaxInt-1 {
		return SourceStatusPage{}, fmt.Errorf("limit exceeds maximum representable value %d", math.MaxInt-1)
	}
	// One lightweight look-ahead row determines continuation without enriching
	// a row outside the selected page.
	args = append(args, limit+1)
	query += "\n\tLIMIT " + sourceStatusPlaceholderAt(db, len(args))
	args = append(args, offset)
	query += "\n\tOFFSET " + sourceStatusPlaceholderAt(db, len(args))
	rows, err := (*db).QueryContext(ctx, query, args...)
	if err != nil {
		return SourceStatusPage{}, fmt.Errorf("failed to %s: %w", operation, err)
	}
	statuses, err := scanSourceStatusRows(rows)
	if closeErr := rows.Close(); closeErr != nil && err == nil {
		err = fmt.Errorf("failed to close source status rows: %w", closeErr)
	}
	if err != nil {
		return SourceStatusPage{}, err
	}
	page := SourceStatusPage{Rows: statuses, HasMore: len(statuses) > limit}
	if page.HasMore {
		page.Rows = page.Rows[:limit]
	}
	if err := attachSourceEmailStatuses(ctx, db, page.Rows); err != nil {
		return SourceStatusPage{}, err
	}
	return page, nil
}

func sourceStatusPlaceholder(db *Handler) string {
	return sourceStatusPlaceholderAt(db, 1)
}

func sourceStatusPlaceholderAt(db *Handler, position int) string {
	switch normalizeInformationSeedDBMS((*db).DBMS()) {
	case DBMySQLStr, DBSQLiteStr:
		return "?"
	default:
		return "$" + strconv.Itoa(position)
	}
}

func scanSourceStatusRows(rows *sql.Rows) ([]SourceStatusRow, error) {
	statuses := []SourceStatusRow{}
	for rows.Next() {
		var row SourceStatusRow
		var configJSON []byte
		if err := rows.Scan(&row.SourceID, &row.SourceUID, &row.URL, &row.Status, &row.Priority, &row.SubPriority, &row.Engine, &row.CreatedAt, &row.LastUpdatedAt, &row.LastCrawledAt, &row.LastError, &row.LastErrorAt, &row.Restricted, &row.Disabled, &row.Flags, &configJSON); err != nil {
			return nil, fmt.Errorf("failed to scan source status: %w", err)
		}
		if len(configJSON) > 0 {
			if err := json.Unmarshal(configJSON, &row.Config); err != nil {
				return nil, fmt.Errorf("failed to unmarshal source status config: %w", err)
			}
		}
		statuses = append(statuses, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate source statuses: %w", err)
	}
	return statuses, nil
}

const sourceEmailStatusSelect = `
	SELECT mailbox.source_id,
	       COUNT(*) AS mailbox_count,
	       SUM(CASE WHEN mailbox.active = TRUE THEN 1 ELSE 0 END) AS active_mailbox_count,
	       MAX(mailbox.last_reconciled_at) AS last_reconciled_at,
	       MAX(mailbox.listener_healthy_at) AS listener_healthy_at,
	       MAX(CASE WHEN COALESCE(mailbox.cursor_token, '') <> '' THEN 1 ELSE 0 END) AS has_token_cursor,
	       MAX(CASE WHEN COALESCE(mailbox.cursor_history_id, '0') NOT IN ('', '0') THEN 1 ELSE 0 END) AS has_history_cursor,
	       MAX(CASE WHEN COALESCE(mailbox.cursor_uid, 0) > 0 OR COALESCE(mailbox.cursor_uid_validity, 0) > 0 THEN 1 ELSE 0 END) AS has_uid_cursor,
	       SUM(CASE WHEN COALESCE(mailbox.cursor_token, '') <> ''
	                     OR COALESCE(mailbox.cursor_history_id, '0') NOT IN ('', '0')
	                     OR COALESCE(mailbox.cursor_uid, 0) > 0
	                     OR COALESCE(mailbox.cursor_uid_validity, 0) > 0 THEN 1 ELSE 0 END) AS checkpointed_mailboxes,
	       COALESCE(messages.processed_count, 0) AS processed_count,
	       COALESCE(messages.failed_count, 0) AS failed_count
	FROM EmailMailboxState mailbox
	LEFT JOIN (
		SELECT source_id,
		       SUM(CASE WHEN disposition IN ('indexed', 'deleted', 'skipped') THEN 1 ELSE 0 END) AS processed_count,
		       SUM(CASE WHEN disposition = 'quarantined' THEN 1 ELSE 0 END) AS failed_count
		FROM EmailMessageState
		GROUP BY source_id
	) messages ON messages.source_id = mailbox.source_id`

const sourceEmailStatusGroupBy = `
	GROUP BY mailbox.source_id, messages.processed_count, messages.failed_count`

const sourceEmailLastErrorsSelect = `
	SELECT source_id, message_status
	FROM EmailMailboxState
	WHERE COALESCE(last_error, '') <> ''
	ORDER BY source_id, last_updated_at DESC`

func attachSourceEmailStatuses(ctx context.Context, db *Handler, statuses []SourceStatusRow) error {
	if len(statuses) == 0 {
		return nil
	}

	bySourceID := make(map[uint64]*SourceEmailStatusRow, len(statuses))
	sourceIDs := make([]uint64, 0, len(statuses))
	seenSourceIDs := make(map[uint64]struct{}, len(statuses))
	for _, status := range statuses {
		if _, seen := seenSourceIDs[status.SourceID]; seen {
			continue
		}
		seenSourceIDs[status.SourceID] = struct{}{}
		sourceIDs = append(sourceIDs, status.SourceID)
	}
	placeholders := make([]string, len(sourceIDs))
	emailArgs := make([]any, len(sourceIDs))
	for i, sourceID := range sourceIDs {
		placeholders[i] = sourceStatusPlaceholderAt(db, i+1)
		emailArgs[i] = sourceID
	}
	query := sourceEmailStatusSelect + "\n\tWHERE mailbox.source_id IN (" + strings.Join(placeholders, ", ") + ")" + sourceEmailStatusGroupBy
	rows, err := (*db).QueryContext(ctx, query, emailArgs...)
	if err != nil {
		return fmt.Errorf("failed to retrieve source email status: %w", err)
	}
	for rows.Next() {
		var (
			sourceID           uint64
			status             SourceEmailStatusRow
			activeMailboxCount uint64
			listenerHealthyAt  sql.NullString
			hasTokenCursor     int
			hasHistoryCursor   int
			hasUIDCursor       int
		)
		if err := rows.Scan(
			&sourceID,
			&status.MailboxCount,
			&activeMailboxCount,
			&status.LastSynchronizedAt,
			&listenerHealthyAt,
			&hasTokenCursor,
			&hasHistoryCursor,
			&hasUIDCursor,
			&status.CheckpointedMailboxes,
			&status.ProcessedCount,
			&status.FailedCount,
		); err != nil {
			_ = rows.Close()
			return fmt.Errorf("failed to scan source email status: %w", err)
		}
		status.HasTokenCursor = hasTokenCursor != 0
		status.HasHistoryCursor = hasHistoryCursor != 0
		status.HasUIDCursor = hasUIDCursor != 0
		switch {
		case activeMailboxCount == 0:
			status.ListenerStatus = "stopped"
		case listenerHealthyAt.Valid:
			status.ListenerStatus = "active"
		default:
			status.ListenerStatus = "starting"
		}
		bySourceID[sourceID] = &status
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("failed to iterate source email statuses: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("failed to close source email status rows: %w", err)
	}

	if len(bySourceID) != 0 {
		if err := attachSourceEmailErrorCategories(ctx, db, bySourceID); err != nil {
			return err
		}
	}
	for i := range statuses {
		statuses[i].EmailStatus = bySourceID[statuses[i].SourceID]
	}
	return nil
}

func attachSourceEmailErrorCategories(ctx context.Context, db *Handler, statuses map[uint64]*SourceEmailStatusRow) error {
	rows, err := (*db).QueryContext(ctx, sourceEmailLastErrorsSelect)
	if err != nil {
		return fmt.Errorf("failed to retrieve source email error categories: %w", err)
	}
	defer rows.Close() //nolint:errcheck // iteration errors are checked below

	seen := make(map[uint64]struct{}, len(statuses))
	for rows.Next() {
		var sourceID uint64
		var messageStatus sql.NullString
		if err := rows.Scan(&sourceID, &messageStatus); err != nil {
			return fmt.Errorf("failed to scan source email error category: %w", err)
		}
		status, wanted := statuses[sourceID]
		if !wanted {
			continue
		}
		if _, exists := seen[sourceID]; exists {
			continue
		}
		status.LastErrorCategory = sourceEmailErrorCategory(messageStatus.String)
		status.ListenerStatus = "degraded"
		seen[sourceID] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("failed to iterate source email error categories: %w", err)
	}
	return nil
}

func sourceEmailErrorCategory(messageStatus string) string {
	switch messageStatus {
	case "retryable_failure":
		return "transient"
	case "permanent_failure":
		return "permanent"
	default:
		return "unknown"
	}
}
