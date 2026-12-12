package historyd

import (
	"context"

	historydv1 "telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1"
	"telegram-ollama-reply-bot/internal/state"
)

// remoteImages is the daemon's image description cache as a state.ImageStore.
// A meta without a cache key is ignored here, as the memory store ignores it,
// and sends nothing: it must not fail while the daemon is down.
type remoteImages struct{ c *Client }

var _ state.ImageStore = remoteImages{}

// Images returns the daemon's image description cache.
func (c *Client) Images() state.ImageStore {
	return remoteImages{c: c}
}

func (i remoteImages) Get(ctx context.Context, meta *state.ImageMeta) (string, bool, error) {
	if err := ctx.Err(); err != nil || meta.CacheKey() == "" {
		return "", false, err
	}
	res, _, err := call(ctx, i.c, "ImageGet", callPlainRead, i.c.images.Get,
		&historydv1.ImageGetRequest{Meta: toProtoImageMeta(meta)})
	if err != nil {
		return "", false, err
	}

	return res.GetDescription(), res.GetFound(), nil
}

func (i remoteImages) GetMany(ctx context.Context, metas []*state.ImageMeta) (map[string]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	keyed := make([]*state.ImageMeta, 0, len(metas))
	for _, meta := range metas {
		if meta.CacheKey() != "" {
			keyed = append(keyed, meta)
		}
	}
	if len(keyed) == 0 {
		return map[string]string{}, nil
	}
	res, _, err := call(ctx, i.c, "ImageGetMany", callPlainRead, i.c.images.GetMany,
		&historydv1.ImageGetManyRequest{Metas: toProtoImageMetas(keyed)})
	if err != nil {
		return nil, err
	}

	return toStateDescriptions(res.GetDescriptions()), nil
}

// Set cuts the description to the daemon's bound.
func (i remoteImages) Set(ctx context.Context, meta *state.ImageMeta, description string) error {
	if err := ctx.Err(); err != nil || meta.CacheKey() == "" {
		return err
	}
	description, _ = fitText(description, maxImageDescriptionBytes)
	_, _, err := call(ctx, i.c, "ImageSet", callPlain, i.c.images.Set,
		&historydv1.ImageSetRequest{Meta: toProtoImageMeta(meta), Description: description})

	return err
}

func (i remoteImages) Stats(ctx context.Context) (state.ImageStats, error) {
	res, _, err := call(ctx, i.c, "ImageStats", callPlainRead, i.c.images.Stats, &historydv1.ImageStatsRequest{})
	if err != nil {
		return state.ImageStats{}, err
	}

	return toStateImageStats(res.GetStats()), nil
}
