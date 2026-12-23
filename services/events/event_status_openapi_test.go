package main

import (
	"testing"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
)

func TestEventStatusOpenAPIUsesEventIDWithoutPagination(t *testing.T) {
	spec := cmn.BuildOpenAPISpec([]cmn.APIRoute{{
		Path:          "/v1/event/status",
		Methods:       []string{"GET"},
		Description:   "Check the status of an event by its ID",
		SuccessStatus: 200,
		QueryType:     eventStatusQuery{},
	}}, cmn.OpenAPIOptions{Title: "test", Version: "v1"})
	operation, ok := spec.Paths["/v1/event/status"]["get"]
	if !ok {
		t.Fatal("event status GET operation missing")
	}
	if len(operation.Parameters) != 1 || operation.Parameters[0].Name != "event_id" || !operation.Parameters[0].Required {
		t.Fatalf("event status parameters = %+v, want required event_id only", operation.Parameters)
	}
	for _, parameter := range operation.Parameters {
		if parameter.Name == "q" || parameter.Name == "limit" || parameter.Name == "offset" {
			t.Fatalf("event status lookup unexpectedly exposes pagination/generic query parameter %q", parameter.Name)
		}
	}
}
