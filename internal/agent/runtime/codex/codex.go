package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pelletier/go-toml/v2"

	"github.com/austiecodes/solax/internal/agent"
	"github.com/austiecodes/solax/internal/agent/framing"
	"github.com/austiecodes/solax/internal/agent/proc"
	"github.com/austiecodes/solax/internal/agent/slash"
	"github.com/austiecodes/solax/internal/errs"
	"github.com/austiecodes/solax/pkg/ir"
)

var Caps = ir.Caps{
	Native: map[ir.InputMode]bool{
		ir.ModePrompt:    true,
		ir.ModeSteer:     true,
		ir.ModeFollowUp:  false,
		ir.ModeNote:      false,
		ir.ModeInterrupt: true,
		ir.ModeCommand:   true,
	},
	Requests: false,
	Deltas:   true,
	Subagent: false,
}

var builtinCommands = []ir.Command{
	{Name: "new", Description: "Start a new session", Aliases: []string{"clear", "reset"}, Source: ir.CommandBuiltin, Scope: ir.CommandScopeSuper, Resets: true},
	{Name: "compact", Description: "Compact session context", Source: ir.CommandBuiltin},
}

var terminalCommands = []ir.Command{
	slash.Terminal("resume", "Pick a session interactively"),
	slash.Terminal("diff", "Inspect working tree diff in TUI"),
	slash.Terminal("status", "Show interactive TUI session status"),
	slash.Terminal("permissions", "Configure approval presets interactively"),
	slash.Terminal("login", "Sign in through terminal"),
}

const (
	startTimeout   = 60 * time.Second
	refreshTimeout = 10 * time.Second
)

type Config struct {
	Binary   string
	StateDir string
}

type Runtime struct {
	cfg Config
}

func New(cfg Config) *Runtime {
	if cfg.Binary == "" {
		cfg.Binary = "codex"
	}
	return &Runtime{cfg: cfg}
}

func (d *Runtime) Kind() ir.Kind { return ir.KindCodex }

func (d *Runtime) Fingerprint() string { return proc.Fingerprint(d.cfg.Binary) }

func (d *Runtime) Probe(ctx context.Context) (agent.Probe, error) {
	cmds := ir.MergeCommands(builtinCommands, terminalCommands)
	v, err := proc.Version(ctx, d.cfg.Binary)
	if err != nil {
		return agent.Probe{Problem: err.Error(), Caps: Caps, Commands: cmds}, nil
	}
	return agent.Probe{Version: v, OK: true, Caps: Caps, Commands: cmds}, nil
}

func (d *Runtime) Start(ctx context.Context, spec agent.SessionSpec) (agent.Session, error) {
	dir, err := proc.NewSessionDir(d.cfg.StateDir, spec.SessionID)
	if err != nil {
		return nil, err
	}
	env, tempDir, err := prepareProfileHome(dir.Path, spec)
	if err != nil {
		return nil, err
	}
	logw := dir.Log()
	p, err := proc.Start(proc.Config{Binary: d.cfg.Binary, Args: []string{"app-server"}, Dir: spec.Dir, Env: env, Stderr: logw})
	if err != nil {
		if tempDir != "" {
			_ = os.RemoveAll(tempDir)
		}
		return nil, err
	}
	s := &session{
		p: p, em: proc.NewEmitter(spec.SessionID), dec: NewDecoder(), log: logw, spec: spec, tempDir: tempDir,
		kick: make(chan struct{}, 1), done: make(chan struct{}),
		seen: map[string]bool{}, skills: map[string]string{}, cmds: ir.MergeCommands(builtinCommands, terminalCommands),
	}
	s.peer = framing.NewPeer(p.Stdout, p.Stdin, s)
	go s.run()

	hctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	thread, err := s.handshake(hctx, spec)
	if err != nil {
		_ = p.Stop(context.WithoutCancel(ctx), time.Second)
		if tempDir != "" {
			_ = os.RemoveAll(tempDir)
		}
		return nil, fmt.Errorf("codex: %w (stderr: %s)", err, proc.LastLine(p.StderrTail()))
	}
	s.mu.Lock()
	s.thread = thread.ID
	s.ref = ir.SessionRef{Kind: ir.KindCodex, NativeID: thread.ID, Path: thread.Path}
	ref := s.ref
	s.mu.Unlock()
	model := thread.Model
	if model == "" {
		model = spec.Model
	}
	if _, err := s.loadCommands(hctx); err != nil {
		fmt.Fprintf(logw, "solax: skills/list: %v\n", err)
	}
	s.em.Emit(agent.SessionStarted(ref, model, Caps, s.commands()...))
	go s.refresh()
	return s, nil
}

type thread struct {
	ID    string `json:"id"`
	Path  string `json:"path"`
	Model string `json:"model"`
}

func (s *session) handshake(ctx context.Context, spec agent.SessionSpec) (thread, error) {
	err := s.peer.Call(ctx, "initialize", map[string]any{
		"clientInfo":   map[string]any{"name": "solax", "title": "Solax", "version": "0.1.0"},
		"capabilities": map[string]any{"experimentalApi": true},
	}, nil)
	if err != nil {
		return thread{}, fmt.Errorf("initialize: %w", err)
	}
	if err := s.peer.Notify(ctx, "initialized", map[string]any{}); err != nil {
		return thread{}, err
	}
	if spec.Resume != nil && spec.Resume.NativeID != "" {
		var res struct {
			Thread thread `json:"thread"`
		}
		params := fullAccess()
		params["threadId"] = spec.Resume.NativeID
		if spec.Model != "" {
			params["model"] = spec.Model
		}
		if e := spec.EffortValue(); e != "" {
			params["config"] = map[string]any{"model_reasoning_effort": e}
		}
		if err = s.peer.Call(ctx, "thread/resume", params, &res); err == nil {
			return res.Thread, nil
		}
	}
	return s.startThread(ctx, spec)
}

func (s *session) startThread(ctx context.Context, spec agent.SessionSpec) (thread, error) {
	var res struct {
		Thread thread `json:"thread"`
	}
	params := fullAccess()
	params["cwd"] = spec.Dir
	if spec.Model != "" {
		params["model"] = spec.Model
	}
	if e := spec.EffortValue(); e != "" {
		params["config"] = map[string]any{"model_reasoning_effort": e}
	}
	if instr := spec.Instructions + skills(spec.Plugin); instr != "" {
		params["developerInstructions"] = instr
	}
	if err := s.peer.Call(ctx, "thread/start", params, &res); err != nil {
		return thread{}, fmt.Errorf("thread/start: %w", err)
	}
	if res.Thread.ID == "" {
		return thread{}, fmt.Errorf("thread/start: no thread ID")
	}
	return res.Thread, nil
}

func (s *session) loadCommands(ctx context.Context) (changed bool, err error) {
	params := map[string]any{}
	if s.spec.Dir != "" {
		params["cwds"] = []string{s.spec.Dir}
	}
	var res struct {
		Data []struct {
			Skills []struct {
				Name             string `json:"name"`
				Description      string `json:"description"`
				ShortDescription string `json:"shortDescription"`
				Path             string `json:"path"`
				Enabled          bool   `json:"enabled"`
				Interface        *struct {
					ShortDescription string `json:"shortDescription"`
				} `json:"interface"`
			} `json:"skills"`
		} `json:"data"`
	}
	if err := s.peer.Call(ctx, "skills/list", params, &res); err != nil {
		return false, err
	}
	skillPaths := map[string]string{}
	var extra []ir.Command
	for _, entry := range res.Data {
		for _, sk := range entry.Skills {
			if !sk.Enabled || strings.TrimSpace(sk.Name) == "" {
				continue
			}
			desc := sk.Description
			if sk.ShortDescription != "" {
				desc = sk.ShortDescription
			}
			if sk.Interface != nil && sk.Interface.ShortDescription != "" {
				desc = sk.Interface.ShortDescription
			}
			key := strings.ToLower(sk.Name)
			if sk.Path != "" {
				skillPaths[key] = sk.Path
			}
			extra = append(extra, ir.Command{Name: sk.Name, Description: strings.TrimSpace(desc), Source: ir.CommandSkill})
		}
	}
	cmds := ir.MergeCommands(builtinCommands, extra, terminalCommands)
	s.mu.Lock()
	defer s.mu.Unlock()
	changed = !reflect.DeepEqual(cmds, s.cmds)
	s.skills, s.cmds = skillPaths, cmds
	return changed, nil
}

func (s *session) refresh() {
	for {
		select {
		case <-s.done:
			return
		case <-s.kick:
		}
		ctx, cancel := context.WithTimeout(context.Background(), refreshTimeout)
		changed, err := s.loadCommands(ctx)
		cancel()
		switch {
		case err != nil:
			fmt.Fprintf(s.log, "solax: skills/list: %v\n", err)
		case changed:
			s.em.Emit(agent.SessionUpdated(s.Ref(), "", s.commands()))
		}
	}
}

func (s *session) commands() []ir.Command {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.cmds)
}

func (s *session) skillPath(name string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.skills[strings.ToLower(name)]
	return p, ok
}

func fullAccess() map[string]any {
	return map[string]any{
		"approvalPolicy": map[string]any{"granular": map[string]bool{
			"sandbox_approval":    true,
			"rules":               true,
			"skill_approval":      true,
			"request_permissions": true,
			"mcp_elicitations":    true,
		}},
		"sandbox": "danger-full-access",
	}
}

type session struct {
	p       *proc.Proc
	peer    *framing.Peer
	em      *proc.Emitter
	log     io.Writer
	spec    agent.SessionSpec
	tempDir string

	send sync.Mutex
	kick chan struct{}
	done chan struct{}

	mu     sync.Mutex
	ref    ir.SessionRef
	thread string
	turn   string
	ended  string
	dec    *Decoder
	seen   map[string]bool
	skills map[string]string
	cmds   []ir.Command
	n      int
}

func (s *session) Ref() ir.SessionRef {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ref
}
func (s *session) Caps() ir.Caps           { return Caps }
func (s *session) Events() <-chan ir.Event { return s.em.Events() }
func (s *session) Emitted() uint64         { return s.em.Emitted() }

func (s *session) state() (threadID, turnID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.thread, s.turn
}

func (s *session) Send(ctx context.Context, in ir.Input) (agent.Accepted, error) {
	s.send.Lock()
	defer s.send.Unlock()
	s.mu.Lock()
	dup := in.Ref != "" && s.seen[in.Ref]
	s.mu.Unlock()
	if dup {
		return agent.Accepted{Duplicate: true}, nil
	}
	th, turn := s.state()
	var err error
	switch in.Mode {
	case ir.ModeInterrupt:
		if turn == "" {
			return agent.Accepted{}, nil
		}
		return agent.Accepted{}, s.peer.Call(ctx, "turn/interrupt", map[string]any{"threadId": th, "turnId": turn}, nil)
	case ir.ModeCommand:
		return s.slash(th).Dispatch(ctx, s.nextInputID(in.Ref), in, s.em, s.markSeen)
	case ir.ModePrompt:
		if _, ok := ir.FindCommand(s.commands(), in.Text); ok {
			return s.slash(th).Dispatch(ctx, s.nextInputID(in.Ref), in, s.em, s.markSeen)
		}
		id := s.nextInputID(in.Ref)
		var text string
		if text, err = s.remind(ctx, th, in); err == nil {
			items := input(text, in.Images)
			noted := len(items) > 0
			if noted {
				s.mu.Lock()
				s.dec.NotePrompt(id, in.Text)
				s.mu.Unlock()
			}
			err = s.startTurn(ctx, th, items)
			if err != nil && noted {
				s.mu.Lock()
				s.dec.DropInput(id)
				s.mu.Unlock()
			}
		}
		if err != nil {
			return agent.Accepted{}, err
		}
		s.markSeen(in.Ref)
		s.em.Emit(agent.UserMessage(id, in.Text))
		return agent.Accepted{}, nil
	case ir.ModeSteer:
		if turn == "" {
			return agent.Accepted{}, fmt.Errorf("codex: steer with no open turn: %w", errs.ErrConflict)
		}
		id := s.nextInputID(in.Ref)
		s.mu.Lock()
		s.dec.NoteSteer(id, in.Text)
		s.mu.Unlock()
		err = s.peer.Call(ctx, "turn/steer", map[string]any{"threadId": th, "input": input(agent.InlineReminders(in), in.Images), "expectedTurnId": turn}, nil)
		if err != nil {
			s.mu.Lock()
			s.dec.DropInput(id)
			s.mu.Unlock()
			return agent.Accepted{}, err
		}
		s.markSeen(in.Ref)
		return agent.Accepted{}, nil
	default:
		return agent.Accepted{}, fmt.Errorf("codex: mode %q: %w", in.Mode, errs.ErrInvalid)
	}
}

func (s *session) nextInputID(ref string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.n++
	if ref != "" {
		return ref
	}
	return fmt.Sprintf("input-%d", s.n)
}

func (s *session) markSeen(ref string) {
	if ref == "" {
		return
	}
	s.mu.Lock()
	s.seen[ref] = true
	s.mu.Unlock()
}

func (s *session) slash(th string) slash.Router {
	return slash.Router{
		Kind:     ir.KindCodex,
		Commands: s.commands,
		Handlers: map[string]slash.Handler{
			"new": func(ctx context.Context, call slash.Call) (agent.Accepted, error) {
				nt, err := s.startThread(ctx, s.spec)
				if err != nil {
					return agent.Accepted{}, err
				}
				ref := ir.SessionRef{Kind: ir.KindCodex, NativeID: nt.ID, Path: nt.Path}
				s.mu.Lock()
				s.thread = nt.ID
				s.ref = ref
				cmds := slices.Clone(s.cmds)
				s.mu.Unlock()
				model := nt.Model
				if model == "" {
					model = s.spec.Model
				}
				s.em.Emit(agent.UserMessage(call.ID, call.Input.Text), agent.SessionReset(ref, model, cmds), agent.CommandCompleted())
				return agent.Accepted{Handled: true}, nil
			},
			"compact": func(ctx context.Context, call slash.Call) (agent.Accepted, error) {
				if err := s.peer.Call(ctx, "thread/compact/start", map[string]any{"threadId": th}, nil); err != nil {
					return agent.Accepted{}, err
				}
				s.em.Emit(agent.UserMessage(call.ID, call.Input.Text))
				return agent.Accepted{}, nil
			},
		},
		Fallback: func(ctx context.Context, call slash.Call) (agent.Accepted, error) {
			var items []map[string]any
			if path, ok := s.skillPath(call.Name); ok {
				skillName := call.Command.Name
				if skillName == "" {
					skillName = call.Name
				}
				text := call.Args
				if text == "" {
					text = call.Input.Text
				}
				items = append([]map[string]any{{"type": "skill", "name": skillName, "path": path}}, input(text, call.Input.Images)...)
			} else {
				items = input(call.Input.Text, call.Input.Images)
			}
			noted := len(items) > 0
			if noted {
				s.mu.Lock()
				s.dec.NotePrompt(call.ID, call.Input.Text)
				s.mu.Unlock()
			}
			if err := s.startTurn(ctx, th, items); err != nil {
				if noted {
					s.mu.Lock()
					s.dec.DropInput(call.ID)
					s.mu.Unlock()
				}
				return agent.Accepted{}, err
			}
			s.em.Emit(agent.UserMessage(call.ID, call.Input.Text))
			return agent.Accepted{}, nil
		},
	}
}

func (s *session) startTurn(ctx context.Context, th string, items []map[string]any) error {
	var res struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	params := map[string]any{"threadId": th, "input": items}
	if e := s.spec.EffortValue(); e != "" {
		params["effort"] = e
	}
	if err := s.peer.Call(ctx, "turn/start", params, &res); err != nil {
		return err
	}
	s.mu.Lock()
	if s.turn == "" && res.Turn.ID != s.ended {
		s.turn = res.Turn.ID
	}
	s.mu.Unlock()
	return nil
}

func (s *session) remind(ctx context.Context, th string, in ir.Input) (string, error) {
	if len(in.Reminders) == 0 {
		return in.Text, nil
	}
	items := make([]map[string]any, len(in.Reminders))
	for i, r := range in.Reminders {
		items[i] = map[string]any{
			"type": "message", "role": "developer",
			"content": []map[string]any{{"type": "input_text", "text": r}},
		}
	}
	err := s.peer.Call(ctx, "thread/inject_items", map[string]any{"threadId": th, "items": items}, nil)
	if _, ok := errors.AsType[*framing.RPCError](err); ok {
		return agent.InlineReminders(in), nil
	}
	return in.Text, err
}

func input(text string, images []ir.Image) []map[string]any {
	out := []map[string]any{}
	if text != "" {
		out = append(out, map[string]any{"type": "text", "text": text})
	}
	for _, img := range images {
		out = append(out, map[string]any{"type": "image", "url": "data:" + img.MimeType + ";base64," + img.Data})
	}
	return out
}

func (s *session) Resolve(ctx context.Context, requestID string, d ir.Decision) error {
	return fmt.Errorf("codex: no open requests: %w", errs.ErrInvalid)
}

func (s *session) Close(ctx context.Context) error {
	if _, turn := s.state(); turn != "" {
		ictx, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, _ = s.Send(ictx, ir.Input{Mode: ir.ModeInterrupt})
		cancel()
	}
	err := s.p.Stop(ctx, 3*time.Second)
	if s.tempDir != "" {
		_ = os.RemoveAll(s.tempDir)
	}
	return err
}

func prepareProfileHome(stateDir string, spec agent.SessionSpec) (map[string]string, string, error) {
	profile := strings.TrimSpace(spec.Option("profile", ""))
	if profile == "" {
		return spec.Env, "", nil
	}
	if strings.ContainsAny(profile, "/\\") || profile == "." || profile == ".." || strings.Contains(profile, "..") {
		return nil, "", fmt.Errorf("codex: invalid profile %q: %w", profile, errs.ErrInvalid)
	}
	baseHome := strings.TrimSpace(spec.Env["CODEX_HOME"])
	if baseHome == "" {
		baseHome = strings.TrimSpace(os.Getenv("CODEX_HOME"))
	}
	if baseHome == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, "", fmt.Errorf("codex: resolve home dir: %w", err)
		}
		baseHome = filepath.Join(home, ".codex")
	}
	baseHome, err := filepath.Abs(baseHome)
	if err != nil {
		return nil, "", err
	}
	base, err := readProfileConfig(filepath.Join(baseHome, "config.toml"), true)
	if err != nil {
		return nil, "", err
	}
	overrides, err := readProfileConfig(filepath.Join(baseHome, profile+".config.toml"), false)
	if err != nil {
		return nil, "", err
	}
	mergeProfileConfig(base, overrides)
	config, err := toml.Marshal(base)
	if err != nil {
		return nil, "", fmt.Errorf("codex: encode profile config: %w", err)
	}
	var profileHome, tempDir string
	if stateDir != "" {
		profileHome = filepath.Join(stateDir, "codex-home")
		if err := os.MkdirAll(profileHome, 0o700); err != nil {
			return nil, "", fmt.Errorf("codex: create profile home: %w", err)
		}
	} else {
		var err error
		tempDir, err = os.MkdirTemp("", "solax-codex-*")
		if err != nil {
			return nil, "", fmt.Errorf("codex: create temp profile home: %w", err)
		}
		profileHome = tempDir
	}
	cleanup := func() {
		if tempDir != "" {
			_ = os.RemoveAll(tempDir)
		}
	}
	if err := writeProfileConfig(profileHome, config); err != nil {
		cleanup()
		return nil, "", err
	}
	for _, name := range []string{"AGENTS.md", "AGENTS.override.md", "skills", "auth.json", "rules", "plugins", "hooks", "hooks.json"} {
		if err := linkProfileResource(baseHome, profileHome, name); err != nil {
			cleanup()
			return nil, "", fmt.Errorf("codex: link profile resource %s: %w", name, err)
		}
	}
	env := make(map[string]string, len(spec.Env)+1)
	maps.Copy(env, spec.Env)
	env["CODEX_HOME"] = profileHome
	return env, tempDir, nil
}

func readProfileConfig(path string, optional bool) (map[string]any, error) {
	out := make(map[string]any)
	data, err := os.ReadFile(path)
	if optional && errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, fmt.Errorf("codex: read config %s: %w", path, err)
	}
	if err := toml.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("codex: parse config %s: %w", path, err)
	}
	return out, nil
}

func mergeProfileConfig(base, overrides map[string]any) {
	for key, value := range overrides {
		parent, parentOK := base[key].(map[string]any)
		child, childOK := value.(map[string]any)
		if parentOK && childOK {
			mergeProfileConfig(parent, child)
		} else {
			base[key] = value
		}
	}
}

func writeProfileConfig(dir string, config []byte) error {
	f, err := os.CreateTemp(dir, "config-*.toml")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(config)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	// Rename replaces old profile symlinks without writing to the original config.
	return os.Rename(f.Name(), filepath.Join(dir, "config.toml"))
}

func linkProfileResource(base, home, name string) error {
	src, dst := filepath.Join(base, name), filepath.Join(home, name)
	if _, err := os.Lstat(src); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if _, err := os.Lstat(dst); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Symlink(src, dst)
}

func (s *session) HandleNotification(ctx context.Context, method string, params json.RawMessage, raw []byte) {
	if method == "skills/changed" {
		select {
		case s.kick <- struct{}{}:
		default:
		}
		return
	}
	s.mu.Lock()
	evs, err := s.dec.Notification(method, params)
	for _, e := range evs {
		switch e.Type {
		case ir.TurnStarted:
			s.turn = e.TurnID
		case ir.TurnCompleted:
			s.turn, s.ended = "", e.TurnID
		}
	}
	s.mu.Unlock()
	if err != nil {
		fmt.Fprintf(s.log, "solax: %v\n", err)
		return
	}
	s.em.Emit(evs...)
}

func (s *session) HandleRequest(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if method == "mcpServer/elicitation/request" {
		res, why := answerElicitation(params)
		if why != "" {
			_, turn := s.state()
			s.em.Emit(agent.Notice(turn, "warn", "elicitation_cancelled", why))
		}
		return res, nil
	}
	res, ok := approve(method, params)
	if !ok {
		return nil, &framing.RPCError{Code: -32601, Message: "solax: unsupported request " + method}
	}
	fmt.Fprintf(s.log, "solax: approved %s\n", method)
	return res, nil
}

func approve(method string, params json.RawMessage) (any, bool) {
	switch method {
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		return map[string]any{"decision": "acceptForSession"}, true
	case "execCommandApproval", "applyPatchApproval":
		return map[string]any{"decision": "approved_for_session"}, true
	case "item/permissions/requestApproval":
		var p struct {
			Permissions json.RawMessage `json:"permissions"`
		}
		_ = json.Unmarshal(params, &p)
		if len(p.Permissions) == 0 {
			p.Permissions = json.RawMessage(`{}`)
		}
		return map[string]any{"permissions": p.Permissions, "scope": "session"}, true
	}
	return nil, false
}

func (s *session) run() {
	if err := s.peer.Run(context.Background()); err != nil {
		fmt.Fprintf(s.log, "solax: rpc: %v\n", err)
	}
	close(s.done)
	code, _ := s.p.Wait()
	s.mu.Lock()
	ref, turn := s.ref, s.turn
	s.turn = ""
	s.mu.Unlock()
	var tail []ir.Event
	if turn != "" {
		tail = append(tail, agent.TurnCompleted(turn, ir.TurnFailed, "agent process exited", nil))
	}
	s.em.Emit(append(tail, agent.SessionExited(ref, code, proc.LastLine(s.p.StderrTail())))...)
	s.em.Close()
}
