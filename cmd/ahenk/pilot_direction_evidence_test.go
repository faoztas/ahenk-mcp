// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/model"
	"github.com/faoztas/ahenk-mcp/internal/readiness"
	"github.com/faoztas/ahenk-mcp/internal/store"
)

// Sanitized projections of host tool calls. The operator retains the source
// transcript independently; an offline consistency check cannot authenticate it.
type pilotCall struct {
	ID, Server, Tool, Host, Kind         string
	RepoID, RequestID, JobID, ArgsSHA256 string
}

type pilotExecution struct {
	Submit, Terminal, Audit, Result               pilotCall
	Target                                        model.TargetSpec
	JobStatus, AuditStatus, ResultStatus          string
	Attempts                                      []store.RoutingExecutionAttempt
	ResultAttempt                                 int
	Summary, SummarySHA256, ObservedSummarySHA256 string
	Verification                                  []string
	Replay                                        *pilotReplay
	OpenCode                                      *pilotOpenCode
}

type pilotReplay struct {
	Submit, Audit, Result pilotCall
	AttemptCount          int
	SummarySHA256         string
}

type pilotOpenCode struct {
	RouteCall     pilotCall
	ObservedRoute *model.CostRoute
	ResultCost    *model.CostEvidence
	// Catalog observation valid at the time of this run. Keep the reviewed
	// catalog digest and selected entry alongside the host transcript.
	ObservedAt, ValidUntil, RunAt time.Time
	Attempt                       model.Attempt
}

type pilotMachine struct{ OS, Arch, Chip, Translation string }

type pilotDirection struct {
	Machine                                                       *pilotMachine
	ID, Kind, Outcome, Reason                                     string
	Arch, Host, HostVersion, WorkerVersion, SourceSHA             string
	Discovery                                                     *pilotCall
	Scheduler, BinarySHA256, ManifestSHA256, SourceSnapshotSHA256 string
	Capability                                                    model.Capability
	ExpectedMarker                                                string
	Execution                                                     *pilotExecution
}

type pilotRoute struct{ arch, host, worker string }

var pilotRoutes = map[string]pilotRoute{
	"i01": {"amd64", "gemini", "codex"}, "i02": {"amd64", "gemini", "opencode"},
	"i03": {"amd64", "opencode", "agy"}, "i04": {"amd64", "opencode", "codex"},
	"i05": {"amd64", "codex", "agy"}, "i06": {"amd64", "codex", "opencode"},
	"i07": {arch: "amd64", host: "codex"}, "i08": {"amd64", "opencode", "codex"},
	"m03": {arch: "arm64"}, "m04": {arch: "arm64"},
	"m01": {"arm64", "codex", "claude"}, "m02": {"arm64", "claude", "codex"},
}

func pilotKnown(s string) bool {
	return strings.TrimSpace(s) == s && s != "" && !slices.Contains([]string{"unknown", "auto", "default", "latest"}, strings.ToLower(s))
}

func (p pilotOpenCode) verifies(cap model.Capability, terminal store.RoutingExecutionAttempt) bool {
	a := p.Attempt
	r := p.ObservedRoute
	if r == nil || !isSHA256Hex(r.OpenCodeCatalogSHA256) || r.OpenCodeCatalogSHA256 != cap.OpenCodeCatalogSHA256 ||
		r.OpenCodeCatalogSHA256 != a.OpenCodeCatalogSHA256 || r.OpenCodeCatalogSHA256 != terminal.OpenCodeCatalogSHA256 || p.ObservedAt.IsZero() || !p.RunAt.Equal(a.StartedAt) ||
		p.RunAt.Before(p.ObservedAt) || (!p.ValidUntil.IsZero() && !p.RunAt.Before(p.ValidUntil)) {
		return false
	}
	if cap.Cost == nil || cap.Cost.Policy != "FREE_ONLY" || cap.Cost.Status != "ZERO_PRICE_CATALOG" || cap.Cost.Documented != "VERIFIED" {
		return false
	}
	cost := p.ResultCost
	if cost == nil || cost.Policy != "FREE_ONLY" || cost.Status != "ZERO_PRICE_CATALOG" || cost.Documented != "VERIFIED" || cost.RuntimeVerified != "VERIFIED" ||
		(cost.Account != "" && cost.Account != model.OpenCodeAnonymous) || cost.VerifiedRoute == nil {
		return false
	}
	// MCP redacts the account from the receipt. Compare every exposed field
	// and require the independently observed anonymous route below.
	expected := *r
	if cost.VerifiedRoute.Account == "" {
		expected.Account = ""
	}
	if *cost.VerifiedRoute != expected {
		return false
	}
	return r.Provider == "opencode" && r.Adapter == "tool_free" && r.Account == model.OpenCodeAnonymous &&
		r.Scope.Mode == "read_only" && r.Scope.DataClass == "synthetic" && !r.Scope.FollowUp && !r.Scope.NativeChild &&
		slices.Contains([]string{"", "restricted", "analysis"}, r.Scope.ExecutionProfile) && a.EffectiveScope != nil && r.Scope == *a.EffectiveScope &&
		strings.HasPrefix(r.Model, "opencode/") && model.ValidID(strings.TrimPrefix(r.Model, "opencode/")) &&
		r.Model == cap.Model && r.Model == terminal.Model && r.Model == a.Model && a.Code == "" && a.Number == terminal.Number && a.Provider == r.Provider &&
		isSHA256Hex(r.Fingerprint) && r.Fingerprint == a.Fingerprint && r.Fingerprint == cap.Fingerprint &&
		r.Endpoint == model.OpenCodeFreeEndpoint && r.Endpoint == a.OpenCodeEndpoint && r.Endpoint == cap.OpenCodeEndpoint &&
		slices.Contains([]string{model.OpenCodeStateless, model.OpenCodeNativeReadAsk}, r.Transport) && r.Transport == cap.OpenCodeTransport && r.Transport == a.OpenCodeTransport &&
		a.OpenCode != nil && a.OpenCode.Model == r.Model && a.OpenCode.PromptSent && a.OpenCode.GuardVerified && a.OpenCode.TerminalVerified && a.OpenCode.ReportedCost != nil && *a.OpenCode.ReportedCost == 0
}

// Expected values come from the independently frozen release record.
type pilotBuild struct {
	id, arch, base, manifest, snapshot, binary string
	delivery                                   *pilotDelivery
}

// A separate, operator-pinned document binds one marker request to its delivery
// and candidate. Populate it from the frozen prompt and release metadata.
type pilotDelivery struct {
	DeliveryID     string `json:"delivery_id"`
	DirectionID    string `json:"direction_id"`
	Arch           string `json:"arch"`
	Host           string `json:"host"`
	RepoID         string `json:"repo_id"`
	BaseSHA        string `json:"base_sha"`
	ManifestSHA256 string `json:"manifest_sha256"`
	SourceSHA256   string `json:"source_sha256"`
	BinarySHA256   string `json:"binary_sha256"`
	RequestID      string `json:"request_id"`
	Marker         string `json:"marker"`
}

func readPilotDelivery(path, digest string) (*pilotDelivery, error) {
	if path == "" || !isSHA256Hex(digest) {
		return nil, errors.New("pilot delivery requires AHENK_PILOT_DELIVERY and a full lowercase AHENK_PILOT_DELIVERY_SHA256")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if model.Hash(data) != digest {
		return nil, errors.New("pilot delivery SHA-256 differs from the independent pin")
	}
	var p pilotDelivery
	if err := json.Unmarshal(data, &p, json.RejectUnknownMembers(true)); err != nil {
		return nil, errors.New("invalid pilot delivery JSON")
	}
	return &p, nil
}

func (p pilotDelivery) verifyScope(expected pilotBuild, route pilotRoute, repo string) error {
	// i08 uses a review oracle. The route check handles multi-job directions.
	if expected.id == "i08" {
		return errors.New("pilot delivery pins apply to marker directions")
	}
	if p.DirectionID != expected.id || p.Arch != expected.arch || p.Host != route.host || p.RepoID != repo ||
		p.BaseSHA != expected.base || p.ManifestSHA256 != expected.manifest || p.SourceSHA256 != expected.snapshot || p.BinarySHA256 != expected.binary {
		return errors.New("pilot delivery differs from the independent candidate, direction, host or repository")
	}
	scope := p.DeliveryID + "-" + p.DirectionID
	nonce, bound := strings.CutPrefix(p.RequestID, "pilot-"+scope+"-")
	if !model.ValidID(p.DeliveryID) || !model.ValidID(p.RequestID) || !bound || !model.ValidID(nonce) ||
		p.Marker != "AHENK-"+strings.ToUpper(scope)+"-"+nonce {
		return errors.New("pilot delivery requires an exact scoped request and marker")
	}
	return nil
}

func (m pilotMachine) matches(arch string) bool {
	if m.OS != "darwin" || m.Arch != arch {
		return false
	}
	switch arch {
	case "amd64":
		return strings.HasPrefix(m.Chip, "Intel(R)") && (m.Translation == "0" || m.Translation == "unavailable")
	case "arm64":
		return m.Chip == "Apple M2 Pro" && m.Translation == "0"
	}
	return false
}

// Run sysctl in the verifier's architecture so a translated process cannot
// rely on a native helper's translation flag. Older Intel kernels omit this OID.
func localPilotMachine() (pilotMachine, error) {
	m := pilotMachine{OS: runtime.GOOS, Arch: runtime.GOARCH}
	architecture := map[string]string{"amd64": "-x86_64", "arm64": "-arm64"}[m.Arch]
	if m.OS != "darwin" || architecture == "" {
		return m, errors.New("pilot host requires macOS on Intel or Apple M2 Pro")
	}
	read := func(option, name string) (string, error) {
		out, err := exec.Command("/usr/bin/arch", architecture, "/usr/sbin/sysctl", option, name).Output()
		return strings.TrimSpace(string(out)), err
	}
	var err error
	if m.Chip, err = read("-n", "machdep.cpu.brand_string"); err != nil {
		return m, err
	}
	if m.Translation, err = read("-in", "sysctl.proc_translated"); err != nil {
		return m, err
	}
	if m.Translation == "" {
		m.Translation = "unavailable"
	}
	return m, nil
}

func TestPilotHostPreflight(t *testing.T) {
	if os.Getenv("AHENK_PILOT_PREFLIGHT") != "1" {
		t.Skip("operator preflight only")
	}
	id := os.Getenv("AHENK_PILOT_ID")
	route, ok := pilotRoutes[id]
	if !ok || os.Getenv("AHENK_PILOT_ARCH") != route.arch {
		t.Fatal("invalid pilot direction or architecture pin")
	}
	m, err := localPilotMachine()
	if err != nil || !m.matches(route.arch) {
		t.Fatalf("physical pilot host mismatch: %+v, %v", m, err)
	}
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("pilot=%s Machine=%s", id, out)
}

func verifyPilotDirection(row pilotDirection, expected pilotBuild, expectedKind string) error {
	if row.ID != expected.id {
		return errors.New("record belongs to a different pilot direction")
	}
	route, ok := pilotRoutes[expected.id]
	// Automatic routing and two-host rows have separate multi-job evidence.
	if !ok || route.worker == "" || route.arch != row.Arch || route.host != row.Host {
		return errors.New("unknown pilot direction or wrong host/architecture")
	}
	if (row.Execution != nil || row.Discovery != nil) && (row.Machine == nil || !row.Machine.matches(route.arch)) {
		return errors.New("missing or mismatched physical pilot host")
	}
	base, err := hex.DecodeString(expected.base)
	if err != nil || len(base) != 20 || row.Arch != expected.arch || !isSHA256Hex(expected.manifest) ||
		!isSHA256Hex(expected.snapshot) || !isSHA256Hex(expected.binary) || row.Kind != expectedKind ||
		!slices.Contains([]string{readiness.EvidenceKindLive, readiness.EvidenceKindSynthetic}, row.Kind) {
		return errors.New("candidate hash and evidence kind are required")
	}
	if row.Outcome != "PASS" && !model.ValidID(row.Reason) || row.Outcome == "PASS" && row.Reason != "" {
		return errors.New("record a bounded reason code for every non-pass outcome")
	}

	repo := "pilot-" + row.ID
	delivery := expected.delivery
	if delivery != nil {
		if err := delivery.verifyScope(expected, route, repo); err != nil {
			return err
		}
		if (row.Execution != nil || row.ExpectedMarker != "") && row.ExpectedMarker != delivery.Marker {
			return errors.New("recorded marker differs from the independent delivery")
		}
	}
	calls := map[string]bool{}
	checkCall := func(call pilotCall, tool, job string) bool {
		valid := model.ValidID(call.ID) && !calls[call.ID] && call.Server == "ahenk" && call.Host == row.Host &&
			call.Kind == row.Kind && call.Tool == tool && call.JobID == job
		calls[call.ID] = true
		return valid
	}
	if row.Discovery != nil && (!checkCall(*row.Discovery, "list_capabilities", "") || row.Discovery.RepoID != repo) {
		return errors.New("discovery must be an Ahenk call scoped to the route repository")
	}
	// A host blocked before discovery can have no observations. Once the
	// candidate is observed, every identity must match the independent pins.
	if row.Discovery != nil || row.Execution != nil || row.SourceSHA != "" || row.ManifestSHA256 != "" || row.SourceSnapshotSHA256 != "" || row.BinarySHA256 != "" {
		if row.SourceSHA != expected.base || row.ManifestSHA256 != expected.manifest || row.SourceSnapshotSHA256 != expected.snapshot || row.BinarySHA256 != expected.binary {
			return errors.New("observed build differs from the expected candidate")
		}
	}
	if row.Discovery != nil && route.worker == "opencode" && row.Discovery.ArgsSHA256 != model.Digest(map[string]any{
		"repo_id": repo, "provider": "opencode", "refresh_catalog": true, "include_quota": true,
	}) {
		return errors.New("OpenCode discovery requires a scoped metadata refresh")
	}
	x := row.Execution
	if x == nil {
		switch row.Outcome {
		case "HOST_BLOCKED", "INCONCLUSIVE":
			return nil
		case "NOT_RUN":
			if row.Discovery != nil {
				return nil
			}
		}
		return errors.New("outcome needs a submitted job or a scoped preflight")
	}
	if row.Discovery == nil || row.Scheduler != "active" ||
		!pilotKnown(row.HostVersion) {
		return errors.New("submitted job lacks candidate build and active host discovery")
	}
	cap := row.Capability
	adapter := map[string]string{"codex": "cli", "claude": "cli", "agy": "headless", "opencode": "tool_free"}[route.worker]
	if cap.Mode != adapter || cap.Status != "available" || cap.Provider != route.worker || cap.Model != x.Target.Model || !pilotKnown(cap.Model) || cap.Model == cap.Provider ||
		x.Target.Provider != route.worker {
		return errors.New("target differs from the available exact route")
	}
	job := x.Submit.JobID
	if !model.ValidID(job) || !checkCall(x.Submit, "delegate_task", job) || x.Submit.RepoID != repo ||
		!model.ValidID(x.Submit.RequestID) || !isSHA256Hex(x.Submit.ArgsSHA256) {
		return errors.New("Ahenk delegation lacks repository, request or job binding")
	}
	if delivery != nil {
		if x.Submit.RequestID != delivery.RequestID {
			return errors.New("submitted request differs from the independent delivery")
		}
	} else {
		nonce, bound := strings.CutPrefix(x.Submit.RequestID, repo+"-")
		if !bound || !model.ValidID(nonce) || row.ExpectedMarker != "AHENK-"+strings.ToUpper(row.ID)+"-"+nonce {
			return errors.New("expected marker missing or scoped to another direction")
		}
	}
	if x.Summary != "" && x.Summary != row.ExpectedMarker {
		return errors.New("record only approved marker text; capture mismatch digests separately")
	}
	// V2 hashes sorted JSON object keys. Bind the actual host arguments to
	// this marker-only protocol, including the exact worker and scope.
	args := map[string]any{
		"repo_id": repo, "request_id": x.Submit.RequestID, "target": map[string]string{"provider": cap.Provider, "model": cap.Model},
		"mode": "read_only", "data_class": "synthetic", "allowed_paths": []string{"fixture.txt"}, "execution_mode": "async", "deadline_seconds": 180,
		"objective": "Return exactly " + row.ExpectedMarker, "acceptance": []map[string]string{{"id": "marker", "description": row.ExpectedMarker}},
	}
	if x.Submit.ArgsSHA256 != model.Digest(args) {
		return errors.New("submission arguments do not match the scoped marker request")
	}
	r := x.Replay
	checkReplaySubmit := func(submit pilotCall) bool {
		return checkCall(submit, "delegate_task", job) && submit.RepoID == repo &&
			submit.RequestID == x.Submit.RequestID && submit.ArgsSHA256 == x.Submit.ArgsSHA256
	}
	if row.Outcome == "INCONCLUSIVE" {
		// Capture is incomplete after submit. This outcome grants no acceptance.
		if delivery != nil && r != nil && !checkReplaySubmit(r.Submit) {
			return errors.New("replay submission differs from the independent delivery")
		}
		return nil
	}
	if !slices.Contains([]string{"get_job_status", "wait_jobs"}, x.Terminal.Tool) || !checkCall(x.Terminal, x.Terminal.Tool, job) ||
		!checkCall(x.Audit, "get_routing_audit", job) || !checkCall(x.Result, "get_job_result", job) ||
		!model.Terminal(x.JobStatus) || x.AuditStatus != x.JobStatus || x.ResultStatus != x.JobStatus {
		return errors.New("terminal, audit and result must agree on the submitted job")
	}
	if r != nil && (!checkReplaySubmit(r.Submit) ||
		!checkCall(r.Audit, "get_routing_audit", job) || !checkCall(r.Result, "get_job_result", job) ||
		r.AttemptCount != len(x.Attempts) || r.SummarySHA256 != x.SummarySHA256) {
		return errors.New("identical replay must preserve job, result digest and attempt count")
	}
	if len(x.Attempts) == 0 {
		if row.Outcome == "NOT_RUN" && slices.Contains([]string{model.Blocked, model.NotRun}, x.JobStatus) &&
			x.ResultAttempt == 0 && x.SummarySHA256 == "" && x.Replay == nil {
			return nil
		}
		return errors.New("no execution attempts for claimed outcome")
	}
	for i, a := range x.Attempts {
		if a.Number != i+1 || !pilotKnown(a.Model) || a.Model == a.Provider ||
			!slices.Contains([]string{"codex", "claude", "agy", "opencode"}, a.Provider) ||
			(i < len(x.Attempts)-1 && a.Status != "FAILED") {
			return errors.New("attempt history is incomplete, duplicated or unresolved")
		}
	}
	last := x.Attempts[len(x.Attempts)-1]
	if x.JobStatus != model.Completed {
		if row.Outcome == "FAIL" && last.Status == "FAILED" && x.ResultAttempt == 0 && x.SummarySHA256 == "" && x.OpenCode == nil {
			return nil
		}
		return errors.New("failed worker outcome requires a terminal failed attempt")
	}
	if !pilotKnown(row.WorkerVersion) || last.Status != "SUCCESS" || last.Number != x.ResultAttempt ||
		!isSHA256Hex(x.SummarySHA256) || !slices.Contains(x.Verification, "PROCESS_EXIT") ||
		(row.Kind == readiness.EvidenceKindLive && slices.Contains(x.Verification, "FIXTURE_OUTPUT")) {
		return errors.New("worker result lacks terminal attempt or verified summary binding")
	}

	if x.Summary != row.ExpectedMarker {
		if row.Outcome == "FAIL" && row.Reason == "MARKER_MISMATCH" && x.Summary == "" &&
			x.SummarySHA256 == x.ObservedSummarySHA256 && x.SummarySHA256 != model.Hash([]byte(row.ExpectedMarker)) {
			return nil
		}
		return errors.New("worker summary differs from expected marker")
	}
	if x.SummarySHA256 != model.Hash([]byte(row.ExpectedMarker)) {
		return errors.New("result digest does not match the marker")
	}
	if last.Provider != route.worker || last.Model != x.Target.Model {
		if row.Outcome == "FALLBACK" {
			return nil
		}
		return errors.New("a different route completed the task")
	}
	if row.Outcome != "PASS" {
		return errors.New("completed marker matches the requested route")
	}
	if last.Provider == "opencode" && (x.OpenCode == nil || !checkCall(x.OpenCode.RouteCall, "get_job_result", job) || !x.OpenCode.verifies(cap, last) || !slices.Contains(x.Verification, "ZERO_PRICE_CATALOG")) {
		return errors.New("OpenCode needs the current exact catalog route and reported zero cost")
	}
	if x.Replay == nil {
		return errors.New("missing replay of completed marker request")
	}
	return nil
}

// Run once per captured row. Set AHENK_PILOT_DELIVERY and
// AHENK_PILOT_DELIVERY_SHA256 together to use an independent delivery document.
// A passing test validates the recorded outcome, including negative outcomes.
// Release sign-off remains a separate operator action.
func TestRecordedPilotDirection(t *testing.T) {
	path := os.Getenv("AHENK_PILOT_RECORD")
	deliveryPath, pathSet := os.LookupEnv("AHENK_PILOT_DELIVERY")
	deliveryDigest, digestSet := os.LookupEnv("AHENK_PILOT_DELIVERY_SHA256")
	if path == "" {
		if pathSet || digestSet {
			t.Fatal("AHENK_PILOT_RECORD is required with pilot delivery pins")
		}
		t.Skip("no recorded operator evidence supplied")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var row pilotDirection
	if err := json.UnmarshalRead(f, &row, json.RejectUnknownMembers(true)); err != nil {
		t.Fatal(err)
	}
	expected := pilotBuild{
		id: os.Getenv("AHENK_PILOT_ID"), arch: os.Getenv("AHENK_PILOT_ARCH"), base: os.Getenv("AHENK_PILOT_BASE_SHA"),
		manifest: os.Getenv("AHENK_PILOT_MANIFEST_SHA256"), snapshot: os.Getenv("AHENK_PILOT_SOURCE_SHA256"), binary: os.Getenv("AHENK_PILOT_BINARY_SHA256"),
	}
	if pathSet || digestSet {
		expected.delivery, err = readPilotDelivery(deliveryPath, deliveryDigest)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := verifyPilotDirection(row, expected, readiness.EvidenceKindLive); err != nil {
		t.Fatal(err)
	}
	if row.Execution != nil || row.Discovery != nil {
		current, err := localPilotMachine()
		if err != nil || current != *row.Machine {
			t.Fatal("recorded chip, architecture or translation differs from this Mac")
		}
	}
	t.Logf("%s %s %s (marker scope only)", row.ID, row.Kind, row.Outcome)
}

func TestPilotPreflightCoversMatrix(t *testing.T) {
	for id, arch := range map[string]string{"i01": "amd64", "i02": "amd64", "i03": "amd64", "i04": "amd64", "i05": "amd64", "i06": "amd64", "i07": "amd64", "i08": "amd64", "m01": "arm64", "m02": "arm64", "m03": "arm64", "m04": "arm64"} {
		if pilotRoutes[id].arch != arch {
			t.Errorf("%s needs %s", id, arch)
		}
	}
}
