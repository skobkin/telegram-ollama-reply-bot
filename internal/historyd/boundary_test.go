package historyd

import (
	"testing"

	"telegram-ollama-reply-bot/internal/support/importboundary"
)

// The daemon role keeps no durable state and never opens SQLite: it must not
// reach the persistence layer (whose boot check for a writable store belongs
// to the bot role) or the bot's runtime wiring.
func TestImportBoundary(t *testing.T) {
	importboundary.Check(t, "historyd", []string{
		importboundary.ModulePath + "/internal/persistence",
		importboundary.ModulePath + "/internal/app",
		"modernc.org/sqlite",
	})
}
