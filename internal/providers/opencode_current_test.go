// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/model"
)

var fixtureOpenCodeBinary = openCodeBinary{openCodePath, model.Hash([]byte("fixture 2.5.0")), "2.5.0"}

func TestOpenCodeIntelBinaryCompatibility(t *testing.T) {
	if !OpenCodeIdentityMatches("opencode/big-pickle", fixtureOpenCodeBinary.fingerprint) || !OpenCodeIdentityMatches(openCodeNativeModel, openCodeFingerprint) || !OpenCodeIdentityMatches("opencode/big-pickle", fixtureOpenCodeBinary.fingerprint[:62]+"00") {
		t.Fatal("binary/model binding")
	}
	c := model.Capability{Provider: "opencode", Model: openCodeNativeModel, Fingerprint: fixtureOpenCodeBinary.fingerprint, Status: "available", OpenCodeTransport: model.OpenCodeNativeReadAsk}
	if AllowsTrustedLocal(c) || AllowsNativeChild(c, model.Task{NativeChild: true}) {
		t.Fatal("inherited privileged route")
	}
}

const publicFixture = `{"opencode":{"id":"opencode","name":"OpenCode","env":["OPENCODE_API_KEY"],"models":{"candidate":{"id":"candidate","name":"Candidate","type":"chat","release_date":"2025-10-17","family":"candidate","modalities":{"input":["text"],"output":["text"]},"limit":{"context":200000,"output":32000},"cost":{"text":{"input":{"price":0,"cache":{"read":0,"write":0}},"output":{"price":0}}},"recommended_api":"chat-completions","api":{"chat-completions":{"base_url":"https://opencode.ai/inference/openai/v1","sdk":{"aisdk":"@ai-sdk/openai-compatible","opencodeai":"@opencode/ai/providers/openai-compatible"}}}}}}}`
const localFixture = `{"id":"candidate","modelID":"candidate","providerID":"opencode","type":"chat","package":"@opencode/ai/providers/openai-compatible","settings":{"apiKey":"public","provider":"opencode","baseURL":"https://opencode.ai/inference/openai/v1"},"enabled":true,"status":"active","cost":[{"input":0,"output":0,"cache":{"read":0,"write":0}}]}`

func fixtureRoutes(t *testing.T, public, local, pin string) []model.Capability {
	t.Helper()
	snapshot, err := currentOpenCodeCatalog([]byte(public))
	if err != nil {
		t.Fatal(err)
	}
	var rows []openCodeCatalogModel
	if err = json.Unmarshal([]byte("["+local+"]"), &rows); err != nil {
		t.Fatal(err)
	}
	cfg := model.ProviderConfig{ID: "opencode", Model: pin, EnableSynthetic: true, Path: openCodePath, ExpectedBinarySHA256: fixtureOpenCodeBinary.fingerprint, OpenCodeTransport: model.OpenCodeNativeReadAsk}
	return snapshot.routes(fixtureOpenCodeBinary, rows, []model.ProviderConfig{cfg})
}
func TestOpenCodeFreeCatalogRotation(t *testing.T) {
	for _, id := range []string{"candidate", "replacement"} {
		p, l := strings.ReplaceAll(publicFixture, "candidate", id), strings.ReplaceAll(localFixture, "candidate", id)
		got := fixtureRoutes(t, p, l, "")
		if len(got) != 1 || got[0].Model != "opencode/"+id || got[0].Cost.RuntimeVerified != "UNKNOWN" || len(got[0].OpenCodeCatalogSHA256) != 64 {
			t.Fatalf("auto %s: %+v", id, got)
		}
		if n := len(fixtureRoutes(t, p, l, "opencode/candidate")); (n == 1) != (id == "candidate") {
			t.Fatalf("pin widened: %d", n)
		}
	}
	for _, change := range [][2]string{{`"type":"chat"`, `"type":"chat","status":"deprecated"`}, {`"read":0,`, ""}, {`"write":0`, `"write":1e-999`}, {`"text":{`, `"hour":1,"text":{`}, {`"base_url":`, `"headers":{"x":"altered"},"base_url":`}, {`openai/v1`, `other/v1`}, {`@opencode/ai/providers/openai-compatible`, `@evil/other`}} {
		if got := fixtureRoutes(t, strings.Replace(publicFixture, change[0], change[1], 1), localFixture, ""); len(got) != 0 {
			t.Errorf("accepted public change %s", change[1])
		}
	}
}

func TestOpenCodeFreeCatalogWithoutCacheWrite(t *testing.T) {
	public := strings.ReplaceAll(publicFixture, "candidate", "seaglass-alpha-free")
	public = strings.Replace(public, `"base_url":`, `"compatibility":{"reasoning_field":"reasoning_content"},"base_url":`, 1)
	local := strings.ReplaceAll(localFixture, "candidate", "seaglass-alpha-free")
	local = strings.Replace(local, `"enabled":true`, `"enabled":true,"compatibility":{"reasoningField":"reasoning_content"}`, 1)
	withoutWrite := strings.Replace(public, `,"write":0`, "", 1)
	routes := fixtureRoutes(t, withoutWrite, local, "opencode/seaglass-alpha-free")
	if len(routes) != 1 || routes[0].Model != "opencode/seaglass-alpha-free" || !FreeRouteIdentity(routes[0]) {
		t.Fatalf("missing exact anonymous route: %+v", routes)
	}
	old := fixtureRoutes(t, public, local, "opencode/seaglass-alpha-free")
	if len(old) != 1 || routes[0].OpenCodeCatalogSHA256 == old[0].OpenCodeCatalogSHA256 {
		t.Fatal("distinct public pricing shapes must have distinct catalog hashes")
	}
	if len(fixtureRoutes(t, withoutWrite, strings.Replace(local, `,"write":0`, "", 1), "")) != 0 {
		t.Fatal("admitted incomplete installed price metadata")
	}
}

func TestOpenCodeCatalogCanonicalIDDoesNotChangeRouting(t *testing.T) {
	public := strings.Replace(publicFixture, `"type":"chat"`, `"type":"chat","canonical_id":"owner/model"`, 1)
	got := fixtureRoutes(t, public, localFixture, "opencode/candidate")
	want := fixtureRoutes(t, publicFixture, localFixture, "opencode/candidate")
	if len(got) != 1 || got[0].Model != want[0].Model || got[0].OpenCodeCatalogSHA256 != want[0].OpenCodeCatalogSHA256 {
		t.Fatalf("descriptive canonical ID changed the admitted route: %+v", got)
	}
	if len(fixtureRoutes(t, public, localFixture, "opencode/owner/model")) != 0 {
		t.Fatal("selected the descriptive canonical ID")
	}
}

func TestOpenCodeCatalogRejectsMalformedOrPaidPricing(t *testing.T) {
	var catalog struct {
		OpenCode struct{ Models map[string]json.RawMessage }
	}
	if err := json.Unmarshal([]byte(publicFixture), &catalog); err != nil {
		t.Fatal(err)
	}
	public := string(catalog.OpenCode.Models["candidate"])
	for _, change := range [][2]string{
		{`"price":0,"cache"`, `"price":1e-999,"cache"`},
		{`"output":{"price":0}`, `"output":{"price":null}`},
		{`"read":0,"write":0`, `"write":0`},
		{`"write":0`, `"write":null`},
		{`"write":0`, `"write":"0"`},
		{`"write":0`, `"write":-0`},
		{`"write":0`, `"write":1,"write":0`},
		{`"write":0`, `"write":0,"Write":1`},
		{`"read":0,"write":0`, `"read":0,"other":0`},
	} {
		if entry := projectCurrentEntry("candidate", []byte(strings.Replace(public, change[0], change[1], 1))); entry != nil {
			t.Errorf("admitted public price change %s", change[1])
		}
	}
}
func TestOpenCodeCandidateTransportProof(t *testing.T) {
	for _, l := range []string{localFixture + "," + localFixture,
		strings.Replace(localFixture, `"enabled":true`, `"enabled":true,"options":{"foo":"bar"}`, 1),
		strings.Replace(localFixture, `"enabled":true`, `"enabled":true,"variants":[{"id":"default","body":{"route":"other"}}]`, 1), strings.Replace(localFixture, "openai/v1", "evil/v1", 1), strings.Replace(localFixture, `"write":0`, `"write":0,"other":2`, 1), strings.Replace(localFixture, `"enabled":true`, `"body":{"route":"other"},"enabled":true`, 1), strings.Replace(localFixture, `"apiKey":"public"`, `"apiKey":"public","proxy":"local"`, 1)} {
		if len(fixtureRoutes(t, publicFixture, l, "")) != 0 {
			t.Error("unverified local route admitted")
		}
	}
	for _, mode := range []string{model.OpenCodeStateless, model.OpenCodeNativeReadAsk} {
		c := model.Capability{Provider: "opencode", Model: "opencode/candidate", Status: "available", Mode: "tool_free", Fingerprint: fixtureOpenCodeBinary.fingerprint, OpenCodeTransport: mode}
		_, err := (Registry{}).Run(context.Background(), t.TempDir(), c, model.Task{Mode: "read_only", DataClass: "synthetic"}, nil, nil)
		if err == nil {
			t.Fatal("missing route proof accepted")
		}
	}
}

func TestOpenCodeInstalledNative(t *testing.T) {
	mode := os.Getenv("AHENK_TEST_OPENCODE_INSTALLED")
	if mode != "offline" && mode != "live" {
		t.Skip("requires an installed OpenCode native CLI")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
	defer cancel()
	cfg := model.ProviderConfig{ID: "opencode", Path: openCodePath, EnableSynthetic: true, OpenCodeTransport: model.OpenCodeNativeReadAsk}
	if mode == "offline" {
		const id = "seaglass-alpha-free"
		fixture := strings.ReplaceAll(publicFixture, "candidate", id)
		fixture = strings.Replace(fixture, `,"write":0`, "", 1)
		fixture = strings.Replace(fixture, `"base_url":`, `"compatibility":{"reasoning_field":"reasoning_content"},"base_url":`, 1)
		s, err := currentOpenCodeCatalog([]byte(fixture))
		if err != nil {
			t.Fatal(err)
		}
		fp, err := Fingerprint(cfg.Path)
		if err != nil {
			t.Fatal(err)
		}
		binary := openCodeBinary{path: cfg.Path, fingerprint: fp, version: observedBinaryVersion(ctx, cfg.Path)}
		err = withCurrentOpenCode(ctx, t.TempDir(), binary, s, func(o openCodeRuntime, local []openCodeCatalogModel) error {
			routes := s.routes(binary, local, []model.ProviderConfig{cfg})
			if len(routes) != 1 || routes[0].Model != "opencode/"+id {
				t.Fatalf("expected isolated SeaGlass route, got %+v", routes)
			}
			return o.verifyNative(ctx, local, id, 2)
		})
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	cfg.Model = "opencode/big-pickle"
	r := New(model.Config{Providers: []model.ProviderConfig{cfg}})
	routes, err := r.RefreshOpenCode(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(routes) != 1 {
		t.Fatal("current catalog does not verify exact anonymous Big Pickle")
	}
	task := model.Task{DataClass: "synthetic", Mode: "read_only", OpenCodeRecheck: true}
	out, err := r.Run(ctx, t.TempDir(), routes[0], task, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	e := out.OpenCode
	if out.Summary != model.OpenCodeRecheckMarker || e == nil || !e.GuardVerified || !e.TerminalVerified || e.Model != routes[0].Model || e.InputTokens <= 0 || e.OutputTokens <= 0 || e.ReportedCost == nil || *e.ReportedCost != 0 {
		t.Fatal("incomplete marker receipt")
	}
	routes[0].Cost = e.Cost
	if e.Cost == nil || !MatchesCostReceipt(routes[0], task) {
		t.Fatal("native terminal has no exact task-bound receipt")
	}
	t.Logf("model=%s catalog=%s marker=%s input=%d output=%d reported_cost=%g", e.Model, routes[0].OpenCodeCatalogSHA256, out.Summary, e.InputTokens, e.OutputTokens, *e.ReportedCost)
}

func TestOpenCodeLegacyRevocation(t *testing.T) {
	var local openCodeCatalogModel
	if err := json.Unmarshal([]byte(localFixture), &local); err != nil {
		t.Fatal(err)
	}
	for _, public := range []string{strings.Replace(publicFixture, `"type":"chat"`, `"type":"chat","status":"deprecated"`, 1), strings.Replace(publicFixture, `"write":0`, `"write":2`, 1), strings.ReplaceAll(publicFixture, "candidate", "other")} {
		rows := openCodeAuditRows(openCodeBinary{fingerprint: openCodeFingerprint}, []openCodeCatalogModel{local}, publicAuditModels([]byte(public)))
		for _, row := range rows {
			if row.Model == "opencode/candidate" && row.Cost == "VERIFIED_FREE_INSTALLED" {
				t.Fatal("legacy local inventory resurrected revoked public route")
			}
		}
	}
	prior := newAudit("opencode", "opencode/candidate", fixtureOpenCodeBinary.fingerprint, "catalog", "chat")
	prior.Inference = "PASS"
	prior.Terminal = true
	next := newAudit("opencode", prior.Model, prior.Binary, "catalog", "chat")
	if reuseAudit(&next, []model.ModelAudit{prior}) {
		t.Fatal("fresh inventory inherited a past inference result")
	}
}

func TestOpenCodeLegacyRefreshKeepsExactQuality(t *testing.T) {
	snapshot, err := currentOpenCodeCatalog([]byte(publicFixture))
	if err != nil {
		t.Fatal(err)
	}
	var m openCodeCatalogModel
	if err := json.Unmarshal([]byte(localFixture), &m); err != nil {
		t.Fatal(err)
	}
	c := model.Capability{Provider: "opencode", Model: "opencode/candidate", Mode: "tool_free", Status: "available", Fingerprint: openCodeFingerprint, OpenCodeAccount: model.OpenCodeAnonymous}
	_, digest := legacyProjection([]byte(publicFixture), snapshot, c)
	refreshed, ok := legacyCatalogCapability(c, []openCodeCatalogModel{m}, digest)
	if !ok || len(refreshed.Quality) != 1 || refreshed.Quality[0].Role != "inference" || refreshed.Quality[0].Tier != 1 || refreshed.Cost.RuntimeVerified != "UNKNOWN" {
		t.Fatal("legacy exact inference lost its scoped evidence")
	}
	if _, ok := legacyCatalogCapability(c, []openCodeCatalogModel{m}, ""); ok {
		t.Fatal("missing public proof")
	}
	if _, ok := legacyCatalogCapability(c, []openCodeCatalogModel{m, m}, digest); ok {
		t.Fatal("ambiguous installed model")
	}
}

func TestOpenCodeColdActivation(t *testing.T) {
	if !openCodePlatform("darwin", "arm64") || openCodePlatform("linux", "amd64") || !openCodePlatform("darwin", "amd64") {
		t.Fatal("wrong executable platform")
	}
	for _, ready := range []bool{true, false} {
		t.Run(fmt.Sprint("ready=", ready), func(t *testing.T) {
			var polls, models int
			o := openCodeRuntime{fingerprint: fixtureOpenCodeBinary.fingerprint, url: "http://127.0.0.1:3333", workdir: "/isolated", http: &http.Client{Transport: openCodeNativeTestTransport(func(r *http.Request) (*http.Response, error) {
				data := "[]"
				switch r.URL.Path {
				case "/api/plugin":
					polls++
					if ready && polls > 1 {
						data = `[{"id":"opencode.provider.opencode","source":{"type":"builtin"},"state":{"status":"active"}}]`
					}
				case "/api/model":
					models++
				default:
					t.Fatal("unexpected request")
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"location":{"directory":"/isolated"},"data":` + data + "}"))}, nil
			})}}
			timeout := 2 * time.Second
			if !ready {
				timeout = 30 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			_, err := o.catalog(ctx)
			if (err == nil) != ready || (models == 1) != ready || ready && polls < 2 {
				t.Fatalf("polls=%d models=%d err=%v", polls, models, err)
			}
		})
	}
}

func TestInstalledOpenCodeDiscovery(t *testing.T) {
	for _, version := range []string{"2.4.3", "2.5.0"} {
		t.Run(version, func(t *testing.T) {
			p := writeVersionFixture(t, version, "")
			fp, err := Fingerprint(p)
			if err != nil {
				t.Fatal(err)
			}
			for _, pin := range []string{"", fp, model.Hash([]byte("other"))} {
				cfg := model.ProviderConfig{ID: "opencode", Path: p, ExpectedBinarySHA256: pin, EnableSynthetic: true, OpenCodeTransport: model.OpenCodeNativeReadAsk}
				reg := New(model.Config{Providers: []model.ProviderConfig{cfg}})
				var c model.Capability
				for _, row := range reg.Candidates {
					if row.Provider == "opencode" {
						c = row
					}
				}
				wire, _ := json.Marshal(c)
				var provenance map[string]any
				_ = json.Unmarshal(wire, &provenance)
				if (pin == "" || pin == fp) && provenance["binary_version"] != version {
					t.Errorf("missing observed version %s", version)
				}
				if pin != "" && pin != fp {
					if c.Reason != "BINARY_CHANGED" {
						t.Errorf("mismatch: %s", c.Reason)
					}
				} else if reg.RefreshOpenCode == nil || c.Fingerprint != fp || c.Reason != "OPENCODE_CURRENT_CATALOG_REQUIRED" || c.Status == "available" {
					t.Errorf("expected discovered worker awaiting catalogs, got %+v", c)
				}
			}
		})
	}
}

func TestOpenCodeDispatchChecksDiscoveredBinaryBeforeCatalog(t *testing.T) {
	path := writeVersionFixture(t, "2.4.3", "")
	reg := New(model.Config{Providers: []model.ProviderConfig{{ID: "opencode", Path: path, EnableSynthetic: true, OpenCodeTransport: model.OpenCodeNativeReadAsk}}})
	c := fixtureRoutes(t, publicFixture, localFixture, "")[0]
	c.Fingerprint, _ = Fingerprint(path)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := reg.RefreshOpenCode(ctx); !cliTestFault(err, "BINARY_CHANGED") {
		t.Errorf("refresh drift: %v", err)
	}
	if _, err := reg.Run(ctx, t.TempDir(), c, model.Task{Mode: "read_only", DataClass: "synthetic"}, nil, nil); !cliTestFault(err, "BINARY_CHANGED") {
		t.Errorf("dispatch drift: %v", err)
	}
}

func TestDynamicLongCatProjection(t *testing.T) {
	body := strings.ReplaceAll(publicFixture, "candidate", openCodeLongCatModelID)
	if p, err := projectOpenCodeLongCatCatalog([]byte(body)); err != nil || len(p) == 0 {
		t.Fatal("fresh zero-price projection:", err)
	}
	if p, err := projectOpenCodeLongCatCatalog([]byte(strings.Replace(body, `,"write":0`, "", 1))); err != nil || len(p) == 0 {
		t.Fatal("fresh zero-price projection without upstream cache writes:", err)
	}
	for _, invalid := range []string{strings.Replace(body, `"write":0`, `"write":1`, 1), strings.Replace(body, `"read":0,`, "", 1)} {
		if _, err := projectOpenCodeLongCatCatalog([]byte(invalid)); err == nil {
			t.Error("unverified public price admitted")
		}
	}
}
