package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	crawler "github.com/pzaino/thecrowler/v2/pkg/crawler"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
)

func TestPerformWebObjectSearchRetrievesPersistedBrowserResponseStatus(t *testing.T) {
	const rawBrowserResponseLog = `{
		"message": {
			"method": "Network.responseReceived",
			"params": {
				"requestId": "req-main-404",
				"type": "Document",
				"response": {
					"url": "https://example.test/missing-page",
					"status": 404,
					"statusText": "Not Found",
					"headers": {"content-type": "text/html; charset=utf-8"},
					"mimeType": "text/html"
				}
			}
		}
	}`

	var logEntry crawler.PerformanceLogEntry
	if err := json.Unmarshal([]byte(rawBrowserResponseLog), &logEntry); err != nil {
		t.Fatalf("decode raw browser log: %v", err)
	}
	details, err := json.Marshal(map[string]any{
		"performance": crawler.PerformanceLog{
			LogEntries: []crawler.PerformanceLogEntry{logEntry},
		},
		"links":         []string{},
		"detected_tech": map[string]any{},
	})
	if err != nil {
		t.Fatalf("marshal persisted WebObject details: %v", err)
	}

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	defer db.Close()
	mock.ExpectQuery(`(?s)WebObjects AS wo`).
		WithArgs(int64(7), 11, 0).
		WillReturnRows(sqlmock.NewRows([]string{
			"source_uid",
			"page_url",
			"object_link",
			"created_at",
			"last_updated_at",
			"object_type",
			"object_hash",
			"object_content",
			"object_html",
			"details",
			"has_more",
		}).AddRow(
			"source-uid-7",
			"https://example.test/about",
			"db",
			"2026-12-18T00:00:00Z",
			"2026-12-18T00:00:00Z",
			"text/html",
			"object-hash-7",
			"page body",
			"<html></html>",
			details,
			false,
		))

	handler := cdb.Handler(&sourceAPITestHandler{db: db})
	response, err := performWebObjectSearchBySourceID(context.Background(), 7, &handler)
	if err != nil {
		t.Fatalf("performWebObjectSearchBySourceID: %v", err)
	}
	if len(response.Items) != 1 {
		t.Fatalf("web object items = %d, want 1", len(response.Items))
	}
	if got := response.Items[0].PageURL; got != "https://example.test/about" {
		t.Fatalf("returned page_url = %q, want indexed SearchIndex.page_url", got)
	}
	if got := response.Items[0].ObjectLink; got != "db" {
		t.Fatalf("returned link = %q, want object storage link db", got)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("database expectations: %v", err)
	}

	var returnedDetails struct {
		Performance struct {
			LogEntries []struct {
				Message struct {
					Params struct {
						Response map[string]any `json:"response"`
					} `json:"params"`
				} `json:"message"`
			} `json:"log_entries"`
		} `json:"performance"`
	}
	if err := json.Unmarshal(response.Items[0].Details, &returnedDetails); err != nil {
		t.Fatalf("decode returned WebObject details: %v", err)
	}
	if len(returnedDetails.Performance.LogEntries) != 1 {
		t.Fatalf("returned performance entries = %d, want 1", len(returnedDetails.Performance.LogEntries))
	}
	statusResponse := returnedDetails.Performance.LogEntries[0].Message.Params.Response
	if statusResponse["status"] != float64(404) {
		t.Fatalf("returned response.status = %#v, want 404", statusResponse["status"])
	}
	if statusResponse["statusCode"] != float64(404) {
		t.Fatalf("returned response.statusCode = %#v, want 404", statusResponse["statusCode"])
	}
	if statusResponse["url"] != "https://example.test/missing-page" ||
		statusResponse["statusText"] != "Not Found" {
		t.Fatalf("returned response metadata changed: %#v", statusResponse)
	}

	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("marshal API response: %v", err)
	}
	if !json.Valid(encoded) {
		t.Fatalf("API response is not valid JSON: %s", encoded)
	}
}
