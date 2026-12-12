package historyd

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"connectrpc.com/connect"

	"telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1/historydv1connect"
	"telegram-ollama-reply-bot/internal/state"
)

const (
	testToken = "historyd-test-token-0123456789abcdef"
	testEpoch = "epoch-1"
)

var testProtocol = strconv.Itoa(ProtocolVersion)

// newTestServer builds a Server over the stores with testToken and testEpoch.
func newTestServer(t *testing.T, conv state.ConversationStore, images state.ImageStore, logger *slog.Logger) *Server {
	t.Helper()
	if logger == nil {
		logger = discardLogger()
	}
	svc := NewService(conv, images, ServiceOptions{Epoch: testEpoch, Logger: logger})
	srv, err := NewServer(svc, ServerConfig{Token: testToken, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}

	return srv
}

// serveServer mounts srv.Handler() on an httptest server and returns the
// generated clients for it.
func serveServer(t *testing.T, srv *Server) (testClients, *httptest.Server) {
	t.Helper()
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)

	return clientsFor(hs.Client(), hs.URL), hs
}

func clientsFor(hc *http.Client, url string) testClients {
	return testClients{
		history: historydv1connect.NewHistoryServiceClient(hc, url),
		images:  historydv1connect.NewImageCacheServiceClient(hc, url),
		system:  historydv1connect.NewSystemServiceClient(hc, url),
	}
}

// serveSpyServer serves spy stores behind the full Server.
func serveSpyServer(t *testing.T, logger *slog.Logger) (*spyRecorder, testClients) {
	t.Helper()
	rec := &spyRecorder{}
	c, _ := serveServer(t, newTestServer(t, spyConversations{rec}, spyImages{rec}, logger))

	return rec, c
}

// setGoodHeaders sets the token, protocol and epoch headers that pass the
// gate.
func setGoodHeaders(h http.Header) {
	h.Set("Authorization", "Bearer "+testToken)
	h.Set(HeaderProtocol, testProtocol)
	h.Set(HeaderEpoch, testEpoch)
}

// gated returns req with the headers that pass the gate.
func gated[T any](req *connect.Request[T]) *connect.Request[T] {
	setGoodHeaders(req.Header())

	return req
}
