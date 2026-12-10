package widget

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

type trackSource struct{ notify func() }

func (s *trackSource) Subscribe(fn func()) func() {
	s.notify = fn
	return func() { s.notify = nil }
}

func TestTrackCoalescesNotificationsWhileHidden(t *testing.T) {
	src := &trackSource{}
	var rev *ui.Signal[uint64]
	tt := ui.NewTester(func() { rev = Track(src) }, 200, 100)
	src.notify()
	tt.Frame()
	if got := rev.Peek(); got != 1 {
		t.Fatalf("visible revision = %d", got)
	}
	tt.SetWindowHidden(true)
	src.notify()
	src.notify()
	tt.Frame()
	if got := rev.Peek(); got != 1 {
		t.Fatalf("hidden revision = %d", got)
	}
	tt.SetWindowHidden(false)
	tt.Frame()
	if got := rev.Peek(); got != 2 {
		t.Fatalf("restored revision = %d", got)
	}
	checkClean(t, tt)
}

func TestHeaderKeepsTitleAndSubtitleDraggable(t *testing.T) {
	tt := ui.NewTester(func() { Header(PageSpec{Title: "Task title", Sub: "Task subtitle"}) }, 800, 200)
	tt.SetTitleBar(ui.TitleBar{Height: 28, Left: 78})
	tt.Frame()
	for _, label := range []string{"Task title", "Task subtitle"} {
		area, ok := tt.Find(label)
		if !ok {
			t.Fatalf("missing %q", label)
		}
		at := area.Center()
		if !tt.DragRegionAt(at) {
			t.Fatalf("%q intercepts the window drag", label)
		}
	}
}
