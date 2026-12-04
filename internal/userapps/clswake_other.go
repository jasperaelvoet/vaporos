//go:build !linux

package userapps

import (
	"context"
	"time"
)

// tempWaker has no inotify here: the watcher only polls.
type tempWaker struct{}

func newTempWaker() *tempWaker { return nil }

func (w *tempWaker) watch(int) {}

func (w *tempWaker) wait(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

func (w *tempWaker) close() {}
