package bot

import (
	"context"
	"testing"

	"telegram-ollama-reply-bot/internal/support/testsocks"
)

// Not parallel: it swaps the package-global fileDownloadClient.
func TestFileDownloadRecoversFromBlackholedConnection(t *testing.T) {
	old := fileDownloadClient
	client := *old
	fileDownloadClient = &client
	t.Cleanup(func() { fileDownloadClient = old })

	proxy, base := testsocks.Reroute(t, fileDownloadClient)

	testsocks.RequireRecovery(t, proxy, func(ctx context.Context) error {
		_, err := downloadFileWithContext(ctx, base+"/file", 1<<20)

		return err
	})
}
