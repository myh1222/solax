package widget

import (
	"sync/atomic"

	"github.com/egoist/mygo/ui"
)

// Observable is implemented by pure-Go state stores (such as remote.State and
// inbox.State) so retained UI components can subscribe without coupling data
// packages to mygo/ui.
type Observable interface {
	Subscribe(fn func()) func()
}

// Track subscribes to src for the lifetime of the current component and returns
// a signal that increments on each notification, deferring updates while the
// window is hidden so off-screen rebuilds do not accumulate unswept UI styles.
func Track(src Observable) *ui.Signal[uint64] {
	sig := ui.NewSignal[uint64](0)
	if src == nil {
		return sig
	}
	c := ui.Current()
	hidden := c.WindowHidden()
	var dirty atomic.Bool
	ui.Watch(hidden.Get, func(isHidden, _ bool) {
		if !isHidden && dirty.Swap(false) {
			sig.Update(func(v uint64) uint64 { return v + 1 })
		}
	})
	unsub := src.Subscribe(func() {
		if ui.Untrack(hidden.Get) {
			dirty.Store(true)
			return
		}
		sig.Update(func(v uint64) uint64 { return v + 1 })
	})
	ui.OnCleanup(unsub)
	return sig
}
