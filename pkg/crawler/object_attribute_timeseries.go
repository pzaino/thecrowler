// Copyright 2026 Paolo Fabio Zaino
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.

package crawler

import (
	"context"
	"database/sql"
	"fmt"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	tse "github.com/pzaino/thecrowler/v2/pkg/timeseries"
)

type crawlerTimeSeriesLogger struct{}

func (crawlerTimeSeriesLogger) Debugf(format string, args ...interface{}) {
	cmn.DebugMsg(cmn.DbgLvlDebug4, "[DEBUG-Indexing] TimeSeries "+format, args...)
}

func (crawlerTimeSeriesLogger) Errorf(format string, args ...interface{}) {
	cmn.DebugMsg(cmn.DbgLvlError, "time-series "+format, args...)
}

type crawlerObjectAttributeScopeResolver struct{ tx *sql.Tx }

func (r crawlerObjectAttributeScopeResolver) ResolveScopes(input tse.ObjectAttributeInput) ([]cdb.TimeSeriesScope, error) {
	if r.tx == nil {
		return nil, fmt.Errorf("object-attribute scope transaction is nil")
	}
	rows, err := r.tx.Query(`
		SELECT DISTINCT woi.index_id, ssi.source_id,
		       sisi.source_information_seed_id, sisi.information_seed_id, em.entity_id
		FROM WebObjectsIndex woi
		JOIN SourceSearchIndex ssi ON ssi.index_id = woi.index_id
		LEFT JOIN SourceInformationSeedIndex sisi
		  ON sisi.source_id = ssi.source_id AND sisi.deleted_at IS NULL
		LEFT JOIN EntityMemberships em
		  ON em.object_type = $1 AND em.object_id = $2
		WHERE woi.object_id = $2`, input.ObjectType, input.ObjectID)
	if err != nil {
		return nil, fmt.Errorf("resolve object-attribute source links: %w", err)
	}
	defer rows.Close()
	scopes := []cdb.TimeSeriesScope{}
	for rows.Next() {
		var indexID, sourceID uint64
		var sourceSeedID, seedID, entityID sql.NullInt64
		if err = rows.Scan(&indexID, &sourceID, &sourceSeedID, &seedID, &entityID); err != nil {
			return nil, err
		}
		objectID := input.ObjectID
		scope := cdb.TimeSeriesScope{IndexID: &indexID, SourceID: &sourceID, ObjectType: input.ObjectType, ObjectID: &objectID}
		if sourceSeedID.Valid {
			value := uint64(sourceSeedID.Int64)
			scope.SourceInformationSeedID = &value
		}
		if seedID.Valid {
			value := uint64(seedID.Int64)
			scope.InformationSeedID = &value
		}
		if entityID.Valid {
			value := uint64(entityID.Int64)
			scope.EntityID = &value
		}
		scopes = append(scopes, scope)
	}
	return scopes, rows.Err()
}

func loadObjectAttributeSiblings(tx *sql.Tx, objectID uint64, objectType, contextRef string) (map[string]interface{}, error) {
	query := `SELECT attribute_key, normalized_value FROM ObjectAttributes WHERE object_type = $1 AND object_id = $2`
	args := []interface{}{objectType, objectID}
	if contextRef != "" {
		query += ` AND context_ref = $3`
		args = append(args, contextRef)
	}
	query += ` ORDER BY created_at, attribute_id`
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("load sibling object attributes: %w", err)
	}
	defer rows.Close()
	values := map[string]interface{}{}
	for rows.Next() {
		var key, value string
		if err = rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		if existing, ok := values[key]; ok {
			switch typed := existing.(type) {
			case []interface{}:
				values[key] = append(typed, value)
			default:
				values[key] = []interface{}{typed, value}
			}
		} else {
			values[key] = value
		}
	}
	return values, rows.Err()
}

type crawlerTimeSeriesCardinalityGuard struct{ tx *sql.Tx }

func (g crawlerTimeSeriesCardinalityGuard) Exceeded(metric cdb.TimeSeriesMetric, scope cdb.TimeSeriesScope, dimensions map[string]interface{}, policy cfg.TimeSeriesCardinalityConfig) (bool, error) {
	return cdb.TimeSeriesCardinalityExceededTx(context.Background(), g.tx, cdb.DBPostgresStr, metric.ID, scope, dimensions, policy)
}
