package workflows

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/ui"

	"github.com/austiecodes/solax/apps/desktop/internal/data/local"
	"github.com/austiecodes/solax/apps/desktop/internal/data/remote"
	"github.com/austiecodes/solax/apps/desktop/internal/data/remote/remotetest"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/widget"
	"github.com/austiecodes/solax/apps/desktop/internal/route"
	"github.com/austiecodes/solax/apps/desktop/locales"
	"github.com/austiecodes/solax/pkg/ir"
	"github.com/austiecodes/solax/pkg/protocol"
)

var testLocale atomic.Pointer[string]

func TestMain(m *testing.M) {
	tag := "en"
	testLocale.Store(&tag)
	i18n.SetLocaleFunc(func() string { return *testLocale.Load() })
	os.Exit(m.Run())
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func sampleRun(now time.Time, ref string) protocol.Workflow {
	return *remotetest.Snapshot(now).Items[ref].Run
}

type fixture struct {
	p       *Page
	rem     *remote.State
	rt      *ui.Router
	tt      *ui.Tester
	errs    []error
	reports []string
}

func open(t *testing.T, store *local.Store, snap remote.Snapshot, loc string) *fixture {
	t.Helper()
	rem := remote.New(func(fn func()) { fn() })
	confirm := &widget.Confirm{}
	f := &fixture{rem: rem}
	f.p = New(rem, store, confirm, errText, func(msg string) { f.reports = append(f.reports, msg) }, func(loc string) { f.rt.Push(loc) })
	rem.OnError = func(err error) { f.errs = append(f.errs, err) }
	rem.Seed(snap)
	f.rt = ui.NewRouter(loc)
	f.rt.Transition = ui.PageNone
	widget.SetChrome(widget.Chrome{Main: f.rt})
	t.Cleanup(func() { widget.SetChrome(widget.Chrome{}) })
	f.tt = ui.NewTester(func() {
		f.rt.View(func(r *ui.Route) {
			switch {
			case r.Match("/workflows"):
				f.p.List(r)
				return
			case r.Match("/workflows/{ref}"):
				f.p.View(r)
				return
			}
			ui.Text("page " + r.Path())
		})
		confirm.View()
	}, 1240, 820)
	return f
}

func openSample(t *testing.T, loc string) *fixture {
	t.Helper()
	return open(t, local.New("", nil), remotetest.Snapshot(time.Now()), loc)
}

func (f *fixture) click(t *testing.T, label string) {
	t.Helper()
	if err := f.tt.Click(label); err != nil {
		t.Fatal(err)
	}
	f.tt.Frame()
}

func (f *fixture) press(t *testing.T, role ui.AccessRole, name string) {
	t.Helper()
	a, ok := f.tt.AccessByRole(role, name)
	if !ok {
		t.Fatalf("no %v %q: %q", role, name, f.tt.Texts())
	}
	f.tt.ClickAt(ui.Point{X: a.Bounds.X + a.Bounds.W/2, Y: a.Bounds.Y + a.Bounds.H/2})
	f.tt.Frame()
}

func (f *fixture) want(t *testing.T, texts ...string) {
	t.Helper()
	for _, s := range texts {
		if !f.tt.HasText(s) {
			t.Errorf("no %q in %q", s, f.tt.Texts())
		}
	}
}

func (f *fixture) value(t *testing.T, field string) string {
	t.Helper()
	a, ok := f.tt.AccessNamed(field)
	if !ok {
		t.Fatalf("no field %q: %q", field, f.tt.Texts())
	}
	return a.Value
}

func (f *fixture) back() {
	f.rt.Back()
	f.tt.Frame()
}

func TestList(t *testing.T) {
	f := openSample(t, route.Workflows())
	f.want(t, locales.NavWorkflows(), locales.WorkflowRuns(), locales.WorkflowSaved(), "fix-until-pass", "update-and-review", locales.WorkflowAsks(), "Coder fixes, reviewer checks, until the review passes")
	f.click(t, "update-and-review")
	if f.rt.Location() != route.Workflow("wfl_2") {
		t.Fatalf("the row opened %q", f.rt.Location())
	}
	f.back()
	if f.rt.Location() != route.Workflows() {
		t.Fatalf("the row replaced the list: back opened %q", f.rt.Location())
	}
}

func TestPushes(t *testing.T) {
	f := open(t, local.New("", nil), remote.Snapshot{}, route.Workflows())
	f.rem.UpsertWorkflow(protocol.Workflow{ID: "wfl_1", Title: "Fix the auth bug", State: "running"})
	f.rem.UpsertWorkflow(protocol.Workflow{ID: "wfl_2", Title: "Update the docs", State: "running"})
	f.rem.UpsertWorkflow(protocol.Workflow{ID: "wfl_1", Title: "Fix the auth bug", State: "waiting"})
	runs := f.rem.Workflows().Runs
	if len(runs) != 2 || runs[0].ID != "wfl_2" || runs[1].State != "waiting" {
		t.Fatalf("runs = %+v", runs)
	}
	f.tt.Frame()
	f.want(t, "Fix the auth bug", "Update the docs", locales.WorkflowAsks())
}

func TestStatus(t *testing.T) {
	rem := remote.New(func(fn func()) { fn() })
	p := New(rem, local.New("", nil), &widget.Confirm{}, errText, func(string) {}, nil)
	rem.Seed(remote.Snapshot{Workflows: protocol.WorkflowList{Runs: []protocol.Workflow{
		{ID: "wfl_1", State: "running"}, {ID: "wfl_2", State: "running"}, {ID: "wfl_3", State: "done"},
	}}})
	tt := ui.NewTester(func() { ui.Row().Children(func() { p.Status() }) }, 200, 40)
	if !tt.HasText("2") {
		t.Fatalf("no live count: %q", tt.Texts())
	}
	rem.UpsertWorkflow(protocol.Workflow{ID: "wfl_4", State: "waiting"})
	tt.Frame()
	if tt.HasText("2") {
		t.Fatalf("a waiting run shows the live count: %q", tt.Texts())
	}
}

func TestRun(t *testing.T) {
	f := openSample(t, route.Workflow("wfl_1"))
	f.want(t,
		locales.WorkflowQuestion(), "The review still fails after 5 rounds. Keep the branch?", "keep", "drop",
		locales.WorkflowProgress(), locales.WorkflowGraph(), locales.WorkflowRail(), "Code", "Review", "Ship", locales.WorkflowWaitsForAnswer(), "fix", locales.WorkflowRoundsOf(2, 3), "R2", "R2 · fix round 2",
		locales.WorkflowLog(), "round 3: 1 issues", locales.WorkflowScript(), locales.WorkflowCancel(),
	)

	f = openSample(t, route.Workflow("wfl_2"))
	f.want(t, locales.WorkflowResult(), "wfl_0", "\"pass\": true")
	if f.tt.HasText(locales.WorkflowCancel()) || f.tt.HasText(locales.WorkflowQuestion()) {
		t.Error("a done run offers cancel or a question")
	}
}

func TestMissing(t *testing.T) {
	f := openSample(t, route.Workflow("wfl_9"))
	f.want(t, locales.WorkflowNotFound(), "wfl_9")
}

func TestCancel(t *testing.T) {
	f := openSample(t, route.Workflow("wfl_1"))
	f.click(t, locales.WorkflowCancel())
	f.want(t, locales.WorkflowCancelQuestion(), locales.WorkflowKeep())
	f.click(t, locales.WorkflowCancel())
	if f.tt.HasText(locales.WorkflowCancelQuestion()) || len(f.errs) != 1 || !errors.Is(f.errs[0], remote.ErrNoClient) {
		t.Fatalf("after the answer: errors %v: %q", f.errs, f.tt.Texts())
	}
}

func TestOpenQuestionAndResult(t *testing.T) {
	q, ok := openQuestion(sampleRun(time.Now(), "wfl_1"))
	if !ok || q.Prompt == "" || len(q.Options) != 2 {
		t.Fatalf("openQuestion = %+v %v", q, ok)
	}
	if _, ok := openQuestion(sampleRun(time.Now(), "wfl_2")); ok {
		t.Fatal("a done run has an open question")
	}
	for raw, want := range map[string]string{
		`"plain text"`: "plain text",
		`{"a":1}`:      "{\n  \"a\": 1\n}",
		`42`:           "42",
	} {
		if got := resultText(json.RawMessage(raw)); got != want {
			t.Errorf("resultText(%s) = %q, want %q", raw, got, want)
		}
	}
}

const argsField = `{"goal": "…"}`

func TestSavedWorkflow(t *testing.T) {
	loc := route.Workflow("fix-until-pass")
	f := openSample(t, loc)
	f.want(t, locales.WorkflowRunTitle(), "A change that must pass a review", locales.WorkflowPhase(2, "Review"), "Up to 5 rounds", locales.WorkflowArgs(), locales.WorkflowRun())
	f.click(t, argsField)
	f.tt.Type("{not json")
	f.click(t, locales.WorkflowRun())
	if len(f.reports) != 1 || f.reports[0] != locales.WorkflowArgsInvalid() || len(f.errs) != 0 || f.p.busy.Peek() || f.rt.Location() != loc {
		t.Fatalf("bad arguments: reports %q errors %v busy %v at %q", f.reports, f.errs, f.p.busy.Peek(), f.rt.Location())
	}

	f = openSample(t, loc)
	f.click(t, locales.WorkflowRun())
	if len(f.reports) != 0 || len(f.errs) != 1 || !errors.Is(f.errs[0], remote.ErrNoClient) || f.p.busy.Peek() || f.rt.Location() != loc {
		t.Fatalf("no arguments: reports %q errors %v busy %v at %q", f.reports, f.errs, f.p.busy.Peek(), f.rt.Location())
	}
}

func TestRunSummary(t *testing.T) {
	f := openSample(t, route.Workflow("wfl_2"))
	f.want(t, locales.FieldStatus(), capital(locales.StateDone()), locales.WorkflowDuration(), locales.WorkflowStepsLabel(), locales.WorkflowTaskCount(1), locales.WorkflowStartedBy(), locales.WorkflowByYou(), "wfl_2", locales.WorkflowResumes(), "wfl_0")
	f.click(t, "wfl_0")
	if f.rt.Location() != route.Workflow("wfl_0") {
		t.Fatalf("the resume link opened %q", f.rt.Location())
	}
	f.back()
	if f.rt.Location() != route.Workflow("wfl_2") {
		t.Fatalf("the resume link replaced the run: back opened %q", f.rt.Location())
	}

	f = openSample(t, route.Workflow("wfl_4"))
	f.want(t, locales.WorkflowStepFailedIn(2, "review again"), "go test: 3 failures", locales.WorkflowOpenTask(), locales.WorkflowResumeRun(), locales.WorkflowStoppedIn(2), locales.WorkflowFailedCount(1))
	f.click(t, locales.WorkflowOpenTask())
	if f.rt.Location() != route.Task("tsk_2") {
		t.Fatalf("the failed step opened %q", f.rt.Location())
	}
	f.back()
	if f.rt.Location() != route.Workflow("wfl_4") {
		t.Fatalf("the failed step replaced the run: back opened %q", f.rt.Location())
	}
}

func TestPlanFirst(t *testing.T) {
	f := openSample(t, route.Workflow("wfl_5"))
	f.want(t, locales.WorkflowProgress(), "Code", "Review", "Ship", locales.WorkflowPlanned(), "Open a pull request")
	progress, ok1 := f.tt.AccessNamed(locales.WorkflowProgress())
	status, ok2 := f.tt.AccessNamed(locales.FieldStatus())
	if !ok1 || !ok2 || progress.Bounds.Y >= status.Bounds.Y {
		t.Fatalf("progress at %+v (%v), summary at %+v (%v): want the graph first", progress.Bounds, ok1, status.Bounds, ok2)
	}
}

func TestActivity(t *testing.T) {
	now := time.Now()
	snap := remotetest.Snapshot(now)
	snap.Tasks[0].SessionID = "ses_1"
	snap.Sessions["ses_1"] = remote.Session{Events: []ir.Event{{Seq: 1, Type: ir.ItemStarted, At: now,
		Item: &ir.Item{ID: "t1", Kind: ir.ItemToolCall, Status: ir.StatusInProgress, Tool: remotetest.Bash("go test ./internal/auth/...")}}}}
	f := open(t, local.New("", nil), snap, route.Workflow("wfl_3"))
	if got := f.p.activity("tsk_1"); !strings.Contains(got, "go test ./internal/auth/...") {
		t.Fatalf("activity = %q", got)
	}
	if got := f.p.activity("tsk_3"); got != "" {
		t.Fatalf("a done task has activity %q", got)
	}
	f.want(t, "fix", locales.WorkflowRoundOf(1, 3), locales.WorkflowPlanned())
}

func TestViewPref(t *testing.T) {
	store := local.New("", nil)
	f := open(t, store, remotetest.Snapshot(time.Now()), route.Workflow("wfl_3"))
	f.click(t, locales.WorkflowRail())
	if a, ok := f.tt.AccessByRole(ui.RoleTab, locales.WorkflowRail()); !ok || !a.Selected {
		t.Fatalf("Rail tab = %+v %v", a, ok)
	}
	f.want(t, locales.WorkflowStepCount(2))
	if f.tt.HasText("You are doing a README pass") {
		t.Fatalf("the rail shows a step of a folded phase: %q", f.tt.Texts())
	}
	f.press(t, ui.RoleButton, "Code")
	f.want(t, "You are doing a README pass")

	f = open(t, store, remotetest.Snapshot(time.Now()), route.Workflow("wfl_3"))
	if a, ok := f.tt.AccessByRole(ui.RoleTab, locales.WorkflowRail()); !ok || !a.Selected {
		t.Fatalf("a new page did not read the view: Rail tab = %+v %v", a, ok)
	}
	if f.tt.HasText("You are doing a README pass") {
		t.Fatalf("a new page kept the open phase: %q", f.tt.Texts())
	}
}

func TestRounds(t *testing.T) {
	f := openSample(t, route.Workflow("wfl_1"))
	f.want(t, "R2 · fix round 2")
	f.click(t, locales.WorkflowRoundN(1))
	f.want(t, "R1 · auth")
	if f.tt.HasText("R2 · fix round 2") {
		t.Fatalf("round 2 still shows: %q", f.tt.Texts())
	}
	f.p.Reset()
	f.tt.Frame()
	f.want(t, "R2 · fix round 2")
}

func TestReset(t *testing.T) {
	f := openSample(t, route.Workflow("fix-until-pass"))
	f.click(t, argsField)
	f.tt.Type(`{"goal": "x"}`)
	f.tt.Frame()
	if f.value(t, argsField) == "" {
		t.Fatal("the arguments field took no text")
	}
	f.p.Reset()
	f.tt.Frame()
	if got := f.value(t, argsField); got != "" {
		t.Fatalf("arguments = %q after Reset", got)
	}
}

func TestWorkflowClickSurvivesUpdates(t *testing.T) {
	for _, update := range []int{0, 1, 2, 3} {
		name := "still"
		if update == 1 {
			name = "chat-push"
		}
		if update == 2 {
			name = "other-workflow-push"
		}
		if update == 3 {
			name = "clicked-workflow-push"
		}
		t.Run(name, func(t *testing.T) {
			f := openSample(t, route.Workflows())
			f.tt.Advance(time.Second)
			a, ok := f.tt.AccessNamed("update-and-review")
			if !ok {
				t.Fatal("workflow button missing")
			}
			pt := ui.Point{X: a.Bounds.X + a.Bounds.W/2, Y: a.Bounds.Y + a.Bounds.H/2}
			if err := f.tt.Hover("update-and-review"); err != nil {
				t.Fatal(err)
			}
			f.tt.PressButton(pt, 0, 1)
			if update == 1 {
				f.rem.UpsertChat(protocol.Chat{ID: "cht_other", Title: "other conversation"})
			}
			if update == 2 {
				f.rem.UpsertWorkflow(protocol.Workflow{ID: "wfl_1", Title: "other workflow", UpdatedAt: time.Now().Add(time.Hour)})
			}
			if update == 3 {
				row, ok := f.rem.Run("wfl_2")
				if !ok {
					t.Fatal("missing run")
				}
				row.Title = "Updated workflow title"
				row.State = protocol.WorkflowDone
				row.UpdatedAt = row.UpdatedAt.Add(time.Second)
				f.rem.UpsertWorkflow(row)
			}
			f.tt.Frame()
			if update == 3 && !f.tt.HasText("Updated workflow title") {
				t.Fatal("row title did not update")
			}
			f.tt.ReleaseButton(pt, 0)
			f.tt.Frame()
			if f.rt.Location() != route.Workflow("wfl_2") {
				t.Fatalf("click did not open workflow (route %s)", f.rt.Location())
			}
		})
	}
}
