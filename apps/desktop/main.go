package main

import (
	"errors"
	"log"
	"path/filepath"

	"github.com/egoist/mygo"

	"github.com/austiecodes/solax/apps/desktop/internal/data/local"
	"github.com/austiecodes/solax/apps/desktop/internal/data/profile"
	"github.com/austiecodes/solax/apps/desktop/internal/data/remote"
	"github.com/austiecodes/solax/apps/desktop/internal/feature/activity"
	"github.com/austiecodes/solax/apps/desktop/internal/feature/agents"
	"github.com/austiecodes/solax/apps/desktop/internal/feature/chat"
	"github.com/austiecodes/solax/apps/desktop/internal/feature/launcher"
	"github.com/austiecodes/solax/apps/desktop/internal/feature/machines"
	"github.com/austiecodes/solax/apps/desktop/internal/feature/projects"
	"github.com/austiecodes/solax/apps/desktop/internal/feature/settings"
	"github.com/austiecodes/solax/apps/desktop/internal/feature/tasks"
	"github.com/austiecodes/solax/apps/desktop/internal/feature/workflows"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/icon"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/widget"
	"github.com/austiecodes/solax/apps/desktop/internal/route"
	"github.com/austiecodes/solax/apps/desktop/internal/shell"
	"github.com/austiecodes/solax/apps/desktop/locales"
)

const keychainService = "dev.austiecodes.solax"

func main() {
	if !mygo.App.RequestSingleInstanceLock() {
		return
	}
	path, err := profile.DefaultPath()
	if err != nil {
		log.Fatal(err)
	}
	profiles, err := profile.Open(path, profile.Keychain{Service: keychainService})
	if err != nil {
		log.Fatal(err)
	}
	cn := build(profiles, local.New(filepath.Join(filepath.Dir(path), "app.json"), mygo.RunOnMain), profile.ReadLocal)
	mygo.App.OnBeforeQuit(func(*mygo.QuitEvent) { cn.quit() })
	cn.sh.Start(func() { go cn.connect() })
	defer cn.rem.Disconnect()
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

func build(profiles *profile.Store, store *local.Store, readLocal func() (profile.Local, error)) *connector {
	cn := newConnector(profiles, store, readLocal)
	sh, rem, inb := cn.sh, cn.rem, cn.inb
	rem.OnTaskEnded = sh.TaskEnded
	rem.OnRunStopped = sh.RunStopped
	rem.OnChanged = sh.DataChanged
	rem.OnSynced = sh.TasksSynced
	rem.OnError = func(err error) {
		if !errors.Is(err, remote.ErrStale) {
			sh.ReportError(shell.ErrorText(err))
		}
	}
	confirm := &widget.Confirm{}

	chatPage := chat.New(rem, sh.Open)
	sh.Add(shell.Main, "/chat", chatPage.View)
	sh.Add(shell.Main, "/chat/{id}", chatPage.View)
	sh.AddNav(nav(route.Chat(), "nav.chat", chatPage.Status))
	cn.onSwitch(chatPage.Reset)

	tasksPage := tasks.New(rem, confirm, shell.ErrorText, sh.Open)
	sh.Add(shell.Detail, "/tasks/{id}", tasksPage.View)
	cn.onSwitch(tasksPage.Reset)

	side := activity.New(rem, inb, store, sh.Open)
	sh.AddSection(side.View)
	cn.onSwitch(side.Reset)

	workflowsPage := workflows.New(rem, store, confirm, shell.ErrorText, sh.ReportError, sh.Open)
	sh.Add(shell.Main, "/workflows", workflowsPage.List)
	sh.Add(shell.Detail, "/workflows/{ref}", workflowsPage.View)
	sh.AddNav(nav(route.Workflows(), "nav.workflows", workflowsPage.Status))
	sh.OnRoute(workflowsPage.Entered)
	cn.onSwitch(workflowsPage.Reset)

	agentsPage := agents.New(rem, confirm)
	sh.Add(shell.Main, "/agents", agentsPage.View)
	sh.AddNav(nav(route.Agents(), "nav.agents", nil))
	cn.onSwitch(agentsPage.Reset)

	projectsPage := projects.New(rem, confirm)
	sh.Add(shell.Main, "/projects", projectsPage.View)
	sh.AddNav(nav(route.Projects(), "nav.projects", nil))
	cn.onSwitch(projectsPage.Reset)

	machinesPage := machines.New(rem)
	sh.Add(shell.Main, "/machines", machinesPage.View)
	sh.AddNav(nav(route.Machines(), "nav.machines", nil))
	cn.onSwitch(machinesPage.Reset)

	cn.settings = settings.New(rem, profiles, shell.ErrorText, settings.Actions{
		ChangeProfile: cn.changeProfile,
		UseLocal:      cn.useLocal,
		CheckLocal:    func() { go cn.checkLocal() },
	})
	cn.settings.AddSection("look", locales.Look, sh.LookView)
	sh.Add(shell.Main, "/settings", cn.settings.View)
	cn.onSwitch(cn.settings.Reset)

	launch := launcher.New(rem, inb, launcher.Actions{Run: sh.Run, Handles: sh.Handles, Open: sh.Open})
	sh.AddOverlay(launch.View)
	sh.Handle("palette.open", launch.Open)
	cn.onSwitch(launch.Reset)

	sh.AddOverlay(confirm.View)
	cn.onSwitch(confirm.Reset)
	return cn
}

func nav(path, action string, status func()) shell.NavItem {
	return shell.NavItem{Path: path, Action: action, Icon: icon.Action(action), Status: status}
}
