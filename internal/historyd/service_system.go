package historyd

import (
	"context"

	"connectrpc.com/connect"

	historydv1 "telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1"
	"telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1/historydv1connect"
)

// systemServer serves historyd.v1.SystemService: the daemon's own identity
// and liveness.
type systemServer struct{ *Service }

var _ historydv1connect.SystemServiceHandler = systemServer{}

func (h systemServer) Hello(context.Context, *connect.Request[historydv1.HelloRequest]) (*connect.Response[historydv1.HelloResponse], error) {
	return connect.NewResponse(&historydv1.HelloResponse{
		ProtocolVersion: ProtocolVersion,
		BuildVersion:    h.buildVersion,
		Epoch:           h.epoch,
		UptimeSeconds:   int64(h.now().Sub(h.started).Seconds()),
	}), nil
}

func (h systemServer) Health(context.Context, *connect.Request[historydv1.HealthRequest]) (*connect.Response[historydv1.HealthResponse], error) {
	return connect.NewResponse(&historydv1.HealthResponse{}), nil
}
