package adminalert

import (
	"testing"

	"telegram-ollama-reply-bot/internal/support/importboundary"
)

// forbiddenImports are the import paths (and everything below them) that
// the alert component must never reach, directly or transitively: it has to
// keep working when everything but Telegram is down.
var forbiddenImports = []string{
	importboundary.ModulePath + "/internal/adminconfig",
	importboundary.ModulePath + "/internal/persistence",
	importboundary.ModulePath + "/internal/llm",
	importboundary.ModulePath + "/internal/tooluse",
	importboundary.ModulePath + "/internal/execution",
	importboundary.ModulePath + "/internal/state",
	importboundary.ModulePath + "/internal/historyd",
	importboundary.ModulePath + "/internal/support/secretscrub", // kept out by rule, whatever it imports today
	"github.com/getsentry/sentry-go",
}

func TestImportBoundary(t *testing.T) {
	importboundary.Check(t, "adminalert", forbiddenImports)
}
