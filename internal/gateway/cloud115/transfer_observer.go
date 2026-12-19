package cloud115

import "context"

type transferSourceKey struct{}

// WithTransferSource labels a transfer for observability. Labels are internal
// constants, without share URLs, user input or credentials.
func WithTransferSource(ctx context.Context, source string) context.Context {
	return context.WithValue(ctx, transferSourceKey{}, source)
}

// WithoutTransferNotification preserves explicit live overrides during plugin
// dry-run while suppressing automatic follow-up work.
func WithoutTransferNotification(ctx context.Context) context.Context {
	return WithTransferSource(ctx, "")
}

// SetTransferSuccessObserver is wired before transfer callers start. The
// observer must return promptly and perform downstream work asynchronously.
func (c *HTTPClient) SetTransferSuccessObserver(observer func(source string)) {
	c.onTransferSuccess = observer
}

func (c *HTTPClient) notifyTransferSuccess(ctx context.Context) {
	if c.onTransferSuccess == nil {
		return
	}
	source, tagged := ctx.Value(transferSourceKey{}).(string)
	if !tagged {
		source = "cloud115"
	}
	if source != "" {
		c.onTransferSuccess(source)
	}
}
