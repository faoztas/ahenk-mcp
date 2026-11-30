// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/model"
	"github.com/faoztas/ahenk-mcp/internal/readiness"
	"github.com/faoztas/ahenk-mcp/internal/store"
)

const pilotCandidate = "a2b4c6d8a2b4c6d8a2b4c6d8a2b4c6d8a2b4c6d8a2b4c6d8a2b4c6d8a2b4c6d8"

func pilotFixtureBuild(id, arch string) pilotBuild {
	return pilotBuild{id: id, arch: arch, base: strings.Repeat("1", 40), manifest: model.Hash([]byte("manifest")), snapshot: model.Hash([]byte("snapshot")), binary: pilotCandidate}
}

func pilotFixture(id, arch, host, worker, selected string) pilotDirection {
	call := func(tool, key string) pilotCall {
		return pilotCall{ID: key, Server: "ahenk", Tool: tool, Host: host, Kind: readiness.EvidenceKindSynthetic, JobID: "job-1"}
	}
	discovery := call("list_capabilities", "discover")
	discovery.JobID, discovery.RepoID = "", "pilot-"+id
	submit := call("delegate_task", "submit")
	submit.RepoID, submit.RequestID = discovery.RepoID, "pilot-"+id+"-1"
	marker := "AHENK-" + strings.ToUpper(id) + "-1"
	submit.ArgsSHA256 = model.Digest(map[string]any{
		"repo_id": discovery.RepoID, "request_id": submit.RequestID, "target": map[string]string{"provider": worker, "model": selected},
		"mode": "read_only", "data_class": "synthetic", "allowed_paths": []string{"fixture.txt"}, "execution_mode": "async", "deadline_seconds": 180,
		"objective": "Return exactly " + marker, "acceptance": []map[string]string{{"id": "marker", "description": marker}},
	})
	replay := submit
	replay.ID = "replay"
	digest := model.Hash([]byte(marker))
	cap := model.Capability{Provider: worker, Model: selected, Status: "available", Mode: map[string]string{"agy": "headless", "opencode": "tool_free", "codex": "cli", "claude": "cli"}[worker]}
	x := &pilotExecution{Submit: submit, Terminal: call("get_job_status", "terminal"), Audit: call("get_routing_audit", "audit"), Result: call("get_job_result", "result"),
		Target: model.TargetSpec{Provider: worker, Model: selected}, JobStatus: model.Completed, AuditStatus: model.Completed, ResultStatus: model.Completed,
		Attempts: []store.RoutingExecutionAttempt{{Number: 1, Provider: worker, Model: selected, Status: "SUCCESS"}}, ResultAttempt: 1, Summary: marker, SummarySHA256: digest,
		Verification: []string{"PROCESS_EXIT", "SCOPED_CONTEXT"}, Replay: &pilotReplay{Submit: replay, Audit: call("get_routing_audit", "replay-audit"), Result: call("get_job_result", "replay-result"), AttemptCount: 1, SummarySHA256: digest}}
	if worker == "opencode" {
		discovery.ArgsSHA256 = model.Digest(map[string]any{"repo_id": discovery.RepoID, "provider": "opencode", "include_quota": true, "refresh_catalog": true})
		zero := 0.0
		now := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
		cap.Cost = &model.CostEvidence{Policy: "FREE_ONLY", Status: "ZERO_PRICE_CATALOG", Documented: "VERIFIED", RuntimeVerified: "UNKNOWN"}
		cap.OpenCodeTransport, cap.OpenCodeEndpoint, cap.Fingerprint, cap.OpenCodeCatalogSHA256 = model.OpenCodeNativeReadAsk, model.OpenCodeFreeEndpoint, model.Hash([]byte("worker")), model.Hash([]byte("catalog"))
		x.OpenCode = &pilotOpenCode{RouteCall: call("get_job_result", "route"), ObservedAt: now, RunAt: now.Add(time.Minute), ValidUntil: now.Add(time.Hour),
			Attempt: model.Attempt{StartedAt: now.Add(time.Minute), Number: 1, Provider: worker, Model: selected, Fingerprint: cap.Fingerprint, OpenCodeEndpoint: cap.OpenCodeEndpoint, OpenCodeTransport: cap.OpenCodeTransport,
				OpenCode: &model.OpenCodeRunEvidence{Model: selected, GuardVerified: true, PromptSent: true, TerminalVerified: true, ReportedCost: &zero}}}
		scope := model.AttemptScope{Mode: "read_only", DataClass: "synthetic"}
		x.OpenCode.ObservedRoute = &model.CostRoute{Provider: worker, Model: selected, Fingerprint: cap.Fingerprint, Adapter: "tool_free", Transport: cap.OpenCodeTransport, Endpoint: cap.OpenCodeEndpoint, Account: model.OpenCodeAnonymous, Scope: scope, OpenCodeCatalogSHA256: cap.OpenCodeCatalogSHA256}
		x.Attempts[0].OpenCodeCatalogSHA256 = cap.OpenCodeCatalogSHA256
		x.OpenCode.Attempt.OpenCodeCatalogSHA256 = cap.OpenCodeCatalogSHA256
		x.OpenCode.Attempt.EffectiveScope = &scope
		receiptRoute := *x.OpenCode.ObservedRoute
		receiptRoute.Account = "" // sanitized MCP projection
		x.OpenCode.ResultCost = &model.CostEvidence{VerifiedRoute: &receiptRoute, Policy: "FREE_ONLY", Status: "ZERO_PRICE_CATALOG", Documented: "VERIFIED", RuntimeVerified: "VERIFIED"}
		x.Verification = append(x.Verification, "ZERO_PRICE_CATALOG")
	}
	machine := &pilotMachine{OS: "darwin", Arch: arch, Chip: "Apple M2 Pro", Translation: "0"}
	if arch == "amd64" {
		machine.Chip, machine.Translation = "Intel(R) Core(TM) i7", "unavailable"
	}
	return pilotDirection{Machine: machine, ID: id, Kind: readiness.EvidenceKindSynthetic, Outcome: "PASS", Arch: arch, Host: host, HostVersion: "1.0", WorkerVersion: "2.0", SourceSHA: strings.Repeat("1", 40), ManifestSHA256: model.Hash([]byte("manifest")), SourceSnapshotSHA256: model.Hash([]byte("snapshot")),
		Discovery: &discovery, Scheduler: "active", BinarySHA256: pilotCandidate, Capability: cap, ExpectedMarker: marker, Execution: x}
}

func TestPilotDirectionEvidence(t *testing.T) {
	for _, route := range [][5]string{
		{"i01", "amd64", "gemini", "codex", "gpt-6.1-sol"}, {"i02", "amd64", "gemini", "opencode", "opencode/rotated-a"},
		{"i03", "amd64", "opencode", "agy", "gemini-3.8-flash-medium"}, {"i04", "amd64", "opencode", "codex", "gpt-6.1-sol"},
		{"i05", "amd64", "codex", "agy", "gemini-3.8-flash-medium"}, {"i06", "amd64", "codex", "opencode", "opencode/rotated-b"},
		{"m01", "arm64", "codex", "claude", "claude-sonnet-4-6"}, {"m02", "arm64", "claude", "codex", "gpt-6.1-sol"},
	} {
		t.Run(route[0], func(t *testing.T) {
			row := pilotFixture(route[0], route[1], route[2], route[3], route[4])
			if err := verifyPilotDirection(row, pilotFixtureBuild(route[0], route[1]), row.Kind); err != nil {
				t.Fatal(err)
			}
		})
	}

	for _, tc := range []struct {
		name  string
		edit  func(*pilotDirection)
		valid bool
	}{
		{"native", func(r *pilotDirection) { r.Execution.Submit.Server = "host" }, false},
		{"fixture adapter", func(r *pilotDirection) { r.Capability.Mode = "fixture" }, false},
		{"missing OpenCode guard", func(r *pilotDirection) { r.Execution.OpenCode.Attempt.OpenCode.GuardVerified = false }, false},
		{"wrong native account", func(r *pilotDirection) { r.Execution.OpenCode.ResultCost.Account = "PAID" }, false},
		{"unbound route reason", func(r *pilotDirection) { r.Execution.OpenCode.Attempt.Code = "FAILED" }, false},
		{"other manifest", func(r *pilotDirection) { r.ManifestSHA256 = model.Hash([]byte("substituted")) }, false},
		{"other source archive", func(r *pilotDirection) { r.SourceSnapshotSHA256 = model.Hash([]byte("substituted")) }, false},
		{"other base commit", func(r *pilotDirection) { r.SourceSHA = strings.Repeat("2", 40) }, false},
		{"unrefreshed discovery", func(r *pilotDirection) { r.Discovery.ArgsSHA256 = "" }, false},
		{"wrong host", func(r *pilotDirection) { r.Host = "opencode" }, false},
		{"stale hash", func(r *pilotDirection) { r.BinarySHA256 = strings.Repeat("0", 64) }, false},
		{"missing hash", func(r *pilotDirection) { r.BinarySHA256 = "" }, false},
		{"busy", func(r *pilotDirection) { r.Scheduler = "state_busy" }, false},
		{"wrong repo", func(r *pilotDirection) { r.Execution.Submit.RepoID = "pilot-i03" }, false},
		{"wrong family", func(r *pilotDirection) { r.Execution.Attempts[0].Provider = "codex" }, false},
		{"unknown model", func(r *pilotDirection) { r.Execution.Attempts[0].Model = "UNKNOWN" }, false},
		{"wrong result", func(r *pilotDirection) { r.Execution.Result.JobID = "job-2" }, false},
		{"wrong marker", func(r *pilotDirection) { r.Execution.Summary = "other" }, false},
		{"unverified marker", func(r *pilotDirection) { r.Execution.SummarySHA256 = "" }, false},
		{"duplicate attempt", func(r *pilotDirection) { r.Execution.Attempts = append(r.Execution.Attempts, r.Execution.Attempts[0]) }, false},
		{"replay spawns", func(r *pilotDirection) { r.Execution.Replay.AttemptCount++ }, false},
		{"different request", func(r *pilotDirection) { r.Execution.Replay.Submit.RequestID = "other" }, false},
		{"changed arguments", func(r *pilotDirection) { r.Execution.Replay.Submit.ArgsSHA256 = strings.Repeat("2", 64) }, false},
		{"independent marker", func(r *pilotDirection) {
			r.ExpectedMarker = "AHENK-I02-other"
			r.Execution.Summary = r.ExpectedMarker
			r.Execution.SummarySHA256 = model.Hash([]byte(r.ExpectedMarker))
			r.Execution.Replay.SummarySHA256 = r.Execution.SummarySHA256
		}, false},
		{"fallback recorded", func(r *pilotDirection) {
			r.Execution.Attempts[0].Provider = "codex"
			r.Execution.Attempts[0].Model = "gpt-6.1-sol"
			r.Execution.OpenCode = nil
			r.Execution.Replay = nil
			r.Outcome = "FALLBACK"
			r.Reason = "OTHER_WORKER"
		}, true},
		{"honest marker failure", func(r *pilotDirection) {
			r.Execution.Summary = ""
			r.Execution.SummarySHA256 = model.Hash([]byte("unexpected worker text"))
			r.Execution.ObservedSummarySHA256 = r.Execution.SummarySHA256
			r.Execution.Replay = nil
			r.Outcome, r.Reason = "FAIL", "MARKER_MISMATCH"
		}, true},
		{"raw marker failure", func(r *pilotDirection) {
			r.Execution.Summary = "unexpected worker text"
			r.Execution.SummarySHA256 = model.Hash([]byte(r.Execution.Summary))
			r.Execution.ObservedSummarySHA256 = r.Execution.SummarySHA256
			r.Execution.Replay = nil
			r.Outcome, r.Reason = "FAIL", "MARKER_MISMATCH"
		}, false},
		{"unbound cost", func(r *pilotDirection) { r.Execution.OpenCode.RouteCall.JobID = "other" }, false},
		{"unbound time", func(r *pilotDirection) { r.Execution.OpenCode.RunAt = r.Execution.OpenCode.RunAt.Add(time.Minute) }, false},
		{"missing replay", func(r *pilotDirection) { r.Execution.Replay = nil }, false},
		{"mislabeled live", func(r *pilotDirection) { r.Kind = readiness.EvidenceKindLive }, false},
		{"price not reported", func(r *pilotDirection) { r.Execution.OpenCode.Attempt.OpenCode.ReportedCost = nil }, false},
		{"transport changed", func(r *pilotDirection) { r.Execution.OpenCode.Attempt.OpenCodeTransport = "stateless" }, false},
		{"removed model", func(r *pilotDirection) { r.Execution.OpenCode.ObservedRoute.Model = "opencode/old" }, false},
		{"inventory without verified price", func(r *pilotDirection) { r.Capability.Cost.Documented = "UNKNOWN" }, false},
		{"payload digests both wrong", func(r *pilotDirection) {
			r.Execution.Submit.ArgsSHA256 = model.Hash([]byte("other"))
			r.Execution.Replay.Submit.ArgsSHA256 = r.Execution.Submit.ArgsSHA256
		}, false},
		{"unobserved route", func(r *pilotDirection) { r.Execution.OpenCode.ObservedRoute = nil }, false},
		{"other catalog receipt", func(r *pilotDirection) {
			r.Execution.OpenCode.ObservedRoute.OpenCodeCatalogSHA256 = model.Hash([]byte("rotated"))
		}, false},
		{"substituted terminal audit catalog", func(r *pilotDirection) { r.Execution.Attempts[0].OpenCodeCatalogSHA256 = model.Hash([]byte("other")) }, false},
		{"other attempt catalog", func(r *pilotDirection) { r.Execution.OpenCode.Attempt.OpenCodeCatalogSHA256 = "" }, false},
		{"paid result", func(r *pilotDirection) { r.Execution.OpenCode.ResultCost.Policy = "PAID" }, false},
		{"missing runtime route", func(r *pilotDirection) { r.Execution.OpenCode.ResultCost.VerifiedRoute = nil }, false},
		{"other receipt scope", func(r *pilotDirection) { r.Execution.OpenCode.ResultCost.VerifiedRoute.Scope.Mode = "patch" }, false},
		{"price missing", func(r *pilotDirection) { r.Capability.Cost = nil }, false},
		{"reported nonzero", func(r *pilotDirection) { one := 1.; r.Execution.OpenCode.Attempt.OpenCode.ReportedCost = &one }, false},
		{"per-dispatch recheck without TTL", func(r *pilotDirection) { r.Execution.OpenCode.ValidUntil = time.Time{} }, true},
		{"stale catalog", func(r *pilotDirection) { r.Execution.OpenCode.RunAt = r.Execution.OpenCode.ValidUntil }, false},
		{"no job PASS", func(r *pilotDirection) { r.Execution = nil }, false},
		{"honest not run", func(r *pilotDirection) { r.Execution = nil; r.Outcome = "NOT_RUN"; r.Reason = "BINARY_CHANGED" }, true},
		{"not run with work", func(r *pilotDirection) { r.Outcome = "NOT_RUN"; r.Reason = "BINARY_CHANGED" }, false},
		{"host blocked", func(r *pilotDirection) {
			r.Execution = nil
			r.Discovery = nil
			r.Outcome = "HOST_BLOCKED"
			r.Reason = "HOST_UNAVAILABLE"
		}, true},
		{"no job FAIL", func(r *pilotDirection) { r.Execution = nil; r.Outcome = "FAIL"; r.Reason = "EXECUTION_FAILED" }, false},
		{"failed attempt", func(r *pilotDirection) {
			x := r.Execution
			x.JobStatus, x.AuditStatus, x.ResultStatus = model.Failed, model.Failed, model.Failed
			x.Attempts[0].Status = "FAILED"
			x.Replay = nil
			x.Summary, x.SummarySHA256 = "", ""
			x.Verification = nil
			x.ResultAttempt = 0
			x.OpenCode = nil
			r.Outcome = "FAIL"
			r.Reason = "EXECUTION_FAILED"
		}, true},
		{"inconclusive without job", func(r *pilotDirection) { r.Execution = nil; r.Outcome = "INCONCLUSIVE"; r.Reason = "MISSING_TRACE" }, true},
		{"unknown outcome", func(r *pilotDirection) { r.Outcome = "MAYBE" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := pilotFixture("i02", "amd64", "gemini", "opencode", "opencode/rotated-a")
			tc.edit(&row)
			if err := verifyPilotDirection(row, pilotFixtureBuild("i02", "amd64"), row.Kind); (err == nil) != tc.valid {
				t.Fatalf("valid=%v, error=%v", tc.valid, err)
			}
		})
	}
}

func TestPilotIndependentBuild(t *testing.T) {
	row := pilotFixture("m02", "arm64", "claude", "codex", "codex-test")
	for _, tc := range []struct {
		name string
		edit func(*pilotBuild)
	}{
		{"other architecture", func(p *pilotBuild) { p.arch = "amd64" }},
		{"other source", func(p *pilotBuild) { p.snapshot = model.Hash([]byte("other")) }},
		{"other base", func(p *pilotBuild) { p.base = strings.Repeat("2", 40) }},
		{"other manifest", func(p *pilotBuild) { p.manifest = model.Hash([]byte("other")) }},
		{"other binary", func(p *pilotBuild) { p.binary = model.Hash([]byte("other")) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pins := pilotFixtureBuild("m02", "arm64")
			tc.edit(&pins)
			if verifyPilotDirection(row, pins, row.Kind) == nil {
				t.Fatal("substituted independent build identity accepted")
			}
		})
	}
}

func TestPilotMachineAndDirectionPins(t *testing.T) {
	for _, tc := range []struct {
		name, id, expectedID, arch, os, chip, translation string
		valid                                             bool
	}{
		{"native Intel", "i02", "i02", "amd64", "darwin", "Intel(R) Core(TM) i7", "unavailable", true},
		{"Intel translation zero", "i02", "i02", "amd64", "darwin", "Intel(R) Core(TM) i7", "0", true},
		{"valid i02 record submitted as i06", "i02", "i06", "amd64", "darwin", "Intel(R) Core(TM) i7", "0", false},
		{"missing expected ID", "i02", "", "amd64", "darwin", "Intel(R) Core(TM) i7", "0", false},
		{"Rosetta x86", "i02", "i02", "amd64", "darwin", "Intel(R) Core(TM) i7", "1", false},
		{"Apple chip for Intel", "i02", "i02", "amd64", "darwin", "Apple M2 Pro", "0", false},
		{"native M2 Pro", "m01", "m01", "arm64", "darwin", "Apple M2 Pro", "0", true},
		{"another Apple chip", "m01", "m01", "arm64", "darwin", "Apple M2 Max", "0", false},
		{"missing translation on ARM", "m01", "m01", "arm64", "darwin", "Apple M2 Pro", "unavailable", false},
		{"non Darwin", "m01", "m01", "arm64", "linux", "Apple M2 Pro", "0", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			route := pilotRoutes[tc.id]
			row := pilotFixture(tc.id, tc.arch, route.host, route.worker, map[string]string{"i02": "opencode/rotated-a", "m01": "claude-test"}[tc.id])
			row.Machine = &pilotMachine{OS: tc.os, Arch: tc.arch, Chip: tc.chip, Translation: tc.translation}
			err := verifyPilotDirection(row, pilotFixtureBuild(tc.expectedID, tc.arch), row.Kind)
			if (err == nil) != tc.valid {
				t.Fatalf("expected valid=%v, got %v", tc.valid, err)
			}
		})
	}
}
