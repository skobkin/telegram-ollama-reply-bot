package audit

import "context"

type sourceKey struct{}

// WithSource returns a context that tells Record which interface the
// administrator is using. The web server and the Telegram admin UI set it once
// per request, so services need not know about their callers.
func WithSource(ctx context.Context, source Source) context.Context {
	return context.WithValue(ctx, sourceKey{}, source)
}

// SourceFrom returns the source set by WithSource, or "" and false when none.
func SourceFrom(ctx context.Context) (Source, bool) {
	source, ok := ctx.Value(sourceKey{}).(Source)

	return source, ok && source != ""
}
