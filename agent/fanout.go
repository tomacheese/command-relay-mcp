package agent

import "context"

// The update and probe sources each signal one channel, so connections reading
// it directly would steal each other's signals. These give every connection a
// channel of its own.

type fannedUpdates struct {
	UpdateSource
	changes chan struct{}
}

func (f fannedUpdates) Changes() <-chan struct{} { return f.changes }

type fannedProbes struct {
	ProbeSource
	changes chan struct{}
}

func (f fannedProbes) Changes() <-chan struct{} { return f.changes }

// FanOutUpdates returns n views of src, each with its own Changes channel, fed
// until ctx is done. Nothing else may read src.Changes.
func FanOutUpdates(ctx context.Context, src UpdateSource, n int) []UpdateSource {
	out := make([]UpdateSource, n)
	for i, ch := range fanOut(ctx, src.Changes(), n) {
		out[i] = fannedUpdates{src, ch}
	}
	return out
}

// FanOutProbes is FanOutUpdates for a ProbeSource.
func FanOutProbes(ctx context.Context, src ProbeSource, n int) []ProbeSource {
	out := make([]ProbeSource, n)
	for i, ch := range fanOut(ctx, src.Changes(), n) {
		out[i] = fannedProbes{src, ch}
	}
	return out
}

// fanOut forwards signals on in to n channels of buffer one, coalescing those a
// subscriber has not read yet. It never blocks on a subscriber: a disconnected connection does not drain its channel.
func fanOut(ctx context.Context, in <-chan struct{}, n int) []chan struct{} {
	out := make([]chan struct{}, n)
	for i := range out {
		out[i] = make(chan struct{}, 1)
	}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-in:
				for _, ch := range out {
					select {
					case ch <- struct{}{}:
					default:
					}
				}
			}
		}
	}()
	return out
}
