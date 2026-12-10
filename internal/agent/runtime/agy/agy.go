package agy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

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
		ir.ModeSteer:     false,
		ir.ModeFollowUp:  false,
		ir.ModeNote:      false,
		ir.ModeInterrupt: true,
		ir.ModeCommand:   true,
	},
	Requests: false,
	Deltas:   true,
	Subagent: true,
}

var builtinCommands = []ir.Command{
	{Name: "clear", Description: "Clear conversation history", Aliases: []string{"new", "reset"}, Source: ir.CommandBuiltin, Scope: ir.CommandScopeSuper, Resets: true},
	{Name: "compact", Description: "Compact conversation history", ArgsHint: "[instructions]", Source: ir.CommandBuiltin},
	{Name: "goal", Description: "Run autonomously until the goal is complete", ArgsHint: "<objective>", Source: ir.CommandBuiltin},
	{Name: "boost", Description: "Run multi-agent deep reasoning loops", ArgsHint: "<task>", Source: ir.CommandBuiltin},
	{Name: "plan", Description: "Outline steps before writing code", ArgsHint: "[task]", Source: ir.CommandBuiltin},
}

var terminalCommands = []ir.Command{
	slash.Terminal("agents", "Open interactive Agent Manager panel"),
	slash.Terminal("config", "Open interactive Settings Editor"),
	slash.Terminal("settings", "Open interactive Settings Editor"),
	slash.Terminal("context", "Open interactive context panel"),
	slash.Terminal("credits", "View AI credits in terminal"),
	slash.Terminal("diff", "Inspect working tree diff in TUI"),
	slash.Terminal("exit", "Close TUI session"),
	slash.Terminal("quit", "Close TUI session"),
	slash.Terminal("hooks", "Browse hooks in TUI"),
	slash.Terminal("keybindings", "Open keyboard shortcut editor"),
	slash.Terminal("logout", "Sign out interactively"),
	slash.Terminal("mcp", "Open MCP server manager in TUI"),
	slash.Terminal("model", "Pick a model interactively"),
	slash.Terminal("permissions", "Manage tool permissions interactively"),
	slash.Terminal("resume", "Pick a conversation interactively"),
	slash.Terminal("usage", "Show account quota usage"),
	slash.Terminal("vim", "Toggle Vim editor mode"),
}

type Config struct {
	Binary   string
	StateDir string
}

type Runtime struct {
	cfg Config
}

func New(cfg Config) *Runtime {
	if cfg.Binary == "" {
		cfg.Binary = string(ir.KindAgy)
	}
	return &Runtime{cfg: cfg}
}

func (d *Runtime) Kind() ir.Kind { return ir.KindAgy }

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
	sdir, err := proc.NewSessionDir(d.cfg.StateDir, spec.SessionID)
	if err != nil {
		return nil, err
	}
	roleDir, tempDir, err := prepareRoleDir(sdir.Path, spec)
	if err != nil {
		return nil, err
	}
	logw := sdir.Log()
	resumeID := ""
	if spec.Resume != nil {
		resumeID = spec.Resume.NativeID
	}
	dec := NewDecoder()
	dec.SessionID = resumeID

	s := &session{
		binary:  d.cfg.Binary,
		spec:    spec,
		roleDir: roleDir,
		tempDir: tempDir,
		em:      proc.NewEmitter(spec.SessionID),
		log:     logw,
		ref:     ir.SessionRef{Kind: ir.KindAgy, NativeID: resumeID},
		dec:     dec,
		seen:    map[string]bool{},
	}
	s.mu.Lock()
	if err := s.spawnLocked(resumeID); err != nil {
		s.mu.Unlock()
		s.em.Close()
		s.cleanupTemp()
		return nil, err
	}
	s.em.Emit(agent.SessionStarted(s.ref, spec.Model, Caps, dec.Commands()...))
	s.mu.Unlock()
	return s, nil
}

type session struct {
	binary  string
	spec    agent.SessionSpec
	roleDir string
	tempDir string
	em      *proc.Emitter
	log     io.Writer

	mu                  sync.Mutex
	p                   *proc.Proc
	w                   *framing.Writer
	gen                 int
	interruptSent       bool
	inputAfterInterrupt bool
	closing             bool
	ref                 ir.SessionRef
	dec                 *Decoder
	seen                map[string]bool
	n                   int
}

func (s *session) Ref() ir.SessionRef {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ref
}

func (s *session) Caps() ir.Caps           { return Caps }
func (s *session) Events() <-chan ir.Event { return s.em.Events() }
func (s *session) Emitted() uint64         { return s.em.Emitted() }

func (s *session) spawnLocked(resumeID string) error {
	args, err := buildArgs(s.spec, s.roleDir, resumeID)
	if err != nil {
		return err
	}
	p, err := proc.Start(proc.Config{
		Binary: s.binary,
		Args:   args,
		Dir:    s.spec.Dir,
		Env:    s.spec.Env,
		Stderr: s.log,
	})
	if err != nil {
		return err
	}
	s.gen++
	gen := s.gen
	s.p = p
	s.interruptSent, s.inputAfterInterrupt = false, false
	s.w = framing.NewWriter(p.Stdin)
	go s.pump(gen, p)
	return nil
}

func buildArgs(spec agent.SessionSpec, roleDir, resumeID string) ([]string, error) {
	settings := map[string]any{
		"artifactReviewPolicy": "always-proceed",
		"notifications":        false,
		"showTips":             false,
		"showFeedbackSurvey":   false,
	}
	if len(spec.Tools.Allow) > 0 || len(spec.Tools.Deny) > 0 {
		perms := map[string]any{}
		if len(spec.Tools.Allow) > 0 {
			perms["allow"] = spec.Tools.Allow
		}
		if len(spec.Tools.Deny) > 0 {
			perms["deny"] = spec.Tools.Deny
		}
		settings["permissions"] = perms
	}
	sb, err := json.Marshal(settings)
	if err != nil {
		return nil, err
	}
	args := []string{
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--dangerously-skip-permissions",
		"--settings", string(sb),
	}
	if resumeID != "" {
		args = append(args, "--conversation", resumeID)
	}
	if spec.Model != "" {
		args = append(args, "--model", spec.Model)
	}
	if roleDir != "" {
		args = append(args, "--add-dir", roleDir)
	}
	return args, nil
}

func (s *session) Send(ctx context.Context, in ir.Input) (agent.Accepted, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return agent.Accepted{}, fmt.Errorf("agy: session is closed: %w", errs.ErrUnavailable)
	}
	if len(in.Images) > 0 {
		return agent.Accepted{}, fmt.Errorf("agy: image input is not supported: %w", errs.ErrInvalid)
	}
	if in.Ref != "" && s.seen[in.Ref] {
		return agent.Accepted{Duplicate: true}, nil
	}
	switch in.Mode {
	case ir.ModeInterrupt:
		if !s.dec.Busy() || s.p == nil {
			return agent.Accepted{}, nil
		}
		s.dec.Interrupted()
		s.interruptSent, s.inputAfterInterrupt = true, false
		s.p.Signal(syscall.SIGINT)
		return agent.Accepted{}, nil
	case ir.ModeCommand:
		return s.slash().Dispatch(ctx, s.nextIDLocked(in.Ref), in, s.em, s.markSeenLocked)
	case ir.ModePrompt:
		if _, ok := ir.FindCommand(s.dec.Commands(), in.Text); ok {
			return s.slash().Dispatch(ctx, s.nextIDLocked(in.Ref), in, s.em, s.markSeenLocked)
		}
	default:
		return agent.Accepted{}, fmt.Errorf("agy: mode %q: %w", in.Mode, errs.ErrInvalid)
	}
	if s.p == nil {
		if err := s.spawnLocked(s.ref.NativeID); err != nil {
			return agent.Accepted{}, err
		}
	}
	id := s.nextIDLocked(in.Ref)
	if err := s.sendLocked(id, in); err != nil {
		return agent.Accepted{}, err
	}
	s.markSeenLocked(in.Ref)
	return agent.Accepted{}, nil
}

func (s *session) sendLocked(id string, in ir.Input) error {
	if err := s.w.Write(userMessage(in)); err != nil {
		return err
	}
	if s.interruptSent && !s.dec.Busy() {
		s.inputAfterInterrupt = true
	}
	s.dec.NoteInput(id, in.Text)
	return nil
}

func (s *session) nextIDLocked(ref string) string {
	s.n++
	if ref != "" {
		return ref
	}
	return fmt.Sprintf("input-%d", s.n)
}

func (s *session) markSeenLocked(ref string) {
	if ref != "" {
		s.seen[ref] = true
	}
}

func (s *session) slash() slash.Router {
	return slash.Router{
		Kind:     ir.KindAgy,
		Commands: s.dec.Commands,
		Handlers: map[string]slash.Handler{
			"clear": s.resetLocked,
		},
		Fallback: func(_ context.Context, call slash.Call) (agent.Accepted, error) {
			if s.p == nil {
				if err := s.spawnLocked(s.ref.NativeID); err != nil {
					return agent.Accepted{}, err
				}
			}
			msgIn := ir.Input{Text: strings.TrimSpace(call.Input.Text), Reminders: call.Input.Reminders}
			return agent.Accepted{}, s.sendLocked(call.ID, msgIn)
		},
	}
}

func (s *session) resetLocked(ctx context.Context, call slash.Call) (agent.Accepted, error) {
	old := s.p
	s.p, s.w = nil, nil
	s.gen++
	s.dec.ResetProcess()
	s.dec.SessionID = ""
	s.ref = ir.SessionRef{Kind: ir.KindAgy}
	if old != nil {
		go func() { _ = old.Stop(context.WithoutCancel(ctx), 2*time.Second) }()
	}
	model := s.dec.Model()
	if model == "" {
		model = s.spec.Model
	}
	s.em.Emit(
		agent.UserMessage(call.ID, call.Input.Text),
		agent.SessionReset(s.ref, model, s.dec.Commands()),
		agent.CommandCompleted(),
	)
	// The next input can start a clean process. Publish the reset first.
	return agent.Accepted{Handled: true}, nil
}

func userMessage(in ir.Input) map[string]any {
	blocks := make([]map[string]any, 0, len(in.Reminders)+1)
	for _, r := range in.Reminders {
		blocks = append(blocks, map[string]any{"type": "text", "text": agent.Reminder(r)})
	}
	if in.Text != "" || len(blocks) == 0 {
		blocks = append(blocks, map[string]any{"type": "text", "text": in.Text})
	}
	return map[string]any{
		"event":   "user",
		"message": map[string]any{"content": blocks},
	}
}

func (s *session) Resolve(context.Context, string, ir.Decision) error {
	return fmt.Errorf("agy: no open requests: %w", errs.ErrInvalid)
}

func (s *session) Close(ctx context.Context) error {
	s.mu.Lock()
	p := s.p
	if !s.closing {
		s.closing = true
		if p == nil {
			s.em.Emit(agent.SessionExited(s.ref, 0, "closed"))
			s.em.Close()
		}
	}
	s.mu.Unlock()
	var err error
	if p != nil {
		err = p.Stop(ctx, 3*time.Second)
	}
	s.cleanupTemp()
	return err
}

func (s *session) cleanupTemp() {
	if s.tempDir != "" {
		_ = os.RemoveAll(s.tempDir)
	}
}

func (s *session) pump(gen int, p *proc.Proc) {
	r := framing.NewReader(p.Stdout)
	for {
		rec, err := r.Next()
		if err != nil {
			break
		}
		s.mu.Lock()
		if s.gen != gen {
			s.mu.Unlock()
			_ = p.Stdout.Close()
			break
		}
		evs, derr := s.dec.Decode(rec)
		if s.inputAfterInterrupt {
			for _, ev := range evs {
				if ev.Type == ir.ItemCompleted && ev.Item != nil && ev.Item.Kind == ir.ItemUserMessage {
					s.interruptSent, s.inputAfterInterrupt = false, false
					break
				}
			}
		}
		turn := s.dec.TurnID()
		if s.dec.SessionID != "" {
			s.ref.NativeID = s.dec.SessionID
		}
		if derr != nil {
			s.em.Emit(agent.Notice(turn, "warn", "decode_error", derr.Error()))
		} else {
			s.em.Emit(evs...)
		}
		s.mu.Unlock()
		if derr != nil {
			fmt.Fprintf(s.log, "solax: %v\n", derr)
		}
	}
	code, _ := p.Wait()

	s.mu.Lock()
	if s.gen != gen {
		s.mu.Unlock()
		return
	}
	wasInterrupted := s.interruptSent
	closing := s.closing
	if wasInterrupted && !closing {
		evs := s.dec.AbortTurn("")
		s.dec.ResetProcess()
		s.p, s.w = nil, nil
		s.em.Emit(evs...)
		s.mu.Unlock()
		return
	}
	var tail []ir.Event
	if s.dec.Busy() {
		tail = append(tail, s.dec.AbortTurn("agent process exited")...)
	}
	ref := s.ref
	s.p, s.w = nil, nil
	s.closing = true
	reason := proc.LastLine(p.StderrTail())
	s.em.Emit(append(tail, agent.SessionExited(ref, code, reason))...)
	s.em.Close()
	s.mu.Unlock()
}

func prepareRoleDir(sessionPath string, spec agent.SessionSpec) (roleDir, tempDir string, err error) {
	instr := strings.TrimSpace(spec.Instructions + pluginSkillsText(spec.Plugin))
	if instr == "" && spec.Plugin == "" {
		return "", "", nil
	}
	if sessionPath != "" {
		roleDir = filepath.Join(sessionPath, "overlay")
	} else {
		tempDir, err = os.MkdirTemp("", "solax-agy-*")
		if err != nil {
			return "", "", err
		}
		roleDir = tempDir
	}
	if err := os.MkdirAll(roleDir, 0o700); err != nil {
		if tempDir != "" {
			_ = os.RemoveAll(tempDir)
		}
		return "", "", err
	}
	if spec.Plugin != "" {
		srcSkills := filepath.Join(spec.Plugin, "skills")
		dstSkills := filepath.Join(roleDir, ".agents", "skills")
		_ = copyDir(srcSkills, dstSkills)
	}
	if instr != "" {
		if err := os.WriteFile(filepath.Join(roleDir, "AGENTS.md"), []byte(instr+"\n"), 0o600); err != nil {
			if tempDir != "" {
				_ = os.RemoveAll(tempDir)
			}
			return "", "", err
		}
	}
	return roleDir, tempDir, nil
}

func pluginSkillsText(plugin string) string {
	if plugin == "" {
		return ""
	}
	files, _ := filepath.Glob(filepath.Join(plugin, "skills", "*", "SKILL.md"))
	sort.Strings(files)
	var b strings.Builder
	for _, f := range files {
		text, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		fmt.Fprintf(&b, "\n\n# Skill %s\n\nThe files of this skill are in %s. Read them when the skill tells you to.\n\n%s",
			filepath.Base(filepath.Dir(f)), filepath.Dir(f), strings.TrimSpace(string(text)))
	}
	return b.String()
}

func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o600)
	})
}
