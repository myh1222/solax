package agy

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/austiecodes/solax/internal/agent"
	"github.com/austiecodes/solax/pkg/ir"
)

type Decoder struct {
	Kind      ir.Kind
	SessionID string

	model       string
	cmds        []ir.Command
	turns       int
	turn        string
	inputs      []queuedInput
	read        bool
	interrupted bool
	cumUsage    usageCounts

	started map[int]bool
	texts   map[int]string
	tools   map[int]*ir.ToolCall
}

type queuedInput struct {
	id, text string
}

type usageCounts struct {
	InputTokens     int64 `json:"input_tokens"`
	OutputTokens    int64 `json:"output_tokens"`
	ThinkingTokens  int64 `json:"thinking_tokens"`
	CacheReadTokens int64 `json:"cache_read_tokens"`
	TotalTokens     int64 `json:"total_tokens"`
}

func NewDecoder() *Decoder {
	return &Decoder{
		Kind:    ir.KindAgy,
		cmds:    ir.MergeCommands(builtinCommands, terminalCommands),
		started: map[int]bool{},
		texts:   map[int]string{},
		tools:   map[int]*ir.ToolCall{},
	}
}

func (d *Decoder) Commands() []ir.Command { return slices.Clone(d.cmds) }

func (d *Decoder) Model() string { return d.model }

func (d *Decoder) NoteInput(id, text string) {
	d.inputs = append(d.inputs, queuedInput{id: id, text: text})
}

func (d *Decoder) Interrupted() { d.interrupted = true }

func (d *Decoder) Busy() bool { return d.turn != "" || len(d.inputs) > 0 }

func (d *Decoder) TurnID() string { return d.turn }

func (d *Decoder) AbortTurn(reason string) []ir.Event {
	var out []ir.Event
	if d.turn == "" && len(d.inputs) > 0 {
		in := d.inputs[0]
		d.inputs = d.inputs[1:]
		d.read = true
		out = append(out, agent.ItemCompleted("", ir.Item{ID: in.id, Kind: ir.ItemUserMessage, Text: in.text}))
		out = append(out, d.open()...)
	}
	if d.turn == "" {
		d.interrupted = false
		return out
	}
	for idx, call := range d.tools {
		out = append(out, agent.ItemCompleted(d.turn, ir.Item{
			ID: d.stepID(idx), Kind: ir.ItemToolCall, Status: ir.StatusInterrupted, Tool: call,
		}))
	}
	status := ir.TurnFailed
	if d.interrupted {
		status = ir.TurnInterrupted
		reason = ""
	}
	out = append(out, agent.TurnCompleted(d.turn, status, reason, nil))
	d.resetTurn()
	return out
}

func (d *Decoder) ResetProcess() {
	d.inputs = nil
	d.cumUsage = usageCounts{}
	d.resetTurn()
}

func (d *Decoder) resetTurn() {
	d.turn = ""
	d.interrupted = false
	d.read = false
	clear(d.started)
	clear(d.texts)
	clear(d.tools)
}

type record struct {
	Event          string      `json:"event"`
	ConversationID string      `json:"conversation_id"`
	Init           *initInfo   `json:"init"`
	StepUpdate     *stepUpdate `json:"step_update"`
	Result         *resultInfo `json:"result"`
}

type initInfo struct {
	Cwd            string   `json:"cwd"`
	Model          string   `json:"model"`
	Agent          string   `json:"agent"`
	Tools          []string `json:"tools"`
	PermissionMode string   `json:"permission_mode"`
}

type stepUpdate struct {
	ConversationID string          `json:"conversation_id"`
	StepIndex      int             `json:"step_index"`
	State          string          `json:"state"`
	StepType       string          `json:"step_type"`
	ToolName       string          `json:"tool_name"`
	TextDelta      string          `json:"text_delta"`
	Usage          *usageCounts    `json:"usage"`
	ToolInfo       *toolInfo       `json:"tool_info"`
	SubagentInfo   json.RawMessage `json:"subagent_info"`
}

type toolInfo struct {
	Name       string          `json:"name"`
	Parameters json.RawMessage `json:"parameters"`
	Output     string          `json:"output"`
	Error      *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

type resultInfo struct {
	ConversationID string       `json:"conversation_id"`
	Status         string       `json:"status"`
	Response       string       `json:"response"`
	Error          string       `json:"error"`
	NumTurns       int          `json:"num_turns"`
	Usage          *usageCounts `json:"usage"`
}

func (d *Decoder) Decode(rec []byte) ([]ir.Event, error) {
	var r record
	if err := json.Unmarshal(rec, &r); err != nil {
		return nil, fmt.Errorf("agy: decode: %w", err)
	}
	switch r.Event {
	case "init":
		return d.decodeInit(r), nil
	case "step_update":
		if r.StepUpdate == nil {
			return nil, nil
		}
		return d.decodeStep(*r.StepUpdate), nil
	case "result":
		if r.Result == nil {
			return nil, nil
		}
		return d.decodeResult(*r.Result), nil
	}
	return nil, nil
}

func (d *Decoder) ref() ir.SessionRef {
	return ir.SessionRef{Kind: d.Kind, NativeID: d.SessionID}
}

func (d *Decoder) updateSession(convID, model string) []ir.Event {
	changed := false
	if convID != "" && convID != d.SessionID {
		d.SessionID = convID
		changed = true
	}
	if model != "" && model != d.model {
		d.model = model
		changed = true
	}
	if !changed {
		return nil
	}
	return []ir.Event{agent.SessionUpdated(d.ref(), d.model, d.Commands())}
}

func (d *Decoder) decodeInit(r record) []ir.Event {
	model := ""
	if r.Init != nil {
		model = r.Init.Model
	}
	return d.updateSession(r.ConversationID, model)
}

func (d *Decoder) open() []ir.Event {
	if d.turn != "" {
		return nil
	}
	d.turns++
	d.turn = fmt.Sprintf("turn-%d", d.turns)
	cause := ir.CauseAuto
	if d.read {
		cause = ir.CauseInput
	}
	d.read = false
	return []ir.Event{agent.TurnStarted(d.turn, cause)}
}

func (d *Decoder) stepID(idx int) string {
	return fmt.Sprintf("turn-%d:step-%d", d.turns, idx)
}

func (d *Decoder) decodeStep(su stepUpdate) []ir.Event {
	out := d.updateSession(su.ConversationID, "")
	switch su.StepType {
	case "user_input":
		if len(d.inputs) > 0 {
			in := d.inputs[0]
			d.inputs = d.inputs[1:]
			d.read = true
			out = append(out, agent.ItemCompleted(d.turn, ir.Item{ID: in.id, Kind: ir.ItemUserMessage, Text: in.text}))
		}
		out = append(out, d.open()...)
		return out
	case "agent_response":
		return append(out, d.decodeTextStep(su, ir.ItemAgentMessage, "text")...)
	case "thinking", "thought", "reasoning":
		return append(out, d.decodeTextStep(su, ir.ItemReasoning, "reasoning")...)
	case "tool", "subagent":
		return append(out, d.decodeToolStep(su)...)
	default:
		if su.ToolInfo != nil || len(su.SubagentInfo) > 0 {
			return append(out, d.decodeToolStep(su)...)
		}
	}
	return out
}

func (d *Decoder) decodeTextStep(su stepUpdate, kind ir.ItemKind, deltaKind string) []ir.Event {
	out := d.open()
	id := d.stepID(su.StepIndex)
	d.texts[su.StepIndex] += su.TextDelta
	switch su.State {
	case "ACTIVE":
		if !d.started[su.StepIndex] {
			d.started[su.StepIndex] = true
			out = append(out, agent.ItemStarted(d.turn, ir.Item{ID: id, Kind: kind, Native: su.StepType}))
		}
		if su.TextDelta != "" {
			out = append(out, agent.ItemDelta(d.turn, id, deltaKind, su.TextDelta))
		}
	case "DONE":
		if d.started[su.StepIndex] && su.TextDelta != "" {
			out = append(out, agent.ItemDelta(d.turn, id, deltaKind, su.TextDelta))
		}
		text := strings.TrimSuffix(d.texts[su.StepIndex], "\n")
		delete(d.texts, su.StepIndex)
		delete(d.started, su.StepIndex)
		out = append(out, agent.ItemCompleted(d.turn, ir.Item{ID: id, Kind: kind, Text: text, Native: su.StepType}))
	}
	return out
}

func (d *Decoder) decodeToolStep(su stepUpdate) []ir.Event {
	out := d.open()
	id := d.stepID(su.StepIndex)
	call := d.buildToolCall(su)
	switch su.State {
	case "ACTIVE":
		d.tools[su.StepIndex] = call
		if !d.started[su.StepIndex] {
			d.started[su.StepIndex] = true
			out = append(out, agent.ItemStarted(d.turn, ir.Item{ID: id, Kind: ir.ItemToolCall, Tool: call, Native: su.StepType}))
		}
	case "DONE":
		delete(d.tools, su.StepIndex)
		delete(d.started, su.StepIndex)
		status := ir.StatusCompleted
		if su.ToolInfo != nil && su.ToolInfo.Error != nil {
			status = ir.StatusFailed
		}
		out = append(out, agent.ItemCompleted(d.turn, ir.Item{ID: id, Kind: ir.ItemToolCall, Status: status, Tool: call, Native: su.StepType}))
	}
	return out
}

func (d *Decoder) buildToolCall(su stepUpdate) *ir.ToolCall {
	var call ir.ToolCall
	if prev, ok := d.tools[su.StepIndex]; ok && prev != nil {
		call = *prev
	}
	name := su.ToolName
	if name == "" && su.ToolInfo != nil {
		name = su.ToolInfo.Name
	}
	if name == "" && len(su.SubagentInfo) > 0 {
		name = "invoke_subagent"
	}
	if name != "" {
		call.Name = name
		call.Class = agent.ClassOf(toolClass, name)
	}
	if len(su.SubagentInfo) > 0 && call.Class == "" {
		call.Class = ir.ToolSubagent
	}
	if call.Class == "" {
		call.Class = ir.ToolOther
	}
	if su.ToolInfo != nil {
		if len(su.ToolInfo.Parameters) > 0 && string(su.ToolInfo.Parameters) != "null" {
			call.Input = su.ToolInfo.Parameters
		}
		output := su.ToolInfo.Output
		if output == "" && su.ToolInfo.Error != nil {
			output = su.ToolInfo.Error.Message
		}
		if output != "" {
			call.Output = agent.CapOutput(output)
		}
	} else if len(su.SubagentInfo) > 0 && len(call.Input) == 0 {
		call.Input = su.SubagentInfo
	}
	return &call
}

func (d *Decoder) decodeResult(res resultInfo) []ir.Event {
	out := d.updateSession(res.ConversationID, "")
	if len(d.inputs) > 0 && d.turn == "" {
		in := d.inputs[0]
		d.inputs = d.inputs[1:]
		d.read = true
		out = append(out, agent.ItemCompleted("", ir.Item{ID: in.id, Kind: ir.ItemUserMessage, Text: in.text}))
	}
	out = append(out, d.open()...)
	for idx, call := range d.tools {
		out = append(out, agent.ItemCompleted(d.turn, ir.Item{
			ID: d.stepID(idx), Kind: ir.ItemToolCall, Status: ir.StatusInterrupted, Tool: call,
		}))
	}
	var u *ir.Usage
	if res.Usage != nil {
		u = d.turnUsage(*res.Usage)
		out = append(out, agent.UsageUpdated(d.turn, *u))
	}
	status := ir.TurnOK
	msg := ""
	switch {
	case d.interrupted || res.Status == "INTERRUPTED" || res.Status == "CANCELED":
		status = ir.TurnInterrupted
	case res.Status != "SUCCESS":
		status = ir.TurnFailed
		msg = res.Error
		if msg == "" {
			msg = strings.TrimSpace(res.Response)
		}
		if msg == "" {
			msg = res.Status
		}
	default:
		msg = strings.TrimSuffix(res.Response, "\n")
	}
	out = append(out, agent.TurnCompleted(d.turn, status, msg, u))
	d.resetTurn()
	return out
}

func (d *Decoder) turnUsage(cur usageCounts) *ir.Usage {
	inTok := cur.InputTokens - d.cumUsage.InputTokens
	outTok := cur.OutputTokens - d.cumUsage.OutputTokens
	cacheTok := cur.CacheReadTokens - d.cumUsage.CacheReadTokens
	if inTok < 0 || outTok < 0 || cacheTok < 0 {
		inTok, outTok, cacheTok = cur.InputTokens, cur.OutputTokens, cur.CacheReadTokens
	}
	d.cumUsage = cur
	return &ir.Usage{
		Input:     inTok,
		Output:    outTok,
		CacheRead: cacheTok,
	}
}
