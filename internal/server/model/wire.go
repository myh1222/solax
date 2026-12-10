package model

import (
	"encoding/json"

	"github.com/austiecodes/solax/pkg/protocol"
)

type (
	TaskState     = protocol.TaskState
	WorkflowState = protocol.WorkflowState
	StepState     = protocol.StepState
	MachineState  = protocol.MachineState
)

const (
	TaskQueued    = protocol.TaskQueued
	TaskRunning   = protocol.TaskRunning
	TaskDone      = protocol.TaskDone
	TaskFailed    = protocol.TaskFailed
	TaskCancelled = protocol.TaskCancelled

	WorkflowRunning   = protocol.WorkflowRunning
	WorkflowWaiting   = protocol.WorkflowWaiting
	WorkflowDone      = protocol.WorkflowDone
	WorkflowFailed    = protocol.WorkflowFailed
	WorkflowCancelled = protocol.WorkflowCancelled

	StepPending = protocol.StepPending
	StepDone    = protocol.StepDone
	StepFailed  = protocol.StepFailed

	MachinePending  = protocol.MachinePending
	MachineApproved = protocol.MachineApproved
	MachineRevoked  = protocol.MachineRevoked
)

func WireTask(j Task, agentName, projectName string) protocol.Task {
	return protocol.Task{
		ID: string(j.ID), Number: j.Number, Agent: agentName, AgentID: string(j.AgentID), Project: projectName, ProjectID: string(j.ProjectID), SessionID: string(j.SessionID),
		RequestedBy: string(j.RequestedBy), TurnBy: string(j.TurnBy), WorkflowID: string(j.WorkflowID), ChatID: string(j.ChatID), Title: j.Title, Prompt: j.Prompt, State: j.State,
		Result: j.Result, Error: j.Error, CreatedAt: j.CreatedAt, UpdatedAt: j.UpdatedAt,
	}
}

func WireChat(c Chat, busy bool) protocol.Chat {
	return protocol.Chat{
		ID: string(c.ID), SessionID: string(c.SessionID), Title: c.Title, Busy: busy,
		CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt,
	}
}

func WireMessage(m Message) protocol.Message {
	return protocol.Message{
		ID: string(m.ID), ChatID: string(m.ChatID), Seq: m.Seq, Author: protocol.Author{Kind: string(m.Author.Kind), ID: string(m.Author.ID)},
		Kind: string(m.Kind), Text: m.Text, CreatedAt: m.CreatedAt,
	}
}

func WirePendingInput(in Input) protocol.PendingInput {
	state := protocol.InputQueued
	if in.Sent {
		state = protocol.InputSteering
	}
	return protocol.PendingInput{
		ID: string(in.ID), SessionID: string(in.SessionID), Mode: in.Mode, State: state,
		Author: string(in.Author), MessageID: string(in.MessageID), Text: in.Text, CreatedAt: in.CreatedAt,
	}
}

func WireWorkflow(w Workflow, steps []WorkflowStep, full bool) protocol.Workflow {
	out := protocol.Workflow{
		ID: string(w.ID), Name: w.Name, Title: w.Title, RequestedBy: string(w.RequestedBy), ResumeFrom: string(w.ResumeFrom),
		State: w.State, Error: w.Error, Logs: w.Logs, CreatedAt: w.CreatedAt, UpdatedAt: w.UpdatedAt,
	}
	if w.Result != "" {
		out.Result = json.RawMessage(w.Result)
	}
	if full {
		out.Source = w.Source
		_ = json.Unmarshal([]byte(w.MetaJSON), &out.Meta)
		for _, s := range steps {
			ws := protocol.WorkflowStep{
				Key: s.Key, Seq: s.Seq, Kind: s.Kind, Target: s.TargetID, Phase: s.Phase, Label: s.Label,
				Loop: s.Loop, Round: s.Round, MaxRounds: s.MaxRounds, State: s.State,
				CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt,
			}
			if s.OutputJSON != "" {
				ws.Output = json.RawMessage(s.OutputJSON)
			}
			out.Steps = append(out.Steps, ws)
		}
	}
	return out
}

func WireSaved(s SavedWorkflow, full bool) protocol.SavedWorkflow {
	out := protocol.SavedWorkflow{Name: s.Name, Description: s.Description, UpdatedAt: s.UpdatedAt}
	_ = json.Unmarshal([]byte(s.MetaJSON), &out.Meta)
	if full {
		out.Source = s.Source
	}
	return out
}
