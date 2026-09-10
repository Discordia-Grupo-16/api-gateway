package resilience

import "context"

// contextWithImmediateCancel returns a context that is already cancelled.
func contextWithImmediateCancel() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx, cancel
}
