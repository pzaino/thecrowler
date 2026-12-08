package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"

	_ "github.com/mattn/go-sqlite3"
)

func TestPostgresIntervalDuration(t *testing.T) {
	if got := postgresIntervalDuration(90 * time.Second); got != "90.000000 seconds" {
		t.Fatalf("unexpected PostgreSQL interval: %q", got)
	}
}

func TestInformationSeedCRUDAndLinksSQLite(t *testing.T) {
	db := openSQLiteMemoryDB(t)
	defer db.Close()
	createInformationSeedTestSchema(t, db)

	handler := Handler(&SQLiteHandler{db: db, dbms: DBSQLiteStr})
	config := json.RawMessage(`{"topic":"security"}`)
	seedID, err := CreateInformationSeed(&handler, &InformationSeed{
		CategoryID:      7,
		UsrID:           11,
		InformationSeed: " security dork ",
		Status:          "pending",
		Priority:        "high",
		Config:          &config,
	})
	if err != nil {
		t.Fatalf("create information seed: %v", err)
	}
	if seedID == 0 {
		t.Fatal("expected seed ID")
	}

	seed, err := GetInformationSeedByID(&handler, seedID)
	if err != nil {
		t.Fatalf("get information seed: %v", err)
	}
	if seed.InformationSeed != "security dork" || seed.Status != "pending" || seed.Priority != "high" || seed.CategoryID != 7 || seed.UsrID != 11 {
		t.Fatalf("unexpected seed: %#v", seed)
	}
	if seed.Config == nil || string(*seed.Config) != string(config) {
		t.Fatalf("unexpected seed config: %v", seed.Config)
	}

	matches, err := ListInformationSeeds(&handler, InformationSeedFilter{Status: "pending", Priority: "high", CategoryID: uint64Ptr(7), UserID: uint64Ptr(11), Limit: 10})
	if err != nil {
		t.Fatalf("list information seeds: %v", err)
	}
	if len(matches) != 1 || matches[0].ID != seedID {
		t.Fatalf("unexpected list matches: %#v", matches)
	}

	if err = UpdateInformationSeedStatus(&handler, seedID, "error", "boom"); err != nil {
		t.Fatalf("update information seed status: %v", err)
	}
	seed, err = GetInformationSeedByID(&handler, seedID)
	if err != nil {
		t.Fatalf("get updated information seed: %v", err)
	}
	if seed.Status != "error" || !seed.LastError.Valid || seed.LastError.String != "boom" || !seed.LastErrorAt.Valid || !seed.LastProcessedAt.Valid {
		t.Fatalf("unexpected updated seed lifecycle: %#v", seed)
	}

	sourceIDs := []uint64{
		insertInformationSeedTestSource(t, db, "https://one.example", "one"),
		insertInformationSeedTestSource(t, db, "https://two.example", "two"),
	}
	links := []SourceSeedLink{
		{SourceID: sourceIDs[0], InformationSeedID: seedID},
		{SourceID: sourceIDs[1], InformationSeedID: seedID},
		{SourceID: sourceIDs[0], InformationSeedID: seedID},
	}
	if err = LinkSourcesToInformationSeed(&handler, links); err != nil {
		t.Fatalf("link sources to information seed: %v", err)
	}
	if err = LinkSourcesToInformationSeed(&handler, links); err != nil {
		t.Fatalf("link duplicate sources to information seed: %v", err)
	}

	sources, err := GetSourcesForInformationSeed(&handler, seedID)
	if err != nil {
		t.Fatalf("get sources for information seed: %v", err)
	}
	if len(sources) != 2 {
		t.Fatalf("expected two linked sources, got %#v", sources)
	}
	if sources[0].ID != sourceIDs[0] || sources[1].ID != sourceIDs[1] {
		t.Fatalf("unexpected linked source order: %#v", sources)
	}
}

func TestInformationSeedCandidateDecisionsSQLite(t *testing.T) {
	db := openSQLiteMemoryDB(t)
	defer db.Close()
	createInformationSeedTestSchema(t, db)

	handler := Handler(&SQLiteHandler{db: db, dbms: DBSQLiteStr})
	seedID, err := CreateInformationSeed(&handler, &InformationSeed{InformationSeed: "candidate audit seed"})
	if err != nil {
		t.Fatalf("create information seed: %v", err)
	}
	metadata := json.RawMessage(`{"provider":"unit"}`)
	decisions := []InformationSeedCandidate{
		{InformationSeedID: seedID, NormalizedURL: "https://accepted.example/", Host: "accepted.example", Provider: "unit", Query: "seed", Rank: 1, Score: 0.9, DecisionStatus: InformationSeedCandidateDecisionAccepted, Metadata: &metadata, RunAttempt: 1},
		{InformationSeedID: seedID, NormalizedURL: "https://rejected.example/", Host: "rejected.example", Provider: "unit", Query: "seed", Rank: 2, Score: 0.1, DecisionStatus: InformationSeedCandidateDecisionRejected, RejectionReason: "built_in_filters:minimum_score", RunAttempt: 1},
	}
	if err = UpsertInformationSeedCandidateDecisions(&handler, decisions); err != nil {
		t.Fatalf("upsert candidate decisions: %v", err)
	}
	decisions[0].Score = 0.95
	if err = UpsertInformationSeedCandidateDecisions(&handler, decisions[:1]); err != nil {
		t.Fatalf("upsert accepted candidate decision: %v", err)
	}

	listed, err := ListInformationSeedCandidateDecisions(&handler, seedID, InformationSeedCandidateFilter{Limit: 10})
	if err != nil {
		t.Fatalf("list candidate decisions: %v", err)
	}
	if len(listed) != 2 {
		t.Fatalf("expected two candidate decisions, got %#v", listed)
	}
	byURL := map[string]InformationSeedCandidate{}
	for _, row := range listed {
		byURL[row.NormalizedURL] = row
	}
	if byURL["https://accepted.example/"].DecisionStatus != InformationSeedCandidateDecisionAccepted || byURL["https://accepted.example/"].RejectionReason != "" || byURL["https://accepted.example/"].Score != 0.95 {
		t.Fatalf("unexpected accepted decision: %#v", byURL["https://accepted.example/"])
	}
	if byURL["https://rejected.example/"].DecisionStatus != InformationSeedCandidateDecisionRejected || byURL["https://rejected.example/"].RejectionReason != "built_in_filters:minimum_score" {
		t.Fatalf("unexpected rejected decision: %#v", byURL["https://rejected.example/"])
	}
}

func TestClaimInformationSeedsSQLiteFiltersByPriority(t *testing.T) {
	db := openSQLiteMemoryDB(t)
	defer db.Close()
	createInformationSeedTestSchema(t, db)

	handler := Handler(&SQLiteHandler{db: db, dbms: DBSQLiteStr})
	lowID := createClaimInformationSeedTestSeed(t, &handler, db, "low seed", "low", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	highID := createClaimInformationSeedTestSeed(t, &handler, db, "high seed", "high", time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC))
	nextHighID := createClaimInformationSeedTestSeed(t, &handler, db, "next high seed", "high", time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC))

	claimed, err := ClaimInformationSeeds(&handler, 10, " high ", "test-engine", time.Hour, time.Hour)
	if err != nil {
		t.Fatalf("claim high-priority information seeds: %v", err)
	}
	if len(claimed) != 2 || claimed[0].ID != highID || claimed[1].ID != nextHighID {
		t.Fatalf("expected high-priority seeds in creation order, got %#v", claimed)
	}
	for _, seed := range claimed {
		if seed.Priority != "high" || seed.Status != "processing" || seed.Engine != "test-engine" || !seed.LastProcessedAt.Valid || seed.Attempts != 1 {
			t.Fatalf("unexpected claimed seed: %#v", seed)
		}
	}

	lowSeed, err := GetInformationSeedByID(&handler, lowID)
	if err != nil {
		t.Fatalf("get low-priority information seed: %v", err)
	}
	if lowSeed.Status != "new" || lowSeed.Engine != "" || lowSeed.Attempts != 0 {
		t.Fatalf("priority filter claimed non-matching seed: %#v", lowSeed)
	}

	claimed, err = ClaimInformationSeeds(&handler, 10, "", "fallback-engine", time.Hour, time.Hour)
	if err != nil {
		t.Fatalf("claim information seeds without priority filter: %v", err)
	}
	if len(claimed) != 1 || claimed[0].ID != lowID || claimed[0].Priority != "low" {
		t.Fatalf("expected unfiltered claim to pick remaining low-priority seed, got %#v", claimed)
	}
}

func TestClaimInformationSeedsSQLiteLifecycleEligibility(t *testing.T) {
	db := openSQLiteMemoryDB(t)
	defer db.Close()
	createInformationSeedTestSchema(t, db)

	handler := Handler(&SQLiteHandler{db: db, dbms: DBSQLiteStr})
	now := time.Now().UTC()
	newID := createLifecycleInformationSeedTestSeed(t, &handler, db, "new seed", "new", false, sql.NullTime{}, sql.NullTime{}, 0)
	pendingID := createLifecycleInformationSeedTestSeed(t, &handler, db, "pending seed", "pending", false, sql.NullTime{}, sql.NullTime{}, 0)
	disabledID := createLifecycleInformationSeedTestSeed(t, &handler, db, "disabled seed", "new", true, sql.NullTime{}, sql.NullTime{}, 0)
	disabledPendingID := createLifecycleInformationSeedTestSeed(t, &handler, db, "disabled pending seed", "pending", true, sql.NullTime{}, sql.NullTime{}, 0)
	freshProcessingID := createLifecycleInformationSeedTestSeed(t, &handler, db, "fresh processing seed", "processing", false, sql.NullTime{Time: now.Add(-10 * time.Minute), Valid: true}, sql.NullTime{}, 2)
	staleProcessingID := createLifecycleInformationSeedTestSeed(t, &handler, db, "stale processing seed", "processing", false, sql.NullTime{Time: now.Add(-2 * time.Hour), Valid: true}, sql.NullTime{}, 3)
	freshErrorID := createLifecycleInformationSeedTestSeed(t, &handler, db, "fresh error seed", "error", false, sql.NullTime{}, sql.NullTime{Time: now.Add(-10 * time.Minute), Valid: true}, 4)
	oldErrorID := createLifecycleInformationSeedTestSeed(t, &handler, db, "old error seed", "error", false, sql.NullTime{}, sql.NullTime{Time: now.Add(-2 * time.Hour), Valid: true}, 5)

	claimed, err := ClaimInformationSeeds(&handler, 10, "", "eligibility-engine", time.Hour, time.Hour)
	if err != nil {
		t.Fatalf("claim information seeds by lifecycle eligibility: %v", err)
	}
	assertInformationSeedIDs(t, claimed, []uint64{newID, pendingID, staleProcessingID, oldErrorID})
	for _, seed := range claimed {
		if seed.Status != "processing" || seed.Engine != "eligibility-engine" || !seed.LastProcessedAt.Valid {
			t.Fatalf("unexpected claimed seed state: %#v", seed)
		}
	}
	assertInformationSeedAttempts(t, claimed, map[uint64]int{
		newID:             1,
		pendingID:         1,
		staleProcessingID: 4,
		oldErrorID:        6,
	})

	assertInformationSeedUnclaimed(t, &handler, disabledID, "new", "", 0)
	assertInformationSeedUnclaimed(t, &handler, disabledPendingID, "pending", "", 0)
	assertInformationSeedUnclaimed(t, &handler, freshProcessingID, "processing", "previous-engine", 2)
	assertInformationSeedUnclaimed(t, &handler, freshErrorID, "error", "", 4)
}

func TestInformationSeedSQLiteLinkSourceIdempotencyAndDiscoveryMetadata(t *testing.T) {
	db := openSQLiteMemoryDB(t)
	defer db.Close()
	createInformationSeedTestSchema(t, db)

	handler := Handler(&SQLiteHandler{db: db, dbms: DBSQLiteStr})
	seedID, err := CreateInformationSeed(&handler, &InformationSeed{InformationSeed: "metadata seed"})
	if err != nil {
		t.Fatalf("create information seed: %v", err)
	}
	sourceID := insertInformationSeedTestSource(t, db, "https://metadata.example", "metadata")

	if err = LinkSourceToInformationSeed(&handler, sourceID, seedID); err != nil {
		t.Fatalf("link source to information seed: %v", err)
	}
	if err = LinkSourceToInformationSeed(&handler, sourceID, seedID); err != nil {
		t.Fatalf("link duplicate source to information seed: %v", err)
	}
	assertSourceInformationSeedLinkCount(t, db, sourceID, seedID, 1)

	provider := "provider-a"
	query := "dork one"
	rank := 3
	score := 0.75
	reason := "promising"
	metadata := json.RawMessage(`{"first":true,"keep":"yes"}`)
	if err = LinkSourceToInformationSeedWithDiscoveryMetadata(&handler, sourceID, seedID, InformationSeedDiscoveryMetadata{
		DiscoveryProvider: &provider,
		DiscoveryQuery:    &query,
		DiscoveryRank:     &rank,
		CandidateScore:    &score,
		CandidateReason:   &reason,
		DiscoveryMetadata: &metadata,
	}); err != nil {
		t.Fatalf("link source with discovery metadata: %v", err)
	}

	updatedQuery := "dork two"
	updatedMetadata := json.RawMessage(`{"second":2,"keep":"updated"}`)
	if err = LinkSourceToInformationSeedWithDiscoveryMetadata(&handler, sourceID, seedID, InformationSeedDiscoveryMetadata{
		DiscoveryQuery:    &updatedQuery,
		DiscoveryMetadata: &updatedMetadata,
	}); err != nil {
		t.Fatalf("upsert source discovery metadata: %v", err)
	}
	assertSourceInformationSeedLinkCount(t, db, sourceID, seedID, 1)

	row := getSourceInformationSeedMetadataRow(t, db, sourceID, seedID)
	if row.discoveryProvider != provider || row.discoveryQuery != updatedQuery || row.discoveryRank != rank || row.candidateScore != score || row.candidateReason != reason {
		t.Fatalf("unexpected preserved/upserted discovery columns: %#v", row)
	}
	if row.discoveryMetadata["first"] != true || row.discoveryMetadata["second"] != float64(2) || row.discoveryMetadata["keep"] != "updated" {
		t.Fatalf("unexpected merged discovery metadata: %#v", row.discoveryMetadata)
	}
}

func createInformationSeedTestSchema(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`
		CREATE TABLE InformationSeed (
			information_seed_id INTEGER PRIMARY KEY AUTOINCREMENT,
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP NOT NULL,
			deleted_at TIMESTAMP,
			last_updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
			category_id INTEGER DEFAULT 0 NOT NULL,
			usr_id INTEGER DEFAULT 0 NOT NULL,
			information_seed VARCHAR(256) NOT NULL,
			status VARCHAR(50) DEFAULT 'new' NOT NULL,
			priority VARCHAR(64) DEFAULT '' NOT NULL,
			engine VARCHAR(256) DEFAULT '' NOT NULL,
			last_processed_at TIMESTAMP,
			last_error TEXT,
			last_error_at TIMESTAMP,
			disabled BOOLEAN DEFAULT FALSE,
			attempts INTEGER DEFAULT 0 NOT NULL,
			claim_token VARCHAR(64),
			fencing_token INTEGER DEFAULT 0 NOT NULL,
			lease_expires_at TIMESTAMP,
			heartbeat_at TIMESTAMP,
			next_retry_at TIMESTAMP,
			config TEXT
		);
		CREATE TABLE InformationSeedCandidate (
			information_seed_candidate_id INTEGER PRIMARY KEY AUTOINCREMENT,
			information_seed_id INTEGER NOT NULL,
			normalized_url VARCHAR(2048) NOT NULL,
			host VARCHAR(255),
			provider VARCHAR(255),
			query TEXT,
			rank INTEGER DEFAULT 0 NOT NULL,
			score REAL DEFAULT 0 NOT NULL,
			decision_status VARCHAR(32) NOT NULL CHECK (decision_status IN ('accepted', 'rejected')),
			rejection_reason TEXT DEFAULT '' NOT NULL,
			metadata TEXT,
			run_attempt INTEGER DEFAULT 0 NOT NULL,
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP NOT NULL,
			last_updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
			UNIQUE (information_seed_id, normalized_url, provider, query, rank, run_attempt)
		);
		CREATE TABLE Sources (
			source_id INTEGER PRIMARY KEY AUTOINCREMENT,
			name VARCHAR(255),
			usr_id INTEGER DEFAULT 0 NOT NULL,
			category_id INTEGER DEFAULT 0 NOT NULL,
			url TEXT NOT NULL UNIQUE,
			priority VARCHAR(64) DEFAULT '' NOT NULL,
			sub_priority INTEGER DEFAULT 0 NOT NULL,
			restricted INTEGER DEFAULT 2 NOT NULL,
			disabled BOOLEAN DEFAULT FALSE,
			flags INTEGER DEFAULT 0 NOT NULL,
			config TEXT
		);
		CREATE TABLE SourceInformationSeedIndex (
			source_information_seed_id INTEGER PRIMARY KEY AUTOINCREMENT,
			source_id INTEGER NOT NULL,
			information_seed_id INTEGER NOT NULL,
			discovery_provider VARCHAR(255),
			discovery_query TEXT,
			discovery_rank INTEGER,
			candidate_score REAL,
			candidate_reason TEXT,
			discovery_metadata TEXT,
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP NOT NULL,
			last_updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
			UNIQUE (source_id, information_seed_id),
			FOREIGN KEY(source_id) REFERENCES Sources(source_id) ON DELETE CASCADE,
			FOREIGN KEY(information_seed_id) REFERENCES InformationSeed(information_seed_id) ON DELETE CASCADE
		);
		CREATE TABLE Events (
			event_id INTEGER PRIMARY KEY AUTOINCREMENT,
			source_id INTEGER NOT NULL,
			information_seed_id INTEGER,
			event_type VARCHAR(255) NOT NULL,
			event_data TEXT,
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP NOT NULL,
			FOREIGN KEY(source_id) REFERENCES Sources(source_id) ON DELETE CASCADE,
			FOREIGN KEY(information_seed_id) REFERENCES InformationSeed(information_seed_id) ON DELETE CASCADE
		);`)
	if err != nil {
		t.Fatalf("create information seed test schema: %v", err)
	}
}

func createClaimInformationSeedTestSeed(t *testing.T, handler *Handler, db *sql.DB, text string, priority string, createdAt time.Time) uint64 {
	t.Helper()
	id, err := CreateInformationSeed(handler, &InformationSeed{
		InformationSeed: text,
		Priority:        priority,
		Status:          "new",
	})
	if err != nil {
		t.Fatalf("create %s information seed: %v", priority, err)
	}
	if _, err = db.Exec(`
		UPDATE InformationSeed
		SET created_at = ?, last_updated_at = ?
		WHERE information_seed_id = ?`, createdAt, createdAt, id); err != nil {
		t.Fatalf("set created_at for information seed %d: %v", id, err)
	}
	return id
}

func insertInformationSeedTestSource(t *testing.T, db *sql.DB, sourceURL, name string) uint64 {
	t.Helper()
	result, err := db.Exec(`
		INSERT INTO Sources (url, name, priority, category_id, usr_id, restricted, flags, config, disabled)
		VALUES (?, ?, 'medium', 7, 11, 2, 3, '{}', FALSE)`, sourceURL, name)
	if err != nil {
		t.Fatalf("insert source %s: %v", sourceURL, err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		t.Fatalf("get source id: %v", err)
	}
	return uint64(id)
}

func createLifecycleInformationSeedTestSeed(t *testing.T, handler *Handler, db *sql.DB, text, status string, disabled bool, lastProcessedAt, lastErrorAt sql.NullTime, attempts int) uint64 {
	t.Helper()
	id, err := CreateInformationSeed(handler, &InformationSeed{
		InformationSeed: text,
		Status:          status,
		Disabled:        disabled,
	})
	if err != nil {
		t.Fatalf("create lifecycle information seed %q: %v", text, err)
	}
	engine := ""
	if status == "processing" {
		engine = "previous-engine"
	}
	var lastError interface{}
	if lastErrorAt.Valid {
		lastError = "previous error"
	}
	if _, err = db.Exec(`
		UPDATE InformationSeed
		SET status = ?, disabled = ?, engine = ?, last_processed_at = ?, last_error = ?, last_error_at = ?, attempts = ?
		WHERE information_seed_id = ?`, status, disabled, engine, nullableTimeArg(lastProcessedAt), lastError, nullableTimeArg(lastErrorAt), attempts, id); err != nil {
		t.Fatalf("set lifecycle fields for information seed %d: %v", id, err)
	}
	return id
}

func nullableTimeArg(value sql.NullTime) interface{} {
	if !value.Valid {
		return nil
	}
	return value.Time
}

func assertInformationSeedIDs(t *testing.T, seeds []InformationSeed, expected []uint64) {
	t.Helper()
	if len(seeds) != len(expected) {
		t.Fatalf("expected seed IDs %v, got %#v", expected, seeds)
	}
	for i, id := range expected {
		if seeds[i].ID != id {
			t.Fatalf("expected seed IDs %v, got %#v", expected, seeds)
		}
	}
}

func assertInformationSeedAttempts(t *testing.T, seeds []InformationSeed, expected map[uint64]int) {
	t.Helper()
	for _, seed := range seeds {
		if seed.Attempts != expected[seed.ID] {
			t.Fatalf("expected seed %d attempts %d, got %d", seed.ID, expected[seed.ID], seed.Attempts)
		}
	}
}

func assertInformationSeedUnclaimed(t *testing.T, handler *Handler, seedID uint64, expectedStatus, expectedEngine string, expectedAttempts int) {
	t.Helper()
	seed, err := GetInformationSeedByID(handler, seedID)
	if err != nil {
		t.Fatalf("get unclaimed information seed %d: %v", seedID, err)
	}
	if seed.Status != expectedStatus || seed.Engine != expectedEngine || seed.Attempts != expectedAttempts {
		t.Fatalf("unexpected unclaimed seed %d: status=%q engine=%q attempts=%d", seedID, seed.Status, seed.Engine, seed.Attempts)
	}
}

func assertSourceInformationSeedLinkCount(t *testing.T, db *sql.DB, sourceID, seedID uint64, expected int) {
	t.Helper()
	var count int
	if err := db.QueryRow(`
		SELECT COUNT(*)
		FROM SourceInformationSeedIndex
		WHERE source_id = ? AND information_seed_id = ?`, sourceID, seedID).Scan(&count); err != nil {
		t.Fatalf("count source/information seed links: %v", err)
	}
	if count != expected {
		t.Fatalf("expected %d source/information seed links, got %d", expected, count)
	}
}

type sourceInformationSeedMetadataTestRow struct {
	discoveryProvider string
	discoveryQuery    string
	discoveryRank     int
	candidateScore    float64
	candidateReason   string
	discoveryMetadata map[string]interface{}
}

func getSourceInformationSeedMetadataRow(t *testing.T, db *sql.DB, sourceID, seedID uint64) sourceInformationSeedMetadataTestRow {
	t.Helper()
	var (
		provider sql.NullString
		query    sql.NullString
		rank     sql.NullInt64
		score    sql.NullFloat64
		reason   sql.NullString
		metadata sql.NullString
	)
	if err := db.QueryRow(`
		SELECT discovery_provider, discovery_query, discovery_rank, candidate_score, candidate_reason, discovery_metadata
		FROM SourceInformationSeedIndex
		WHERE source_id = ? AND information_seed_id = ?`, sourceID, seedID).Scan(&provider, &query, &rank, &score, &reason, &metadata); err != nil {
		t.Fatalf("get source/information seed metadata row: %v", err)
	}
	if !provider.Valid || !query.Valid || !rank.Valid || !score.Valid || !reason.Valid || !metadata.Valid {
		t.Fatalf("expected all discovery metadata fields to be set: provider=%#v query=%#v rank=%#v score=%#v reason=%#v metadata=%#v", provider, query, rank, score, reason, metadata)
	}
	decoded := map[string]interface{}{}
	if err := json.Unmarshal([]byte(metadata.String), &decoded); err != nil {
		t.Fatalf("decode discovery metadata %q: %v", metadata.String, err)
	}
	return sourceInformationSeedMetadataTestRow{
		discoveryProvider: provider.String,
		discoveryQuery:    query.String,
		discoveryRank:     int(rank.Int64),
		candidateScore:    score.Float64,
		candidateReason:   reason.String,
		discoveryMetadata: decoded,
	}
}

func uint64Ptr(value uint64) *uint64 {
	return &value
}

func TestCreateInformationSeedAndNotifyWakesOnlyEnabledClaimableSeedsSQLite(t *testing.T) {
	db := openSQLiteMemoryDB(t)
	defer db.Close()
	createInformationSeedTestSchema(t, db)
	handler := Handler(&SQLiteHandler{db: db, dbms: DBSQLiteStr})

	wakeups, stop := SubscribeInformationSeedWakeups()
	defer stop()

	id, err := CreateInformationSeedAndNotify(nil, &handler, &InformationSeed{InformationSeed: "notify me", Status: "new"})
	if err != nil {
		t.Fatalf("create and notify information seed: %v", err)
	}
	if id == 0 {
		t.Fatal("expected seed ID")
	}
	assertInformationSeedWakeup(t, wakeups, true)

	if _, err = CreateInformationSeedAndNotify(nil, &handler, &InformationSeed{InformationSeed: "disabled", Disabled: true}); err != nil {
		t.Fatalf("create disabled information seed: %v", err)
	}
	assertInformationSeedWakeup(t, wakeups, false)

	if _, err = CreateInformationSeedAndNotify(nil, &handler, &InformationSeed{InformationSeed: "completed", Status: "completed"}); err != nil {
		t.Fatalf("create completed information seed: %v", err)
	}
	assertInformationSeedWakeup(t, wakeups, false)
}

func TestInformationSeedWakeupsAreCoalesced(t *testing.T) {
	wakeups, stop := SubscribeInformationSeedWakeups()
	defer stop()

	WakeInformationSeedSchedulers()
	WakeInformationSeedSchedulers()
	WakeInformationSeedSchedulers()

	assertInformationSeedWakeup(t, wakeups, true)
	assertInformationSeedWakeup(t, wakeups, false)
}

func assertInformationSeedWakeup(t *testing.T, wakeups <-chan struct{}, expected bool) {
	t.Helper()
	select {
	case <-wakeups:
		if !expected {
			t.Fatal("received unexpected information seed wakeup")
		}
	case <-time.After(100 * time.Millisecond):
		if expected {
			t.Fatal("timed out waiting for information seed wakeup")
		}
	}
}

func TestListInformationSeedsSQLiteFiltersAndPaginationBoundaries(t *testing.T) {
	db := openSQLiteMemoryDB(t)
	defer db.Close()
	createInformationSeedTestSchema(t, db)
	handler := Handler(&SQLiteHandler{db: db, dbms: DBSQLiteStr})

	ids := []uint64{}
	seedData := []InformationSeed{
		{InformationSeed: "alpha", Status: "new", Priority: "low", CategoryID: 1, UsrID: 10},
		{InformationSeed: "beta", Status: "pending", Priority: "high", CategoryID: 2, UsrID: 20},
		{InformationSeed: "gamma", Status: "pending", Priority: "high", CategoryID: 2, UsrID: 20, Disabled: true},
		{InformationSeed: "delta", Status: "completed", Priority: "medium", CategoryID: 3, UsrID: 30},
	}
	for i, seed := range seedData {
		id, err := CreateInformationSeed(&handler, &seed)
		if err != nil {
			t.Fatalf("create list seed %d: %v", i, err)
		}
		ids = append(ids, id)
	}

	disabled := true
	category := uint64(2)
	user := uint64(20)
	matches, err := ListInformationSeeds(&handler, InformationSeedFilter{Status: "pending", Priority: "high", Disabled: &disabled, CategoryID: &category, UserID: &user, Limit: 10})
	if err != nil {
		t.Fatalf("list filtered information seeds: %v", err)
	}
	assertInformationSeedIDs(t, matches, []uint64{ids[2]})

	page, err := ListInformationSeeds(&handler, InformationSeedFilter{Limit: 2, Offset: 1})
	if err != nil {
		t.Fatalf("list paginated information seeds: %v", err)
	}
	assertInformationSeedIDs(t, page, []uint64{ids[1], ids[2]})

	emptyPage, err := ListInformationSeeds(&handler, InformationSeedFilter{Limit: 2, Offset: 99})
	if err != nil {
		t.Fatalf("list out-of-range page: %v", err)
	}
	if len(emptyPage) != 0 {
		t.Fatalf("expected empty out-of-range page, got %#v", emptyPage)
	}
	if _, err = ListInformationSeeds(&handler, InformationSeedFilter{Limit: -1}); err == nil {
		t.Fatal("expected negative limit to fail")
	}
	if _, err = ListInformationSeedsWithStats(&handler, InformationSeedFilter{Offset: -1}); err == nil {
		t.Fatal("expected negative offset to fail")
	}
}

func TestListSourcesForInformationSeedSQLitePaginationAndMetadata(t *testing.T) {
	db := openSQLiteMemoryDB(t)
	defer db.Close()
	createInformationSeedTestSchema(t, db)
	handler := Handler(&SQLiteHandler{db: db, dbms: DBSQLiteStr})
	seedID, err := CreateInformationSeed(&handler, &InformationSeed{InformationSeed: "linked source list"})
	if err != nil {
		t.Fatalf("create information seed: %v", err)
	}
	sourceOne := insertInformationSeedTestSource(t, db, "https://linked-one.example", "linked one")
	sourceTwo := insertInformationSeedTestSource(t, db, "https://linked-two.example", "linked two")
	provider := "unit-provider"
	query := "unit query"
	rank := 7
	score := 0.66
	reason := "accepted"
	metadata := json.RawMessage(`{"note":"kept"}`)
	if err = LinkSourceToInformationSeedWithDiscoveryMetadata(&handler, sourceOne, seedID, InformationSeedDiscoveryMetadata{DiscoveryProvider: &provider, DiscoveryQuery: &query, DiscoveryRank: &rank, CandidateScore: &score, CandidateReason: &reason, DiscoveryMetadata: &metadata}); err != nil {
		t.Fatalf("link first source with metadata: %v", err)
	}
	if err = LinkSourceToInformationSeed(&handler, sourceTwo, seedID); err != nil {
		t.Fatalf("link second source: %v", err)
	}

	page, err := ListSourcesForInformationSeed(&handler, seedID, InformationSeedLinkedSourceFilter{Limit: 1, Offset: 0})
	if err != nil {
		t.Fatalf("list linked sources page: %v", err)
	}
	if len(page) != 1 || page[0].Source.ID != sourceOne {
		t.Fatalf("unexpected linked source page: %#v", page)
	}
	if !page[0].Index.DiscoveryProvider.Valid || page[0].Index.DiscoveryProvider.String != provider || !page[0].Index.DiscoveryRank.Valid || int(page[0].Index.DiscoveryRank.Int64) != rank || !page[0].Index.DiscoveryMetadata.Valid {
		t.Fatalf("expected discovery metadata on linked source: %#v", page[0].Index)
	}

	page, err = ListSourcesForInformationSeed(&handler, seedID, InformationSeedLinkedSourceFilter{Limit: 1, Offset: 1})
	if err != nil {
		t.Fatalf("list linked sources second page: %v", err)
	}
	if len(page) != 1 || page[0].Source.ID != sourceTwo {
		t.Fatalf("unexpected linked source second page: %#v", page)
	}
	if _, err = ListSourcesForInformationSeed(&handler, seedID, InformationSeedLinkedSourceFilter{Offset: -1}); err == nil {
		t.Fatal("expected negative linked-source offset to fail")
	}
}

func TestTimeSeriesInformationSeedLifecycleObservationsSQLite(t *testing.T) {
	db := openSQLiteMemoryDB(t)
	defer db.Close()
	createInformationSeedTestSchema(t, db)
	migration, err := os.ReadFile("db_migrations/sqlite-migration-v1.09.sqlite3")
	if err != nil {
		t.Fatalf("read time-series migration: %v", err)
	}
	if _, err = db.Exec(string(migration)); err != nil {
		t.Fatalf("create time-series schema: %v", err)
	}
	if _, err = db.Exec(`ALTER TABLE TimeSeriesObservations ADD COLUMN series_hash VARCHAR(64)`); err != nil {
		t.Fatalf("add series hash acceleration field: %v", err)
	}
	cardinalityMigration, err := os.ReadFile("db_migrations/sqlite-migration-v1.14.sqlite3")
	if err != nil {
		t.Fatalf("read cardinality migration: %v", err)
	}
	if _, err = db.Exec(string(cardinalityMigration)); err != nil {
		t.Fatalf("create cardinality state: %v", err)
	}
	membershipMigration, err := os.ReadFile("db_migrations/sqlite-migration-v1.15.sqlite3")
	if err != nil {
		t.Fatalf("read membership migration: %v", err)
	}
	if _, err = db.Exec(`CREATE TABLE DBSchemaVersion(version TEXT PRIMARY KEY,description TEXT,is_current INTEGER)`); err != nil {
		t.Fatalf("create schema version fixture: %v", err)
	}
	if _, err = db.Exec(string(membershipMigration)); err != nil {
		t.Fatalf("create cardinality memberships: %v", err)
	}
	handler := Handler(&SQLiteHandler{db: db, dbms: DBSQLiteStr})
	metric := func(key string, kind cfg.TimeSeriesSourceKind, valueType cfg.TimeSeriesValueType, selector, dimensions string) uint64 {
		t.Helper()
		stored, metricErr := UpsertTimeSeriesMetric(&handler, &TimeSeriesMetric{Key: key, DisplayName: key, SourceKind: kind,
			ValueType: valueType, Aggregate: cfg.TimeSeriesAggregateCount, Bucket: cfg.TimeSeriesBucketOneHour,
			TimeBasis: cfg.TimeSeriesTimeObservedAt, DedupeScope: cfg.TimeSeriesDedupeObject,
			FailurePolicy: cfg.TimeSeriesFailureFailIndexing, Selector: json.RawMessage(selector),
			Dimensions: json.RawMessage(dimensions), Enabled: true, StoreValueText: true})
		if metricErr != nil {
			t.Fatalf("create metric %s: %v", key, metricErr)
		}
		return stored.ID
	}
	acceptedMetric := metric("seed.candidates.accepted", cfg.TimeSeriesSourceInformationSeedCandidate, cfg.TimeSeriesValueCount,
		`{"decision_status":"accepted","field":"accepted_count"}`,
		`[{"key":"provider","selector":{"field":"provider"}},{"key":"decision","selector":{"field":"decision_status"}}]`)
	rejectedMetric := metric("seed.candidates.rejected", cfg.TimeSeriesSourceInformationSeedCandidate, cfg.TimeSeriesValueCount,
		`{"decision_status":"rejected","field":"rejected_count"}`,
		`[{"key":"provider","selector":{"field":"provider"}},{"key":"reason","selector":{"field":"rejection_reason"}}]`)
	scoreMetric := metric("seed.candidates.score", cfg.TimeSeriesSourceInformationSeedCandidate, cfg.TimeSeriesValueDecimal,
		`{"field":"score"}`, `[{"key":"provider","selector":{"field":"provider"}}]`)
	rankMetric := metric("seed.candidates.rank", cfg.TimeSeriesSourceInformationSeedCandidate, cfg.TimeSeriesValueInteger,
		`{"field":"rank"}`, `[]`)
	seedStatusMetric := metric("seed.lifecycle.status", cfg.TimeSeriesSourceInformationSeed, cfg.TimeSeriesValueString,
		`{"event":"status_changed","field":"status"}`,
		`[{"key":"status","selector":{"field":"status"}}]`)
	promotedMetric := metric("seed.sources.promoted", cfg.TimeSeriesSourceDiscovery, cfg.TimeSeriesValueCount,
		`{"event":"promoted","field":"promoted_count"}`,
		`[{"key":"provider","selector":{"field":"discovery_provider"}},{"key":"query","selector":{"field":"discovery_query"}}]`)

	seedID, err := CreateInformationSeed(&handler, &InformationSeed{InformationSeed: "dashboard seed", Status: "pending"})
	if err != nil {
		t.Fatalf("create information seed: %v", err)
	}
	if err = UpdateInformationSeedStatus(&handler, seedID, "processing", ""); err != nil {
		t.Fatalf("update seed lifecycle: %v", err)
	}
	seedResult, err := QueryTimeSeriesObservations(&handler, TimeSeriesQueryFilter{MetricID: &seedStatusMetric,
		InformationSeedID: &seedID, Dimensions: map[string]interface{}{"status": "processing"}})
	if err != nil || len(seedResult.Observations) != 1 {
		t.Fatalf("seed lifecycle dashboard filter: %#v, %v", seedResult, err)
	}
	decisions := []InformationSeedCandidate{
		{InformationSeedID: seedID, NormalizedURL: "https://accepted.example/", Provider: "search", Query: "safe query", Rank: 1, Score: .91, DecisionStatus: InformationSeedCandidateDecisionAccepted, RunAttempt: 1},
		{InformationSeedID: seedID, NormalizedURL: "https://rejected.example/", Provider: "search", Query: "safe query", Rank: 2, Score: .2, DecisionStatus: InformationSeedCandidateDecisionRejected, RejectionReason: "minimum_score", RunAttempt: 1},
	}
	if err = UpsertInformationSeedCandidateDecisions(&handler, decisions); err != nil {
		t.Fatalf("persist candidate observations: %v", err)
	}
	// A runner retry of identical durable decisions must not duplicate facts.
	if err = UpsertInformationSeedCandidateDecisions(&handler, decisions); err != nil {
		t.Fatalf("retry candidate observations: %v", err)
	}

	candidateRows, err := ListInformationSeedCandidateDecisions(&handler, seedID, InformationSeedCandidateFilter{Limit: 10})
	if err != nil || len(candidateRows) != 2 {
		t.Fatalf("list persisted candidates: %#v, %v", candidateRows, err)
	}
	acceptedID := candidateRows[0].ID
	if candidateRows[0].DecisionStatus != InformationSeedCandidateDecisionAccepted {
		acceptedID = candidateRows[1].ID
	}
	candidateResult, err := QueryTimeSeriesObservations(&handler, TimeSeriesQueryFilter{MetricID: &acceptedMetric,
		InformationSeedID: &seedID, InformationSeedCandidateID: &acceptedID, Dimensions: map[string]interface{}{"provider": "search"}})
	if err != nil || len(candidateResult.Observations) != 1 {
		t.Fatalf("candidate scope dashboard filter: %#v, %v", candidateResult, err)
	}
	rejectedResult, err := QueryTimeSeriesObservations(&handler, TimeSeriesQueryFilter{MetricID: &rejectedMetric,
		InformationSeedID: &seedID, Dimensions: map[string]interface{}{"reason": "minimum_score"}})
	if err != nil || len(rejectedResult.Observations) != 1 {
		t.Fatalf("rejection dimension filter: %#v, %v", rejectedResult, err)
	}
	for _, metricID := range []uint64{scoreMetric, rankMetric} {
		result, queryErr := QueryTimeSeriesObservations(&handler, TimeSeriesQueryFilter{MetricID: &metricID, InformationSeedID: &seedID})
		if queryErr != nil || len(result.Observations) != 2 {
			t.Fatalf("numeric candidate metric %d: %#v, %v", metricID, result, queryErr)
		}
	}

	sourceID := insertInformationSeedTestSource(t, db, "https://accepted.example/", "accepted")
	provider, query, rank, score, reason := "search", "safe query", 1, .91, "promoted"
	metadata := InformationSeedDiscoveryMetadata{DiscoveryProvider: &provider, DiscoveryQuery: &query, DiscoveryRank: &rank, CandidateScore: &score, CandidateReason: &reason}
	if err = LinkSourceToInformationSeedWithDiscoveryMetadata(&handler, sourceID, seedID, metadata); err != nil {
		t.Fatalf("link promoted source: %v", err)
	}
	if err = LinkSourceToInformationSeedWithDiscoveryMetadata(&handler, sourceID, seedID, metadata); err != nil {
		t.Fatalf("retry promoted source: %v", err)
	}
	discoveryResult, err := QueryTimeSeriesObservations(&handler, TimeSeriesQueryFilter{MetricID: &promotedMetric,
		InformationSeedID: &seedID, SourceID: &sourceID, Dimensions: map[string]interface{}{"provider": "search", "query": "safe query"}})
	if err != nil || len(discoveryResult.Observations) != 1 {
		t.Fatalf("source discovery scope/dashboard filter: %#v, %v", discoveryResult, err)
	}
}

func TestClaimInformationSeedsSQLiteLeaseFencingAndHeartbeat(t *testing.T) {
	db := openSQLiteMemoryDB(t)
	defer db.Close()
	createInformationSeedTestSchema(t, db)
	handler := Handler(&SQLiteHandler{db: db, dbms: DBSQLiteStr})
	seedID := createClaimInformationSeedTestSeed(t, &handler, db, "lease seed", "high", time.Now().UTC())

	claimed, err := ClaimInformationSeedsContext(context.Background(), &handler, 1, "", "engine-a", "claim-one", time.Hour, time.Hour, 2*time.Second, 0)
	if err != nil {
		t.Fatalf("claim with lease: %v", err)
	}
	if len(claimed) != 1 || claimed[0].ID != seedID || claimed[0].ClaimToken != "claim-one" || claimed[0].FencingToken != 1 {
		t.Fatalf("unexpected first claim: %#v", claimed)
	}
	if !claimed[0].LeaseExpiresAt.Valid || !claimed[0].HeartbeatAt.Valid {
		t.Fatalf("claimed seed missing lease timestamps: %#v", claimed[0])
	}
	if err := HeartbeatInformationSeedClaimContext(context.Background(), &handler, seedID, "wrong-token", 1, time.Minute); !errors.Is(err, ErrInformationSeedClaimLost) {
		t.Fatalf("wrong-token heartbeat error = %v, want claim lost", err)
	}
	if err := HeartbeatInformationSeedClaimContext(context.Background(), &handler, seedID, "claim-one", 1, time.Minute); err != nil {
		t.Fatalf("valid heartbeat: %v", err)
	}
	if immediate, err := ClaimInformationSeedsContext(context.Background(), &handler, 1, "", "engine-b", "claim-two", time.Hour, time.Hour, 2*time.Second, 0); err != nil || len(immediate) != 0 {
		t.Fatalf("active lease was stolen: seeds=%#v err=%v", immediate, err)
	}

	if _, err := db.Exec(`UPDATE InformationSeed SET lease_expires_at = ? WHERE information_seed_id = ?`, time.Now().UTC().Add(-time.Second), seedID); err != nil {
		t.Fatalf("expire lease: %v", err)
	}
	reclaimed, err := ClaimInformationSeedsContext(context.Background(), &handler, 1, "", "engine-b", "claim-two", time.Hour, time.Hour, time.Minute, 0)
	if err != nil {
		t.Fatalf("reclaim expired lease: %v", err)
	}
	if len(reclaimed) != 1 || reclaimed[0].FencingToken != 2 || reclaimed[0].ClaimToken != "claim-two" {
		t.Fatalf("unexpected reclaim: %#v", reclaimed)
	}
	if err := UpdateInformationSeedStatusFencedContext(context.Background(), &handler, seedID, "claim-one", 1, "completed", "", nil); !errors.Is(err, ErrInformationSeedClaimLost) {
		t.Fatalf("stale worker finalize error = %v, want claim lost", err)
	}
	if err := UpdateInformationSeedStatusFencedContext(context.Background(), &handler, seedID, "claim-two", 2, "completed", "", nil); err != nil {
		t.Fatalf("current worker finalize: %v", err)
	}
}

func TestClaimInformationSeedsSQLitePrioritizesNewWorkAndEnforcesCapsAndBackoff(t *testing.T) {
	db := openSQLiteMemoryDB(t)
	defer db.Close()
	createInformationSeedTestSchema(t, db)
	handler := Handler(&SQLiteHandler{db: db, dbms: DBSQLiteStr})
	now := time.Now().UTC()
	old := now.Add(-6 * time.Hour)
	errorID := createLifecycleInformationSeedTestSeed(t, &handler, db, "old error", "error", false, sql.NullTime{}, sql.NullTime{Time: old, Valid: true}, 1)
	newID := createClaimInformationSeedTestSeed(t, &handler, db, "new work", "", now)

	claimed, err := ClaimInformationSeedsContext(context.Background(), &handler, 1, "", "fair-engine", "fair-token", time.Hour, time.Hour, time.Minute, 5)
	if err != nil {
		t.Fatalf("fair claim: %v", err)
	}
	if len(claimed) != 1 || claimed[0].ID != newID {
		t.Fatalf("new work was starved by retry: %#v", claimed)
	}
	if _, err := db.Exec(`UPDATE InformationSeed SET lease_expires_at = ? WHERE information_seed_id = ?`, now.Add(-time.Minute), newID); err != nil {
		t.Fatalf("expire new lease: %v", err)
	}
	if capped, err := ClaimInformationSeedsContext(context.Background(), &handler, 10, "", "capped-engine", "capped-token", time.Hour, time.Hour, time.Minute, 1); err != nil || len(capped) != 0 {
		t.Fatalf("attempt cap not enforced: seeds=%#v err=%v", capped, err)
	}
	if _, err := db.Exec(`UPDATE InformationSeed SET status = 'completed', claim_token = NULL, lease_expires_at = NULL WHERE information_seed_id = ?`, newID); err != nil {
		t.Fatalf("retire new seed: %v", err)
	}
	if _, err := db.Exec(`UPDATE InformationSeed SET next_retry_at = ? WHERE information_seed_id = ?`, now.Add(time.Hour), errorID); err != nil {
		t.Fatalf("set future retry: %v", err)
	}
	if backedOff, err := ClaimInformationSeedsContext(context.Background(), &handler, 10, "", "backoff-engine", "backoff-token", time.Hour, time.Hour, time.Minute, 5); err != nil || len(backedOff) != 0 {
		t.Fatalf("future retry was claimed: seeds=%#v err=%v", backedOff, err)
	}
	if _, err := db.Exec(`UPDATE InformationSeed SET next_retry_at = ? WHERE information_seed_id = ?`, now.Add(-time.Second), errorID); err != nil {
		t.Fatalf("set past retry: %v", err)
	}
	if retried, err := ClaimInformationSeedsContext(context.Background(), &handler, 10, "", "backoff-engine", "backoff-token-2", time.Hour, time.Hour, time.Minute, 5); err != nil || len(retried) != 1 || retried[0].ID != errorID {
		t.Fatalf("eligible retry not claimed: seeds=%#v err=%v", retried, err)
	}
}

func TestInformationSeedRetentionIsOptInBoundedAndSafe(t *testing.T) {
	db := openSQLiteMemoryDB(t)
	defer db.Close()
	createInformationSeedTestSchema(t, db)
	handler := Handler(&SQLiteHandler{db: db, dbms: DBSQLiteStr})
	now := time.Now().UTC()
	old := now.Add(-60 * 24 * time.Hour)
	recent := now.Add(-time.Hour)
	create := func(text, status string, updated time.Time, disabled bool) uint64 {
		id, err := CreateInformationSeed(&handler, &InformationSeed{InformationSeed: text, Status: status, Disabled: disabled})
		if err != nil {
			t.Fatalf("create %s: %v", text, err)
		}
		if _, err := db.Exec(`UPDATE InformationSeed SET last_updated_at = ?, claim_token = NULL, lease_expires_at = NULL WHERE information_seed_id = ?`, updated, id); err != nil {
			t.Fatalf("stamp %s: %v", text, err)
		}
		return id
	}
	completedOld := create("completed old", "completed", old, false)
	completedRecent := create("completed recent", "completed", recent, false)
	pendingOld := create("pending old", "pending", old, false)
	errorOld := create("error old", "error", old, false)
	processingOld := create("processing old", "processing", old, false)
	disabledOld := create("disabled old", "disabled", old, true)
	exhaustedOld := create("exhausted old", "exhausted", old, false)

	policy := cfg.InformationSeedRetentionConfig{Enabled: false, CompletedDays: 30, DisabledDays: 30, ExhaustedDays: 30, BatchSize: 10}
	result, err := PurgeInformationSeedRetentionContext(context.Background(), &handler, policy)
	if err != nil || result.Considered != 0 || result.Deleted != 0 {
		t.Fatalf("disabled retention changed rows: %#v err=%v", result, err)
	}

	policy.Enabled = true
	policy.DryRun = true
	result, err = PurgeInformationSeedRetentionContext(context.Background(), &handler, policy)
	if err != nil || result.Considered != 3 || result.Deleted != 0 || !result.DryRun {
		t.Fatalf("dry-run retention = %#v err=%v", result, err)
	}

	policy.DryRun = false
	result, err = PurgeInformationSeedRetentionContext(context.Background(), &handler, policy)
	if err != nil || result.Deleted != 3 {
		t.Fatalf("retention delete = %#v err=%v", result, err)
	}
	for _, id := range []uint64{completedRecent, pendingOld, errorOld, processingOld} {
		if _, err := GetInformationSeedByID(&handler, id); err != nil {
			t.Fatalf("safe seed %d was removed: %v", id, err)
		}
	}
	for _, id := range []uint64{completedOld, disabledOld, exhaustedOld} {
		if _, err := GetInformationSeedByID(&handler, id); err == nil {
			t.Fatalf("terminal seed %d was retained", id)
		}
	}
}

func TestClaimInformationSeedsSQLitePriorityListMatchesPostgresSemantics(t *testing.T) {
	db := openSQLiteMemoryDB(t)
	defer db.Close()
	createInformationSeedTestSchema(t, db)
	handler := Handler(&SQLiteHandler{db: db, dbms: DBSQLiteStr})
	lowID := createClaimInformationSeedTestSeed(t, &handler, db, "low", "low", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	highID := createClaimInformationSeedTestSeed(t, &handler, db, "high", "high", time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC))
	mediumID := createClaimInformationSeedTestSeed(t, &handler, db, "medium", "medium", time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC))
	claimed, err := ClaimInformationSeeds(&handler, 10, " HIGH, medium ", "priority-list-engine", time.Hour, time.Hour)
	if err != nil {
		t.Fatalf("claim priority list: %v", err)
	}
	assertInformationSeedIDs(t, claimed, []uint64{highID, mediumID})
	if lowID == 0 {
		t.Fatal("unexpected zero low id")
	}
}

func TestRerunExhaustedInformationSeedResetsAutomaticAttempts(t *testing.T) {
	db := openSQLiteMemoryDB(t)
	defer db.Close()
	createInformationSeedTestSchema(t, db)
	handler := Handler(&SQLiteHandler{db: db, dbms: DBSQLiteStr})
	id := createLifecycleInformationSeedTestSeed(t, &handler, db, "exhausted seed", "exhausted", false, sql.NullTime{}, sql.NullTime{Time: time.Now().UTC(), Valid: true}, 5)
	if _, err := db.Exec(`UPDATE InformationSeed SET next_retry_at = ?, claim_token = 'stale', fencing_token = 3 WHERE information_seed_id = ?`, time.Now().UTC().Add(time.Hour), id); err != nil {
		t.Fatalf("prepare exhausted seed: %v", err)
	}
	if err := RerunInformationSeed(&handler, id); err != nil {
		t.Fatalf("rerun exhausted seed: %v", err)
	}
	seed, err := GetInformationSeedByID(&handler, id)
	if err != nil {
		t.Fatalf("load rerun seed: %v", err)
	}
	if seed.Status != "pending" || seed.Attempts != 0 || seed.ClaimToken != "" || seed.FencingToken != 0 || seed.NextRetryAt.Valid || seed.LastError.Valid {
		t.Fatalf("rerun did not reset exhausted accounting: %#v", seed)
	}
}

func TestGenericUpdateAndRemoveRevokeActiveClaims(t *testing.T) {
	db := openSQLiteMemoryDB(t)
	defer db.Close()
	createInformationSeedTestSchema(t, db)
	handler := Handler(&SQLiteHandler{db: db, dbms: DBSQLiteStr})
	seedID := createClaimInformationSeedTestSeed(t, &handler, db, "revoke claim", "high", time.Now().UTC())
	claimed, err := ClaimInformationSeedsContext(context.Background(), &handler, 1, "", "revoke-engine", "revoke-token", time.Hour, time.Hour, time.Minute, 5)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim seed: %#v err=%v", claimed, err)
	}
	seed, err := GetInformationSeedByID(&handler, seedID)
	if err != nil {
		t.Fatalf("load seed: %v", err)
	}
	seed.Disabled = true
	if err := UpdateInformationSeedContext(context.Background(), &handler, seed); err != nil {
		t.Fatalf("update seed: %v", err)
	}
	if err := HeartbeatInformationSeedClaimContext(context.Background(), &handler, seedID, "revoke-token", claimed[0].FencingToken, time.Minute); !errors.Is(err, ErrInformationSeedClaimLost) {
		t.Fatalf("heartbeat after update = %v, want claim lost", err)
	}
	if err := UpdateInformationSeedStatusFencedContext(context.Background(), &handler, seedID, "revoke-token", claimed[0].FencingToken, "completed", "", nil); !errors.Is(err, ErrInformationSeedClaimLost) {
		t.Fatalf("fenced finalize after update = %v, want claim lost", err)
	}

	seed, err = GetInformationSeedByID(&handler, seedID)
	if err != nil {
		t.Fatalf("reload seed: %v", err)
	}
	seed.Disabled = false
	seed.Status = "pending"
	if err := UpdateInformationSeedContext(context.Background(), &handler, seed); err != nil {
		t.Fatalf("enable seed: %v", err)
	}
	reclaimed, err := ClaimInformationSeedsContext(context.Background(), &handler, 1, "", "remove-engine", "remove-token", time.Hour, time.Hour, time.Minute, 5)
	if err != nil || len(reclaimed) != 1 {
		t.Fatalf("reclaim seed: %#v err=%v", reclaimed, err)
	}
	if err := RemoveInformationSeedContext(context.Background(), &handler, seedID); err != nil {
		t.Fatalf("remove seed: %v", err)
	}
	if err := HeartbeatInformationSeedClaimContext(context.Background(), &handler, seedID, "remove-token", reclaimed[0].FencingToken, time.Minute); !errors.Is(err, ErrInformationSeedClaimLost) {
		t.Fatalf("heartbeat after remove = %v, want claim lost", err)
	}
}

func TestClaimReleaseRestoresAttemptAndExpiredFinalClaimExhausts(t *testing.T) {
	db := openSQLiteMemoryDB(t)
	defer db.Close()
	createInformationSeedTestSchema(t, db)
	handler := Handler(&SQLiteHandler{db: db, dbms: DBSQLiteStr})
	seedID := createClaimInformationSeedTestSeed(t, &handler, db, "release attempt", "high", time.Now().UTC())
	claimed, err := ClaimInformationSeedsContext(context.Background(), &handler, 1, "", "release-engine", "release-token", time.Hour, time.Hour, time.Minute, 5)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim: %#v err=%v", claimed, err)
	}
	if err := ReleaseInformationSeedClaimContext(context.Background(), &handler, seedID, "release-token", claimed[0].FencingToken, "pending", "", nil); err != nil {
		t.Fatalf("release claim: %v", err)
	}
	seed, err := GetInformationSeedByID(&handler, seedID)
	if err != nil {
		t.Fatalf("load released seed: %v", err)
	}
	if seed.Status != "pending" || seed.Attempts != 0 || seed.ClaimToken != "" {
		t.Fatalf("release consumed automatic attempt: %#v", seed)
	}
	reclaimed, err := ClaimInformationSeedsContext(context.Background(), &handler, 1, "", "final-engine", "final-token", time.Hour, time.Hour, time.Minute, 1)
	if err != nil || len(reclaimed) != 1 {
		t.Fatalf("final claim: %#v err=%v", reclaimed, err)
	}
	if _, err := db.Exec(`UPDATE InformationSeed SET lease_expires_at = ? WHERE information_seed_id = ?`, time.Now().UTC().Add(-time.Minute), seedID); err != nil {
		t.Fatalf("expire final lease: %v", err)
	}
	if err := ExhaustExpiredInformationSeedClaimsContext(context.Background(), &handler, 1); err != nil {
		t.Fatalf("exhaust expired claim: %v", err)
	}
	seed, err = GetInformationSeedByID(&handler, seedID)
	if err != nil {
		t.Fatalf("load exhausted seed: %v", err)
	}
	if seed.Status != "exhausted" || seed.ClaimToken != "" || seed.LeaseExpiresAt.Valid {
		t.Fatalf("expired final claim not exhausted: %#v", seed)
	}
	if again, err := ClaimInformationSeedsContext(context.Background(), &handler, 1, "", "after-engine", "after-token", time.Hour, time.Hour, time.Minute, 1); err != nil || len(again) != 0 {
		t.Fatalf("exhausted seed reclaimed: %#v err=%v", again, err)
	}
}
