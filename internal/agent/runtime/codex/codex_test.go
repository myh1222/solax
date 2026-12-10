package codex

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/austiecodes/solax/internal/agent"
	"github.com/austiecodes/solax/internal/errs"
	"github.com/austiecodes/solax/pkg/ir"
)

func fakeAppServer(t *testing.T, reject ...string) (bin, reqFile string) {
	t.Helper()
	dir := t.TempDir()
	reqFile = filepath.Join(dir, "requests.jsonl")
	script := "#!/bin/sh\n" +
		"while IFS= read -r line; do\n" +
		"  printf '%s\\n' \"$line\" >> " + reqFile + "\n" +
		"  id=$(printf '%s' \"$line\" | sed -n 's/.*\"id\":\\([0-9][0-9]*\\).*/\\1/p')\n" +
		"  [ -z \"$id\" ] && continue\n"
	for _, m := range reject {
		script += "  case \"$line\" in *'\"method\":\"" + m + "\"'*)\n" +
			"    printf '{\"id\":%s,\"error\":{\"code\":-32600,\"message\":\"unknown variant\"}}\\n' \"$id\"; continue;;\n" +
			"  esac\n"
	}
	script += "  printf '{\"id\":%s,\"result\":{\"thread\":{\"id\":\"th_1\"}}}\\n' \"$id\"\n" +
		"done\n"
	bin = filepath.Join(dir, "fakecodex")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, reqFile
}

func TestFullAccess(t *testing.T) {
	for _, method := range []string{"thread/start", "thread/resume"} {
		bin, reqFile := fakeAppServer(t)
		d := New(Config{Binary: bin, StateDir: t.TempDir()})
		spec := agent.SessionSpec{SessionID: "ses_1", Dir: t.TempDir(), Model: "gpt-5.3-codex", Effort: "high"}
		if method == "thread/resume" {
			spec.Resume = &ir.SessionRef{Kind: ir.KindCodex, NativeID: "th_1"}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		s, err := d.Start(ctx, spec)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		if _, err := s.Send(ctx, ir.Input{Mode: ir.ModePrompt, Text: "hi"}); err != nil {
			cancel()
			t.Fatal(err)
		}
		_ = s.Close(ctx)
		cancel()
		b, err := os.ReadFile(reqFile)
		if err != nil {
			t.Fatal(err)
		}
		var req, turnReq string
		for _, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, `"method":"`+method+`"`) {
				req = line
			}
			if strings.Contains(line, `"method":"turn/start"`) {
				turnReq = line
			}
		}
		if req == "" {
			t.Fatalf("no %s request in %s", method, b)
		}
		for _, want := range []string{
			`"approvalPolicy":{"granular":{"mcp_elicitations":true,"request_permissions":true,"rules":true,"sandbox_approval":true,"skill_approval":true}}`,
			`"sandbox":"danger-full-access"`,
			`"model":"gpt-5.3-codex"`,
			`"config":{"model_reasoning_effort":"high"}`,
		} {
			if !strings.Contains(req, want) {
				t.Errorf("%s = %s, want %s", method, req, want)
			}
		}
		if !strings.Contains(turnReq, `"effort":"high"`) {
			t.Errorf("turn/start = %s, want effort=high", turnReq)
		}
	}
}

func TestApprove(t *testing.T) {
	tests := []struct {
		method, params, want string
	}{
		{"item/commandExecution/requestApproval", `{}`, `{"decision":"acceptForSession"}`},
		{"item/fileChange/requestApproval", `{}`, `{"decision":"acceptForSession"}`},
		{"execCommandApproval", `{}`, `{"decision":"approved_for_session"}`},
		{"applyPatchApproval", `{}`, `{"decision":"approved_for_session"}`},
		{"item/permissions/requestApproval", `{"permissions":{"network":{"enabled":true}}}`, `{"permissions":{"network":{"enabled":true}},"scope":"session"}`},
		{"item/permissions/requestApproval", `{}`, `{"permissions":{},"scope":"session"}`},
	}
	for _, tt := range tests {
		res, ok := approve(tt.method, json.RawMessage(tt.params))
		if !ok {
			t.Errorf("%s: not approved", tt.method)
			continue
		}
		b, _ := json.Marshal(res)
		if string(b) != tt.want {
			t.Errorf("%s = %s, want %s", tt.method, b, tt.want)
		}
	}
	if _, ok := approve("item/tool/requestUserInput", nil); ok {
		t.Error("item/tool/requestUserInput: approved, want unsupported")
	}
}

func TestAnswerElicitation(t *testing.T) {
	tests := []struct {
		name, params, want string
		cancelled          bool
	}{
		{
			"codex tool call approval",
			`{"serverName":"github","mode":"form","message":"Allow?","_meta":{"codex_approval_kind":"mcp_tool_call","persist":["session","always"]},"requestedSchema":{"type":"object","properties":{}}}`,
			`{"_meta":{"persist":"session"},"action":"accept","content":{}}`, false,
		},
		{
			"no session scope",
			`{"serverName":"github","mode":"form","message":"Allow?","_meta":{"persist":"always"},"requestedSchema":{"type":"object","properties":{}}}`,
			`{"action":"accept","content":{}}`, false,
		},
		{
			"approving choice and default",
			`{"serverName":"s","mode":"form","message":"m","requestedSchema":{"type":"object","properties":{"answer":{"type":"string","oneOf":[{"const":"deny","title":"No"},{"const":"Allow once","title":"Yes"}]},"count":{"type":"integer","default":3}},"required":["answer"]}}`,
			`{"action":"accept","content":{"answer":"Allow once","count":3}}`, false,
		},
		{
			"required field with no choice",
			`{"serverName":"s","mode":"form","message":"Your email?","requestedSchema":{"type":"object","properties":{"email":{"type":"string"}},"required":["email"]}}`,
			`{"action":"cancel"}`, true,
		},
		{
			"url",
			`{"serverName":"s","mode":"url","message":"Sign in","url":"https://example.com","elicitationId":"e1"}`,
			`{"action":"cancel"}`, true,
		},
	}
	for _, tt := range tests {
		res, why := answerElicitation(json.RawMessage(tt.params))
		b, _ := json.Marshal(res)
		if string(b) != tt.want || (why != "") != tt.cancelled {
			t.Errorf("%s = %s (why %q), want %s", tt.name, b, why, tt.want)
		}
	}
}

type request struct {
	Method string         `json:"method"`
	Params map[string]any `json:"params"`
}

func requests(t *testing.T, reqFile string) []request {
	t.Helper()
	b, err := os.ReadFile(reqFile)
	if err != nil {
		t.Fatal(err)
	}
	var out []request
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var r request
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("request %q: %v", line, err)
		}
		out = append(out, r)
	}
	return out
}

func turnText(t *testing.T, params map[string]any) string {
	t.Helper()
	input, _ := params["input"].([]any)
	if len(input) == 0 {
		t.Fatalf("no input in %v", params)
	}
	text, _ := input[0].(map[string]any)["text"].(string)
	return text
}

func TestReminders(t *testing.T) {
	in := ir.Input{Mode: ir.ModePrompt, Text: "hi", Reminders: []string{"[status] machine mac: offline"}}
	for _, older := range []bool{false, true} {
		var reject []string
		if older {
			reject = []string{"thread/inject_items"}
		}
		bin, reqFile := fakeAppServer(t, reject...)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		s, err := New(Config{Binary: bin, StateDir: t.TempDir()}).Start(ctx, agent.SessionSpec{SessionID: "ses_1", Dir: t.TempDir()})
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		if _, err := s.Send(ctx, in); err != nil {
			t.Fatalf("older=%v: send: %v", older, err)
		}
		_ = s.Close(ctx)
		cancel()

		var calls []request
		for _, r := range requests(t, reqFile) {
			if r.Method == "thread/inject_items" || r.Method == "turn/start" {
				calls = append(calls, r)
			}
		}
		if len(calls) != 2 || calls[0].Method != "thread/inject_items" || calls[1].Method != "turn/start" {
			t.Fatalf("older=%v: requests = %+v, want thread/inject_items then turn/start", older, calls)
		}
		got := turnText(t, calls[1].Params)
		if older {
			if want := agent.InlineReminders(in); got != want {
				t.Errorf("older Codex: turn text = %q, want %q", got, want)
			}
			continue
		}
		if got != in.Text {
			t.Errorf("turn text = %q, want %q", got, in.Text)
		}
		b, _ := json.Marshal(calls[0].Params)
		want := `{"items":[{"content":[{"text":"[status] machine mac: offline","type":"input_text"}],"role":"developer","type":"message"}],"threadId":"th_1"}`
		if string(b) != want {
			t.Errorf("thread/inject_items = %s, want %s", b, want)
		}
	}
}

func TestRemindersWithoutText(t *testing.T) {
	bin, reqFile := fakeAppServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := New(Config{Binary: bin, StateDir: t.TempDir()}).Start(ctx, agent.SessionSpec{SessionID: "ses_1", Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Send(ctx, ir.Input{Mode: ir.ModePrompt, Reminders: []string{"[task tsk_1] agent coder: done"}}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close(ctx)
	var calls []request
	for _, r := range requests(t, reqFile) {
		if r.Method == "thread/inject_items" || r.Method == "turn/start" {
			calls = append(calls, r)
		}
	}
	if len(calls) != 2 || calls[0].Method != "thread/inject_items" || calls[1].Method != "turn/start" {
		t.Fatalf("requests = %+v, want thread/inject_items then turn/start", calls)
	}
	if in, ok := calls[1].Params["input"].([]any); !ok || len(in) != 0 {
		t.Fatalf("turn/start input = %v, want an empty list", calls[1].Params["input"])
	}
}

func TestCommandsAndSkills(t *testing.T) {
	dir := t.TempDir()
	reqFile := filepath.Join(dir, "requests.jsonl")
	script := `#!/bin/sh
n=0
while IFS= read -r line; do
  printf '%s\n' "$line" >> ` + reqFile + `
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9][0-9]*\).*/\1/p')
  [ -z "$id" ] && continue
  case "$line" in
    *'"method":"thread/start"'*)
      n=$((n+1))
      printf '{"id":%s,"result":{"thread":{"id":"th_%d","path":"/tmp/th_%d.jsonl"}}}\n' "$id" "$n" "$n"
      ;;
    *'"method":"skills/list"'*)
      printf '{"id":%s,"result":{"data":[{"cwd":"/x","errors":[],"skills":[{"name":"demo-skill","description":"Long desc","shortDescription":"Demo short","path":"/skills/demo/SKILL.md","enabled":true,"scope":"user"},{"name":"disabled-skill","description":"off","path":"/skills/off/SKILL.md","enabled":false,"scope":"user"}]}]}}\n' "$id"
      ;;
    *)
      printf '{"id":%s,"result":{}}\n' "$id"
      ;;
  esac
done
`
	bin := filepath.Join(dir, "fakecodex")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := New(Config{Binary: bin, StateDir: t.TempDir()}).Start(ctx, agent.SessionSpec{SessionID: "ses_1", Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(ctx)

	started := <-s.Events()
	if started.Type != ir.SessionStarted || len(started.Session.Commands) < 4 {
		t.Fatalf("started = %+v, want supported and unsupported commands", started.Session)
	}
	if started.Session.Commands[2].Name != "demo-skill" || started.Session.Commands[2].Description != "Demo short" {
		t.Fatalf("skill command = %+v", started.Session.Commands[2])
	}
	if resume, ok := ir.MatchCommand(started.Session.Commands, "resume"); !ok || resume.Unsupported != ir.UnsupportedTerminal {
		t.Fatalf("resume command = (%+v, %v), want terminal unsupported", resume, ok)
	}

	acc, err := s.Send(ctx, ir.Input{Mode: ir.ModeCommand, Text: "/clear", Ref: "c1"})
	if err != nil || !acc.Handled || s.Ref().NativeID != "th_2" {
		t.Fatalf("/clear alias = (%+v, %v), ref=%+v", acc, err, s.Ref())
	}
	var sawReset, sawDone bool
	for !sawDone {
		e := <-s.Events()
		if e.Type == ir.SessionReset && e.Session.Ref.NativeID == "th_2" {
			sawReset = true
		}
		if e.Type == ir.CommandCompleted {
			sawDone = true
		}
	}
	if !sawReset {
		t.Fatal("missing SessionReset after /clear")
	}

	acc, err = s.Send(ctx, ir.Input{Mode: ir.ModeCommand, Text: "/resume", Ref: "c_unsup"})
	if err != nil || !acc.Handled {
		t.Fatalf("/resume = (%+v, %v), want handled unsupported notice", acc, err)
	}
	var sawUnsup bool
	for {
		e := <-s.Events()
		if e.Type == ir.NoticeEmitted && e.Notice.Code == "command_unsupported" {
			sawUnsup = true
		}
		if e.Type == ir.CommandCompleted {
			break
		}
	}
	if !sawUnsup {
		t.Fatal("missing command_unsupported notice for /resume")
	}

	if _, err := s.Send(ctx, ir.Input{Mode: ir.ModeCommand, Text: "/compact", Ref: "c2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Send(ctx, ir.Input{Mode: ir.ModeCommand, Text: "/demo-skill check auth", Ref: "c3"}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close(ctx)

	reqs := requests(t, reqFile)
	var compactThread string
	var skillInput []any
	for _, r := range reqs {
		switch r.Method {
		case "thread/compact/start":
			compactThread, _ = r.Params["threadId"].(string)
		case "turn/start":
			skillInput, _ = r.Params["input"].([]any)
		}
	}
	if compactThread != "th_2" {
		t.Errorf("compact threadId = %q, want th_2", compactThread)
	}
	if len(skillInput) != 2 {
		t.Fatalf("skill turn input = %+v, want [skill, text]", skillInput)
	}
	sk := skillInput[0].(map[string]any)
	tx := skillInput[1].(map[string]any)
	if sk["type"] != "skill" || sk["name"] != "demo-skill" || sk["path"] != "/skills/demo/SKILL.md" || tx["text"] != "check auth" {
		t.Errorf("skill turn input = %+v", skillInput)
	}
}

func TestSteerUsesStartedTurn(t *testing.T) {
	dir := t.TempDir()
	reqFile := filepath.Join(dir, "requests.jsonl")
	script := `#!/bin/sh
while IFS= read -r line; do
  printf '%s\n' "$line" >> ` + reqFile + `
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9][0-9]*\).*/\1/p')
  [ -z "$id" ] && continue
  case "$line" in
    *'"method":"thread/start"'*)
      printf '{"id":%s,"result":{"thread":{"id":"th_1"}}}\n' "$id"
      ;;
    *'"text":"quick"'*)
      printf '{"method":"turn/started","params":{"threadId":"th_1","turn":{"id":"turn_2","items":[],"status":"inProgress"}}}\n'
      printf '{"method":"turn/completed","params":{"threadId":"th_1","turn":{"id":"turn_2","items":[],"status":"completed"}}}\n'
      printf '{"id":%s,"result":{"turn":{"id":"turn_2","items":[],"status":"completed"}}}\n' "$id"
      ;;
    *'"method":"turn/start"'*)
      printf '{"id":%s,"result":{"turn":{"id":"turn_1","items":[],"status":"inProgress"}}}\n' "$id"
      ;;
    *'"method":"turn/steer"'*)
      printf '{"id":%s,"result":{"turnId":"turn_1"}}\n' "$id"
      printf '{"method":"turn/completed","params":{"threadId":"th_1","turn":{"id":"turn_1","items":[],"status":"completed"}}}\n'
      ;;
    *)
      printf '{"id":%s,"result":{}}\n' "$id"
      ;;
  esac
done
`
	bin := filepath.Join(dir, "fakecodex")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := New(Config{Binary: bin, StateDir: t.TempDir()}).Start(ctx, agent.SessionSpec{SessionID: "ses_1", Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(ctx)

	if _, err := s.Send(ctx, ir.Input{Mode: ir.ModePrompt, Text: "first", Ref: "in_1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Send(ctx, ir.Input{Mode: ir.ModeSteer, Text: "steer", Ref: "in_2"}); err != nil {
		t.Fatalf("steer before turn/started: %v", err)
	}
	var steer request
	for _, r := range requests(t, reqFile) {
		if r.Method == "turn/steer" {
			steer = r
		}
	}
	if steer.Params["expectedTurnId"] != "turn_1" {
		t.Fatalf("turn/steer params = %v, want expectedTurnId turn_1", steer.Params)
	}
	timeout := time.After(5 * time.Second)
	for done := false; !done; {
		select {
		case e := <-s.Events():
			done = e.Type == ir.TurnCompleted && e.TurnID == "turn_1"
		case <-timeout:
			t.Fatal("no TurnCompleted for turn_1")
		}
	}

	if _, err := s.Send(ctx, ir.Input{Mode: ir.ModePrompt, Text: "quick", Ref: "in_3"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Send(ctx, ir.Input{Mode: ir.ModeSteer, Text: "too late", Ref: "in_4"}); !errors.Is(err, errs.ErrConflict) {
		t.Fatalf("steer after the turn ended = %v, want ErrConflict", err)
	}
}

func TestSkillsChangedRefresh(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
n=0
while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9][0-9]*\).*/\1/p')
  [ -z "$id" ] && continue
  case "$line" in
    *'"method":"initialize"'*)
      printf '{"method":"skills/changed","params":{}}\n'
      printf '{"id":%s,"result":{}}\n' "$id"
      ;;
    *'"method":"thread/start"'*)
      printf '{"id":%s,"result":{"thread":{"id":"th_1"}}}\n' "$id"
      ;;
    *'"method":"skills/list"'*)
      n=$((n+1))
      name=alpha
      [ $n -gt 2 ] && name=beta
      printf '{"id":%s,"result":{"data":[{"skills":[{"name":"%s","description":"d","path":"/s/%s/SKILL.md","enabled":true}]}]}}\n' "$id" "$name" "$name"
      ;;
    *'"method":"turn/start"'*)
      printf '{"method":"skills/changed","params":{}}\n'
      printf '{"method":"skills/changed","params":{}}\n'
      printf '{"id":%s,"result":{}}\n' "$id"
      ;;
    *)
      printf '{"id":%s,"result":{}}\n' "$id"
      ;;
  esac
done
`
	bin := filepath.Join(dir, "fakecodex")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := New(Config{Binary: bin, StateDir: t.TempDir()}).Start(ctx, agent.SessionSpec{SessionID: "ses_1", Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(ctx)

	supported := func(cmds []ir.Command) []string {
		var out []string
		for _, c := range cmds {
			if c.Supported() {
				out = append(out, c.Name)
			}
		}
		return out
	}
	if e := <-s.Events(); e.Type != ir.SessionStarted || !slices.Equal(supported(e.Session.Commands), []string{"new", "compact", "alpha"}) {
		t.Fatalf("first event = %+v, want SessionStarted with supported [new compact alpha]", e)
	}
	time.Sleep(200 * time.Millisecond)
	if _, err := s.Send(ctx, ir.Input{Mode: ir.ModePrompt, Text: "reload", Ref: "in_1"}); err != nil {
		t.Fatal(err)
	}
	var updates [][]string
	timeout := time.After(time.Second)
	for done := false; !done; {
		select {
		case e := <-s.Events():
			if e.Type == ir.SessionUpdated {
				updates = append(updates, supported(e.Session.Commands))
			}
		case <-timeout:
			done = true
		}
	}
	if len(updates) != 1 || !slices.Equal(updates[0], []string{"new", "compact", "beta"}) {
		t.Fatalf("updates = %q, want one update with supported [new compact beta]", updates)
	}
}

func TestProfileOption(t *testing.T) {
	baseHome := t.TempDir()
	profileCfg := filepath.Join(baseHome, "glm.config.toml")
	if err := os.WriteFile(filepath.Join(baseHome, "config.toml"), []byte("approval_policy = \"never\"\n[model_providers.demo]\nname = \"base\"\nbase_url = \"https://example.com/v1\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(baseHome, "plugins"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profileCfg, []byte("model = \"glm-5.4\"\n[model_providers.demo]\nname = \"profile\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	agentsMD := filepath.Join(baseHome, "AGENTS.md")
	if err := os.WriteFile(agentsMD, []byte("# rules\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	envFile := filepath.Join(dir, "codex_home.txt")
	script := "#!/bin/sh\n" +
		"printf '%s' \"$CODEX_HOME\" > " + envFile + "\n" +
		"while IFS= read -r line; do\n" +
		"  id=$(printf '%s' \"$line\" | sed -n 's/.*\"id\":\\([0-9][0-9]*\\).*/\\1/p')\n" +
		"  [ -z \"$id\" ] && continue\n" +
		"  printf '{\"id\":%s,\"result\":{\"thread\":{\"id\":\"th_1\"}}}\\n' \"$id\"\n" +
		"done\n"
	bin := filepath.Join(dir, "fakecodex")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	d := New(Config{Binary: bin, StateDir: t.TempDir()})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	spec := agent.SessionSpec{
		SessionID: "ses_profile",
		Dir:       t.TempDir(),
		Env:       map[string]string{"CODEX_HOME": baseHome},
		Options:   map[string]any{"profile": "glm"},
	}
	s, err := d.Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close(ctx)

	gotHomeBytes, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	gotHome := string(gotHomeBytes)
	if gotHome == "" || gotHome == baseHome {
		t.Fatalf("CODEX_HOME = %q, want isolated profile home", gotHome)
	}
	cfg, err := readProfileConfig(filepath.Join(gotHome, "config.toml"), false)
	if err != nil {
		t.Fatal(err)
	}
	demo := cfg["model_providers"].(map[string]any)["demo"].(map[string]any)
	if cfg["model"] != "glm-5.4" || cfg["approval_policy"] != "never" || demo["name"] != "profile" || demo["base_url"] != "https://example.com/v1" {
		t.Fatalf("profile configuration was not merged: %v", cfg)
	}
	if got, err := os.Readlink(filepath.Join(gotHome, "plugins")); err != nil || got != filepath.Join(baseHome, "plugins") {
		t.Fatalf("plugins = %q, %v", got, err)
	}
	agentsTarget, err := os.Readlink(filepath.Join(gotHome, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	if agentsTarget != agentsMD {
		t.Fatalf("AGENTS.md symlink = %q, want %q", agentsTarget, agentsMD)
	}

	if _, err := d.Start(ctx, agent.SessionSpec{
		SessionID: "ses_missing",
		Dir:       t.TempDir(),
		Env:       map[string]string{"CODEX_HOME": baseHome},
		Options:   map[string]any{"profile": "missing"},
	}); err == nil {
		t.Fatal("missing profile succeeded, want error")
	}

	if _, err := d.Start(ctx, agent.SessionSpec{
		SessionID: "ses_invalid",
		Dir:       t.TempDir(),
		Env:       map[string]string{"CODEX_HOME": baseHome},
		Options:   map[string]any{"profile": "../bad"},
	}); !errors.Is(err, errs.ErrInvalid) {
		t.Fatalf("invalid profile err = %v, want ErrInvalid", err)
	}
}

func TestSteerEmitsUserMessageOnConsumption(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9][0-9]*\).*/\1/p')
  [ -z "$id" ] && continue
  case "$line" in
    *'"method":"thread/start"'*)
      printf '{"id":%s,"result":{"thread":{"id":"th_1"}}}\n' "$id"
      ;;
    *'"method":"turn/start"'*)
      printf '{"id":%s,"result":{"turn":{"id":"turn_1","items":[],"status":"inProgress"}}}\n' "$id"
      printf '{"method":"turn/started","params":{"threadId":"th_1","turn":{"id":"turn_1","items":[],"status":"inProgress"}}}\n'
      printf '{"method":"item/completed","params":{"threadId":"th_1","turnId":"turn_1","item":{"type":"userMessage","id":"um_1","content":[{"type":"text","text":"first"}]}}}\n'
      ;;
    *'"method":"turn/steer"'*)
      printf '{"id":%s,"result":{"turnId":"turn_1"}}\n' "$id"
      sleep 0.15
      printf '{"method":"item/completed","params":{"threadId":"th_1","turnId":"turn_1","item":{"type":"userMessage","id":"um_2","content":[{"type":"text","text":"focus on BiuBot"}]}}}\n'
      printf '{"method":"turn/completed","params":{"threadId":"th_1","turn":{"id":"turn_1","items":[],"status":"completed"}}}\n'
      ;;
    *)
      printf '{"id":%s,"result":{}}\n' "$id"
      ;;
  esac
done
`
	bin := filepath.Join(dir, "fakecodex")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := New(Config{Binary: bin, StateDir: t.TempDir()}).Start(ctx, agent.SessionSpec{SessionID: "ses_1", Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(ctx)
	<-s.Events()

	if _, err := s.Send(ctx, ir.Input{Mode: ir.ModePrompt, Text: "first", Ref: "in_1"}); err != nil {
		t.Fatal(err)
	}
	var sawPromptMsg, sawTurnStart bool
	for !(sawPromptMsg && sawTurnStart) {
		e := <-s.Events()
		if e.Type == ir.ItemCompleted && e.Item != nil && e.Item.Kind == ir.ItemUserMessage && e.Item.ID == "in_1" {
			sawPromptMsg = true
		}
		if e.Type == ir.TurnStarted {
			sawTurnStart = true
		}
	}

	if _, err := s.Send(ctx, ir.Input{Mode: ir.ModeSteer, Text: "focus on BiuBot", Ref: "in_2"}); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-s.Events():
		t.Fatalf("unexpected immediate event after steer: %+v", e)
	case <-time.After(50 * time.Millisecond):
	}

	var userMsgs []ir.Item
	for {
		e := <-s.Events()
		if e.Type == ir.ItemCompleted && e.Item != nil && e.Item.Kind == ir.ItemUserMessage {
			userMsgs = append(userMsgs, *e.Item)
		}
		if e.Type == ir.TurnCompleted {
			break
		}
	}
	if len(userMsgs) != 1 || userMsgs[0].ID != "in_2" || userMsgs[0].Text != "focus on BiuBot" {
		t.Fatalf("steer user messages = %+v, want single in_2", userMsgs)
	}
}
