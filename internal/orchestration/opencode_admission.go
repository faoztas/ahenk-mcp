// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package orchestration

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/model"
	"github.com/faoztas/ahenk-mcp/internal/providers"
)

// The registry is immutable during dispatch. Only its OpenCode projection is
// replaced, so a worker already executing retains the exact admitted identity.
func (e *Engine) candidatesLocked() []model.Capability {
	if e.currentCandidates != nil {
		return e.currentCandidates
	}
	return e.reg.Candidates
}

// CandidatesSnapshot returns the latest applied admission snapshot without a
// provider request. Callers can project or redact fields in their own copy.
func (e *Engine) CandidatesSnapshot() []model.Capability {
	e.mu.Lock()
	defer e.mu.Unlock()
	rows := slices.Clone(e.candidatesLocked())
	for i := range rows {
		c := &rows[i]
		c.Quality = slices.Clone(c.Quality)
		c.Profiles = slices.Clone(c.Profiles)
		if c.AuditValidUntil != nil {
			until := *c.AuditValidUntil
			c.AuditValidUntil = &until
		}
		if c.Cost != nil {
			cost := *c.Cost
			if cost.VerifiedRoute != nil {
				route := *cost.VerifiedRoute
				cost.VerifiedRoute = &route
			}
			c.Cost = &cost
		}
	}
	return rows
}

func openCodeTaskPin(t model.Task) string {
	if t.PreferredModel == "" {
		return ""
	}
	provider := NormalizeProvider(t.PreferredProvider)
	prefix, name, qualified := strings.Cut(t.PreferredModel, "/")
	if qualified && NormalizeProvider(prefix) == "opencode" && (provider == "" || provider == "auto" || provider == "opencode") {
		return "opencode/" + name
	}
	if provider == "opencode" {
		return "opencode/" + t.PreferredModel
	}
	return ""
}
func (e *Engine) setOpenCodeCandidates(rows []model.Capability, emptyReason string) {
	next := make([]model.Capability, 0, len(e.reg.Candidates)+len(rows))
	for _, c := range e.reg.Candidates {
		if c.Provider != "opencode" || c.Mode == "fixture" {
			next = append(next, c)
		}
	}
	n := len(next)
	for _, c := range rows {
		if c.Provider != "opencode" || c.Mode == "fixture" {
			continue
		}
		if c.Status == "available" && (!model.ValidSHA256(c.OpenCodeCatalogSHA256) || !providers.FreeRouteIdentity(c) || !workerCostAllowed(c)) {
			c.Status, c.Reason = "unavailable", "OPENCODE_ROUTE_UNVERIFIED"
		}
		next = append(next, c)
	}
	if len(next) == n {
		next = append(next, model.Capability{Provider: "opencode", Mode: "tool_free", Status: "unavailable", Reason: emptyReason})
	}
	e.currentCandidates = next
}

func (e *Engine) hasSubmission(repoID, requestID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, ok := e.requestJob(repoID, requestID)
	return ok
}

// RefreshOpenCodeCatalog requests bounded provider metadata and atomically
// publishes the result. Empty catalogs are authoritative; a refresh error
// invalidates previously available OpenCode candidates.
func (e *Engine) RefreshOpenCodeCatalog(parent context.Context) error {
	refresh := e.reg.RefreshOpenCode
	if refresh == nil {
		return nil
	}
	sequence := e.refreshIssued.Add(1)
	ctx, cancel := context.WithTimeout(parent, 45*time.Second)
	defer cancel()
	if e.ctx != nil {
		stop := context.AfterFunc(e.ctx, cancel)
		defer stop()
	}
	rows, err := refresh(ctx)
	e.mu.Lock()
	defer e.mu.Unlock()
	reason := "OPENCODE_CATALOG_EMPTY"
	if err != nil || ctx.Err() != nil {
		rows, reason = nil, "OPENCODE_CATALOG_UNVERIFIED"
	}
	if sequence > e.refreshApplied {
		e.setOpenCodeCandidates(rows, reason)
		e.refreshApplied = sequence
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return model.Error("OPENCODE_CATALOG_UNVERIFIED", "OpenCode catalog refresh failed")
	}
	return nil
}

func (e *Engine) periodicOpenCodeRefresh() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-e.ctx.Done():
			return
		case <-ticker.C:
			e.RefreshOpenCodeCatalog(e.ctx)
		}
	}
}

func openCodeReceiptMatches(a model.Attempt, c model.Capability) bool {
	if a.Provider != c.Provider || a.Model != c.Model || a.Fingerprint != c.Fingerprint || a.OpenCodeCatalogSHA256 != c.OpenCodeCatalogSHA256 {
		return false
	}
	if c.OpenCodeCatalogSHA256 != "" {
		return a.OpenCodeAccount == c.OpenCodeAccount && a.OpenCodeTransport == c.OpenCodeTransport && a.OpenCodeEndpoint == c.OpenCodeEndpoint
	}
	return openCodeRoute(a.Model, a.OpenCodeAccount, a.OpenCodeTransport, a.OpenCodeEndpoint) == openCodeRoute(c.Model, c.OpenCodeAccount, c.OpenCodeTransport, c.OpenCodeEndpoint)
}

// A candidate's prior receipt can qualify its price profile. The new attempt
// has unknown actual cost until the adapter returns its own terminal evidence.
func openCodeAttemptCost(c model.Capability) *model.CostEvidence {
	if c.Provider != "opencode" || c.Cost == nil {
		return c.Cost
	}
	cost := *c.Cost
	cost.RuntimeVerified = "UNKNOWN"
	cost.VerifiedRoute = nil
	return &cost
}

func openCodeReportedZero(c model.Capability, ev *model.OpenCodeRunEvidence) bool {
	return ev != nil && ev.Model == c.Model && ev.GuardVerified && ev.PromptSent && ev.TerminalVerified && ev.ReportedCost != nil && *ev.ReportedCost == 0
}

func openCodeObservedCost(c model.Capability, task model.Task, ev *model.OpenCodeRunEvidence) *model.CostEvidence {
	if !openCodeReportedZero(c, ev) || !verifiedFreeReceipt(ev.Cost) || !providers.FreeRouteIdentity(c) {
		return nil
	}
	c.Cost = ev.Cost
	if !providers.MatchesCostReceipt(c, task) {
		return nil
	}
	return ev.Cost
}
