package route

import (
	"net/url"
	"strings"
)

func Chat() string { return "/chat" }

const chatPrefix = "/chat/"

func ChatID(id string) string {
	if id == "" {
		return Chat()
	}
	return chatPrefix + url.PathEscape(id)
}

const taskPrefix = "/tasks/"

func Task(id string) string { return taskPrefix + url.PathEscape(id) }

func TaskID(path string) (string, bool) { return lastPart(path, taskPrefix) }

func Workflows() string { return "/workflows" }

const workflowPrefix = "/workflows/"

func Workflow(ref string) string { return workflowPrefix + url.PathEscape(ref) }

func WorkflowRef(path string) (string, bool) { return lastPart(path, workflowPrefix) }

func lastPart(path, prefix string) (string, bool) {
	part, ok := strings.CutPrefix(path, prefix)
	if !ok || part == "" || strings.Contains(part, "/") {
		return "", false
	}
	v, err := url.PathUnescape(part)
	if err != nil {
		return "", false
	}
	return v, true
}

func Agents() string { return "/agents" }

func Agent(name string) string { return "/agents?name=" + url.QueryEscape(name) }

func Projects() string { return "/projects" }

func Project(id string) string { return "/projects?id=" + url.QueryEscape(id) }

func Machines() string { return "/machines" }

func Machine(id string) string { return "/machines?id=" + url.QueryEscape(id) }

func Settings() string { return "/settings" }
