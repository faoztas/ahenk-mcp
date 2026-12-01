// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package providers

import (
	"slices"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/model"
)

func (r *Registry) addAuditedModels(inventory *model.ModelInventory, now time.Time) {
	if inventory == nil || !inventory.Fresh(now) {
		return
	}
	expiry := inventory.ObservedAt.Add(24 * time.Hour)
	// OpenCode capabilities come from current public and installed catalogs.
	for _, row := range inventory.Models {
		if row.Provider != "agy" || row.Inference != "PASS" || !row.Terminal || row.Actual != row.Model {
			continue
		}
		speed := "fast"
		if r.agy.Speed != "" {
			speed = r.agy.Speed
		}
		if row.LatencyMS >= 30000 {
			speed = "slow"
		}
		c := model.Capability{Provider: row.Provider, Model: row.Model, Fingerprint: row.Binary, BinaryVersion: row.BinaryVersion, Status: "available",
			Reason: "AUDIT_VERIFIED_READ_ONLY", AuditValidUntil: &expiry, AuditLatencyMS: row.LatencyMS, Speed: speed}

		if !r.agy.EnableSynthetic || r.agy.ExpectedBinarySHA256 != row.Binary || !model.ValidSHA256(row.Binary) ||
			AGYModelFamily(row.Model) == "" || !model.ValidID(row.Model) || row.Cost != "SUBSCRIPTION_PRECHECK" ||
			row.Interface != "headless_json" {
			continue
		}
		c.Mode = "headless"
		c.Profiles = []model.ExecutionProfile{
			{Name: "restricted", Status: "preflight_required"},
			{Name: "analysis", Status: "preflight_required"},
		}
		if !slices.ContainsFunc(r.Candidates, func(existing model.Capability) bool {
			return existing.Provider == c.Provider && existing.Model == c.Model
		}) {
			r.Candidates = append(r.Candidates, c)
		}
	}
}

func AuditRouteAllows(c model.Capability, t model.Task, now time.Time) bool {
	return c.AuditValidUntil == nil || now.Before(*c.AuditValidUntil) && t.Mode == "read_only" &&
		t.DataClass == "synthetic" && t.Risk != "critical" &&
		slices.Contains([]string{"", "analysis", "restricted"}, t.ExecutionProfile)
}
