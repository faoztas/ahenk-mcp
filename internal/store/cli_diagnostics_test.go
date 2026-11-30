// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/faoztas/ahenk-mcp/internal/model"
)

func TestCLIDiagnosticReasons(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		for _, reason := range []string{"cli_invalid_config", "cli_invalid_arguments", "PRIVATE_STDERR_MARKER"} {
			j := model.Job{Status: model.Failed, Reason: "EXECUTION_FAILED", Attempts: []model.Attempt{{Provider: provider, Code: "EXECUTION_FAILED", ProviderReason: reason}}}
			view := ProjectRoutingEvidence(j, nil)
			wire, err := json.Marshal(view)
			if err != nil || strings.Contains(string(wire), "PRIVATE_STDERR_MARKER") {
				t.Fatal("unexpected diagnostic contents")
			}
			last := view.ExecutionAttempts[0]
			if reason != "PRIVATE_STDERR_MARKER" && (last.ProviderReason != reason || last.FailureStage != "cli_startup" || view.NextAction == "") {
				t.Errorf("missing %s %s diagnostic", provider, reason)
			}
		}
	}
}

func TestPersistOnlyKnownCLIFaultReason(t *testing.T) {
	for _, provider := range []string{"codex", "claude", "opencode"} {
		for _, reason := range []string{"cli_invalid_config", "cli_invalid_arguments", "unclassified-message"} {
			j := model.Job{Attempts: []model.Attempt{{Provider: provider, ProviderReason: reason}}}
			b, err := marshalJob(j)
			if err != nil {
				t.Fatal(err)
			}
			var restored model.Job
			if err := unmarshalJob(b, &restored); err != nil {
				t.Fatal(err)
			}
			want := reason
			if provider != "opencode" && reason == "unclassified-message" {
				want = ""
			}
			if restored.Attempts[0].ProviderReason != want {
				t.Errorf("%s persisted unexpected reason", provider)
			}
			if j.Attempts[0].ProviderReason != reason {
				t.Error("mutated caller's attempt")
			}
		}
	}
}

func TestPublicVerificationMarkers(t *testing.T) {
	j := model.Job{Result: &model.Result{Verification: []string{"SCOPED_CONTEXT", "PROCESS_EXIT", "PRIVATE_MARKER", "OBJECTIVE_ONLY", "SCOPED_CONTEXT"}}}
	wire, err := json.Marshal(ProjectRoutingEvidence(j, nil))
	var out struct{ Verification []string }
	if err != nil || json.Unmarshal(wire, &out) != nil || strings.Join(out.Verification, ",") != "SCOPED_CONTEXT,PROCESS_EXIT,OBJECTIVE_ONLY" {
		t.Fatal("expected bounded known verification outcomes")
	}
}

func TestSchedulerReasonsProjected(t *testing.T) {
	for _, reason := range strings.Fields(`OPENCODE_CATALOG_UNVERIFIED OPENCODE_CATALOG_EMPTY
		OPENCODE_TASK_POLICY OPENCODE_PINNED_ROUTE_REQUIRED OPENCODE_ROUTE_UNVERIFIED
		AUDIT_ROLE_OR_FRESHNESS_GATE CIRCUIT_BREAKER_OPEN DEADLINE_BUDGET ALREADY_ATTEMPTED
		DISTINCT_PROVIDER_REQUIRED CHECKPOINT_DISTINCT_PROVIDER_REQUIRED NATIVE_CHILD_PROVIDER_UNAVAILABLE
		SESSION_PROVIDER_UNAVAILABLE SYNTHETIC_READ_ONLY_PILOT OFFLINE_PROVIDER_REQUIRED
		FIXTURE_REQUIRES_SYNTHETIC_DATA FIXTURE_ROUTE_REQUIRES_EXPLICIT_OFFLINE_POLICY`) {
		if got := ProjectRoutingEvidence(model.Job{Reason: reason}, nil).ReasonCode; got != reason {
			t.Errorf("projected %s as %q", reason, got)
		}
	}
}
