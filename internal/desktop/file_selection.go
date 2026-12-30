package desktop

import (
	"context"
	"errors"
	"sync"
)

var ErrFileSelectionBusy = errors.New("another file selection is open")

// FileSelectionGate covers native pickers and backup close notices, never file I/O.
// No callback or wait runs under mu. Requests are rejected, not queued.
type FileSelectionGate struct {
	mu   sync.Mutex
	busy bool
}

func (g *FileSelectionGate) Choose(ctx context.Context, choose func(context.Context) (string, error)) (string, error) {
	g.mu.Lock()
	if g.busy {
		g.mu.Unlock()
		return "", ErrFileSelectionBusy
	}
	g.busy = true
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		g.busy = false
		g.mu.Unlock()
	}()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return choose(ctx)
}
