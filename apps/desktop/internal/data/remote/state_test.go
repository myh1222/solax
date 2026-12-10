package remote

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/austiecodes/solax/pkg/client"
	"github.com/austiecodes/solax/pkg/ir"
	"github.com/austiecodes/solax/pkg/protocol"
)

type loop struct {
	t    *testing.T
	ch   chan func()
	done chan struct{}
}

func newLoop(t *testing.T) *loop {
	l := &loop{t: t, ch: make(chan func(), 64), done: make(chan struct{})}
	t.Cleanup(func() { close(l.done) })
	return l
}

func (l *loop) post(fn func()) {
	select {
	case l.ch <- fn:
	case <-l.done:
	}
}

func (l *loop) until(what string, cond func() bool) {
	l.t.Helper()
	limit := time.After(5 * time.Second)
	for !cond() {
		select {
		case fn := <-l.ch:
			fn()
		case <-limit:
			l.t.Fatalf("timed out: %s", what)
		}
	}
}

func (l *loop) idle() {
	l.t.Helper()
	select {
	case <-l.ch:
		l.t.Fatal("a goroutine posted work")
	case <-time.After(50 * time.Millisecond):
	}
}

type record struct {
	calls []string
	errs  []error
}

func (r *record) hook(s *State) {
	s.OnTaskEnded = func(j protocol.Task, notify bool) {
		r.calls = append(r.calls, fmt.Sprintf("ended %s %v", j.ID, notify))
	}
	s.OnSynced = func(first bool) { r.calls = append(r.calls, fmt.Sprintf("synced %v", first)) }
	s.OnError = func(err error) { r.errs = append(r.errs, err) }
}

func (r *record) take() []string {
	c := r.calls
	r.calls = nil
	return c
}

type server struct {
	*httptest.Server
	mu     sync.Mutex
	snap   Snapshot
	tasks  map[string]protocol.Task
	items  map[string]protocol.WorkflowItem
	events map[string][]ir.Event
	inputs map[string][]protocol.PendingInput
	hits   map[string]int
	afters []string
	fails  map[string]int
	gates  map[string]chan struct{}
	ws     chan net.Conn
	done   chan struct{}
}

func newServer(t *testing.T, init func(sv *server)) *server {
	t.Helper()
	sv := &server{
		tasks: map[string]protocol.Task{}, items: map[string]protocol.WorkflowItem{},
		events: map[string][]ir.Event{}, inputs: map[string][]protocol.PendingInput{}, hits: map[string]int{}, fails: map[string]int{},
		gates: map[string]chan struct{}{}, ws: make(chan net.Conn, 8), done: make(chan struct{}),
	}
	if init != nil {
		init(sv)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/super/chats", sv.list(func() any { return sv.snap.Chats }))
	mux.HandleFunc("GET /v1/super/messages", sv.list(func() any { return sv.snap.Messages }))
	mux.HandleFunc("GET /v1/tasks", sv.list(func() any { return sv.snap.Tasks }))
	mux.HandleFunc("GET /v1/agents", sv.list(func() any { return sv.snap.Agents }))
	mux.HandleFunc("GET /v1/projects", sv.list(func() any { return sv.snap.Projects }))
	mux.HandleFunc("GET /v1/machines", sv.list(func() any { return sv.snap.Machines }))
	mux.HandleFunc("GET /v1/workflows", sv.list(func() any { return sv.snap.Workflows }))
	mux.HandleFunc("GET /v1/tasks/{id}", sv.one(func(r *http.Request) (any, bool) {
		j, ok := sv.tasks[r.PathValue("id")]
		return j, ok
	}))
	mux.HandleFunc("GET /v1/workflows/{ref}", sv.one(func(r *http.Request) (any, bool) {
		it, ok := sv.items[r.PathValue("ref")]
		return it, ok
	}))
	mux.HandleFunc("GET /v1/sessions/{id}/events", sv.one(func(r *http.Request) (any, bool) {
		after, _ := strconv.ParseUint(r.URL.Query().Get("after"), 10, 64)
		sv.afters = append(sv.afters, r.URL.Query().Get("after"))
		out := []ir.Event{}
		for _, e := range sv.events[r.PathValue("id")] {
			if e.Seq > after {
				out = append(out, e)
			}
		}
		return out, true
	}))
	mux.HandleFunc("GET /v1/sessions/{id}/inputs", sv.one(func(r *http.Request) (any, bool) {
		out := sv.inputs[r.PathValue("id")]
		if out == nil {
			out = []protocol.PendingInput{}
		}
		return out, true
	}))
	mux.HandleFunc("GET /v1/stream", sv.stream)
	sv.Server = httptest.NewServer(mux)
	t.Cleanup(func() {
		close(sv.done)
		for len(sv.ws) > 0 {
			(<-sv.ws).Close()
		}
		sv.Close()
	})
	return sv
}

func (sv *server) list(get func() any) http.HandlerFunc {
	return sv.one(func(*http.Request) (any, bool) { return get(), true })
}

func (sv *server) one(get func(r *http.Request) (any, bool)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sv.mu.Lock()
		path := r.URL.Path
		sv.hits[path]++
		gate := sv.gates[path]
		sv.mu.Unlock()
		if gate != nil {
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			case <-sv.done:
				return
			}
		}
		sv.mu.Lock()
		defer sv.mu.Unlock()
		if sv.fails[path] > 0 {
			sv.fails[path]--
			http.Error(w, `{"error":"broken"}`, http.StatusInternalServerError)
			return
		}
		v, ok := get(r)
		if !ok {
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
}

func (sv *server) with(fn func()) {
	sv.mu.Lock()
	defer sv.mu.Unlock()
	fn()
}

func (sv *server) count(path string) int {
	sv.mu.Lock()
	defer sv.mu.Unlock()
	return sv.hits[path]
}

func (sv *server) hold(path string) (release func()) {
	gate := make(chan struct{})
	sv.with(func() { sv.gates[path] = gate })
	var once sync.Once
	return func() {
		once.Do(func() {
			sv.with(func() { delete(sv.gates, path) })
			close(gate)
		})
	}
}

func (sv *server) stream(w http.ResponseWriter, r *http.Request) {
	sv.with(func() { sv.hits[r.URL.Path]++ })
	sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	conn, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + base64.StdEncoding.EncodeToString(sum[:]) + "\r\n\r\n")
	if rw.Flush() != nil {
		conn.Close()
		return
	}
	select {
	case sv.ws <- conn:
	default:
		conn.Close()
	}
}

func (sv *server) conn(t *testing.T) net.Conn {
	t.Helper()
	select {
	case c := <-sv.ws:
		return c
	case <-time.After(5 * time.Second):
		t.Fatal("no stream connection")
		return nil
	}
}

func send(t *testing.T, conn net.Conn, p protocol.Push) {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	frame := []byte{0x81}
	switch n := len(b); {
	case n < 126:
		frame = append(frame, byte(n))
	case n < 1<<16:
		frame = append(frame, 126)
		frame = binary.BigEndian.AppendUint16(frame, uint16(n))
	default:
		frame = append(frame, 127)
		frame = binary.BigEndian.AppendUint64(frame, uint64(n))
	}
	if _, err := conn.Write(append(frame, b...)); err != nil {
		t.Fatal(err)
	}
}

func push(t *testing.T, event string, v any) protocol.Push {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return protocol.Push{Event: event, Payload: b}
}

func connected(t *testing.T, sv *server) (*State, *loop, *record) {
	t.Helper()
	l := newLoop(t)
	s := New(l.post)
	t.Cleanup(s.Disconnect)
	r := &record{}
	r.hook(s)
	s.attach(sv.URL, "")
	s.Reload()
	l.until("first snapshot", func() bool { return s.Loaded() && !s.data.syncing })
	r.take()
	return s, l, r
}

func TestDoWithoutClient(t *testing.T) {
	l := newLoop(t)
	s := New(l.post)
	r := &record{}
	r.hook(s)
	var ran atomic.Bool
	var got []error
	work := func(context.Context, *client.Client) (func(), error) {
		ran.Store(true)
		return nil, nil
	}
	s.Do(work, func(err error) { got = append(got, err) })
	s.Seed(Snapshot{})
	s.Do(work, nil)
	if len(got) != 1 || !errors.Is(got[0], ErrNoClient) {
		t.Fatalf("done = %v, want one ErrNoClient at once", got)
	}
	if len(r.errs) != 2 || !errors.Is(r.errs[1], ErrNoClient) {
		t.Fatalf("OnError = %v", r.errs)
	}
	l.idle()
	if ran.Load() {
		t.Fatal("work ran without a client")
	}
}

func TestDoResult(t *testing.T) {
	sv := newServer(t, nil)
	s, l, r := connected(t, sv)
	var order []string
	s.Do(func(context.Context, *client.Client) (func(), error) {
		return func() { order = append(order, "apply") }, nil
	}, func(err error) { order = append(order, fmt.Sprint("done ", err)) })
	l.until("success", func() bool { return len(order) == 2 })
	if !slices.Equal(order, []string{"apply", "done <nil>"}) || len(r.errs) != 0 {
		t.Fatalf("order = %q errors = %v", order, r.errs)
	}

	boom := errors.New("boom")
	order = nil
	s.Do(func(context.Context, *client.Client) (func(), error) {
		return func() { order = append(order, "apply") }, boom
	}, func(err error) { order = append(order, fmt.Sprint("done ", err)) })
	l.until("failure", func() bool { return len(order) == 1 })
	if order[0] != "done boom" || len(r.errs) != 1 || r.errs[0] != boom {
		t.Fatalf("order = %q errors = %v", order, r.errs)
	}
}

func TestDoStale(t *testing.T) {
	sv := newServer(t, nil)
	s, l, r := connected(t, sv)
	release := make(chan struct{})
	applied, finished := false, false
	var got error
	s.Do(func(context.Context, *client.Client) (func(), error) {
		<-release
		return func() { applied = true }, errors.New("late failure")
	}, func(err error) { got, finished = err, true })
	id := s.Conn().ID
	s.attach(sv.URL, "")
	if s.Conn().ID == id {
		t.Fatal("connID did not change")
	}
	close(release)
	l.until("stale done", func() bool { return finished })
	if !errors.Is(got, ErrStale) || applied || len(r.errs) != 0 {
		t.Fatalf("done(%v) applied %v errors %v", got, applied, r.errs)
	}
}

func TestConnect(t *testing.T) {
	now := time.Now()
	sv := newServer(t, func(sv *server) {
		sv.snap = Snapshot{
			Tasks: []protocol.Task{
				{ID: "t1", State: "running", UpdatedAt: now},
				{ID: "t2", State: "done", UpdatedAt: now},
			},
			Agents: []protocol.Agent{{ID: "a1", Name: "solax", Role: "super", SessionID: "ses_s"}},
		}
	})
	l := newLoop(t)
	s := New(l.post)
	t.Cleanup(s.Disconnect)
	r := &record{}
	r.hook(s)

	s.Connect(sv.URL, "tok")
	if c := s.Conn(); c.State != Connecting || c.Server != sv.URL || s.Loaded() {
		t.Fatalf("after Connect: %+v loaded %v", c, s.Loaded())
	}
	l.until("first snapshot", s.Loaded)
	if c := s.Conn(); c.State != Connected {
		t.Fatalf("conn = %+v", c)
	}
	if got := r.take(); !slices.Equal(got, []string{"ended t2 false", "synced true"}) {
		t.Fatalf("hooks = %q", got)
	}
	if s.Super().Session != "ses_s" {
		t.Fatalf("super session = %q", s.Super().Session)
	}

	conn := sv.conn(t)
	send(t, conn, push(t, "task", protocol.Task{ID: "t1", State: "done", UpdatedAt: now.Add(time.Second)}))
	l.until("task push", func() bool { j, _ := s.Task("t1"); return j.State == protocol.TaskDone })
	if got := r.take(); !slices.Equal(got, []string{"ended t1 true"}) {
		t.Fatalf("hooks = %q", got)
	}

	conn.Close()
	l.until("stream end", func() bool { return s.Conn().State == Disconnected })
	if s.Conn().Err == nil || !s.Loaded() {
		t.Fatalf("after the stream ended: %+v loaded %v", s.Conn(), s.Loaded())
	}
	l.until("resync", func() bool { return len(r.calls) > 0 })
	if got := r.take(); !slices.Equal(got, []string{"synced false"}) {
		t.Fatalf("hooks after resync = %q", got)
	}
	if s.Conn().State != Connected {
		t.Fatalf("conn after resync = %+v", s.Conn())
	}

	id := s.Conn().ID
	s.Disconnect()
	if c := s.Conn(); c.State != Disconnected || c.ID == id || s.Loaded() || s.Tasks() != nil {
		t.Fatalf("after Disconnect: %+v loaded %v tasks %v", c, s.Loaded(), s.Tasks())
	}
}

func TestFirstSnapshotFails(t *testing.T) {
	sv := newServer(t, func(sv *server) { sv.fails["/v1/agents"] = 1 })
	l := newLoop(t)
	s := New(l.post)
	t.Cleanup(s.Disconnect)
	r := &record{}
	r.hook(s)

	s.Connect(sv.URL, "")
	l.until("failed snapshot", func() bool { return len(r.errs) > 0 })
	var ce *client.Error
	if c := s.Conn(); c.State != Disconnected || !errors.As(c.Err, &ce) || ce.Status != http.StatusInternalServerError || s.Loaded() {
		t.Fatalf("after a failed first snapshot: %+v loaded %v", c, s.Loaded())
	}
	l.until("retry", s.Loaded)
	if c := s.Conn(); c.State != Connected || sv.count("/v1/stream") != 2 {
		t.Fatalf("after the retry: %+v streams %d", c, sv.count("/v1/stream"))
	}
}
