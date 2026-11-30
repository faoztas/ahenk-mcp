// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package providers

import (
	"bytes"
	"context"
	"encoding/json"
	strict "encoding/json/v2"
	"errors"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/execution"
	"github.com/faoztas/ahenk-mcp/internal/model"
)

const openCode241Fingerprint = "01a3c90a9de90d2d350e6f618e392d63a234bc2edc482062f1581fbf3ab03b53"
const publicZeroPrice = `{"text":{"input":{"price":0,"cache":{"read":0,"write":0}},"output":{"price":0}}}`
const localZeroPrice = `[{"input":0,"output":0,"cache":{"read":0,"write":0}}]`

// Compare the complete pricing tree. Preserve number lexemes so even a tiny
// positive amount below float64 precision cannot be mistaken for zero.
func zeroPriceShape(raw json.RawMessage, shape string) bool {
	decode := func(b []byte) any {
		d := json.NewDecoder(bytes.NewReader(b))
		d.UseNumber()
		var v any
		if d.Decode(&v) != nil {
			return nil
		}
		return v
	}
	return sameZeroTree(decode(raw), decode([]byte(shape)))
}

func openCodeIntelBuild(fp, goos, arch string) bool {
	return goos == "darwin" && arch == "amd64" && (fp == openCodeFingerprint || fp == openCode241Fingerprint)
}

var exactZero = regexp.MustCompile(`^0(?:\.0+)?(?:[Ee][+-]?[0-9]+)?$`)

func sameZeroTree(value, shape any) bool {
	switch spec := shape.(type) {
	case json.Number:
		n, ok := value.(json.Number)
		return ok && exactZero.MatchString(n.String())
	case []any:
		a, ok := value.([]any)
		if !ok || len(a) != len(spec) {
			return false
		}
		for i, s := range spec {
			if !sameZeroTree(a[i], s) {
				return false
			}
		}
		return true
	case map[string]any:
		a, ok := value.(map[string]any)
		if !ok || len(a) != len(spec) {
			return false
		}
		for k, s := range spec {
			if !sameZeroTree(a[k], s) {
				return false
			}
		}
		return true
	}
	return false
}

type currentSnapshot struct {
	entries    map[string]json.RawMessage
	projection []byte
}

func currentOpenCodeCatalog(body []byte) (currentSnapshot, error) {
	var providers map[string]json.RawMessage
	var c struct {
		Name   string                     `json:"name"`
		Doc    string                     `json:"doc"`
		ID     string                     `json:"id"`
		Env    []string                   `json:"env"`
		Models map[string]json.RawMessage `json:"models"`
	}
	var s currentSnapshot
	if strict.Unmarshal(body, &providers) != nil || strict.Unmarshal(providers["opencode"], &c, strict.RejectUnknownMembers(true)) != nil ||
		c.ID != "opencode" || !slices.Equal(c.Env, []string{"OPENCODE_API_KEY"}) || c.Models == nil {
		return s, model.Error("OPENCODE_CATALOG_UNAVAILABLE", "invalid OpenCode provider catalog")
	}
	s.entries = map[string]json.RawMessage{}
	for id, b := range c.Models {
		if entry := projectCurrentEntry(id, b); entry != nil {
			s.entries[id] = entry
		}
	}
	s.projection, _ = json.Marshal(map[string]any{"opencode": map[string]any{"id": "opencode", "name": "OpenCode", "env": []string{"OPENCODE_API_KEY"}, "models": s.entries}})
	return s, nil
}

func projectCurrentEntry(id string, body []byte) json.RawMessage {
	// Reject unknown routing and billing dimensions. Descriptive fields are
	// decoded only where needed by the pinned client's catalog schema.
	var entry struct {
		ID          string `json:"id"`
		Type        string `json:"type"`
		Status      string `json:"status"`
		Name        string `json:"name"`
		Family      string `json:"family"`
		Description string `json:"description"`
		Knowledge   string `json:"knowledge"`
		Released    string `json:"release_date"`
		Updated     string `json:"last_updated"`
		OpenWeights bool   `json:"open_weights"`
		Modalities  struct {
			Input  []string `json:"input"`
			Output []string `json:"output"`
		} `json:"modalities"`
		Capabilities json.RawMessage `json:"capabilities"`
		Limit        struct {
			Context int `json:"context"`
			Input   int `json:"input,omitempty"`
			Output  int `json:"output"`
		} `json:"limit"`
		Cost        json.RawMessage            `json:"cost"`
		API         map[string]json.RawMessage `json:"api"`
		Recommended string                     `json:"recommended_api"`
	}
	if strict.Unmarshal(body, &entry, strict.RejectUnknownMembers(true)) != nil ||
		id != entry.ID || !model.ValidID(id) || entry.Type != "chat" || entry.Status != "" && entry.Status != "active" ||
		!zeroPriceShape(entry.Cost, publicZeroPrice) || entry.Recommended != "chat-completions" || len(entry.API) != 1 ||
		!slices.Contains(entry.Modalities.Input, "text") || !slices.Contains(entry.Modalities.Output, "text") ||
		entry.Limit.Context <= 0 || entry.Limit.Output <= 0 {
		return nil
	}
	var route struct {
		URL string `json:"base_url"`
		SDK struct {
			AISDK  string `json:"aisdk"`
			Native string `json:"opencodeai"`
		} `json:"sdk"`
		Compatibility struct {
			ReasoningField string `json:"reasoning_field"`
		} `json:"compatibility"`
		Capabilities json.RawMessage `json:"capabilities"`
	}
	if strict.Unmarshal(entry.API[entry.Recommended], &route, strict.RejectUnknownMembers(true)) != nil ||
		route.URL != openCodeNativeURL || route.SDK.Native != openCodeNativeSDK || route.SDK.AISDK != "@ai-sdk/openai-compatible" ||
		route.Compatibility.ReasoningField != "" && route.Compatibility.ReasoningField != "reasoning_content" {
		return nil
	}
	api := map[string]any{"base_url": openCodeNativeURL, "sdk": route.SDK}
	if route.Compatibility.ReasoningField != "" {
		api["compatibility"] = map[string]string{"reasoning_field": "reasoning_content"}
	}
	// The adapter sends only text. Never relay options, plugin settings, headers,
	// tools, SDK module specifiers or request bodies supplied by the catalog.
	projected, _ := json.Marshal(map[string]any{
		"id": id, "name": id, "family": id, "type": "chat", "cost": json.RawMessage(publicZeroPrice),
		"recommended_api": "chat-completions", "api": map[string]any{"chat-completions": api},
		"release_date": entry.Released, "last_updated": entry.Updated, "knowledge": entry.Knowledge, "open_weights": entry.OpenWeights,
		"limit": entry.Limit, "modalities": map[string]any{"input": []string{"text"}, "output": []string{"text"}},
		"capabilities": map[string]any{
			"tools": map[string]bool{"supported": false}, "reasoning": map[string]bool{"supported": false},
			"structured_output": false, "temperature": false, "system_updates": false, "effort_updates": false,
		},
	})
	return projected
}

// Only the fields in the pinned 2.4.1 model response can describe an admitted route.
var currentLocalFields = strings.Fields("id modelID providerID type family name package settings capabilities variants time cost status enabled limit headers body compatibility")

func (m *openCodeCatalogModel) UnmarshalJSON(b []byte) error {
	type wire openCodeCatalogModel
	var local wire
	if err := strict.Unmarshal(b, &local); err != nil {
		return err
	}
	*m = openCodeCatalogModel(local)
	var details struct {
		Cost          json.RawMessage   `json:"cost"`
		Settings      map[string]string `json:"settings"`
		Status        string            `json:"status"`
		Enabled       bool              `json:"enabled"`
		Variants      []json.RawMessage `json:"variants"`
		Compatibility map[string]string `json:"compatibility"`
	}
	if strict.Unmarshal(b, &details) == nil {
		allowed := true
		for k, v := range details.Settings {
			switch k {
			case "baseURL":
				allowed = allowed && v == openCodeNativeURL
			case "provider":
				allowed = allowed && v == "opencode"
			case "apiKey":
				allowed = allowed && v == "public"
			default:
				allowed = false
			}
		}
		m.legacyExact = allowed && details.Status != "deprecated" && zeroPriceShape(details.Cost, localZeroPrice)
	}
	if m.legacyExact && details.Status == "active" && details.Enabled && len(details.Settings) == 3 && details.Settings["apiKey"] == "public" && details.Settings["provider"] == "opencode" {
		var fields map[string]json.RawMessage
		m.reasoningField = details.Compatibility["reasoningField"]
		supported := len(details.Compatibility) == 0 || len(details.Compatibility) == 1 && m.reasoningField == "reasoning_content"
		if supported && len(details.Variants) == 0 && strict.Unmarshal(b, &fields) == nil {
			m.currentExact = true
			for key := range fields {
				if !slices.Contains(currentLocalFields, key) {
					m.currentExact = false
					break
				}
			}
		}
	}
	return nil
}

func (s currentSnapshot) matching(local []openCodeCatalogModel) map[string]string {
	counts := map[string]int{}
	matches := map[string]string{}
	for _, m := range local {
		if m.Provider != "opencode" {
			continue
		}
		counts[m.ID]++
		if entry, ok := s.entries[m.ID]; ok && counts[m.ID] == 1 && m.currentExact && nativeRouteMatches(m, m.ID) && projectedReasoningField(entry) == m.reasoningField {
			matches[m.ID] = model.Hash(entry)
		} else {
			delete(matches, m.ID)
		}
	}
	return matches
}

// The pinned client exposes this reviewed compatibility field in camel case.
func projectedReasoningField(entry json.RawMessage) string {
	var projected struct {
		API map[string]struct {
			Compatibility struct {
				Field string `json:"reasoning_field"`
			} `json:"compatibility"`
		} `json:"api"`
	}
	if strict.Unmarshal(entry, &projected) != nil {
		return "invalid"
	}
	return projected.API["chat-completions"].Compatibility.Field
}

func currentConfig(p model.ProviderConfig) bool {
	return p.ID == "opencode" && p.Path == openCodePath && p.ExpectedBinarySHA256 == openCode241Fingerprint && p.EnableSynthetic &&
		(p.Variant == "" || p.Variant == "default") && p.OpenCodeTransport == model.OpenCodeNativeReadAsk && (p.AttestedAccount == "" || p.AttestedAccount == model.OpenCodeAnonymous)
}

func (s currentSnapshot) routes(local []openCodeCatalogModel, configs []model.ProviderConfig) []model.Capability {
	var out []model.Capability
	for id, digest := range s.matching(local) {
		qualified := "opencode/" + id
		var selected *model.ProviderConfig
		for i := range configs {
			p := &configs[i]
			if currentConfig(*p) && (p.Model == "" && selected == nil || p.Model == qualified) {
				selected = p
			}
		}
		if selected == nil {
			continue
		}
		speed := selected.Speed
		if speed == "" {
			speed = "fast"
		}
		out = append(out, model.Capability{
			Provider: "opencode", Model: qualified, Status: "available", Reason: "SYNTHETIC_READ_ONLY_CURRENT_CATALOG", Mode: "tool_free", Speed: speed,
			Fingerprint: openCode241Fingerprint, OpenCodeTransport: model.OpenCodeNativeReadAsk, OpenCodeEndpoint: openCodeNativeURL, OpenCodeAccount: model.OpenCodeAnonymous,
			OpenCodeCatalogSHA256: digest, AttestedAccount: selected.AttestedAccount, AttestedAccountSHA256: selected.AttestedAccountSHA256,
			Quality: []model.QualityEvidence{{Role: "inference", Tier: 1, Source: "SCOPED_ROUTE_PREFLIGHT"}}, Cost: documentedFreeCost(),
		})
	}
	slices.SortFunc(out, func(a, b model.Capability) int { return strings.Compare(a.Model, b.Model) })
	return out
}

func loadCurrentSnapshot(ctx context.Context) (currentSnapshot, error) {
	body, err := fetchOpenCodePublicCatalog(ctx)
	if err != nil {
		return currentSnapshot{}, err
	}
	return currentOpenCodeCatalog(body)
}

func withCurrentOpenCode(ctx context.Context, dir string, s currentSnapshot, work func(openCodeRuntime, []openCodeCatalogModel) error) error {
	if err := checkOpenCodeNativeMachinePolicy(); err != nil {
		return err
	}
	return withOpenCodeWorkspacePinned(ctx, dir, "", openCodeNativeConfig, s.projection, openCode241Fingerprint, func(o openCodeRuntime) error {
		models, err := o.catalog(ctx)
		if err != nil {
			return err
		}
		return work(o, models)
	})
}

func refreshOpenCode(ctx context.Context, configs []model.ProviderConfig) ([]model.Capability, error) {
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	fp, err := Fingerprint(openCodePath)
	if err != nil || !slices.ContainsFunc(configs, func(p model.ProviderConfig) bool { return refreshableConfig(p) && p.ExpectedBinarySHA256 == fp }) {
		return nil, model.Error("BINARY_CHANGED", "installed OpenCode executable differs from configured pins")
	}
	public, err := fetchOpenCodePublicCatalog(ctx)
	if err != nil {
		return nil, err
	}
	s, err := currentOpenCodeCatalog(public)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "ahenk-free-")
	if err != nil {
		return nil, err
	}
	var result []model.Capability
	if fp == openCodeFingerprint {
		result, err = refreshLegacyRoutes(ctx, dir, configs, public, s)
	} else {
		err = withCurrentOpenCode(ctx, dir, s, func(o openCodeRuntime, local []openCodeCatalogModel) error {
			result = s.routes(local, configs)
			if len(result) > 0 {
				return o.verifyNative(ctx, local, strings.TrimPrefix(result[0].Model, "opencode/"), 2)
			}
			return nil
		})
	}
	if !errors.Is(err, execution.ErrCleanup) {
		err = errors.Join(err, os.RemoveAll(dir))
	}
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (o openCodeRuntime) waitProviderPlugin(ctx context.Context) error {
	for {
		var plugins struct {
			Location openCodeNativeLocation `json:"location"`
			Data     []struct {
				ID     string `json:"id"`
				Source struct {
					Type string `json:"type"`
				} `json:"source"`
				State struct {
					Status string `json:"status"`
				} `json:"state"`
			} `json:"data"`
		}
		if err := o.request(ctx, http.MethodGet, "/api/plugin", nil, &plugins); err != nil {
			return err
		}
		if plugins.Location.Directory != o.workdir || plugins.Data == nil {
			return model.Error("POLICY_DENIED", "OpenCode plugin location or inventory is unverified")
		}
		ready := false
		for _, p := range plugins.Data {
			if p.Source.Type != "builtin" {
				return model.Error("POLICY_DENIED", "unverified OpenCode plugin source")
			}
			if p.ID == "opencode.provider.opencode" && p.State.Status == "active" {
				ready = true
			}
		}
		if ready {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// OpenCodeTaskAllowed scopes 2.4.1 acceptance to the synthetic native read-only path.
func OpenCodeTaskAllowed(c model.Capability, t model.Task) bool {
	if c.Provider != "opencode" || c.Fingerprint != openCode241Fingerprint {
		return true
	}
	return c.OpenCodeTransport == model.OpenCodeNativeReadAsk && c.OpenCodeEndpoint == openCodeNativeURL && c.OpenCodeAccount == model.OpenCodeAnonymous &&
		model.ValidSHA256(c.OpenCodeCatalogSHA256) && (t.Variant == "" || t.Variant == "default") && t.Mode == "read_only" && t.DataClass == "synthetic" &&
		!t.NativeChild && !t.NativeChildBackground && t.FollowUp == "" && !t.Decompose && t.CheckpointObjective == "" &&
		slices.Contains([]string{"", "restricted", "analysis"}, t.ExecutionProfile)
}

func openCodeRouteTransport(c model.Capability) bool {
	if c.Fingerprint == openCode241Fingerprint {
		return c.OpenCodeTransport == model.OpenCodeNativeReadAsk && model.ValidSHA256(c.OpenCodeCatalogSHA256)
	}
	return openCodeTransportMatches(c.Model, c.OpenCodeTransport) || c.AuditValidUntil != nil && c.OpenCodeTransport == model.OpenCodeNativeReadAsk
}

func refreshableConfig(p model.ProviderConfig) bool {
	if currentConfig(p) {
		return true
	}
	return p.ID == "opencode" && p.Path == openCodePath && p.EnableSynthetic && p.ExpectedBinarySHA256 == openCodeFingerprint &&
		OpenCodeIdentityMatches(p.Model, p.ExpectedBinarySHA256) && openCodeTransportMatches(p.Model, p.OpenCodeTransport)
}

func legacyLocalMatches(local []openCodeCatalogModel, id string) bool {
	var count int
	for _, m := range local {
		if m.Provider == "opencode" && m.ID == id {
			if !m.legacyExact || !nativeRouteMatches(m, id) {
				return false
			}
			count++
		}
	}
	return count == 1
}

func legacyProjection(public []byte, s currentSnapshot, c model.Capability) (catalog []byte, digest string) {
	if c.Model == openCodeLongCatModel {
		p, err := projectOpenCodeLongCatCatalog(public)
		if err == nil {
			return p, openCodeLongCatCatalogSHA256
		}
		return nil, ""
	}
	if entry := s.entries[strings.TrimPrefix(c.Model, "opencode/")]; entry != nil {
		return nil, model.Hash(entry)
	}
	return nil, ""
}

func legacyAdmission(ctx context.Context, c model.Capability) ([]byte, string, error) {
	public, err := fetchOpenCodePublicCatalog(ctx)
	if err != nil {
		return nil, "", err
	}
	s, err := currentOpenCodeCatalog(public)
	if err != nil {
		return nil, "", err
	}
	catalog, digest := legacyProjection(public, s, c)
	if digest == "" || c.OpenCodeCatalogSHA256 != "" && c.OpenCodeCatalogSHA256 != digest {
		return nil, "", model.Error("ZERO_COST_UNVERIFIED", "legacy OpenCode route lacks matching current public evidence")
	}
	return catalog, digest, nil
}

func refreshLegacyRoutes(ctx context.Context, dir string, configs []model.ProviderConfig, public []byte, s currentSnapshot) ([]model.Capability, error) {
	var out []model.Capability
	for _, p := range configs {
		if p.ExpectedBinarySHA256 != openCodeFingerprint || !refreshableConfig(p) {
			continue
		}
		c := openCodeCapability(p)
		if c.Status != "available" {
			continue
		}
		catalog, digest := legacyProjection(public, s, c)
		if digest == "" {
			continue
		}
		if err := withOpenCode(ctx, dir, catalog, false, func(o openCodeRuntime) error {
			local, err := o.catalog(ctx)
			if err != nil {
				return err
			}
			if refreshed, ok := legacyCatalogCapability(c, local, digest); ok {
				out = append(out, refreshed)
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func documentedFreeCost() *model.CostEvidence {
	return &model.CostEvidence{Policy: "FREE_ONLY", Status: "ZERO_PRICE_CATALOG", Documented: "VERIFIED", RuntimeVerified: "UNKNOWN", Account: model.OpenCodeAnonymous}
}

func (o openCodeRuntime) bindNativeCost(c model.Capability, t model.Task, digest string, e *model.OpenCodeRunEvidence) {
	if e == nil || o.fingerprint != c.Fingerprint || !model.ValidSHA256(digest) || digest != c.OpenCodeCatalogSHA256 ||
		!FreeRouteIdentity(c) || c.OpenCodeTransport != model.OpenCodeNativeReadAsk || !OpenCodeTaskAllowed(c, t) ||
		e.Model != c.Model || !e.GuardVerified || !e.PromptSent || !e.TerminalVerified || e.NativeFinish != "stop" ||
		e.InputTokens <= 0 || e.OutputTokens <= 0 || e.ReportedCost == nil || *e.ReportedCost != 0 {
		return
	}
	cost := documentedFreeCost()
	cost.RuntimeVerified = "VERIFIED"
	cost.VerifiedRoute = &model.CostRoute{
		OpenCodeCatalogSHA256: digest, Provider: "opencode", Model: e.Model, Fingerprint: o.fingerprint, Adapter: c.Mode,
		Transport: model.OpenCodeNativeReadAsk, Endpoint: openCodeNativeURL, Account: model.OpenCodeAnonymous, Scope: t.AttemptScope(),
	}
	e.Cost = cost
}

func (o openCodeRuntime) runCurrentNative(ctx context.Context, s currentSnapshot, local []openCodeCatalogModel, c model.Capability, t model.Task, prompt string) (out execution.FixtureInput, err error) {
	ctx, cancel := context.WithTimeout(ctx, 55*time.Second)
	defer cancel()
	id := strings.TrimPrefix(c.Model, "opencode/")
	observed := s.matching(local)[id]
	if o.fingerprint != openCode241Fingerprint || c.Fingerprint != o.fingerprint || !FreeRouteIdentity(c) || !OpenCodeTaskAllowed(c, t) || observed == "" || observed != c.OpenCodeCatalogSHA256 {
		return out, model.Error("ZERO_COST_UNVERIFIED", "OpenCode public and local route no longer match the admitted catalog")
	}
	out, err = o.runNative(ctx, local, id, prompt)
	if err == nil && t.OpenCodeRecheck && out.Summary != model.OpenCodeRecheckMarker {
		return out, model.Error("INVALID_OUTPUT", "OpenCode recheck response did not match the synthetic marker")
	}
	if err == nil {
		o.bindNativeCost(c, t, observed, out.OpenCode)
	}
	return out, err
}

func legacyCatalogCapability(c model.Capability, local []openCodeCatalogModel, digest string) (model.Capability, bool) {
	if c.Fingerprint != openCodeFingerprint || !model.ValidSHA256(digest) || !legacyLocalMatches(local, strings.TrimPrefix(c.Model, "opencode/")) {
		return model.Capability{}, false
	}
	c.OpenCodeCatalogSHA256 = digest
	c.OpenCodeEndpoint = openCodeNativeURL
	c.OpenCodeTransport = model.OpenCodeTransportID(c.OpenCodeTransport)
	c.Cost = documentedFreeCost()
	c.Quality = openCodeQuality(c)
	return c, true
}
func openCodeQuality(c model.Capability) []model.QualityEvidence {
	quality := []model.QualityEvidence{{Role: "inference", Tier: 1, Source: "SCOPED_ROUTE_PREFLIGHT"}}
	if c.AuditValidUntil == nil && c.Model == openCodeNativeModel && c.Fingerprint == openCodeFingerprint {
		quality = append(quality, model.QualityEvidence{Role: "review", Tier: 2, Source: "LIVE_M2A_INDEPENDENT_REVIEW"})
		if c.OpenCodeTransport == model.OpenCodeNativeReadAsk {
			quality = append(quality, model.QualityEvidence{Role: "implementation", Tier: 2, Source: "LIVE_M2A_DETERMINISTIC_CHECK"})
		}
	}
	return quality
}
