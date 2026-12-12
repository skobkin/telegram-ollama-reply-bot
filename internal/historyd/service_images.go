package historyd

import (
	"context"

	"connectrpc.com/connect"

	historydv1 "telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1"
	"telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1/historydv1connect"
)

// imageServer serves state.ImageStore as historyd.v1.ImageCacheService. A
// missing meta or an empty cache key reaches the store, which reports a miss.
type imageServer struct{ *Service }

var _ historydv1connect.ImageCacheServiceHandler = imageServer{}

func (h imageServer) Get(ctx context.Context, req *connect.Request[historydv1.ImageGetRequest]) (*connect.Response[historydv1.ImageGetResponse], error) {
	c := h.begin("ImageGet", nil)
	if err := validateImageGet(req.Msg); err != nil {
		return nil, h.fail(ctx, c, err)
	}
	desc, found, err := h.images.Get(ctx, toStateImageMeta(req.Msg.GetMeta()))
	if err != nil {
		return nil, h.fail(ctx, c, err)
	}
	h.done(ctx, c, "found", found)

	return connect.NewResponse(&historydv1.ImageGetResponse{Found: found, Description: desc}), nil
}

func (h imageServer) GetMany(ctx context.Context, req *connect.Request[historydv1.ImageGetManyRequest]) (*connect.Response[historydv1.ImageGetManyResponse], error) {
	c := h.begin("ImageGetMany", nil)
	if err := validateImageGetMany(req.Msg); err != nil {
		return nil, h.fail(ctx, c, err)
	}
	descs, err := h.images.GetMany(ctx, toStateImageMetas(req.Msg.GetMetas()))
	if err != nil {
		return nil, h.fail(ctx, c, err)
	}
	h.done(ctx, c, "metas", len(req.Msg.GetMetas()), "hits", len(descs))

	return connect.NewResponse(&historydv1.ImageGetManyResponse{Descriptions: descs}), nil
}

func (h imageServer) Set(ctx context.Context, req *connect.Request[historydv1.ImageSetRequest]) (*connect.Response[historydv1.ImageSetResponse], error) {
	c := h.begin("ImageSet", nil)
	if err := validateImageSet(req.Msg); err != nil {
		return nil, h.fail(ctx, c, err)
	}
	if err := h.images.Set(ctx, toStateImageMeta(req.Msg.GetMeta()), req.Msg.GetDescription()); err != nil {
		return nil, h.fail(ctx, c, err)
	}
	h.done(ctx, c)

	return connect.NewResponse(&historydv1.ImageSetResponse{}), nil
}

func (h imageServer) Stats(ctx context.Context, _ *connect.Request[historydv1.ImageStatsRequest]) (*connect.Response[historydv1.ImageStatsResponse], error) {
	c := h.begin("ImageStats", nil)
	st, err := h.images.Stats(ctx)
	if err != nil {
		return nil, h.fail(ctx, c, err)
	}
	h.done(ctx, c)

	return connect.NewResponse(&historydv1.ImageStatsResponse{Stats: toProtoImageStats(st)}), nil
}
