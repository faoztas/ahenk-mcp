// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package providers

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/model"
)

func TestWorkerQuotaIdentityAttribution(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "fixture")
	if err := os.WriteFile(bin, []byte("signed observer fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	bin, err := filepath.EvalSymlinks(bin)
	if err != nil {
		t.Fatal(err)
	}
	fp, err := Fingerprint(bin)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("configured observer pin takes precedence over audited releases", func(t *testing.T) {
		stubCodexBarEnv(t, fakeCodesign(t, codexBarExpectedTeam, true), map[string]string{fp: "audited"})
		if _, _, _, err := verifyCodexBarBinary(t.Context(), bin, strings.Repeat("a", 64)); !unverifiedFault(t, err) {
			t.Fatal("different audited observer accepted despite configured binary pin")
		}
	})
	t.Run("account declaration cannot attest a changed AGY executable", func(t *testing.T) {
		cfg := model.ProviderConfig{ID: "agy", Path: bin, ExpectedBinarySHA256: agy154Fingerprint, AttestedAccountSHA256: model.Hash([]byte("declared-fixture"))}
		digest, err := AttestAGYAccount(t.Context(), cfg, t.TempDir())
		if err == nil || digest != "" {
			t.Fatal("unverified executable attested the declared account")
		}
	})
	t.Run("wrong duration cannot supply the five hour Codex balance", func(t *testing.T) {
		now := time.Date(2026, 11, 12, 9, 45, 0, 0, time.UTC)
		raw := strings.Replace(codexBar084Fixture(t, "codexbar_084_codex.json"), `"windowMinutes":300`, `"windowMinutes":60`, 1)
		rows, err := decodeCodexBar(strings.NewReader(raw), "codex", "oauth", model.Hash([]byte("fixture@example.invalid")), now)
		if err != nil || len(rows) != 2 {
			t.Fatalf("decode: %v", err)
		}
		if rows[0].State != "UNKNOWN" || rows[0].Remaining != nil || rows[1].State != "KNOWN" || rows[1].Remaining == nil || *rows[1].Remaining != 68.3 {
			t.Fatal("wrong-duration burst supplied a balance or removed the weekly observation")
		}
	})
	t.Run("verification deadline is a transient observation", func(t *testing.T) {
		stubCodexBarEnv(t, fakeCodesign(t, codexBarExpectedTeam, true), map[string]string{fp: "audited"})
		ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
		defer cancel()
		rows := readCodexBar(ctx, "codex", model.ProviderConfig{}, "", fp, bin)
		if len(rows) != 1 || rows[0].Reason != "USAGE_UNAVAILABLE" || rows[0].Remaining != nil {
			t.Fatal("timeout revoked prior verified identity", rows)
		}
		rows = readCodexBar(ctx, "codex", model.ProviderConfig{}, "", strings.Repeat("b", 64), bin)
		if rows[0].Reason != "CODEXBAR_BINARY_UNVERIFIED" || rows[0].Remaining != nil {
			t.Fatal("completed local fingerprint mismatch was hidden by the deadline", rows)
		}
	})
	for _, tc := range []struct{ provider, source, fixture, old, new string }{
		{"codex", "oauth", "codexbar_084_codex.json", "2026-11-12T14:00:00Z", "2027-01-12T14:00:00Z"},
		{"antigravity", "cli", "codexbar_084_antigravity.json", `"windowMinutes":300`, `"windowMinutes":60`},
	} {
		t.Run(tc.provider+" contradictory window", func(t *testing.T) {
			raw := strings.Replace(codexBar084Fixture(t, tc.fixture), tc.old, tc.new, 1)
			now := time.Date(2026, 11, 12, 9, 45, 0, 0, time.UTC)
			rows, err := decodeCodexBar(strings.NewReader(raw), tc.provider, tc.source, model.Hash([]byte("fixture@example.invalid")), now)
			if err != nil || len(rows) < 2 || rows[0].Remaining != nil || rows[0].ResetAt != nil || rows[0].State != "UNKNOWN" || rows[1].Remaining == nil {
				t.Fatal("contradictory quota or reset escaped normalization")
			}
		})
	}
}
