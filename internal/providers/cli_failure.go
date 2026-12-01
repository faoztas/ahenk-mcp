// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package providers

import (
	"strings"

	"github.com/faoztas/ahenk-mcp/internal/model"
)

// Keep the leading diagnostic and the final failure while draining all stderr.
// A verbose worker must be able to finish writing even after the capture fills.
type cliStderr struct {
	head, tail []byte
	truncated  bool
}

func (w *cliStderr) Write(p []byte) (int, error) {
	const half = 16 << 10
	n := len(p)
	first := min(n, half-len(w.head))
	w.head = append(w.head, p[:first]...)
	p = p[first:]
	if excess := len(w.tail) + len(p) - half; excess > 0 {
		w.truncated = true
		if len(p) >= half {
			p = p[len(p)-half:]
			w.tail = w.tail[:0]
		} else {
			w.tail = w.tail[:copy(w.tail, w.tail[excess:])]
		}
	}
	w.tail = append(w.tail, p...)
	return n, nil
}

func (w *cliStderr) String() string {
	if w.truncated {
		return string(w.head) + "\n" + string(w.tail)
	}
	return string(w.head) + string(w.tail)
}

// Provider output can contain prompts, paths, configuration values and secrets.
// Only fixed fault messages and recognized reason codes cross the CLI boundary.
func cliFailure(message, fallbackCode string) *model.Fault {
	low := strings.ToLower(message)
	switch {
	case strings.Contains(low, "unexpected argument"), strings.Contains(low, "unknown option"), strings.Contains(low, "unknown argument"):
		return &model.Fault{Code: fallbackCode, ProviderReason: "cli_invalid_arguments", Message: "The CLI rejected its arguments."}
	case strings.Contains(low, "failed to load bootstrap configuration"), strings.Contains(low, "error loading config"), strings.Contains(low, "invalid mcp configuration"), strings.Contains(low, "invalid transport"):
		return &model.Fault{Code: fallbackCode, ProviderReason: "cli_invalid_config", Message: "The CLI rejected its configuration."}
	case strings.Contains(low, "429"), strings.Contains(low, "529"), strings.Contains(low, "overloaded"), strings.Contains(low, "rate limit"), strings.Contains(low, "rate_limit"), strings.Contains(low, "usage_limit"), strings.Contains(low, "too many"):
		return model.Error("RATE_LIMIT", "The CLI reported a rate limit.")
	case strings.Contains(low, "401"), strings.Contains(low, "unauthorized"), strings.Contains(low, "not logged in"), strings.Contains(low, "authentication"), strings.Contains(low, "credit balance"), strings.Contains(low, "invalid_api_key"):
		return model.Error("AUTH_REQUIRED", "The CLI requires authentication or account access.")
	default:
		return model.Error(fallbackCode, "The CLI reported a failure.")
	}
}
