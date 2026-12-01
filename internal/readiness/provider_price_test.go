// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package readiness

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/faoztas/ahenk-mcp/internal/model"
)

func TestProviderAcceptancePriceRequiresObservedReceipt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*ProviderAcceptanceRow, **model.CostRoute)
		ok     bool
	}{
		{"matched", func(*ProviderAcceptanceRow, **model.CostRoute) {}, true},
		{"no cost", func(r *ProviderAcceptanceRow, _ **model.CostRoute) { r.Cost = nil }, false},
		{"unknown", func(r *ProviderAcceptanceRow, _ **model.CostRoute) { r.Cost.RuntimeVerified = "UNKNOWN" }, false},
		{"no observed route", func(_ *ProviderAcceptanceRow, r **model.CostRoute) { *r = nil }, false},
		{"changed worker", func(_ *ProviderAcceptanceRow, r **model.CostRoute) { (*r).Fingerprint = strings.Repeat("c", 64) }, false},
		{"changed scope", func(_ *ProviderAcceptanceRow, r **model.CostRoute) { (*r).Scope.ExecutionProfile = "restricted" }, false},
		{"changed catalog", func(_ *ProviderAcceptanceRow, r **model.CostRoute) {
			(*r).OpenCodeCatalogSHA256 = strings.Repeat("d", 64)
		}, false},
		{"no spawn", func(r *ProviderAcceptanceRow, _ **model.CostRoute) { r.StartupVerified = false }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := acceptanceBenchmarkFixture(t).Runs[3].Attempts[0]
			row := validRow("opencode")
			row.Profile, row.Account, row.Model, row.Cost = "price", a.Account, a.Model, a.CostEvidence
			tc.change(&row, &a.ObservedRoute)
			row.ObservedRoute = a.ObservedRoute
			encoded, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			var persisted ProviderAcceptanceRow
			if err := json.Unmarshal(encoded, &persisted); err != nil {
				t.Fatal(err)
			}
			if err := VerifyProviderAcceptanceRow(persisted); (err == nil) != tc.ok {
				t.Fatalf("accepted=%t want=%t, err=%v", err == nil, tc.ok, err)
			}
		})
	}
}
