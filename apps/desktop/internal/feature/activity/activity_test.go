package activity

import (
	"fmt"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/austiecodes/solax/apps/desktop/internal/data/inbox"
	"github.com/austiecodes/solax/apps/desktop/internal/data/local"
	"github.com/austiecodes/solax/apps/desktop/internal/data/remote"
	"github.com/austiecodes/solax/apps/desktop/internal/data/remote/remotetest"
	"github.com/austiecodes/solax/apps/desktop/internal/data/work"
	"github.com/austiecodes/solax/apps/desktop/internal/route"
	"github.com/austiecodes/solax/apps/desktop/locales"
	"github.com/austiecodes/solax/pkg/protocol"
)

var testLocale atomic.Pointer[string]

func TestMain(m *testing.M) {
	tag := "en"
	testLocale.Store(&tag)
	i18n.SetLocaleFunc(func() string { return *testLocale.Load() })
	os.Exit(m.Run())
}

func midday() time.Time {
	y, m, d := time.Now().Date()
	return time.Date(y, m, d, 12, 0, 0, 0, time.Local)
}

type fixture struct {
	s      *Sidebar
	rem    *remote.State
	inb    *inbox.State
	store  *local.Store
	tt     *ui.Tester
	detail *ui.Signal[string]
	opened []string
}

func open(t *testing.T, snap remote.Snapshot) *fixture {
	t.Helper()
	store := local.New("", nil)
	store.SetProfile("home", "http://home")
	f := &fixture{
		rem:    remote.New(func(fn func()) { fn() }),
		inb:    inbox.New(store),
		store:  store,
		detail: ui.NewSignal(""),
	}
	f.rem.Seed(snap)
	f.s = New(f.rem, f.inb, store, func(loc string) {
		f.opened = append(f.opened, loc)
		f.detail.Set(loc)
	})
	f.s.now = midday
	f.tt = ui.NewTester(func() {
		ui.ScrollView().Style(s.Width(300), s.Height(s.Fill)).Children(func() { f.s.View(f.detail.Get) })
	}, 300, 2000)
	return f
}

func (f *fixture) click(t *testing.T, label string) {
	t.Helper()
	if err := f.tt.Click(label); err != nil {
		t.Fatal(err)
	}
	f.tt.Frame()
}

func (f *fixture) has(t *testing.T, want ...string) {
	t.Helper()
	for _, w := range want {
		if !f.tt.HasText(w) {
			t.Errorf("no %q in %q", w, f.tt.Texts())
		}
	}
}

func (f *fixture) lacks(t *testing.T, words ...string) {
	t.Helper()
	for _, w := range words {
		if f.tt.HasText(w) {
			t.Errorf("%q shows in %q", w, f.tt.Texts())
		}
	}
}

func TestLists(t *testing.T) {
	snap := remotetest.Snapshot(midday())
	f := open(t, snap)
	f.inb.MarkUnread("tsk_2")
	f.tt.Frame()
	f.has(t, locales.SideNeedsYou(), "fix-until-pass", locales.TagAsks(), "Review the auth change", locales.TagFailed(),
		locales.SideWorking(), "Add a README to the repo", "2:00",
		locales.SideToday(), "You are doing a README pass", "update-and-review")

	f.click(t, "Review the auth change")
	f.click(t, "fix-until-pass")
	if want := []string{route.Task("tsk_2"), route.Workflow("wfl_1")}; !slices.Equal(f.opened, want) {
		t.Fatalf("opened %q, want %q", f.opened, want)
	}
	f.click(t, "fix-until-pass")
	if len(f.opened) != 2 {
		t.Fatalf("a click on the open row opened it again: %q", f.opened)
	}

	f.inb.MarkRead("tsk_2")
	f.tt.Frame()
	f.lacks(t, locales.TagFailed())
	f.has(t, "Review the auth change")
}

func TestRunTasks(t *testing.T) {
	now := midday()
	snap := remote.Snapshot{
		Tasks: []protocol.Task{
			{ID: "k1", Agent: "coder", Title: "Update the CLI help", State: "running", WorkflowID: "w1", CreatedAt: now.Add(-3 * time.Minute)},
			{ID: "k2", Agent: "reviewer", Title: "Review the help text", State: "queued", WorkflowID: "w1", CreatedAt: now.Add(-time.Minute)},
			{ID: "k3", Agent: "coder", Title: "Old step", State: "done", WorkflowID: "w2", CreatedAt: now.Add(-time.Hour)},
		},
		Workflows: protocol.WorkflowList{Runs: []protocol.Workflow{
			{ID: "w1", Title: "update-and-review", State: "running", CreatedAt: now.Add(-4 * time.Minute)},
			{ID: "w2", Title: "release-check", State: "done", CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-50 * time.Minute)},
		}},
	}
	f := open(t, snap)
	f.has(t, locales.SideWorking(), "update-and-review", "Update the CLI help", "Review the help text", "reviewer", "release-check")
	f.lacks(t, "Old step")
	upd, _ := f.tt.Find("update-and-review")
	step, _ := f.tt.Find("Update the CLI help")
	if step.Y <= upd.Y || step.Y > upd.Y+upd.H+2 {
		t.Fatalf("the step is not under its run: %v, %v", upd, step)
	}
	f.click(t, "Review the help text")
	if f.opened[0] != route.Task("k2") {
		t.Fatalf("the step opened %q", f.opened)
	}
}

func TestWorkspaces(t *testing.T) {
	now := midday()
	snap := remotetest.Snapshot(now)
	snap.Tasks = append(snap.Tasks, protocol.Task{ID: "tsk_4", Agent: "coder", Title: "Fix the build", ProjectID: "prj_1", State: "done", CreatedAt: now.Add(-time.Minute)})
	f := open(t, snap)
	f.inb.MarkUnread("tsk_2")
	f.tt.Frame()
	f.has(t, locales.SideWorkspaces(), locales.SideAll(), "solax", "app", locales.SideTasks(4), locales.SideTasks(2))

	f.click(t, "solax")
	f.has(t, "Add a README to the repo", "Fix the build", locales.SideNeedsYou(), "Review the auth change", "fix-until-pass")
	f.lacks(t, "You are doing a README pass", "update-and-review")
	if f.s.space.Peek() != "prj_1" {
		t.Fatalf("space = %q", f.s.space.Peek())
	}

	f.store.SetProfile("work", "http://work")
	f.s.Reset()
	f.tt.Frame()
	f.has(t, "Review the auth change")
	f.store.SetProfile("home", "http://home")
	f.s.Reset()
	f.tt.Frame()
	if f.s.space.Peek() != "prj_1" {
		t.Fatalf("home lost its workspace: %q", f.s.space.Peek())
	}

	f.click(t, "app")
	f.has(t, "Review the auth change")
	f.lacks(t, "Add a README to the repo", "Fix the build")
	f.rem.Seed(remote.Snapshot{Tasks: snap.Tasks, Workflows: snap.Workflows, Projects: snap.Projects[:1]})
	f.tt.Frame()
	f.has(t, "Review the auth change", "Add a README to the repo")

	f.click(t, locales.SideAll())
	f.click(t, "solax")
	f.rem.Seed(remote.Snapshot{Projects: snap.Projects, Tasks: snap.Tasks[1:2]})
	f.tt.Frame()
	f.has(t, locales.SideEmptyIn("solax"), "Review the auth change")
}

func TestTileFlags(t *testing.T) {
	f := open(t, remotetest.Snapshot(midday()))
	f.inb.MarkUnread("tsk_2")
	tiles := f.s.tiles(work.Split(f.rem.Tasks(), f.rem.Workflows().Runs, f.inb.Unread))
	byID := map[string]tile{}
	for _, tl := range tiles {
		byID[tl.id] = tl
	}
	if tiles[0].id != "" || tiles[0].tasks != 3 || tiles[0].working != 1 {
		t.Fatalf("all tile = %+v", tiles[0])
	}
	if tl := byID["prj_2"]; tl.tasks != 1 || tl.flag == 0 {
		t.Fatalf("app tile = %+v", tl)
	}
	if tl := byID["prj_1"]; tl.working != 1 || tl.flag != 0 {
		t.Fatalf("solax tile = %+v", tl)
	}
	if tiles[1].id != "prj_1" {
		t.Fatalf("the newest project is not first: %+v", tiles)
	}
}

func TestShowMore(t *testing.T) {
	now := midday()
	var tasks []protocol.Task
	for i := range endedShown + 2 {
		tasks = append(tasks, protocol.Task{ID: fmt.Sprintf("t%02d", i), Agent: "coder", Title: fmt.Sprintf("Task %02d", i), State: "done",
			CreatedAt: now.Add(-time.Duration(i+1) * time.Second)})
	}
	f := open(t, remote.Snapshot{Tasks: tasks})
	f.has(t, "Task 00", "Task 09", locales.ShowMore(2))
	f.lacks(t, "Task 10", "Task 11")
	f.click(t, locales.ShowMore(2))
	f.has(t, "Task 10", "Task 11", locales.ShowLess())
	f.click(t, locales.ShowLess())
	f.lacks(t, "Task 11")
	f.s.Reset()
	f.tt.Frame()
	f.has(t, locales.ShowMore(2))
}

func TestDays(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.Local)
	at := func(t time.Time, id string) work.Item {
		return work.Item{Task: &protocol.Task{ID: id, CreatedAt: t}}
	}
	items := []work.Item{
		at(now.Add(-time.Hour), "today"),
		at(time.Date(2026, 12, 8, 0, 0, 0, 0, time.Local), "midnight"),
		at(time.Date(2026, 12, 7, 23, 59, 0, 0, time.Local), "yesterday"),
		at(time.Date(2026, 12, 6, 23, 59, 0, 0, time.Local), "earlier"),
	}
	today, yesterday, earlier := days(items, now)
	if len(today) != 2 || len(yesterday) != 1 || yesterday[0].ID() != "yesterday" || len(earlier) != 1 {
		t.Fatalf("today %d, yesterday %d, earlier %d", len(today), len(yesterday), len(earlier))
	}
}

func TestInitial(t *testing.T) {
	for in, want := range map[string]string{"solax": "S", " app": "A", "中文": "中", "": "?"} {
		if got := initial(in); got != want {
			t.Errorf("initial(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSidebarShowsQueuedChat(t *testing.T) {
	f := open(t, remote.Snapshot{Chats: []protocol.Chat{{
		ID: "cht_queued", Title: "Sample conversation", Queued: true, UpdatedAt: midday(),
	}}})
	f.has(t, "Sample conversation", locales.ChatQueued())
	f.rem.UpsertChat(protocol.Chat{
		ID: "cht_queued", Title: "Sample conversation", Busy: true, Queued: true, UpdatedAt: midday(),
	})
	f.tt.Frame()
	f.lacks(t, locales.ChatQueued())
}
