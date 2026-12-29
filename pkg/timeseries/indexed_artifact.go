// Copyright 2026 Paolo Fabio Zaino
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.

package timeseries

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
)

// IndexedArtifactInput describes a persisted artifact after its index linkage succeeds.
// It is shared by all persisted, index-owned artifact sources.
type IndexedArtifactInput struct {
	SourceKind           cfg.TimeSeriesSourceKind
	IndexID              uint64
	RowID                uint64
	LinkID               uint64
	SubjectKey           string
	Name                 string
	RawValue             string
	Value                interface{}
	Occurrences          int64
	Attributes           map[string]interface{}
	ObservedAt           time.Time
	SourceUpdatedAt      *time.Time
	ObjectType           string
	ObjectID             uint64
	Hash                 string
	Details              map[string]interface{}
	NormalizedAttributes map[string]interface{}
	AttributePaths       map[string]string
}

// IndexedArtifactScopeResolver keeps crawler ownership queries outside the emitter.
type IndexedArtifactScopeResolver interface {
	ResolveIndexedArtifactScopes(input IndexedArtifactInput) ([]cdb.TimeSeriesScope, error)
}

// resolvedArtifactScopes is the immutable ownership and identity snapshot for
// one persisted artifact. The slice and its pointer fields are kept private so
// metric evaluation cannot mutate the snapshot returned by the crawler.
type resolvedArtifactScopes struct {
	scopes []cdb.TimeSeriesScope
}

func artifactScopeID(value uint64) *uint64 {
	copy := value
	return &copy
}

// cloneTimeSeriesScope copies every field in the historical scope model,
// including independent storage for each optional identifier.
func cloneTimeSeriesScope(scope cdb.TimeSeriesScope) cdb.TimeSeriesScope {
	clone := scope
	clone.InformationSeedID = cloneArtifactScopeID(scope.InformationSeedID)
	clone.InformationSeedCandidateID = cloneArtifactScopeID(scope.InformationSeedCandidateID)
	clone.SourceID = cloneArtifactScopeID(scope.SourceID)
	clone.SourceInformationSeedID = cloneArtifactScopeID(scope.SourceInformationSeedID)
	clone.IndexID = cloneArtifactScopeID(scope.IndexID)
	clone.EntityID = cloneArtifactScopeID(scope.EntityID)
	clone.SubjectID = cloneArtifactScopeID(scope.SubjectID)
	clone.ObjectID = cloneArtifactScopeID(scope.ObjectID)
	clone.CorrelationRuleID = cloneArtifactScopeID(scope.CorrelationRuleID)
	clone.CorrelationObjectID1 = cloneArtifactScopeID(scope.CorrelationObjectID1)
	clone.CorrelationObjectID2 = cloneArtifactScopeID(scope.CorrelationObjectID2)
	return clone
}

func cloneArtifactScopeID(value *uint64) *uint64 {
	if value == nil {
		return nil
	}
	return artifactScopeID(*value)
}

func (e *Emitter) resolveIndexedArtifactScopes(input IndexedArtifactInput) (resolvedArtifactScopes, error) {
	resolved, err := e.ArtifactScopes.ResolveIndexedArtifactScopes(input)
	if err != nil {
		recordEmitterOperation(metricOperationScopeResolution, "error")
		return resolvedArtifactScopes{}, fmt.Errorf("resolve scopes: %w", err)
	}
	recordEmitterOperation(metricOperationScopeResolution, "success")
	if len(resolved) == 0 {
		indexID := input.IndexID
		resolved = []cdb.TimeSeriesScope{{IndexID: &indexID}}
	}

	snapshot := resolvedArtifactScopes{scopes: make([]cdb.TimeSeriesScope, len(resolved))}
	for i := range resolved {
		scope := cloneTimeSeriesScope(resolved[i])
		scope.SubjectType = string(input.SourceKind)
		scope.SubjectID = artifactScopeID(input.RowID)
		scope.SubjectText = indexedArtifactSubject(input)
		if input.ObjectType != "" && input.ObjectID != 0 {
			scope.ObjectType = input.ObjectType
			scope.ObjectID = artifactScopeID(input.ObjectID)
		}
		snapshot.scopes[i] = scope
	}
	return snapshot, nil
}

// EmitIndexedArtifact emits matching persisted-artifact metrics through the shared
// parsing, privacy, change-detection, dedupe, and persistence path.
func (e *Emitter) EmitIndexedArtifact(snapshot *EnabledMetricSnapshot, input IndexedArtifactInput) error {
	if e == nil || e.Repository == nil || e.ArtifactScopes == nil || e.Config == nil || !e.Config.Enabled {
		return nil
	}
	if !isIndexedArtifactSource(input.SourceKind) {
		return nil
	}
	metrics := snapshot.source(input.SourceKind)
	if len(metrics) == 0 {
		return nil
	}
	resolvedScopes, err := e.resolveIndexedArtifactScopes(input)
	if err != nil {
		return e.handleFailure(e.Config.Defaults.FailurePolicy, "resolve artifact scopes", err)
	}
	for i := range metrics {
		metric := metrics[i]
		if err := e.emitIndexedArtifactMetric(snapshot, metric, input, resolvedScopes); err != nil {
			policy := metric.FailurePolicy
			if policy == "" {
				policy = e.Config.Defaults.FailurePolicy
			}
			if failure := e.handleFailure(policy, fmt.Sprintf("emit metric %q", metric.Key), err); failure != nil {
				return failure
			}
		}
	}
	return nil
}

func (e *Emitter) emitIndexedArtifactMetric(snapshot *EnabledMetricSnapshot, metric cdb.TimeSeriesMetric, input IndexedArtifactInput, resolvedScopes resolvedArtifactScopes) error {
	selector, err := decodeMap(metric.Selector)
	if err != nil {
		return fmt.Errorf("decode selector: %w", err)
	}
	if e.preferNormalizedObjectAttribute(snapshot, metric, input, selector) {
		return nil
	}
	selected, transformations, matched, err := selectIndexedArtifactValue(input, selector)
	if err != nil || !matched {
		return err
	}
	value, err := parseIndexedArtifactValue(metric.ValueType, selected)
	if err != nil {
		return err
	}
	dimensions, err := e.resolveIndexedArtifactDimensions(metric, input, selected)
	if err == nil {
		dimensions, err = redactDimensions(dimensions, e.preparationPolicy(metric).RedactPatterns)
	}
	if err != nil {
		return err
	}
	observedAt := input.ObservedAt.UTC()
	if observedAt.IsZero() {
		observedAt = e.now()
	}
	effectiveAt, sourceUpdatedAt, timestampSource, err := e.resolveIndexedArtifactTimes(metric, input, selected)
	if err != nil {
		return err
	}
	bucketStart, bucketEnd, err := cdb.TimeSeriesBucketBounds(observedAt, metric.Bucket)
	if err != nil {
		return err
	}
	e.debugf("indexed_artifact source=%s metric=%q row_id=%d scopes=%d", input.SourceKind, metric.Key, input.RowID, len(resolvedScopes.scopes))
	basePolicy := e.preparationPolicy(metric)
	cardinalityPolicy := e.cardinalityPolicy(metric)
	for i := range resolvedScopes.scopes {
		recordEmitterOperation(metricOperationObservationAttempt, "attempted")
		// Every observation owns a complete copy; neither preparation nor a
		// historical lookup can retain or alter the artifact snapshot.
		scope := cloneTimeSeriesScope(resolvedScopes.scopes[i])
		policy := basePolicy
		if e.Cardinality != nil {
			policy.CardinalityExceeded, err = e.Cardinality.Exceeded(metric, scope, dimensions, cardinalityPolicy)
			if err != nil {
				recordEmitterOperation(metricOperationCardinalityCheck, "error")
				return fmt.Errorf("check cardinality: %w", err)
			}
			recordEmitterOperation(metricOperationCardinalityCheck, "success")
		}
		observation := cdb.TimeSeriesObservation{MetricID: metric.ID, ObservedAt: observedAt, EffectiveAt: effectiveAt, CollectedAt: e.now(), SourceUpdatedAt: sourceUpdatedAt, BucketStart: bucketStart, BucketEnd: bucketEnd, Scope: scope, Value: value, Dimensions: cloneMap(dimensions)}
		prepared, prepareErr := cdb.PrepareTimeSeriesObservation(observation, metric.ValueType, policy)
		if prepareErr != nil {
			if policy.CardinalityExceeded && errors.Is(prepareErr, cdb.ErrTimeSeriesValueRejected) {
				e.debugf("observation metric=%q result=cardinality_rejected", metric.Key)
				continue
			}
			return prepareErr
		}
		observation = prepared.Observation
		lookupScope := indexedArtifactChangeScope(scope, input, selector)
		previous, previousErr := e.Repository.PreviousObservation(cdb.TimeSeriesChangeLookup{MetricID: metric.ID, Scope: lookupScope, Dimensions: observation.Dimensions, Before: observedAt, TimeBasis: metric.TimeBasis})
		if previousErr != nil && !errors.Is(previousErr, cdb.ErrTimeSeriesObservationNotFound) {
			recordEmitterOperation(metricOperationPreviousLookup, "error")
			return fmt.Errorf("lookup previous observation: %w", previousErr)
		}
		if errors.Is(previousErr, cdb.ErrTimeSeriesObservationNotFound) {
			recordEmitterOperation(metricOperationPreviousLookup, "not_found")
		} else {
			recordEmitterOperation(metricOperationPreviousLookup, "found")
		}
		applyChange(&observation, previous, previousErr, observedAt)
		nonce := ""
		if metric.DedupeScope == cfg.TimeSeriesDedupeNone {
			nonce = fmt.Sprintf("%s:%d:%d:%s", input.SourceKind, input.RowID, input.LinkID, observedAt.Format(time.RFC3339Nano))
		}
		observation.DedupeKey, err = cdb.TimeSeriesDedupeKey(metric.DedupeScope, metric.ID, observation, nonce)
		if err != nil {
			return err
		}
		provenance := map[string]interface{}{
			"source_kind":   string(input.SourceKind),
			"row_id":        input.RowID,
			"link_id":       input.LinkID,
			"index_id":      input.IndexID,
			"subject_key":   indexedArtifactSubject(input),
			"parser":        string(metric.ValueType),
			"artifact_type": string(input.SourceKind),
			"source_row_id": input.RowID,
		}
		switch input.SourceKind {
		case cfg.TimeSeriesSourceKeyword:
			provenance["keyword_id"] = input.RowID
			provenance["keyword_index_id"] = input.LinkID
			provenance["normalized_keyword"] = input.SubjectKey
			provenance["occurrences"] = input.Occurrences
		case cfg.TimeSeriesSourceMetatag:
			provenance["metatag_id"] = input.RowID
			provenance["metatag_index_id"] = input.LinkID
			provenance["normalized_name"] = input.SubjectKey
		}
		if input.ObjectType != "" {
			provenance["object_type"] = input.ObjectType
			provenance["object_id"] = input.ObjectID
		}
		if path := stringValue(selector["path"]); path != "" {
			provenance["selector_path"] = path
		}
		if derived := artifactDerivation(selector, transformations); derived != "" {
			provenance["derived_value"] = derived
		}
		if timestampSource != "" {
			provenance["timestamp_source"] = timestampSource
		}
		if len(transformations) > 0 {
			provenance["transformations"] = transformations
		}
		if prepared.Redacted {
			provenance["redacted"] = true
		}
		if prepared.HashedOnly {
			provenance["hash_only"] = true
		}
		if prepared.Truncated {
			provenance["truncated"] = true
		}
		observation.Provenance, err = json.Marshal(provenance)
		if err != nil {
			return err
		}
		observation.ProvenanceHash, err = cdb.TimeSeriesProvenanceHash(observation.Provenance)
		if err != nil {
			return err
		}
		insertResult, insertErr := e.Repository.InsertObservation(&observation)
		if insertErr != nil {
			recordEmitterOperation(metricOperationInsert, "error")
			err = insertErr
			return err
		}
		if insertResult.Duplicate {
			recordEmitterOperation(metricOperationInsert, "duplicate")
			e.debugf("observation metric=%q result=duplicate observation_id=%d", metric.Key, insertResult.ObservationID)
		} else {
			recordEmitterOperation(metricOperationInsert, "inserted")
			e.debugf("observation metric=%q result=inserted observation_id=%d", metric.Key, insertResult.ObservationID)
		}
	}
	return nil
}

func parseIndexedArtifactValue(valueType cfg.TimeSeriesValueType, input interface{}) (cdb.TimeSeriesValue, error) {
	if valueType != cfg.TimeSeriesValueCount {
		return parseValue(valueType, input)
	}
	value := reflect.ValueOf(input)
	if input == nil {
		return parseValue(cfg.TimeSeriesValueInteger, 0)
	}
	if value.Kind() == reflect.Array || value.Kind() == reflect.Slice || value.Kind() == reflect.Map || value.Kind() == reflect.String {
		return parseValue(cfg.TimeSeriesValueInteger, value.Len())
	}
	if _, err := strconv.ParseInt(strings.TrimSpace(fmt.Sprint(input)), 10, 64); err == nil {
		return parseValue(cfg.TimeSeriesValueInteger, input)
	}
	return parseValue(cfg.TimeSeriesValueInteger, 1)
}

func selectIndexedArtifactValue(input IndexedArtifactInput, selector map[string]interface{}) (interface{}, []string, bool, error) {
	if input.SourceKind != cfg.TimeSeriesSourceKeyword && input.SourceKind != cfg.TimeSeriesSourceMetatag {
		value, ok, err := resolveIndexedArtifactSelector(selector, input, input.Value)
		if err != nil || !ok {
			return nil, nil, false, err
		}
		if expected, exists := selector["equals"]; exists && fmt.Sprint(value) != fmt.Sprint(expected) {
			return nil, nil, false, nil
		}
		operation := strings.ToLower(strings.TrimSpace(stringValue(selector["operation"])))
		if operation == "" {
			operation = strings.ToLower(strings.TrimSpace(stringValue(selector["derive"])))
		}
		transformations := stringSlice(selector["transformations"])
		if one := stringValue(selector["transform"]); one != "" {
			transformations = append(transformations, one)
		}
		provenanceTransformations := append([]string(nil), transformations...)
		if operation != "" {
			var derived string
			value, derived, err = deriveIndexedArtifactValue(value, operation, input.ObservedAt)
			if err != nil {
				return nil, provenanceTransformations, false, err
			}
			provenanceTransformations = append(provenanceTransformations, derived)
		}
		value, err = applyTransformations(value, transformations)
		return value, provenanceTransformations, err == nil, err
	}
	caseInsensitive := true
	exact := stringValue(selector["subject_key"])
	if exact == "" {
		if input.SourceKind == cfg.TimeSeriesSourceKeyword {
			exact = stringValue(selector["keyword"])
		} else {
			exact = stringValue(selector["metatag_name"])
			if exact == "" {
				exact = stringValue(selector["name"])
			}
		}
	}
	if exact == "" {
		exact = stringValue(selector["equals"])
	}
	if exact != "" && !artifactTextEqual(input.SubjectKey, exact, caseInsensitive) {
		return nil, nil, false, nil
	}
	matchValue := input.SubjectKey
	if rule, ok := selector["rule"].(map[string]interface{}); ok {
		matched, err := matchArtifactRule(matchValue, rule, caseInsensitive)
		if err != nil || !matched {
			return nil, nil, false, err
		}
	}
	expression := stringValue(selector["subject_regex"])
	if expression == "" {
		expression = stringValue(selector["regex"])
	}
	if expression != "" {
		if caseInsensitive && !strings.HasPrefix(expression, "(?") {
			expression = "(?i)" + expression
		}
		re, err := regexp.Compile(expression)
		if err != nil {
			return nil, nil, false, err
		}
		if !re.MatchString(matchValue) {
			return nil, nil, false, nil
		}
	}
	value := input.Value
	if from := stringValue(selector["from"]); from != "" {
		resolved, ok, err := resolveIndexedArtifactSelector(map[string]interface{}{"from": from, "path": selector["path"]}, input, value)
		if err != nil || !ok {
			return nil, nil, false, err
		}
		value = resolved
	}
	transformations := stringSlice(selector["transformations"])
	if one := stringValue(selector["transform"]); one != "" {
		transformations = append(transformations, one)
	}
	value, err := applyTransformations(value, transformations)
	return value, transformations, err == nil, err
}

func matchArtifactRule(value string, rule map[string]interface{}, caseInsensitive bool) (bool, error) {
	normalize := func(text string) string {
		if caseInsensitive {
			return strings.ToLower(text)
		}
		return text
	}
	candidate := normalize(value)
	for key, raw := range rule {
		expected := normalize(stringValue(raw))
		switch strings.ToLower(key) {
		case "equals":
			if candidate != expected {
				return false, nil
			}
		case "contains":
			if !strings.Contains(candidate, expected) {
				return false, nil
			}
		case "prefix", "starts_with":
			if !strings.HasPrefix(candidate, expected) {
				return false, nil
			}
		case "suffix", "ends_with":
			if !strings.HasSuffix(candidate, expected) {
				return false, nil
			}
		case "regex":
			expression := stringValue(raw)
			if caseInsensitive && !strings.HasPrefix(expression, "(?") {
				expression = "(?i)" + expression
			}
			re, err := regexp.Compile(expression)
			if err != nil {
				return false, err
			}
			if !re.MatchString(value) {
				return false, nil
			}
		default:
			return false, fmt.Errorf("unsupported artifact rule %q", key)
		}
	}
	return true, nil
}

func artifactTextEqual(left, right string, caseInsensitive bool) bool {
	if caseInsensitive {
		return strings.EqualFold(strings.TrimSpace(left), strings.TrimSpace(right))
	}
	return strings.TrimSpace(left) == strings.TrimSpace(right)
}

func (e *Emitter) resolveIndexedArtifactDimensions(metric cdb.TimeSeriesMetric, input IndexedArtifactInput, selected interface{}) (map[string]interface{}, error) {
	var definitions []cfg.TimeSeriesDimensionConfig
	if configured := findMetricConfig(e.Config.Metrics, metric.Key); configured != nil {
		definitions = configured.Dimensions
	}
	if len(definitions) == 0 && len(metric.Dimensions) > 0 {
		if err := json.Unmarshal(metric.Dimensions, &definitions); err != nil {
			return nil, fmt.Errorf("decode dimensions: %w", err)
		}
	}
	result := make(map[string]interface{}, len(definitions))
	for _, definition := range definitions {
		value, ok, err := resolveIndexedArtifactSelector(definition.Selector, input, selected)
		if err != nil {
			return nil, fmt.Errorf("dimension %q: %w", definition.Key, err)
		}
		if ok {
			result[definition.Key] = value
		}
	}
	return result, nil
}

func resolveIndexedArtifactSelector(selector map[string]interface{}, input IndexedArtifactInput, selected interface{}) (interface{}, bool, error) {
	if constant, ok := selector["constant"]; ok {
		return constant, true, nil
	}
	var root interface{}
	switch stringValue(selector["from"]) {
	case "value":
		root = selected
	case "content", "raw_value":
		root = input.RawValue
	case "subject", "subject_key", "name", "keyword":
		root = input.SubjectKey
	case "occurrences":
		root = input.Occurrences
	case "details", "stored_details":
		root = input.Details
	case "attributes", "metadata":
		root = input.Attributes
	case "hash", "content_hash":
		root = input.Hash
	case "metric", "artifact":
		root = map[string]interface{}{"source_kind": string(input.SourceKind), "subject_key": input.SubjectKey, "name": input.Name, "row_id": input.RowID, "link_id": input.LinkID, "index_id": input.IndexID, "object_type": input.ObjectType, "object_id": input.ObjectID, "hash": input.Hash, "occurrences": input.Occurrences}
	default:
		if len(input.Details) > 0 {
			root = input.Details
		} else {
			root = input.Attributes
		}
	}
	if root == nil {
		return nil, false, nil
	}
	if path := stringValue(selector["path"]); path != "" {
		if text, ok := root.(string); ok {
			decoded, err := cmn.DecodeJSONStringUseNumber(text)
			if err != nil {
				return nil, false, fmt.Errorf("selector path %q requires JSON: %w", path, err)
			}
			root = decoded
		}
		value, ok := lookupPath(root, path)
		return value, ok, nil
	}
	return root, true, nil
}

func (e *Emitter) resolveIndexedArtifactTimes(metric cdb.TimeSeriesMetric, input IndexedArtifactInput, selected interface{}) (*time.Time, *time.Time, string, error) {
	var timestampSelector map[string]interface{}
	if configured := findMetricConfig(e.Config.Metrics, metric.Key); configured != nil {
		timestampSelector = configured.TimestampSelector
	}
	var selectedTime *time.Time
	timestampSource := ""
	if len(timestampSelector) > 0 {
		value, ok, err := resolveIndexedArtifactSelector(timestampSelector, input, selected)
		if err != nil {
			return nil, nil, "", err
		}
		if !ok {
			return nil, nil, "", fmt.Errorf("timestamp selector is not resolvable")
		}
		parsed, err := parseTimestamp(value)
		if err != nil {
			return nil, nil, "", err
		}
		selectedTime = &parsed
		timestampSource = stringValue(timestampSelector["from"])
		if timestampSource == "" {
			timestampSource = "attributes"
		}
	}
	switch metric.TimeBasis {
	case "", cfg.TimeSeriesTimeObservedAt:
		return nil, nil, timestampSource, nil
	case cfg.TimeSeriesTimeSourceTimestamp:
		if selectedTime == nil && input.SourceUpdatedAt != nil {
			value := input.SourceUpdatedAt.UTC()
			selectedTime = &value
			timestampSource = "stored_source_timestamp"
		}
		if selectedTime == nil {
			return nil, nil, "", fmt.Errorf("source timestamp is not resolvable")
		}
		return nil, selectedTime, timestampSource, nil
	case cfg.TimeSeriesTimeEventAt:
		if selectedTime == nil {
			return nil, nil, "", fmt.Errorf("event timestamp is not resolvable")
		}
		return selectedTime, nil, timestampSource, nil
	default:
		return nil, nil, "", fmt.Errorf("unsupported time basis %q", metric.TimeBasis)
	}
}

func isIndexedArtifactSource(kind cfg.TimeSeriesSourceKind) bool {
	switch kind {
	case cfg.TimeSeriesSourceKeyword, cfg.TimeSeriesSourceMetatag, cfg.TimeSeriesSourceWebObject,
		cfg.TimeSeriesSourceHTTPInfo, cfg.TimeSeriesSourceNetInfo, cfg.TimeSeriesSourceScreenshot,
		cfg.TimeSeriesSourceFile:
		return true
	default:
		return false
	}
}

func deriveIndexedArtifactValue(value interface{}, operation string, observedAt time.Time) (interface{}, string, error) {
	switch operation {
	case "presence", "present", "exists":
		return artifactValuePresent(value), "presence", nil
	case "count", "length":
		reflected := reflect.ValueOf(value)
		if value == nil {
			return 0, "count", nil
		}
		switch reflected.Kind() {
		case reflect.Array, reflect.Slice, reflect.Map, reflect.String:
			return reflected.Len(), "count", nil
		default:
			return 1, "count", nil
		}
	case "sha256", "hash":
		canonical, err := cdb.CanonicalTimeSeriesJSON(value)
		if err != nil {
			return nil, "", err
		}
		return cdb.TimeSeriesSubjectHash(string(canonical)), "sha256", nil
	case "days_until", "remaining_days":
		at, err := parseTimestamp(value)
		if err != nil {
			return nil, "", err
		}
		basis := observedAt.UTC()
		if basis.IsZero() {
			basis = time.Now().UTC()
		}
		return at.Sub(basis).Hours() / 24, "days_until(observed_at)", nil
	case "duration_until", "seconds_until":
		at, err := parseTimestamp(value)
		if err != nil {
			return nil, "", err
		}
		basis := observedAt.UTC()
		if basis.IsZero() {
			basis = time.Now().UTC()
		}
		return at.Sub(basis).Seconds(), "duration_until(observed_at)", nil
	case "days_since":
		at, err := parseTimestamp(value)
		if err != nil {
			return nil, "", err
		}
		basis := observedAt.UTC()
		if basis.IsZero() {
			basis = time.Now().UTC()
		}
		return basis.Sub(at).Hours() / 24, "days_since(observed_at)", nil
	case "duration_since", "seconds_since":
		at, err := parseTimestamp(value)
		if err != nil {
			return nil, "", err
		}
		basis := observedAt.UTC()
		if basis.IsZero() {
			basis = time.Now().UTC()
		}
		return basis.Sub(at).Seconds(), "duration_since(observed_at)", nil
	default:
		return nil, "", fmt.Errorf("unsupported artifact derivation %q", operation)
	}
}

func artifactValuePresent(value interface{}) bool {
	if value == nil {
		return false
	}
	reflected := reflect.ValueOf(value)
	switch reflected.Kind() {
	case reflect.Array, reflect.Slice, reflect.Map, reflect.String:
		return reflected.Len() > 0
	case reflect.Pointer, reflect.Interface:
		return !reflected.IsNil()
	default:
		return true
	}
}

func artifactDerivation(selector map[string]interface{}, transformations []string) string {
	if value := stringValue(selector["operation"]); value != "" {
		return value
	}
	if value := stringValue(selector["derive"]); value != "" {
		return value
	}
	for _, transformation := range transformations {
		switch strings.ToLower(transformation) {
		case "count", "length", "sha256", "hash", "days_until", "remaining_days", "duration_until", "seconds_until", "days_since", "duration_since", "seconds_since":
			return transformation
		}
	}
	return ""
}

func (e *Emitter) preferNormalizedObjectAttribute(snapshot *EnabledMetricSnapshot, _ cdb.TimeSeriesMetric, input IndexedArtifactInput, selector map[string]interface{}) bool {
	if input.ObjectType == "" || input.ObjectID == 0 || len(input.NormalizedAttributes) == 0 || e.Repository == nil {
		return false
	}
	path := strings.TrimPrefix(strings.TrimPrefix(stringValue(selector["path"]), "$"), ".")
	explicitKey := stringValue(selector["attribute_key"])
	metrics := snapshot.sourceObject(cfg.TimeSeriesSourceObjectAttribute, input.ObjectType)
	for _, candidate := range metrics {
		candidateSelector, decodeErr := decodeMap(candidate.Selector)
		if decodeErr != nil {
			continue
		}
		key := stringValue(candidateSelector["attribute_key"])
		_, exists := input.NormalizedAttributes[key]
		if !exists {
			continue
		}
		candidatePath := strings.TrimPrefix(strings.TrimPrefix(input.AttributePaths[key], "$"), ".")
		if explicitKey != "" && explicitKey != key {
			continue
		}
		if explicitKey == "" && path != "" && candidatePath != path {
			continue
		}
		return true
	}
	return false
}

func indexedArtifactChangeScope(scope cdb.TimeSeriesScope, input IndexedArtifactInput, selector map[string]interface{}) cdb.TimeSeriesScope {
	changeScope := strings.ToLower(strings.TrimSpace(stringValue(selector["change_scope"])))
	from := strings.ToLower(strings.TrimSpace(stringValue(selector["from"])))
	if changeScope == "index" || changeScope == "source" || (input.SourceKind == cfg.TimeSeriesSourceWebObject && (from == "hash" || from == "content_hash")) {
		scope.SubjectType = ""
		scope.SubjectID = nil
		scope.SubjectText = ""
		scope.ObjectType = ""
		scope.ObjectID = nil
		if changeScope == "source" {
			scope.IndexID = nil
		}
	}
	return scope
}

func indexedArtifactSubject(input IndexedArtifactInput) string {
	if input.SourceKind == cfg.TimeSeriesSourceKeyword || input.SourceKind == cfg.TimeSeriesSourceMetatag {
		return input.SubjectKey
	}
	if input.Hash != "" {
		return input.Hash
	}
	if input.SubjectKey == "" {
		return ""
	}
	return cdb.TimeSeriesSubjectHash(input.SubjectKey)
}
