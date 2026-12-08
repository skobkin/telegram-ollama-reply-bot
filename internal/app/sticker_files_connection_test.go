package app

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"telegram-ollama-reply-bot/internal/support/testsocks"
)

func TestStickerFileClientRecoversFromBlackholedConnection(t *testing.T) {
	t.Parallel()

	client := newStickerFileClient()
	if err := client.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect() = %v, the client must not follow redirects", err)
	}
	proxy, base := testsocks.Reroute(t, client)

	testsocks.RequireRecovery(t, proxy, func(ctx context.Context) error {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, base, nil)
		if err != nil {
			return err
		}
		response, err := client.Do(request)
		if err != nil {
			return err
		}

		return response.Body.Close()
	})
}
