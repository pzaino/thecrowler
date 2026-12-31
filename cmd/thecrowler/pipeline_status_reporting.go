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

package main

import (
	crowler "github.com/pzaino/thecrowler/v2/pkg/crawler"
)

type reportingStatusView struct {
	Status   *crowler.Status
	Snapshot crowler.StatusSnapshot
	Active   bool
}

// reportingStatusViews captures a read-only view of status objects from either
// the ownership-aware registry or the legacy slice shape used by older
// internal callers/tests. It never holds the registry lock while snapshotting
// individual status values.
func reportingStatusViews(source interface{}) []reportingStatusView {
	switch typed := source.(type) {
	case nil:
		return nil
	case *pipelineStatusRegistry:
		if typed == nil {
			return nil
		}
		views := typed.views()
		result := make([]reportingStatusView, 0, len(views))
		for _, view := range views {
			if view.Status == nil {
				continue
			}
			result = append(result, reportingStatusView{
				Status:   view.Status,
				Snapshot: view.Status.Snapshot(),
				Active:   view.Active,
			})
		}
		return result
	case *[]crowler.Status:
		if typed == nil {
			return nil
		}
		result := make([]reportingStatusView, 0, len(*typed))
		for idx := range *typed {
			snapshot := (*typed)[idx].Snapshot()
			result = append(result, reportingStatusView{
				Status:   &(*typed)[idx],
				Snapshot: snapshot,
				Active:   snapshot.PipelineRunning == 1,
			})
		}
		return result
	case []crowler.Status:
		result := make([]reportingStatusView, 0, len(typed))
		for idx := range typed {
			snapshot := typed[idx].Snapshot()
			result = append(result, reportingStatusView{
				Status:   &typed[idx],
				Snapshot: snapshot,
				Active:   snapshot.PipelineRunning == 1,
			})
		}
		return result
	case []*crowler.Status:
		result := make([]reportingStatusView, 0, len(typed))
		for _, status := range typed {
			if status == nil {
				continue
			}
			snapshot := status.Snapshot()
			result = append(result, reportingStatusView{
				Status:   status,
				Snapshot: snapshot,
				Active:   snapshot.PipelineRunning == 1,
			})
		}
		return result
	case *[]*crowler.Status:
		if typed == nil {
			return nil
		}
		result := make([]reportingStatusView, 0, len(*typed))
		for _, status := range *typed {
			if status == nil {
				continue
			}
			snapshot := status.Snapshot()
			result = append(result, reportingStatusView{
				Status:   status,
				Snapshot: snapshot,
				Active:   snapshot.PipelineRunning == 1,
			})
		}
		return result
	default:
		return nil
	}
}

func statusSnapshotFrom(source interface{}) (crowler.StatusSnapshot, bool) {
	switch typed := source.(type) {
	case nil:
		return crowler.StatusSnapshot{}, false
	case *crowler.Status:
		if typed == nil {
			return crowler.StatusSnapshot{}, false
		}
		return typed.Snapshot(), true
	case crowler.StatusSnapshot:
		return typed, true
	case *crowler.StatusSnapshot:
		if typed == nil {
			return crowler.StatusSnapshot{}, false
		}
		return *typed, true
	default:
		return crowler.StatusSnapshot{}, false
	}
}
