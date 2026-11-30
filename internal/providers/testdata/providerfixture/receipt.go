// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package providerfixture

import (
	_ "embed"
	"encoding/json"
	"testing"

	"github.com/faoztas/ahenk-mcp/internal/execution"
	"github.com/faoztas/ahenk-mcp/internal/model"
)

//go:embed native-receipt.json
var receipt []byte

// NativeReceipt returns the synthetic catalog admission and terminal evidence
// that TestOpenCodeNativeReceiptFixture checks against the offline native adapter.
func NativeReceipt(t testing.TB) (model.Capability, execution.FixtureInput) {
	t.Helper()
	var fixture struct {
		Candidate model.Capability
		Output    execution.FixtureInput
	}
	if err := json.Unmarshal(receipt, &fixture); err != nil {
		t.Fatal(err)
	}
	return fixture.Candidate, fixture.Output
}
