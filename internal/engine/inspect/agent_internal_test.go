package inspect

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kanggu12/zellij-reaper/internal/machine/procfs"
	"github.com/kanggu12/zellij-reaper/internal/machine/repo"
	"github.com/kanggu12/zellij-reaper/internal/testutil"
)

// projectsDir makes a folder of projects, in no repository itself: web-app,
// billing and docs-site are checkouts, notes is not.
func projectsDir(t *testing.T) string {
	t.Helper()
	ws := t.TempDir()
	for _, d := range []string{"web-app/.git", "web-app/src", "billing/.git", "docs-site/.git", "notes"} {
		if err := os.MkdirAll(filepath.Join(ws, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return ws
}

// markOf is a process's start mark, which the test fails without.
func markOf(t *testing.T, root string, pid int) int64 {
	t.Helper()
	m, ok := procfs.StartMark(root, pid)
	if !ok {
		t.Fatalf("no start for %d", pid)
	}
	return m
}

// readTable reads the fake machine.
func readTable(t *testing.T, fp *testutil.FakeProc) *procfs.Table {
	t.Helper()
	table, err := procfs.Read(fp.Root)
	if err != nil {
		t.Fatal(err)
	}
	return table
}

// only is the agent of a session that has one, which the test fails without.
func only(t *testing.T, ws []AgentWork) AgentWork {
	t.Helper()
	if len(ws) != 1 {
		t.Fatalf("agents %+v, want one", ws)
	}
	return ws[0]
}

func TestAnAgentWorksWhereItsNewestCommandsRun(t *testing.T) {
	ws := projectsDir(t)
	fp := testutil.NewFakeProc(t)
	tty := testutil.TTY(t, t.TempDir(), "pane", time.Now())
	// A server with two panes: a shell an agent was started from, in the
	// folder of projects, and an editor.
	fp.Add(testutil.Proc{PID: 100, PPID: 1, Comm: "zellij", Argv: []string{"zellij", "--server", "/tmp/s"}, Started: time.Second})
	fp.Add(testutil.Proc{PID: 101, PPID: 100, Comm: "bash", Argv: []string{"-bash"}, Stdin: tty, Cwd: ws, Started: 2 * time.Second})
	fp.Add(testutil.Proc{PID: 102, PPID: 101, Comm: "claude", Argv: []string{"claude"}, Stdin: tty, Cwd: ws, Started: 3 * time.Second})
	// The agent's commands: one in web-app that runs go, a newer one in
	// billing, the newest in notes, a folder in no repository whose name only
	// says what it holds, which is the folder of projects' own and no project
	// (TestWorkFolder), and one in docs-site that has ended and waits to be
	// collected.
	fp.Add(testutil.Proc{PID: 110, PPID: 102, Comm: "bash", Argv: []string{"bash", "-c", "go test ./..."}, Cwd: filepath.Join(ws, "web-app/src"), Started: 50 * time.Second})
	fp.Add(testutil.Proc{PID: 111, PPID: 110, Comm: "go", Argv: []string{"go", "test", "./..."}, Cwd: filepath.Join(ws, "web-app/src"), Started: 55 * time.Second})
	fp.Add(testutil.Proc{PID: 112, PPID: 102, Comm: "bash", Argv: []string{"bash", "-c", "make"}, Cwd: filepath.Join(ws, "billing"), Started: 60 * time.Second})
	fp.Add(testutil.Proc{PID: 113, PPID: 102, Comm: "ls", Argv: []string{"ls"}, Cwd: filepath.Join(ws, "notes"), Started: 70 * time.Second})
	fp.Add(testutil.Proc{PID: 114, PPID: 102, Comm: "git", State: "Z", Cwd: filepath.Join(ws, "docs-site"), Started: 80 * time.Second})
	// An editor in docs-site: no agent, so where it is says nothing here.
	fp.Add(testutil.Proc{PID: 120, PPID: 100, Comm: "vim", Argv: []string{"vim"}, Stdin: tty, Cwd: filepath.Join(ws, "docs-site"), Started: 4 * time.Second})
	table := readTable(t, fp)
	w := only(t, agentsAt(table, panes(table, 100, shellSet(nil)), []string{"claude", "codex"}, &repo.Finder{}, fp.Root))
	// Each command counts from when it started: go under the one in web-app
	// is part of it.
	want := []Sighting{{Place: filepath.Join(ws, "billing"), Mark: markOf(t, fp.Root, 112)}, {Place: filepath.Join(ws, "web-app"), Mark: markOf(t, fp.Root, 110)}}
	if w.Program != "claude" || w.Started != "" || !slices.Equal(w.Work, want) {
		t.Errorf("agent work %+v, want claude, no start, %+v", w, want)
	}
	// It is told from an agent started later by its pid and start.
	if id := "102:" + strconv.FormatInt(markOf(t, fp.Root, 102), 10); w.ID != id {
		t.Errorf("id %q, want %q", w.ID, id)
	}
	// With the agent out of the list, nothing here is an agent's.
	if ws := agentsAt(table, panes(table, 100, shellSet(nil)), []string{"codex"}, &repo.Finder{}, fp.Root); len(ws) != 0 {
		t.Errorf("no agent: %+v", ws)
	}
}

func TestACommandThatKeepsStartingProcessesIsOneCommand(t *testing.T) {
	ws := projectsDir(t)
	fp := testutil.NewFakeProc(t)
	tty := testutil.TTY(t, t.TempDir(), "pane", time.Now())
	fp.Add(testutil.Proc{PID: 150, PPID: 1, Comm: "zellij", Argv: []string{"zellij", "--server", "/tmp/v"}, Started: time.Second})
	fp.Add(testutil.Proc{PID: 151, PPID: 150, Comm: "claude", Argv: []string{"claude"}, Stdin: tty, Cwd: ws, Started: 2 * time.Second})
	// A loop it left running in web-app, which has just started another
	// sleep, and a language server started in the folder of projects that
	// has just run go in docs-site; then a build in billing, newer than both
	// as commands, older than what they started.
	fp.Add(testutil.Proc{PID: 160, PPID: 151, Comm: "bash", Argv: []string{"bash", "-c", "until done; do sleep 5; done"}, Cwd: filepath.Join(ws, "web-app"), Started: 30 * time.Second})
	fp.Add(testutil.Proc{PID: 161, PPID: 160, Comm: "sleep", Argv: []string{"sleep", "5"}, Cwd: filepath.Join(ws, "web-app"), Started: 290 * time.Second})
	fp.Add(testutil.Proc{PID: 170, PPID: 151, Comm: "gopls", Argv: []string{"gopls"}, Cwd: ws, Started: 40 * time.Second})
	fp.Add(testutil.Proc{PID: 171, PPID: 170, Comm: "go", Argv: []string{"go", "list"}, Cwd: filepath.Join(ws, "docs-site"), Started: 295 * time.Second})
	fp.Add(testutil.Proc{PID: 180, PPID: 151, Comm: "bash", Argv: []string{"bash", "-c", "make"}, Cwd: filepath.Join(ws, "billing"), Started: 100 * time.Second})
	table := readTable(t, fp)
	w := only(t, agentsAt(table, panes(table, 150, shellSet(nil)), []string{"claude"}, &repo.Finder{}, fp.Root))
	want := []Sighting{
		{Place: filepath.Join(ws, "billing"), Mark: markOf(t, fp.Root, 180)},
		{Place: filepath.Join(ws, "docs-site"), Mark: markOf(t, fp.Root, 170)},
		{Place: filepath.Join(ws, "web-app"), Mark: markOf(t, fp.Root, 160)},
	}
	if !slices.Equal(w.Work, want) {
		t.Errorf("work %+v, want %+v", w.Work, want)
	}
}

func TestABigOldCommandLeavesTheNewOnesSeen(t *testing.T) {
	ws := projectsDir(t)
	fp := testutil.NewFakeProc(t)
	tty := testutil.TTY(t, t.TempDir(), "pane", time.Now())
	fp.Add(testutil.Proc{PID: 500, PPID: 1, Comm: "zellij", Argv: []string{"zellij", "--server", "/tmp/x"}, Started: time.Second})
	fp.Add(testutil.Proc{PID: 501, PPID: 500, Comm: "claude", Argv: []string{"claude"}, Stdin: tty, Cwd: ws, Started: 2 * time.Second})
	// A build server it started long ago in web-app, with more workers than
	// a survey reads, and a newer command in billing, with a higher pid.
	fp.Add(testutil.Proc{PID: 510, PPID: 501, Comm: "bash", Argv: []string{"bash", "-c", "make serve"}, Cwd: filepath.Join(ws, "web-app"), Started: 20 * time.Second})
	for i := range maxAgentProcs {
		fp.Add(testutil.Proc{PID: 1000 + i, PPID: 510, Comm: "worker", Argv: []string{"worker"}, Cwd: filepath.Join(ws, "web-app"), Started: 21 * time.Second})
	}
	fp.Add(testutil.Proc{PID: 5000, PPID: 501, Comm: "bash", Argv: []string{"bash", "-c", "make"}, Cwd: filepath.Join(ws, "billing"), Started: 100 * time.Second})
	table := readTable(t, fp)
	w := only(t, agentsAt(table, panes(table, 500, shellSet(nil)), []string{"claude"}, &repo.Finder{}, fp.Root))
	want := []Sighting{{Place: filepath.Join(ws, "billing"), Mark: markOf(t, fp.Root, 5000)}, {Place: filepath.Join(ws, "web-app"), Mark: markOf(t, fp.Root, 510)}}
	if !slices.Equal(w.Work, want) {
		t.Errorf("work %+v, want %+v", w.Work, want)
	}
}

func TestEndedChildrenLeaveTheCommandsSeen(t *testing.T) {
	ws := projectsDir(t)
	fp := testutil.NewFakeProc(t)
	tty := testutil.TTY(t, t.TempDir(), "pane", time.Now())
	fp.Add(testutil.Proc{PID: 600, PPID: 1, Comm: "zellij", Argv: []string{"zellij", "--server", "/tmp/y"}, Started: time.Second})
	fp.Add(testutil.Proc{PID: 601, PPID: 600, Comm: "claude", Argv: []string{"claude"}, Stdin: tty, Cwd: ws, Started: 2 * time.Second})
	// More ended children than a survey reads, waiting to be collected,
	// and then a command in billing.
	for i := range maxAgentProcs {
		fp.Add(testutil.Proc{PID: 2000 + i, PPID: 601, Comm: "bash", State: "Z", Started: 10 * time.Second})
	}
	fp.Add(testutil.Proc{PID: 9000, PPID: 601, Comm: "bash", Argv: []string{"bash", "-c", "make"}, Cwd: filepath.Join(ws, "billing"), Started: 100 * time.Second})
	table := readTable(t, fp)
	w := only(t, agentsAt(table, panes(table, 600, shellSet(nil)), []string{"claude"}, &repo.Finder{}, fp.Root))
	if len(w.Work) != 1 || w.Work[0].Place != filepath.Join(ws, "billing") {
		t.Errorf("work %+v", w.Work)
	}
}

func TestAnAgentStartedInAProjectWorksThere(t *testing.T) {
	ws := projectsDir(t)
	fp := testutil.NewFakeProc(t)
	tty := testutil.TTY(t, t.TempDir(), "pane", time.Now())
	// The pane runs the agent itself, started in billing, and nothing under it.
	fp.Add(testutil.Proc{PID: 200, PPID: 1, Comm: "zellij", Argv: []string{"zellij", "--server", "/tmp/t"}, Started: time.Second})
	fp.Add(testutil.Proc{PID: 201, PPID: 200, Comm: "codex", Argv: []string{"codex"}, Stdin: tty, Cwd: filepath.Join(ws, "billing"), Started: 2 * time.Second})
	table := readTable(t, fp)
	w := only(t, agentsAt(table, panes(table, 200, shellSet(nil)), []string{"claude", "codex"}, &repo.Finder{}, fp.Root))
	if w.Program != "codex" || w.Started != filepath.Join(ws, "billing") || len(w.Work) != 0 {
		t.Errorf("agent work %+v", w)
	}
}

func TestEachPanesAgentIsSeenOnItsOwn(t *testing.T) {
	ws := projectsDir(t)
	fp := testutil.NewFakeProc(t)
	tty := testutil.TTY(t, t.TempDir(), "pane", time.Now())
	// Two panes, an agent in each, at work in two projects: neither one's
	// commands are the other's.
	fp.Add(testutil.Proc{PID: 300, PPID: 1, Comm: "zellij", Argv: []string{"zellij", "--server", "/tmp/u"}, Started: time.Second})
	fp.Add(testutil.Proc{PID: 301, PPID: 300, Comm: "claude", Argv: []string{"claude"}, Stdin: tty, Cwd: ws, Started: 2 * time.Second})
	fp.Add(testutil.Proc{PID: 302, PPID: 300, Comm: "codex", Argv: []string{"codex"}, Stdin: tty, Cwd: ws, Started: 3 * time.Second})
	fp.Add(testutil.Proc{PID: 310, PPID: 301, Comm: "make", Argv: []string{"make"}, Cwd: filepath.Join(ws, "web-app"), Started: 50 * time.Second})
	fp.Add(testutil.Proc{PID: 311, PPID: 302, Comm: "make", Argv: []string{"make"}, Cwd: filepath.Join(ws, "billing"), Started: 60 * time.Second})
	table := readTable(t, fp)
	got := agentsAt(table, panes(table, 300, shellSet(nil)), []string{"claude", "codex"}, &repo.Finder{}, fp.Root)
	if len(got) != 2 ||
		got[0].Program != "claude" || len(got[0].Work) != 1 || got[0].Work[0].Place != filepath.Join(ws, "web-app") ||
		got[1].Program != "codex" || len(got[1].Work) != 1 || got[1].Work[0].Place != filepath.Join(ws, "billing") {
		t.Errorf("agents %+v", got)
	}
}

func TestAnAgentStartedAgainUnderItselfWorksThroughItsChild(t *testing.T) {
	ws := projectsDir(t)
	fp := testutil.NewFakeProc(t)
	tty := testutil.TTY(t, t.TempDir(), "pane", time.Now())
	// An agent that starts itself again with more memory, as its only
	// child, whose commands run under the child.
	fp.Add(testutil.Proc{PID: 400, PPID: 1, Comm: "zellij", Argv: []string{"zellij", "--server", "/tmp/w"}, Started: time.Second})
	fp.Add(testutil.Proc{PID: 401, PPID: 400, Comm: "node", Argv: []string{"node", "/usr/local/bin/gemini"}, Stdin: tty, Cwd: ws, Started: 2 * time.Second})
	fp.Add(testutil.Proc{PID: 402, PPID: 401, Comm: "node", Argv: []string{"/usr/bin/node", "--max-old-space-size=8192", "/usr/local/bin/gemini"}, Stdin: tty, Cwd: ws, Started: 3 * time.Second})
	fp.Add(testutil.Proc{PID: 410, PPID: 402, Comm: "bash", Argv: []string{"bash", "-c", "make"}, Cwd: filepath.Join(ws, "billing"), Started: 50 * time.Second})
	fp.Add(testutil.Proc{PID: 411, PPID: 402, Comm: "bash", Argv: []string{"bash", "-c", "make"}, Cwd: filepath.Join(ws, "web-app"), Started: 60 * time.Second})
	table := readTable(t, fp)
	w := only(t, agentsAt(table, panes(table, 400, shellSet(nil)), []string{"claude", "gemini"}, &repo.Finder{}, fp.Root))
	want := []Sighting{{Place: filepath.Join(ws, "web-app"), Mark: markOf(t, fp.Root, 411)}, {Place: filepath.Join(ws, "billing"), Mark: markOf(t, fp.Root, 410)}}
	if w.Program != "gemini" || !slices.Equal(w.Work, want) {
		t.Errorf("agent work %+v, want gemini, %+v", w, want)
	}
	// The agent as found names it, whatever runs under it.
	if id := "401:" + strconv.FormatInt(markOf(t, fp.Root, 401), 10); w.ID != id {
		t.Errorf("id %q, want %q", w.ID, id)
	}
	// An agent with a child of its own name next to its commands runs them
	// itself: claude serving as a tool's server is one of its children.
	fp.Add(testutil.Proc{PID: 450, PPID: 400, Comm: "claude", Argv: []string{"claude"}, Stdin: tty, Cwd: ws, Started: 4 * time.Second})
	fp.Add(testutil.Proc{PID: 451, PPID: 450, Comm: "bash", Argv: []string{"bash", "-c", "make"}, Cwd: filepath.Join(ws, "docs-site"), Started: 70 * time.Second})
	fp.Add(testutil.Proc{PID: 452, PPID: 450, Comm: "claude", Argv: []string{"claude", "mcp", "serve"}, Cwd: ws, Started: 5 * time.Second})
	table = readTable(t, fp)
	if w := only(t, agentsAt(table, []Pane{{PID: 450}}, []string{"claude"}, &repo.Finder{}, fp.Root)); len(w.Work) != 1 || w.Work[0].Place != filepath.Join(ws, "docs-site") {
		t.Errorf("an agent with its own name as a child: %+v", w)
	}
}

func TestWhatIsAnAgent(t *testing.T) {
	agents := []string{"claude", "codex", "gemini", "aider"}
	for _, c := range []struct {
		comm string
		argv []string
		want string
	}{
		{"claude", []string{"claude", "--dangerously-skip-permissions"}, "claude"},
		{"node", []string{"node", "/usr/local/bin/claude"}, "claude"},
		{"node", []string{"node", "/usr/lib/node_modules/@anthropic-ai/claude-code/cli.js"}, "claude"},
		{"node", []string{"/usr/bin/node", "--max-old-space-size=8192", "/usr/local/bin/gemini"}, "gemini"},
		{"python3.12", []string{"python3.12", "-m", "aider"}, "aider"},
		// A script run by its shebang: the kernel names it after the file.
		{"codex", []string{"/bin/sh", "/usr/local/sbin/codex"}, "codex"},
		// Installed with npm, scoped or not, on Linux or Windows.
		{"node", []string{"node", "/usr/local/lib/node_modules/@openai/codex/bin/codex.js"}, "codex"},
		{"node", []string{"node", "/usr/local/lib/node_modules/@google/gemini-cli/dist/index.js"}, "gemini"},
		{"node", []string{"node", `C:\Users\me\AppData\Roaming\npm\node_modules\@anthropic-ai\claude-code\cli.js`}, "claude"},
		{"python3", []string{"python3", "-m", "aider.main"}, "aider"},
		// The package's folder itself, whose main node runs.
		{"node", []string{"node", "/usr/local/lib/node_modules/@anthropic-ai/claude-code"}, "claude"},
		// A folder of someone's own with an agent's name in it.
		{"python3", []string{"python3", "/home/me/claude-tools/web/server.py"}, ""},
		{"bash", []string{"bash", "/home/me/codex-notes/run.sh"}, ""},
		{"node", []string{"node", "/srv/gemini-playground/node_modules/vite/bin/vite.js"}, ""},
		// Another program's argument is a file it works on.
		{"vim", []string{"vim", "codex"}, ""},
		{"less", []string{"less", "claude.md"}, ""},
		{"man", []string{"man", "claude"}, ""},
		// Code a shell is given to run is no script.
		{"bash", []string{"bash", "-c", "claude"}, ""},
		{"bash", []string{"-bash"}, ""},
	} {
		p := &procfs.Proc{PID: 1, Comm: c.comm, Argv: c.argv}
		if got := agentName(p, agents); got != c.want {
			t.Errorf("%v: %q, want %q", c.argv, got, c.want)
		}
	}
}

func TestACommandWorksWhereItsCommandLinePoints(t *testing.T) {
	ws := projectsDir(t)
	// A repository under a hidden folder of the home directory: a tool's.
	if err := os.MkdirAll(filepath.Join(ws, ".claude/projects/notes/.git"), 0o755); err != nil {
		t.Fatal(err)
	}
	fp := testutil.NewFakeProc(t)
	tty := testutil.TTY(t, t.TempDir(), "pane", time.Now())
	fp.Add(testutil.Proc{PID: 700, PPID: 1, Comm: "zellij", Argv: []string{"zellij", "--server", "/tmp/z"}, Started: time.Second})
	fp.Add(testutil.Proc{PID: 701, PPID: 700, Comm: "claude", Argv: []string{"claude"}, Stdin: tty, Cwd: ws, Started: 2 * time.Second})
	// command adds a command of the agent's: its shell, and what it runs.
	command := func(pid int, cwd string, at time.Duration, code string, children ...[]string) {
		fp.Add(testutil.Proc{PID: pid, PPID: 701, Comm: "bash", Argv: []string{"/bin/bash", "-c", code}, Cwd: cwd, Started: at})
		for i, argv := range children {
			fp.Add(testutil.Proc{PID: pid + 1 + i, PPID: pid, Comm: argv[0], Argv: argv, Cwd: cwd, Started: at})
		}
	}
	read := func() []Sighting {
		t.Helper()
		table := readTable(t, fp)
		return only(t, agentsAt(table, panes(table, 700, shellSet(nil)), []string{"claude"}, &repo.Finder{Home: ws}, fp.Root)).Work
	}
	webApp := filepath.Join(ws, "web-app")
	// A helper agent that still stands in billing and works on web-app, by
	// its paths in full, as Claude Code runs one: web-app, however many of
	// the command's processes run in billing.
	command(710, filepath.Join(ws, "billing"), 50*time.Second,
		"source "+ws+"/.claude/shell-snapshots/s.sh && eval 'grep -rn foo "+webApp+"/src | head -5' < /dev/null && pwd -P >| /tmp/claude-1-cwd",
		[]string{"grep", "-rn", "foo", webApp + "/src"}, []string{"head", "-5"})
	if w := read(); len(w) != 1 || w[0].Place != webApp {
		t.Errorf("a helper standing in billing: %+v", w)
	}
	fp.Remove(710)
	fp.Remove(711)
	fp.Remove(712)
	// From a folder in no repository, a path in the home's own words.
	command(720, ws, 60*time.Second, "make -C ~/docs-site/site")
	if w := read(); len(w) != 1 || w[0].Place != filepath.Join(ws, "docs-site") {
		t.Errorf("a path under ~: %+v", w)
	}
	fp.Remove(720)
	// Two repositories named once each say nothing; nor does a tool's
	// repository, and the command counts where it runs.
	command(730, ws, 70*time.Second, "diff "+webApp+"/a "+ws+"/billing/a")
	if w := read(); len(w) != 0 {
		t.Errorf("two named once each: %+v", w)
	}
	command(740, filepath.Join(ws, "billing"), 80*time.Second, "cat "+ws+"/.claude/projects/notes/MEMORY.md")
	if w := read(); len(w) != 1 || w[0].Place != filepath.Join(ws, "billing") || w[0].Mark != markOf(t, fp.Root, 740) {
		t.Errorf("two named, a tool's: %+v", w)
	}
	fp.Remove(730)
	fp.Remove(740)
	// Two named once each, from where one of them is: that one.
	command(750, webApp, 90*time.Second, "diff "+webApp+"/a "+ws+"/billing/a")
	if w := read(); len(w) != 1 || w[0].Place != webApp {
		t.Errorf("two named, run in one: %+v", w)
	}
	fp.Remove(750)
	// A tool's checkout out of the command's reach, as Homebrew's prefix is
	// on Apple silicon: its interpreter, its script and its prefix say
	// nothing, and the command works where it runs.
	brew := t.TempDir()
	if err := os.MkdirAll(filepath.Join(brew, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	command(760, webApp, 100*time.Second, "pytest -q tests/ && cmake -DCMAKE_PREFIX_PATH="+brew+" -S "+brew+"/share/x",
		[]string{brew + "/opt/python@3.12/bin/python3.12", brew + "/bin/pytest", "-q", "tests/"})
	if w := read(); len(w) != 1 || w[0].Place != webApp {
		t.Errorf("a tool's checkout: %+v", w)
	}
	fp.Remove(760)
	fp.Remove(761)
	// A path with a blank in it is one path, and names the repository it is
	// in, not a neighbour whose name begins the same.
	spaced := filepath.Join(ws, "web app")
	if err := os.MkdirAll(filepath.Join(spaced, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	command(770, ws, 110*time.Second, "cat '"+ws+"/web-app x/a' '"+spaced+"/README'",
		[]string{"cat", ws + "/web-app x/a", spaced + "/README"})
	if w := read(); len(w) != 1 || w[0].Place != spaced {
		t.Errorf("a path with a blank: %+v", w)
	}
}

func TestNamedPaths(t *testing.T) {
	home := "/home/me"
	homes := []string{"/home/me", "/data/me"}
	// claude is Claude Code's way to run a command: a bash -c string with the
	// command in an eval, each single quote in it written '"'"'.
	claude := func(cmd string) []string {
		return []string{"/bin/bash", "-c", "source /home/me/.claude/shell-snapshots/s.sh && eval '" +
			strings.ReplaceAll(cmd, "'", `'"'"'`) + "' < /dev/null && pwd -P >| /tmp/claude-1-cwd"}
	}
	for _, c := range []struct {
		argv []string
		want []string
	}{
		{[]string{"git", "-C", "/srv/api", "log"}, []string{"/srv/api"}},
		// In shell code a quoted path with a blank in it is one path; "=" and
		// ":" end one, and a bin folder holds programs.
		{[]string{"bash", "-c", "cd '/srv/web app'/x && make --dir=/srv/b PATH=/usr/bin:/srv/c"}, []string{"/srv/web app/x", "/srv/b", "/srv/c"}},
		// A plain argument is a word as it stands.
		{[]string{"cat", "/srv/web app/README", "--out=/srv/b c"}, []string{"/srv/web app/README", "/srv/b c"}},
		{claude(`cat '/srv/web app/a' "/srv/it's" /srv/d`), []string{"/srv/web app/a", "/srv/it's", "/srv/d", "/dev/null", "/tmp/claude-1-cwd"}},
		// A program run by its path is no work, in shell code too: a helper
		// running one project's tool on another's file works on the file.
		{claude("/a/target/fmt /b/src/x.go"), []string{"/b/src/x.go", "/dev/null", "/tmp/claude-1-cwd"}},
		{[]string{"bash", "-lc", "/a/fmt /b/x"}, []string{"/b/x"}},
		{[]string{"sudo", "-n", "/a/run", "/b/x"}, []string{"/b/x"}},
		{[]string{"timeout", "10", "/a/fmt", "/b/x"}, []string{"/b/x"}},
		{[]string{"env", "FOO=/srv/f", "/a/run", "/b/x"}, []string{"/srv/f", "/b/x"}},
		{[]string{"sh", "-c", "X=1 /a/run /b/x 2>&1 | tee /b/log &> /b/all"}, []string{"/b/x", "/b/log", "/b/all"}},
		// The script source reads is the shell's program, wherever the
		// settings it comes from are kept.
		{[]string{"/bin/bash", "-c", "source /home/me/dotfiles/claude/shell-snapshots/s.sh && eval 'make -C /b'"}, []string{"/b"}},
		{[]string{"vim", "~/notes/today.md", "~/.config/x", "/home/me/.cache/y"}, []string{"/home/me/notes/today.md"}},
		// The home as its link resolves has hidden folders too.
		{[]string{"cat", "/data/me/.claude/MEMORY.md", "/data/me/src/x"}, []string{"/data/me/src/x"}},
		{[]string{"ls", "./src", "relative/path", "/srv/x/../y"}, []string{"/srv/y"}},
		// The program is no work: its first word, the script an interpreter
		// runs from a bin folder, and the bin folders on a PATH.
		{[]string{"/opt/homebrew/opt/python@3.12/bin/python3.12", "/opt/homebrew/bin/pytest", "-q", "tests/"}, nil},
		// npm's .bin is in the project that installed it.
		{[]string{"node", "/srv/app/node_modules/.bin/vitest", "/srv/app/src"}, []string{"/srv/app/node_modules/.bin/vitest", "/srv/app/src"}},
		{[]string{"/srv/tool/run", "PATH=/opt/homebrew/bin:/usr/local/sbin:/srv/x"}, []string{"/srv/x"}},
		// Code with no quotes or operators in it.
		{[]string{"sh", "-c", "ls /srv/a /srv/b"}, []string{"/srv/a", "/srv/b"}},
		// A shell option's value is no script: make's .SHELLFLAGS and just
		// run recipes as bash -eu -o pipefail -c CODE.
		{[]string{"bash", "-eu", "-o", "pipefail", "-c", "/c/tool/gen --out /b/src"}, []string{"/b/src"}},
		{[]string{"bash", "-euo", "pipefail", "-c", "/c/tool/gen /b/x"}, []string{"/b/x"}},
		{[]string{"bash", "-O", "extglob", "-c", "/c/tool/gen /b/x"}, []string{"/b/x"}},
		{[]string{"bash", "--rcfile", "/c/rc", "-c", "/c/tool/gen /b/x"}, []string{"/b/x"}},
		// A quote in a path is part of it; a command that begins with a
		// program's path is code all the same.
		{[]string{"cat", "/srv/it's", "/srv/web app/a"}, []string{"/srv/it's", "/srv/web app/a"}},
		{claude("/srv/tool/run.sh && make -C /srv/y"), []string{"/srv/y", "/dev/null", "/tmp/claude-1-cwd"}},
	} {
		if got := namedPaths(c.argv, home, homes, nil); !slices.Equal(got, c.want) {
			t.Errorf("%q: %q, want %q", c.argv, got, c.want)
		}
	}
	// A compiler given many files: the first say as much.
	many := []string{"cc"}
	for i := range 40 {
		many = append(many, "/srv/f"+strconv.Itoa(i))
	}
	if got := namedPaths(many, home, homes, nil); len(got) != maxNamedPaths {
		t.Errorf("%d paths read", len(got))
	}
	// A script handed to a shell whole: its start.
	long := "cd /srv/start && " + strings.Repeat("x", maxArgBytes) + " /srv/end"
	if got := namedPaths([]string{"bash", "-c", long}, home, homes, nil); !slices.Equal(got, []string{"/srv/start"}) {
		t.Errorf("a long script: %q", got)
	}
}

func TestShellCommands(t *testing.T) {
	r := redirected
	for _, c := range []struct {
		code string
		want [][]string
	}{
		{"a b; c && d || e | f & g", [][]string{{"a", "b"}, {"c"}, {"d"}, {"e"}, {"f"}, {"g"}}},
		// A redirection's word is a file, >| and 2>&1 included.
		{"x 2>&1 >| /f &> /g", [][]string{{"x", "2", r + "1", r + "/f", r + "/g"}}},
		// A substitution where a word goes keeps the command around it going.
		{"y $(z /p) /q `w` /s", [][]string{{"z", "/p"}, {"w"}, {"y", "$(…)", "/q", "$(…)", "/s"}}},
		{"{ a; } && (b)", [][]string{{"a"}, {"b"}}},
		{"cp ${SRC} /b/dest", [][]string{{"SRC"}, {"cp", "$(…)", "/b/dest"}}},
		{"arr=(/b/a /b/b); echo", [][]string{{"arr=", r + "/b/a", r + "/b/b"}, {"echo"}}},
		// {} and {a,b} are words; a group's { has a blank after it.
		{"ls | xargs -I {} mv {} /d/", [][]string{{"ls"}, {"xargs", "-I", "{}", "mv", "{}", "/d/"}}},
		{"cp {x,y}.go /d", [][]string{{"cp", "{x,y}.go", "/d"}}},
		{"case $x in a) cat /b/x;; esac", [][]string{{"case", "$x", "in", "a"}, {"cat", "/b/x"}, {"esac"}}},
		// A comment, but not $# or ${#x}.
		{"# don't\ncd /b # here\necho $# ${#x}", [][]string{{"cd", "/b"}, {"#x"}, {"echo", "$#", "$(…)"}}},
	} {
		got := shellCommands(strings.ReplaceAll(c.code, `\n`, "\n"))
		var words [][]string
		for _, cmd := range got {
			words = append(words, cmd.words)
		}
		if len(words) != len(c.want) {
			t.Errorf("%q: %q, want %q", c.code, words, c.want)
			continue
		}
		for i := range words {
			if !slices.Equal(words[i], c.want[i]) {
				t.Errorf("%q: %q, want %q", c.code, words, c.want)
				break
			}
		}
	}
	// A heredoc's lines are a command of their own, code when a shell reads
	// them.
	got := shellCommands("python3 - <<'EOF'\nopen('/b/x')\nEOF\nbash <<-X\n\t/a/run /b/y\n\tX\necho done")
	if len(got) != 5 || got[1].body != "open('/b/x')" || got[1].code || got[3].body != "\t/a/run /b/y" || !got[3].code ||
		!slices.Equal(got[4].words, []string{"echo", "done"}) {
		t.Errorf("heredocs: %+v", got)
	}
}

// TestACommandLineNamesItsWork reads command lines agents run, through Claude
// Code's wrapper: each names the paths its work is in, not its programs'.
func TestACommandLineNamesItsWork(t *testing.T) {
	home := "/home/me"
	wrap := func(cmd string) []string {
		return []string{"/bin/bash", "-c", "source /home/me/.claude/shell-snapshots/s.sh 2>/dev/null || true && eval '" +
			strings.ReplaceAll(cmd, "'", `'"'"'`) + "' < /dev/null && pwd -P >| /tmp/claude-1-cwd"}
	}
	for _, c := range []struct {
		cmd  string
		want []string
	}{
		// A heredoc's lines, a script's or a file's.
		{"python3 - <<'EOF'\nimport json\nprint(json.load(open('/b/x.json')))\nEOF", []string{"/b/x.json"}},
		{"python3 - <<'EOF'\nfrom pathlib import Path\nfor p in Path(\"/b/src\").rglob(\"*.go\"):\n    print(p)\nEOF", []string{"/b/src"}},
		{"cat > /b/notes.md <<'EOF'\n/b/docs is where it lives\nEOF", []string{"/b/notes.md", "/b/docs"}},
		// A shell reads its heredoc as code: its program is no work.
		{"bash <<'EOF'\n/a/target/tool /b/x\nEOF", []string{"/b/x"}},
		// After a substitution or a group, the command goes on.
		{"echo $(date) >> /b/log", []string{"/b/log"}},
		{"cp ${SRC} /b/dest", []string{"/b/dest"}},
		{"ls | xargs -I {} mv {} /b/dest/", []string{"/b/dest"}},
		{"find . -name '*.orig' -exec mv {} /b/trash/ \\;", []string{"/b/trash"}},
		{"find /b -name '*.go' -exec /a/target/tool {} \\;", []string{"/b"}},
		{"$(which python3) /b/x.py", []string{"/b/x.py"}},
		{"(cd /b && go build ./...)", []string{"/b"}},
		{"diff <(sort /c/a) /b/a", []string{"/c/a", "/b/a"}},
		{"arr=(/b/a /b/b); echo ${arr[@]}", []string{"/b/a", "/b/b"}},
		// What a runner runs is no work, and an option's value no program.
		{"sudo -u postgres /a/scripts/migrate /b/schema.sql", []string{"/b/schema.sql"}},
		{"timeout -s KILL 30 /a/target/tool /b/x", []string{"/b/x"}},
		{"timeout -k 5 30 /a/target/tool /b/x", []string{"/b/x"}},
		{"env -u HOME /a/target/tool /b/x", []string{"/b/x"}},
		{"strace -f /a/target/tool /b/x", []string{"/b/x"}},
		{"nohup /a/target/server --root /b > /tmp/log 2>&1 &", []string{"/b", "/tmp/log"}},
		// A shell's script: an option after it is the script's.
		{"bash ./deploy.sh -c /b/prod.yml", []string{"/b/prod.yml"}},
		{"bash /a/run.sh -c /b/prod.yml /b/x", []string{"/a/run.sh", "/b/prod.yml", "/b/x"}},
		// A comment says nothing, and does not end the line's reading early.
		{"# don't run this\ncd /b && make", []string{"/b"}},
		{"git commit -m \"$(cat <<'EOF'\nFix the thing in /b/x\nEOF\n)\"", []string{"/b/x"}},
		// Arithmetic: its << is a shift, not a heredoc.
		{"n=$((1<<20))\n/c/tool/gen --size $n /b/x", []string{"/b/x"}},
		// A case pattern's ) in a substitution closes nothing.
		{"y=$(case $m in fast) /c/tool/run /b/x;; esac)", []string{"/b/x"}},
		// .5 is a number; long options take their values too.
		{"timeout .5 /c/tool/migrate /b/x", []string{"/b/x"}},
		{"sudo --user postgres /c/scripts/migrate /b/schema.sql", []string{"/b/schema.sql"}},
		{"timeout --signal KILL 30 /c/tool /b/x", []string{"/b/x"}},
		// # after an operator begins a comment.
		{"true;# /c/x\ncd /b", []string{"/b"}},
	} {
		got := namedPaths(wrap(strings.ReplaceAll(c.cmd, `\n`, "\n")), home, []string{home}, nil)
		// The wrapper's own files are not the command's.
		var paths []string
		for _, p := range got {
			if p != "/dev/null" && p != "/tmp/claude-1-cwd" {
				paths = append(paths, p)
			}
		}
		if !slices.Equal(paths, c.want) {
			t.Errorf("%q: %q, want %q", c.cmd, paths, c.want)
		}
	}
	// The agent's own settings folder, wherever it is kept, is a tool's: its
	// status line and hooks name it.
	own := []string{"/home/me/dotfiles/claude"}
	for _, argv := range [][]string{
		{"/bin/sh", "-c", "bash /home/me/dotfiles/claude/statusline.sh"},
		{"/bin/sh", "-c", "node /home/me/dotfiles/claude/hooks/guard.js /b/x"},
		{"/bin/bash", "-c", "source /home/me/dotfiles/claude/shell-snapshots/s.sh && eval 'make -C /b'"},
	} {
		if got := namedPaths(argv, home, []string{home}, own); slices.ContainsFunc(got, func(p string) bool {
			return strings.HasPrefix(p, "/home/me/dotfiles")
		}) {
			t.Errorf("%q names the agent's settings: %q", argv, got)
		}
	}
}

func TestBesideARepositoryIsNotRightUnderTheRoot(t *testing.T) {
	// A repository in /opt is beside Homebrew's prefix: /opt is no
	// neighbourhood, and the command's paths there count only under where it
	// runs.
	ws := projectsDir(t)
	fp := testutil.NewFakeProc(t)
	fp.Add(testutil.Proc{PID: 900, PPID: 1, Comm: "bash", Argv: []string{"cmake", "-DCMAKE_PREFIX_PATH=" + ws + "/billing/x", "-S", "."}, Cwd: filepath.Join(ws, "web-app"), Started: time.Second})
	table := readTable(t, fp)
	f := &repo.Finder{Home: "/nonexistent-home"}
	procs := []*procfs.Proc{table.ByPID[900]}
	// ws is deep: billing beside web-app counts, named once, and wins.
	if got, _ := commandPlace(table, procs, f, nil, ws); got != filepath.Join(ws, "billing") {
		t.Errorf("beside a deep repository: %q", got)
	}
	for repo, want := range map[string]bool{"/opt/app": false, "/app": false, "/srv/projects/app": true, "/mnt/c/src/app": true} {
		if parent, got := beside(repo); got != want || parent != filepath.Dir(repo) {
			t.Errorf("beside %s: %q, %v", repo, parent, got)
		}
	}
}

// workspace makes a folder of projects, in no repository itself, as an agent
// may be started in: office/handbook (a project with a build script, its
// output, chapters and a scratch folder), office/clients (a folder holding a
// repository, a plain folder and a client folder that holds a repository and
// a plain folder), apps (a repository and a project beside it), src and
// 2-projects (named for holding projects), notes and 6-backup (named for what
// they hold) and a README.
func workspace(t *testing.T) string {
	t.Helper()
	ws := t.TempDir()
	for _, d := range []string{"office/handbook/output", "office/handbook/_scratch", "office/handbook/chapters/intro",
		"office/clients/old-site/.git", "office/clients/plans", "office/clients/acme/api/.git",
		"office/clients/acme/browser", "apps/web/.git", "apps/notes-site/src", "src/tool-x", "2-projects/tool-y",
		"notes", "6-backup/old", ".cache/x", "_scratch/try", "go/pkg/mod/lib-x"} {
		if err := os.MkdirAll(filepath.Join(ws, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"README.md", "office/handbook/build.sh", "office/handbook/output/book.pdf",
		"office/clients/STATUS.md", "notes/todo.md"} {
		if err := os.WriteFile(filepath.Join(ws, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return ws
}

func TestWorkFolder(t *testing.T) {
	ws := workspace(t)
	in := func(rel string) string { return filepath.Join(ws, rel) }
	f := &repo.Finder{Home: filepath.Dir(ws)}
	handbook := in("office/handbook")
	for _, c := range []struct {
		what   string
		path   string
		folder string
		name   string
	}{
		{"a file names its folder's project", in("office/handbook/build.sh"), handbook, "handbook"},
		{"so does a folder of the project, however deep", in("office/handbook/chapters/intro"), handbook, "handbook"},
		{"and a file not made yet", in("office/handbook/chapters/intro/new.md"), handbook, "handbook"},
		{"and its output", in("office/handbook/output/book.pdf"), handbook, "handbook"},
		{"and its scratch", in("office/handbook/_scratch/plan.md"), handbook, "handbook"},
		{"the project itself", handbook, handbook, "handbook"},
		{"a file in the start folder says nothing", in("README.md"), "", ""},
		{"nor does the start folder", ws, "", ""},
		{"nor a path elsewhere", "/etc/hosts", "", ""},
		{"nor the folder above", filepath.Dir(ws), "", ""},
		{"nor a hidden folder", in(".cache/x/y"), "", ""},
		{"nor one whose name begins with _", in("_scratch/try/a.md"), "", ""},
		{"nor a folder named for what it holds", in("notes/todo.md"), "", ""},
		{"nor a folder of projects: one with a repository in it", in("office/clients/STATUS.md"), "", ""},
		{"or a level further down", in("office"), "", ""},
		{"a plain folder in one is a project, three levels down after its parent", in("office/clients/plans/q1.md"), in("office/clients/plans"), "clients-plans"},
		{"so is one in a client's folder", in("office/clients/acme/browser/index.html"), in("office/clients/acme/browser"), "acme-browser"},
		{"one beside a repository, two levels down by its own name", in("apps/notes-site/src/main.go"), in("apps/notes-site"), "notes-site"},
		{"a folder named for holding projects is gone through", in("src/tool-x/main.go"), in("src/tool-x"), "tool-x"},
		{"with a number that orders it too", in("2-projects/tool-y/main.go"), in("2-projects/tool-y"), "tool-y"},
		{"and one named for what it holds is still that", in("6-backup/old/a.tar"), "", ""},
		{"a folder that is gone, or on another machine, is none here", in("office/gone/plan.md"), "", ""},
		{"nor is one spelled with a variable", in("office/$d/plan.md"), "", ""},
	} {
		folder, name := workFolder(c.path, ws, f)
		if folder != c.folder || name != c.name {
			t.Errorf("%s: %q called %q, want %q called %q", c.what, folder, name, c.folder, c.name)
		}
	}
}

func TestAToolchainsFolderInTheHomeIsNoProject(t *testing.T) {
	// go build in a plain folder hands its compiler files of ~/go in full.
	// Anywhere else, a folder called go is a project.
	ws := workspace(t)
	lib := filepath.Join(ws, "go/pkg/mod/lib-x/a.go")
	if folder, name := workFolder(lib, ws, &repo.Finder{Home: ws}); folder != "" {
		t.Errorf("in the home: %q called %q", folder, name)
	}
	if folder, _ := workFolder(lib, ws, &repo.Finder{Home: filepath.Dir(ws)}); folder != filepath.Join(ws, "go") {
		t.Errorf("in a folder of projects: %q", folder)
	}
}

func TestAPathOfAnotherMachineNamesNothing(t *testing.T) {
	// Paths on a server, in a container and with a shell variable in them can
	// read like paths here: the home is often the same (/root). What is left
	// is where the command runs, or nothing.
	ws := workspace(t)
	handbook := filepath.Join(ws, "office/handbook")
	fp := testutil.NewFakeProc(t)
	f := &repo.Finder{Home: ws}
	for i, c := range []struct{ code, cwd, want string }{
		{`ssh prod "cd ` + ws + `/deploy/shop && docker compose up -d"`, ws, ""},
		{`ssh prod "tail ` + ws + `/deploy/shop/app.log"`, handbook, handbook},
		{`rsync -a output/ prod:` + ws + `/www/site/`, handbook, handbook},
		{`docker exec app ls ` + ws + `/app/server`, ws, ""},
		{`for d in a b; do cat ` + ws + `/$d/README.md; done`, ws, ""},
		{`wc -l ` + ws + `/*/README.md`, ws, ""},
	} {
		pid := 700 + i
		fp.Add(testutil.Proc{PID: pid, PPID: 1, Comm: "bash", Argv: []string{"/bin/bash", "-c", c.code}, Cwd: c.cwd, Started: time.Second})
		table := readTable(t, fp)
		if got, _ := commandPlace(table, []*procfs.Proc{table.ByPID[pid]}, f, nil, ws); got != c.want {
			t.Errorf("%s: %q, want %q", c.code, got, c.want)
		}
	}
}

func TestOnlyAFolderOfProjectsHasProjectFolders(t *testing.T) {
	ws := workspace(t)
	home := t.TempDir()
	for _, d := range []string{"thesis/chapters", "projects/game"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f := &repo.Finder{Home: home}
	for _, c := range []struct {
		what, start, started, want string
	}{
		{"one with a repository a level down", ws, "", ws},
		{"the home directory", home, "", home},
		{"one named for holding projects", filepath.Join(home, "projects"), "", filepath.Join(home, "projects")},
		{"a project of its own is none: its folders are its parts", filepath.Join(home, "thesis"), "", ""},
		{"and neither is one in a project", filepath.Join(ws, "office/handbook"), "", ""},
		{"nor a repository", filepath.Join(ws, "apps/web"), filepath.Join(ws, "apps/web"), ""},
		{"nor the root", "/", "", ""},
		{"nor where no one can tell", "", "", ""},
		{"nor a relative path", "relative/dir", "", ""},
	} {
		if got := workspaceOf(c.start, c.started, f); got != c.want {
			t.Errorf("%s: %q, want %q", c.what, got, c.want)
		}
	}
}

func TestAHomeReachedThroughALinkIsOneHome(t *testing.T) {
	// Spelled as the system does: a survey's paths are clean ones.
	homes := []string{filepath.FromSlash("/data/me"), filepath.FromSlash("/home/me")}
	for _, c := range []struct {
		p, want string
		ok      bool
	}{
		{"/data/me/work/office/x", "office/x", true},
		{"/home/me/work/office/x", "office/x", true},
		{"/home/me/work", "", false},
		{"/home/me2/work/office", "", false},
		{"/home/me/other/office", "", false},
	} {
		got, ok := below(filepath.FromSlash(c.p), filepath.FromSlash("/data/me/work"), homes)
		if got != filepath.FromSlash(c.want) || ok != c.ok {
			t.Errorf("below(%s) = %q, %v, want %q, %v", c.p, got, ok, c.want, c.ok)
		}
	}
}

func TestWhatAProjectFolderIsCalled(t *testing.T) {
	for _, c := range []struct {
		parts []string
		want  string
	}{
		{[]string{"handbook"}, "handbook"},
		{[]string{"office", "handbook"}, "handbook"},
		{[]string{"office", "acme", "browser"}, "acme-browser"},
		{[]string{"office", "src", "tool-x"}, "tool-x"},
		{[]string{"office", "01_projects", "tool-x"}, "tool-x"},
		{[]string{"office", "acme", "팀"}, "팀"},
	} {
		if got := folderName(c.parts); got != c.want {
			t.Errorf("folderName(%q) = %q, want %q", c.parts, got, c.want)
		}
	}
}

func TestAnAgentOutsideAnyRepositoryWorksInAFolder(t *testing.T) {
	ws := workspace(t)
	handbook := filepath.Join(ws, "office/handbook")
	plans := filepath.Join(ws, "office/clients/plans")
	fp := testutil.NewFakeProc(t)
	tty := testutil.TTY(t, t.TempDir(), "pane", time.Now())
	fp.Add(testutil.Proc{PID: 950, PPID: 1, Comm: "zellij", Argv: []string{"zellij", "--server", "/tmp/w"}, Started: time.Second})
	fp.Add(testutil.Proc{PID: 951, PPID: 950, Comm: "claude", Argv: []string{"claude"}, Stdin: tty, Cwd: ws, Started: 2 * time.Second})
	read := func() []Sighting {
		t.Helper()
		table := readTable(t, fp)
		return only(t, agentsAt(table, panes(table, 950, shellSet(nil)), []string{"claude"}, &repo.Finder{Home: filepath.Dir(ws)}, fp.Root)).Work
	}
	// A check run from the start folder on files of the handbook, in full, as
	// Claude Code runs its commands: the handbook.
	fp.Add(testutil.Proc{PID: 960, PPID: 951, Comm: "bash", Argv: []string{"/bin/bash", "-c",
		"python3 " + handbook + "/check.py " + handbook + "/output/book.pdf"}, Cwd: ws, Started: 50 * time.Second})
	if w := read(); len(w) != 1 || w[0].Place != handbook || w[0].Name != "handbook" || w[0].Mark != markOf(t, fp.Root, 960) {
		t.Errorf("named in full: %+v", w)
	}
	fp.Remove(960)
	// One that went there first: the folder its processes run in, from a
	// folder of the project.
	fp.Add(testutil.Proc{PID: 961, PPID: 951, Comm: "bash", Argv: []string{"/bin/bash", "-c", "cd chapters && ls"}, Cwd: handbook + "/chapters", Started: 60 * time.Second})
	fp.Add(testutil.Proc{PID: 962, PPID: 961, Comm: "ls", Argv: []string{"ls"}, Cwd: handbook + "/chapters", Started: 60 * time.Second})
	if w := read(); len(w) != 1 || w[0].Place != handbook {
		t.Errorf("run there: %+v", w)
	}
	fp.Remove(961)
	fp.Remove(962)
	// A command that touches a repository is the repository's, whatever
	// else it names.
	web := filepath.Join(ws, "apps/web")
	fp.Add(testutil.Proc{PID: 963, PPID: 951, Comm: "bash", Argv: []string{"/bin/bash", "-c", "cp " + handbook + "/output/book.pdf " + web + "/public/"}, Cwd: ws, Started: 70 * time.Second})
	if w := read(); len(w) != 1 || w[0].Place != web || w[0].Name != "" {
		t.Errorf("with a repository: %+v", w)
	}
	fp.Remove(963)
	// Only files of the start folder, or of a tool's hidden one: nowhere.
	fp.Add(testutil.Proc{PID: 964, PPID: 951, Comm: "bash", Argv: []string{"/bin/bash", "-c", "cat " + ws + "/README.md " + ws + "/.cache/x/y"}, Cwd: ws, Started: 80 * time.Second})
	if w := read(); len(w) != 0 {
		t.Errorf("the start folder's own: %+v", w)
	}
	fp.Remove(964)
	// A helper standing in the handbook that names a file of plans in full
	// works in plans, as with repositories.
	fp.Add(testutil.Proc{PID: 965, PPID: 951, Comm: "bash", Argv: []string{"/bin/bash", "-c", "wc -l " + plans + "/q1.md"}, Cwd: handbook, Started: 90 * time.Second})
	if w := read(); len(w) != 1 || w[0].Place != plans || w[0].Name != "clients-plans" {
		t.Errorf("named from elsewhere: %+v", w)
	}
	fp.Remove(965)
	// Two projects named once each: the one the command runs in, and from
	// the start folder, neither.
	fp.Add(testutil.Proc{PID: 966, PPID: 951, Comm: "bash", Argv: []string{"/bin/bash", "-c", "diff " + handbook + "/build.sh " + plans + "/q1.md"}, Cwd: handbook, Started: 100 * time.Second})
	if w := read(); len(w) != 1 || w[0].Place != handbook {
		t.Errorf("a tie, run in one: %+v", w)
	}
	fp.Remove(966)
	fp.Add(testutil.Proc{PID: 967, PPID: 951, Comm: "bash", Argv: []string{"/bin/bash", "-c", "diff " + handbook + "/build.sh " + plans + "/q1.md"}, Cwd: ws, Started: 110 * time.Second})
	if w := read(); len(w) != 0 {
		t.Errorf("a tie, run in neither: %+v", w)
	}
}

func TestAnAgentStartedInAFolderOfItsOwnNamesNoPartOfIt(t *testing.T) {
	// An agent started in the handbook, a project kept out of git, works on
	// the handbook as a whole: its chapters are no project of their own.
	ws := workspace(t)
	handbook := filepath.Join(ws, "office/handbook")
	fp := testutil.NewFakeProc(t)
	tty := testutil.TTY(t, t.TempDir(), "pane", time.Now())
	fp.Add(testutil.Proc{PID: 970, PPID: 1, Comm: "zellij", Argv: []string{"zellij", "--server", "/tmp/h"}, Started: time.Second})
	fp.Add(testutil.Proc{PID: 971, PPID: 970, Comm: "claude", Argv: []string{"claude"}, Stdin: tty, Cwd: handbook, Started: 2 * time.Second})
	fp.Add(testutil.Proc{PID: 972, PPID: 971, Comm: "bash", Argv: []string{"/bin/bash", "-c", "ls " + handbook + "/chapters/intro"}, Cwd: handbook + "/chapters", Started: 50 * time.Second})
	table := readTable(t, fp)
	if w := only(t, agentsAt(table, panes(table, 970, shellSet(nil)), []string{"claude"}, &repo.Finder{Home: filepath.Dir(ws)}, fp.Root)); len(w.Work) != 0 {
		t.Errorf("a part of its own folder: %+v", w.Work)
	}
}

func TestShellWords(t *testing.T) {
	for _, c := range []struct {
		code string
		want []string
	}{
		{`a 'b c' "d e" f\ g`, []string{"a", "b c", "d e", "f g"}},
		{`x;y&&z|w>v<(u)`, []string{"x", "y", "z", "u", "w", "v"}},
		{`'it'"'"'s' "say \"hi\" \$x \q"`, []string{"it's", `say "hi" $x \q`}},
		{"a \\\nb ''", []string{"a", "b", ""}},
		{"cat $(ls /srv/x) `pwd`", []string{"ls", "/srv/x", "pwd", "cat", "$(…)", "$(…)"}},
		{"'open", []string{"open"}},
	} {
		if got := shellWords(c.code); !slices.Equal(got, c.want) {
			t.Errorf("%q: %q, want %q", c.code, got, c.want)
		}
	}
}

func TestTheAgentsSettingsFolderIsNoProject(t *testing.T) {
	// CLAUDE_CONFIG_DIR and CODEX_HOME in the agent's environment are its
	// settings, a tool's, unless they hold the home or where it was started,
	// which hold projects.
	ws := projectsDir(t)
	for _, c := range []struct {
		env  []string
		want []string
	}{
		{[]string{"CLAUDE_CONFIG_DIR=" + ws + "/dotfiles/claude"}, []string{ws + "/dotfiles/claude"}},
		{[]string{"CODEX_HOME=" + ws + "/dotfiles/codex", "CLAUDE_CONFIG_DIR=relative/path"}, []string{ws + "/dotfiles/codex"}},
		// The home itself, a folder above it, the folder the agent was
		// started in, and / say nothing.
		{[]string{"CLAUDE_CONFIG_DIR=" + ws}, nil},
		{[]string{"CLAUDE_CONFIG_DIR=" + filepath.Dir(ws)}, nil},
		{[]string{"CLAUDE_CONFIG_DIR=" + ws + "/web-app"}, nil},
		{[]string{"CLAUDE_CONFIG_DIR=/"}, nil},
	} {
		fp := testutil.NewFakeProc(t)
		fp.Add(testutil.Proc{PID: 701, PPID: 1, Comm: "claude", Argv: []string{"claude"}, Cwd: ws + "/web-app", Env: c.env, Started: time.Second})
		table := readTable(t, fp)
		f := &repo.Finder{Home: ws}
		if got := settingsOf(fp.Root, table.ByPID[701], f.Homes(), table.Cwd(701)); !slices.Equal(got, c.want) {
			t.Errorf("%q: %q, want %q", c.env, got, c.want)
		}
	}
}

func TestPathologicalShellCodeReadsInLinearTime(t *testing.T) {
	// Heredocs in heredocs' lines and arrays in arrays read again at every
	// level once: 64 KiB took seconds.
	for name, code := range map[string]string{
		"nested heredocs": strings.Repeat("a<<A\n", 13000),
		"nested arrays":   strings.Repeat("a=(", 16000) + strings.Repeat(")", 16000),
		"runner heredocs": strings.Repeat("sudo ", 6000) + strings.Repeat("<<A ", 6000),
	} {
		start := time.Now()
		namedPaths([]string{"/bin/bash", "-c", code}, "/home/me", []string{"/home/me"}, nil)
		if d := time.Since(start); d > time.Second {
			t.Errorf("%s: %v", name, d)
		}
	}
}
