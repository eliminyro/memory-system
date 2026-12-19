// Package periodic runs a function on a live-configurable interval.
package periodic

import (
	"context"
	"time"
)

// Run calls fn once now, then after every interval() until ctx ends. interval is
// re-read after each run; when changed signals and interval() differs from the one
// in force, the timer restarts with the new value instead of finishing the old wait.
func Run(ctx context.Context, interval func() time.Duration, changed <-chan struct{}, fn func()) {
	fn()
	cur := interval()
	t := time.NewTimer(cur)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			fn()
			cur = interval()
			t.Reset(cur)
		case <-changed:
			next := interval()
			if next == cur {
				continue
			}
			cur = next
			if !t.Stop() {
				select {
				case <-t.C:
				default:
				}
			}
			t.Reset(cur)
		}
	}
}
