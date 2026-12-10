package chat

import (
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/ui"

	"github.com/austiecodes/solax/apps/desktop/internal/data/remote"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/widget"
	"github.com/austiecodes/solax/apps/desktop/internal/route"
	"github.com/austiecodes/solax/apps/desktop/locales"
	"github.com/austiecodes/solax/pkg/protocol"
)

var testLocale atomic.Pointer[string]

func TestMain(m *testing.M) {
	setTestLocale("en")
	i18n.SetLocaleFunc(func() string { return *testLocale.Load() })
	os.Exit(m.Run())
}

func setTestLocale(tag string) { testLocale.Store(&tag) }

func sample() remote.Snapshot {
	now := time.Now()
	sys := func(id string, seq int64, text string) protocol.Message {
		return protocol.Message{ID: id, Seq: seq, Author: protocol.Author{Kind: "system"}, Text: text, CreatedAt: now}
	}
	return remote.Snapshot{
		Agents: []protocol.Agent{{ID: "a2", Name: "solax", Role: "super", Runtime: "pi", Online: true, Machine: "mbp"}},
		Tasks:  []protocol.Task{{ID: "tsk_3", Agent: "coder", State: "done", Title: "You are doing a README pass", CreatedAt: now}},
		Workflows: protocol.WorkflowList{Runs: []protocol.Workflow{
			{ID: "wfl_1", Name: "fix-until-pass", Title: "fix-until-pass", State: "waiting", CreatedAt: now},
		}},
		Messages: []protocol.Message{
			{ID: "m1", Seq: 1, Author: protocol.Author{Kind: "human"}, Text: "hello", CreatedAt: now},
			sys("e1", 2, "[task tsk_3] agent coder: done"),
			sys("e2", 3, "[workflow wfl_1] fix-until-pass: asks: Ship it?"),
		},
	}
}

func open(t *testing.T, snap remote.Snapshot) (*Page, *remote.State, *[]string, *ui.Tester) {
	t.Helper()
	rem := remote.New(func(fn func()) { fn() })
	rem.Seed(snap)
	opened := &[]string{}
	p := New(rem, func(loc string) { *opened = append(*opened, loc) })
	rt := ui.NewRouter(route.Chat())
	rt.Transition = ui.PageNone
	tt := ui.NewTester(func() {
		rt.View(func(r *ui.Route) {
			if r.Match(route.Chat()) {
				p.View(r)
				return
			}
			ui.Text("page " + r.Path())
		})
	}, 1000, 900)
	tt.Advance(time.Second)
	return p, rem, opened, tt
}

func TestEventCardsOpen(t *testing.T) {
	_, _, opened, tt := open(t, sample())
	if !tt.HasText(locales.WorkflowAnswer()) || !tt.HasText("You are doing a README pass") || !tt.HasText("Ship it?") {
		t.Fatalf("the cards lack their lines: %q", tt.Texts())
	}
	if err := tt.Click(locales.WorkflowAnswer()); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("You are doing a README pass"); err != nil {
		t.Fatal(err)
	}
	if want := []string{route.Workflow("wfl_1"), route.Task("tsk_3")}; !slices.Equal(*opened, want) {
		t.Fatalf("the cards opened %q, want %q", *opened, want)
	}
	if !tt.HasText("hello") {
		t.Fatalf("a card click left the chat: %q", tt.Texts())
	}
}

func TestDraft(t *testing.T) {
	snap := sample()
	snap.Messages = nil
	p, rem, _, tt := open(t, snap)
	var errs []error
	rem.OnError = func(err error) { errs = append(errs, err) }
	idea := locales.ChatSuggestionReadme()
	if err := tt.Click(idea); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a, ok := tt.AccessNamed(locales.ChatPlaceholder()); !ok || a.Value != idea {
		t.Fatalf("the suggestion did not fill the draft: %+v", a)
	}
	if err := tt.Click(locales.Send()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if p.state("").sending.Peek() || rem.Super().Waiting || len(errs) != 1 || !errors.Is(errs[0], remote.ErrNoClient) || p.state("").draft.Peek() != idea {
		t.Fatalf("a failed send: sending %v waiting %v errors %v draft %q", p.state("").sending.Peek(), rem.Super().Waiting, errs, p.state("").draft.Peek())
	}
	p.Reset()
	tt.Frame()
	if a, _ := tt.AccessNamed(locales.ChatPlaceholder()); a.Value != "" {
		t.Fatalf("Reset kept the draft %q", a.Value)
	}
}

func TestStop(t *testing.T) {
	p, rem, _, tt := open(t, sample())
	var errs []error
	rem.OnError = func(err error) { errs = append(errs, err) }
	rem.SetSuperWaiting(true)
	tt.Frame()
	for range 2 {
		if err := tt.Click(locales.Stop()); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
	}
	if p.state("").stopping || len(errs) != 2 {
		t.Fatalf("stopping %v after failed stops: errors %v", p.state("").stopping, errs)
	}
}

func TestStatus(t *testing.T) {
	rem := remote.New(func(fn func()) { fn() })
	rem.Seed(sample())
	p := New(rem, nil)
	tt := ui.NewTester(func() {
		ui.Row().Children(func() { p.Status() })
	}, 200, 100)
	if len(tt.Texts()) != 0 {
		t.Fatalf("an idle Solax shows %q", tt.Texts())
	}
}

func TestSuggestionsFollowLocale(t *testing.T) {
	setTestLocale("zh-Hans")
	t.Cleanup(func() { setTestLocale("en") })
	if got := suggestions[0].text(); got != "让 coder 给仓库加一个 README" {
		t.Fatalf("suggestion = %q", got)
	}
}

func TestChatStagingTrayHidesPendingFromTranscript(t *testing.T) {
	snap := sample()
	snap.Agents[0].SessionID = "ses_sup"
	snap.Messages = append(snap.Messages, protocol.Message{
		ID: "m_staged", Seq: 4, Author: protocol.Author{Kind: "human"}, Text: "focus BiuBot", CreatedAt: time.Now(),
	})
	snap.Sessions = map[string]remote.Session{
		"ses_sup": {
			Inputs: []protocol.PendingInput{
				{ID: "in_s1", SessionID: "ses_sup", State: protocol.InputSteering, MessageID: "m_staged", Text: "focus BiuBot"},
			},
		},
	}
	_, _, _, tt := open(t, snap)
	if !tt.HasText(locales.StagedSteering()) || !tt.HasText("focus BiuBot") {
		t.Fatalf("chat staging tray missing staged steer: %q", tt.Texts())
	}
	count := 0
	for _, s := range tt.Texts() {
		if s == "focus BiuBot" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("staged message rendered %d times, want 1 (tray only): %q", count, tt.Texts())
	}
	info, ok := tt.AccessNamed(locales.StagedSteering())
	if !ok || info.Bounds.H <= 0 || info.Bounds.W <= 0 {
		t.Fatalf("staging tray chip not visibly laid out: ok=%v bounds=%+v", ok, info.Bounds)
	}
}

func TestChatStagingTrayAppearsDynamicallyWithVisibleBounds(t *testing.T) {
	snap := sample()
	snap.Agents[0].SessionID = "ses_sup"
	snap.Sessions = map[string]remote.Session{"ses_sup": {}}
	_, rem, _, tt := open(t, snap)
	if tt.HasText(locales.StagedSteering()) {
		t.Fatalf("tray shown while empty: %q", tt.Texts())
	}

	// Simulate live session.inputs + super.message push while Super is busy.
	rem.AddMessage(protocol.Message{
		ID: "m_live_steer", Seq: 4, Author: protocol.Author{Kind: "human"}, Text: "steer live now", CreatedAt: time.Now(),
	})
	rem.Seed(func() remote.Snapshot {
		s := snap
		s.Messages = append(slices.Clone(snap.Messages), protocol.Message{
			ID: "m_live_steer", Seq: 4, Author: protocol.Author{Kind: "human"}, Text: "steer live now", CreatedAt: time.Now(),
		})
		s.Sessions = map[string]remote.Session{
			"ses_sup": {
				Inputs: []protocol.PendingInput{
					{ID: "in_live", SessionID: "ses_sup", State: protocol.InputSteering, MessageID: "m_live_steer", Text: "steer live now"},
				},
			},
		}
		return s
	}())
	tt.Frame()
	if !tt.HasText(locales.StagedSteering()) || !tt.HasText("steer live now") {
		t.Fatalf("dynamic staging tray missing text: %q", tt.Texts())
	}
	info, ok := tt.AccessNamed(locales.StagedSteering())
	if !ok || info.Bounds.H <= 0 || info.Bounds.W <= 0 {
		t.Fatalf("dynamic staging tray chip has zero bounds: ok=%v bounds=%+v", ok, info.Bounds)
	}
	row, ok := tt.AccessNamed("steer live now")
	if !ok || row.Bounds.H <= 0 || row.Bounds.W <= 0 {
		t.Fatalf("dynamic staging tray row has zero bounds: ok=%v bounds=%+v", ok, row.Bounds)
	}
}

func TestChatRoutePinsTargetAndKeepsDrafts(t *testing.T) {
	snap := sample()
	now := time.Now()
	a := protocol.Chat{ID: "cht_a", Title: "Chat A", UpdatedAt: now}
	b := protocol.Chat{ID: "cht_b", Title: "Chat B", UpdatedAt: now.Add(-time.Minute)}
	snap.Chats = []protocol.Chat{a, b}
	rem := remote.New(func(fn func()) { fn() })
	rem.Seed(snap)
	p := New(rem, nil)
	rt := ui.NewRouter(route.Chat())
	rt.Transition = ui.PageNone
	widget.SetChrome(widget.Chrome{Main: rt})
	t.Cleanup(func() { widget.SetChrome(widget.Chrome{}) })
	tt := ui.NewTester(func() {
		rt.View(func(r *ui.Route) {
			if r.Match(route.Chat()) || r.Match("/chat/{id}") {
				p.View(r)
			}
		})
	}, 1000, 900)
	tt.Advance(time.Second)
	if rt.Location() != route.ChatID(a.ID) || !tt.HasText(a.Title) {
		t.Fatalf("home selected %s, text %q", rt.Location(), tt.Texts())
	}
	p.state(a.ID).draft.Set("draft for A")
	b.UpdatedAt = now.Add(time.Minute)
	rem.UpsertChat(b)
	tt.Frame()
	if rt.Location() != route.ChatID(a.ID) || !tt.HasText(a.Title) {
		t.Fatal("B update switched the route")
	}
	rt.Push(route.ChatID(b.ID))
	tt.Advance(time.Second)
	if item, _ := tt.AccessNamed(locales.ChatPlaceholder()); item.Value != "" {
		t.Fatalf("B got A's draft: %q", item.Value)
	}
	p.state(b.ID).draft.Set("draft for B")
	rt.Back()
	tt.Advance(time.Second)
	if item, _ := tt.AccessNamed(locales.ChatPlaceholder()); item.Value != "draft for A" {
		t.Fatalf("A lost its draft: %q", item.Value)
	}
	rt.Push(route.ChatID("missing"))
	tt.Advance(time.Second)
	if !tt.HasText(locales.ChatNotFound()) || tt.HasText(a.Title) || tt.HasText(b.Title) {
		t.Fatalf("missing chat fell back to another target: %q", tt.Texts())
	}
	if _, ok := p.resolveChat("missing"); ok {
		t.Fatal("missing chat accepts a send")
	}
}

func TestChatShowsQueuedAndOpensRename(t *testing.T) {
	snap := sample()
	snap.Chats = []protocol.Chat{{ID: "cht_a", Title: "Old title", Queued: true}}
	rem := remote.New(func(fn func()) { fn() })
	rem.Seed(snap)
	p := New(rem, nil)
	rt := ui.NewRouter(route.ChatID("cht_a"))
	tt := ui.NewTester(func() {
		rt.View(func(r *ui.Route) {
			if r.Match("/chat/{id}") {
				p.View(r)
			}
		})
	}, 1000, 900)
	tt.Advance(time.Second)
	if !tt.HasText(locales.ChatQueued()) || tt.HasText(locales.ChatWorking()) {
		t.Fatalf("queued state: %q", tt.Texts())
	}
	if err := tt.Click(locales.ChatRename()); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if item, _ := tt.AccessNamed(locales.ChatTitle()); item.Value != "Old title" {
		t.Fatalf("rename field value = %q, text = %q", item.Value, tt.Texts())
	}
	if err := tt.Click(locales.Cancel()); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if _, ok := tt.AccessNamed(locales.ChatTitle()); ok {
		t.Fatal("rename dialog did not close")
	}
}

func TestChatSendAndRenameUseShownID(t *testing.T) {
	now := time.Now()
	a := protocol.Chat{ID: "cht_a", Title: "First topic", UpdatedAt: now}
	b := protocol.Chat{ID: "cht_b", Title: "Second topic", UpdatedAt: now.Add(-time.Minute)}
	sent := make(chan protocol.TextRequest, 1)
	release := make(chan struct{}, 1)
	renamed := make(chan protocol.RenameChatRequest, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/stream", func(w http.ResponseWriter, r *http.Request) {
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + base64.StdEncoding.EncodeToString(sum[:]) + "\r\n\r\n")
		if rw.Flush() == nil {
			_, _ = io.Copy(io.Discard, rw)
		}
	})
	write := func(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }
	mux.HandleFunc("GET /v1/super/chats", func(w http.ResponseWriter, _ *http.Request) { write(w, []protocol.Chat{a, b}) })
	mux.HandleFunc("GET /v1/agents", func(w http.ResponseWriter, _ *http.Request) { write(w, sample().Agents) })
	mux.HandleFunc("GET /v1/workflows", func(w http.ResponseWriter, _ *http.Request) { write(w, protocol.WorkflowList{}) })
	mux.HandleFunc("GET /", func(w http.ResponseWriter, _ *http.Request) { write(w, []any{}) })
	mux.HandleFunc("POST /v1/super/messages", func(w http.ResponseWriter, r *http.Request) {
		var req protocol.TextRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(400)
			return
		}
		sent <- req
		select {
		case <-release:
			write(w, protocol.Message{ID: "msg_a", ChatID: req.ChatID, Text: req.Text, Author: protocol.Author{Kind: "human"}})
		case <-r.Context().Done():
		}
	})
	mux.HandleFunc("PATCH /v1/super/chats/"+b.ID, func(w http.ResponseWriter, r *http.Request) {
		var req protocol.RenameChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(400)
			return
		}
		renamed <- req
		ch := b
		ch.Title = req.Title
		write(w, ch)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	posts := make(chan func(), 32)
	rem := remote.New(func(fn func()) { posts <- fn })
	rem.Connect(srv.URL, "")
	defer rem.Disconnect()
	p := New(rem, nil)
	rt := ui.NewRouter(route.Chat())
	rt.Transition = ui.PageNone
	widget.SetChrome(widget.Chrome{Main: rt})
	t.Cleanup(func() { widget.SetChrome(widget.Chrome{}) })
	tt := ui.NewTester(func() {
		rt.View(func(r *ui.Route) {
			if r.Match(route.Chat()) || r.Match("/chat/{id}") {
				p.View(r)
			}
		})
	}, 1000, 900)
	pump := func(ready func() bool) {
		t.Helper()
		end := time.After(3 * time.Second)
		for !ready() {
			select {
			case f := <-posts:
				f()
				tt.Advance(time.Millisecond)
			case <-end:
				t.Fatalf("timed out on %s, screen %q", rt.Location(), tt.Texts())
			}
		}
	}
	pump(func() bool { return rt.Location() == route.ChatID(a.ID) })
	p.state(a.ID).draft.Set("for A")
	recent := b
	recent.UpdatedAt = now.Add(time.Minute)
	rem.UpsertChat(recent)
	tt.Advance(time.Second)
	if err := tt.Click(locales.Send()); err != nil {
		t.Fatal(err)
	}
	select {
	case req := <-sent:
		if req.ChatID != a.ID || req.Text != "for A" {
			t.Fatalf("send = %+v", req)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no send")
	}
	rt.Push(route.ChatID(b.ID))
	tt.Advance(time.Second)
	p.state(b.ID).draft.Set("for B")
	release <- struct{}{}
	pump(func() bool { return !p.state(a.ID).sending.Peek() })
	if p.state(a.ID).draft.Peek() != "" || p.state(b.ID).draft.Peek() != "for B" {
		t.Fatal("send from A cleared the wrong draft")
	}
	if err := tt.Click(locales.ChatRename()); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if err := tt.Click(locales.ChatTitle()); err != nil {
		t.Fatal(err)
	}
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("Renamed topic")
	tt.Advance(time.Millisecond)
	if err := tt.Click(locales.Save()); err != nil {
		t.Fatal(err)
	}
	pump(func() bool { return tt.HasText("Renamed topic") })
	select {
	case req := <-renamed:
		if req.Title != "Renamed topic" {
			t.Fatalf("rename = %+v", req)
		}
	default:
		t.Fatal("no rename")
	}
}
