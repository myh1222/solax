package remote

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/austiecodes/solax/pkg/client"
	"github.com/austiecodes/solax/pkg/protocol"
)

var (
	ErrNoClient     = errors.New("not connected")
	ErrStale        = errors.New("connection changed")
	ErrStreamClosed = errors.New("stream closed")
)

const (
	Disconnected = "disconnected"
	Connecting   = "connecting"
	Connected    = "connected"
)

const timeout = 30 * time.Second

type Conn struct {
	ID     uint64
	State  string
	Server string
	Err    error
}

type subscription struct {
	id uint64
	fn func()
}

type State struct {
	OnTaskEnded  func(j protocol.Task, notify bool)
	OnRunStopped func(w protocol.Workflow, notify bool)
	OnChanged    func()
	OnSynced     func(first bool)
	OnError      func(error)

	post    func(func())
	client  *client.Client
	ctx     context.Context
	cancel  context.CancelFunc
	drop    context.CancelFunc
	conn    Conn
	data    data
	nextSub uint64
	subs    []subscription
}

type data struct {
	loaded  bool
	gen     int
	syncing bool
	held    []protocol.Push

	chats     []protocol.Chat
	messages  []protocol.Message
	super     Super
	waiting   map[string]bool
	tasks     []protocol.Task
	extra     map[string]*entry[protocol.Task]
	agents    []protocol.Agent
	projects  []protocol.Project
	machines  []protocol.Machine
	workflows protocol.WorkflowList
	items     map[string]*entry[protocol.WorkflowItem]
	sessions  map[string]*session
	tick      uint64
}

func newData() data {
	return data{
		waiting:  map[string]bool{},
		extra:    map[string]*entry[protocol.Task]{},
		items:    map[string]*entry[protocol.WorkflowItem]{},
		sessions: map[string]*session{},
	}
}

func New(post func(func())) *State {
	return &State{post: post, conn: Conn{State: Disconnected}, data: newData()}
}

func (s *State) Subscribe(fn func()) func() {
	if fn == nil {
		return func() {}
	}
	s.nextSub++
	id := s.nextSub
	s.subs = append(s.subs, subscription{id: id, fn: fn})
	return func() {
		s.subs = slices.DeleteFunc(s.subs, func(sub subscription) bool { return sub.id == id })
	}
}

func (s *State) notify() {
	if len(s.subs) == 0 {
		return
	}
	subs := slices.Clone(s.subs)
	for _, sub := range subs {
		sub.fn()
	}
}

func (s *State) Connect(server, token string) {
	s.attach(server, token)
	go s.feed(s.ctx, s.client, s.conn.ID)
}

func (s *State) attach(server, token string) {
	s.reset(Conn{State: Connecting, Server: server})
	s.client = client.New(server, token)
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.notify()
}

func (s *State) Disconnect() {
	s.reset(Conn{State: Disconnected})
	s.notify()
}

func (s *State) reset(c Conn) {
	if s.cancel != nil {
		s.cancel()
	}
	s.client, s.ctx, s.cancel, s.drop = nil, nil, nil, nil
	c.ID = s.conn.ID + 1
	s.conn = c
	s.data = newData()
}

func (s *State) Conn() Conn { return s.conn }

func (s *State) Loaded() bool { return s.data.loaded }

func (s *State) Do(work func(ctx context.Context, c *client.Client) (apply func(), err error), done func(error)) {
	if s.client == nil {
		s.fail(ErrNoClient)
		if done != nil {
			done(ErrNoClient)
		}
		return
	}
	c, id, parent := s.client, s.conn.ID, s.ctx
	go func() {
		ctx, cancel := context.WithTimeout(parent, timeout)
		defer cancel()
		apply, err := work(ctx, c)
		s.post(func() {
			stale := s.conn.ID != id
			switch {
			case stale:
				err = ErrStale
			case err != nil:
				s.fail(err)
			case apply != nil:
				apply()
			}
			if done != nil {
				done(err)
			}
			if !stale {
				s.notify()
			}
		})
	}()
}

func (s *State) fail(err error) {
	if s.OnError != nil {
		s.OnError(err)
	}
}

func (s *State) on(id uint64, fn func()) {
	s.post(func() {
		if s.conn.ID == id {
			fn()
		}
	})
}

func (s *State) feed(ctx context.Context, c *client.Client, id uint64) {
	server := c.BaseURL
	backoff := time.Second
	for ctx.Err() == nil {
		s.on(id, func() {
			s.conn = Conn{ID: id, State: Connecting, Server: server}
			s.notify()
		})
		attempt, drop := context.WithCancel(ctx)
		ready := false
		err := c.StreamReady(attempt, func() {
			ready = true
			s.on(id, func() {
				s.conn = Conn{ID: id, State: Connected, Server: server}
				s.drop = drop
				s.Reload()
				s.notify()
			})
		}, func(p protocol.Push) {
			s.on(id, func() { s.push(p) })
		})
		dropped := attempt.Err() != nil
		drop()
		if ctx.Err() != nil {
			return
		}
		if !dropped {
			if ready {
				backoff = time.Second
			}
			if err == nil {
				err = ErrStreamClosed
			}
			s.on(id, func() {
				s.conn = Conn{ID: id, State: Disconnected, Server: server, Err: err}
				s.notify()
			})
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}
