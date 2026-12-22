package inspect_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kanggu12/zellij-reaper/internal/core/policy"
	"github.com/kanggu12/zellij-reaper/internal/core/rename"
	"github.com/kanggu12/zellij-reaper/internal/engine/inspect"
	"github.com/kanggu12/zellij-reaper/internal/machine/procfs"
	"github.com/kanggu12/zellij-reaper/internal/machine/zellij"
	"github.com/kanggu12/zellij-reaper/internal/testutil"
)

var now = time.Now()

// clients is a fake `list-clients`: rows per session, or an error.
type clients map[string]any

func (c clients) ListClients(_ context.Context, name string) ([]zellij.ClientRow, error) {
	switch v := c[name].(type) {
	case int:
		rows := make([]zellij.ClientRow, v)
		return rows, nil
	case error:
		return nil, v
	}
	return nil, nil
}

// machine is one fake machine: /proc, a socket directory, session_info.
type machine struct {
	proc    *testutil.FakeProc
	sockDir string
	info    string
	ttys    string
	socks   []procfs.UnixSocket
	clients clients
	// idx is zellij's session index; nil when it has none.
	idx *zellij.Index
}

func newMachine(t *testing.T) *machine {
	t.Helper()
	return &machine{
		proc:    testutil.NewFakeProc(t),
		sockDir: testutil.SocketDir(t),
		info:    filepath.Join(t.TempDir(), "session_info"),
		ttys:    t.TempDir(),
		clients: clients{},
	}
}

// server adds a running session: its socket, its server process (pid) and
// its session files. argvName is the name on the server's command line,
// which differs from name after a rename.
func (m *machine) server(t *testing.T, name, argvName string, pid int, metadata, layout string) string {
	t.Helper()
	sock := testutil.Socket(t, m.sockDir, name)
	m.proc.Add(testutil.Proc{PID: pid, PPID: 1, Comm: "zellij", Argv: []string{"/usr/bin/zellij", "--server", filepath.Join(m.sockDir, argvName)}, Sockets: []uint32{uint32(pid * 10)}})
	// The kernel's view: a listening socket whose file is sock.
	ino, dev, _ := procfs.FileID(sock)
	m.socks = append(m.socks, procfs.UnixSocket{Inode: uint32(pid * 10), State: 10, Name: filepath.Join(m.sockDir, argvName), VFSIno: ino, VFSDev: dev})
	testutil.SessionFiles(t, m.info, name, metadata, layout, now.Add(-time.Minute))
	return sock
}

// pane adds a pane process under a server, reading a terminal last used at.
func (m *machine) pane(t *testing.T, pid, server int, comm string, argv []string, at time.Time) {
	t.Helper()
	tty := testutil.TTY(t, m.ttys, filepath.Base(t.Name())+"-"+comm+"-"+time.Duration(pid).String(), at)
	m.proc.Add(testutil.Proc{PID: pid, PPID: server, Comm: comm, Argv: argv, Stdin: tty})
}

func (m *machine) gather(t *testing.T, withSocks bool, listed ...zellij.Listed) []inspect.Session {
	t.Helper()
	src := inspect.Sources{ProcRoot: m.proc.Root, InfoDir: m.info, SocketDirs: []string{m.sockDir}, UID: -1, Clients: m.clients, Index: m.idx}
	src.UID = osUID()
	if withSocks {
		src.Sockets = func() ([]procfs.UnixSocket, error) { return m.socks, nil }
	}
	rules := inspect.Rules{ProtectCommands: []string{"claude", "codex"}, Protected: func(n string) (bool, string) { return n == "keep", "protected list" }}
	out, err := inspect.Gather(context.Background(), src, rules, listed)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func running(name string) zellij.Listed { return zellij.Listed{Name: name} }

func TestIdleAndBusyPanes(t *testing.T) {
	m := newMachine(t)
	m.server(t, "idle", "idle", 100, testutil.Metadata(0, "Pane #1"), "")
	m.pane(t, 101, 100, "bash", []string{"-bash"}, now.Add(-3*time.Hour))
	m.pane(t, 102, 100, "zsh", []string{"/usr/bin/zsh", "-l"}, now.Add(-2*time.Hour))

	m.server(t, "shellcmd", "shellcmd", 200, testutil.Metadata(0, "Pane #1"), "")
	m.pane(t, 201, 200, "bash", []string{"/bin/bash"}, now)
	m.proc.Add(testutil.Proc{PID: 202, PPID: 201, Comm: "sleep", Argv: []string{"sleep", "99"}})

	m.server(t, "cmdpane", "cmdpane", 300, testutil.Metadata(0, "htop"), "")
	m.pane(t, 301, 300, "htop", []string{"htop"}, now)

	m.server(t, "script", "script", 400, testutil.Metadata(0, "build"), "")
	m.pane(t, 401, 400, "build.sh", []string{"/bin/bash", "./build.sh"}, now)

	m.server(t, "zombie", "zombie", 500, testutil.Metadata(0, "x"), "")
	m.proc.Add(testutil.Proc{PID: 501, PPID: 500, Comm: "bash", State: "Z"})

	got := m.gather(t, true, running("idle"), running("shellcmd"), running("cmdpane"), running("script"), running("zombie"))
	want := map[string]string{"idle": "", "shellcmd": "sleep 99", "cmdpane": "htop", "script": "/bin/bash ./build.sh"}
	for _, s := range got {
		f := s.Facts
		if s.Name() == "zombie" {
			if f.PaneCount != 0 {
				t.Errorf("zombie pane counted: %+v", f)
			}
			continue
		}
		if f.BusyWith != want[s.Name()] || f.ServerPID == 0 || !f.SocketOK || f.PaneCount == 0 {
			t.Errorf("%s: %+v", s.Name(), f)
		}
	}
	// Last activity is the newest pane terminal, not the session files.
	idle := got[0].Facts
	if idle.ActivitySource != "pane terminals" || now.Sub(idle.LastActive) > 2*time.Hour+time.Second || now.Sub(idle.LastActive) < 2*time.Hour-time.Second {
		t.Errorf("idle activity: %v from %s", now.Sub(idle.LastActive), idle.ActivitySource)
	}
}

func TestASessionKnowsWhenItsServerStarted(t *testing.T) {
	m := newMachine(t)
	m.server(t, "web", "web", 700, testutil.Metadata(0, "x"), "")
	// Its server started 7 s after boot: another server that gets its pid
	// later starts at another moment.
	m.proc.Remove(700)
	m.proc.Add(testutil.Proc{PID: 700, PPID: 1, Comm: "zellij", Argv: []string{"/usr/bin/zellij", "--server", filepath.Join(m.sockDir, "web")}, Sockets: []uint32{7000}, Started: 7 * time.Second})
	m.pane(t, 701, 700, "bash", []string{"-bash"}, now)
	got := m.gather(t, true, running("web"))
	want, _ := procfs.StartMark(m.proc.Root, 700)
	if len(got) != 1 || want == 0 || got[0].ServerStart != want {
		t.Errorf("server start %+v, want %d", got, want)
	}
}

func TestASessionZellijBroughtBackIsToldByItsSavedPanes(t *testing.T) {
	m := newMachine(t)
	const layout = "layout {\n}\n"
	// Made anew: its socket first, then the file of panes zellij saves.
	m.server(t, "fresh", "fresh", 800, testutil.Metadata(0, "x"), "")
	m.pane(t, 801, 800, "bash", []string{"-bash"}, now)
	time.Sleep(20 * time.Millisecond)
	testutil.SavePanes(t, m.info, "fresh", layout)
	// later starts a server whose socket comes after what is in its folder.
	later := func(name string, pid int) {
		time.Sleep(20 * time.Millisecond)
		sock := testutil.Socket(t, m.sockDir, name)
		m.proc.Add(testutil.Proc{PID: pid, PPID: 1, Comm: "zellij", Argv: []string{"/usr/bin/zellij", "--server", sock}, Sockets: []uint32{uint32(pid * 10)}})
		ino, dev, _ := procfs.FileID(sock)
		m.socks = append(m.socks, procfs.UnixSocket{Inode: uint32(pid * 10), State: 10, Name: sock, VFSIno: ino, VFSDev: dev})
		m.pane(t, pid+1, pid, "bash", []string{"-bash"}, now)
	}
	// Brought back from exited: the panes saved before, then the socket of
	// the server that started now.
	testutil.SessionFiles(t, m.info, "back", testutil.Metadata(0, "x"), "", now.Add(-time.Minute))
	testutil.SavePanes(t, m.info, "back", layout)
	later("back", 810)
	// A folder a session left before zellij saved its panes, and a new
	// session under that name: its panes are saved after its socket.
	testutil.SessionFiles(t, m.info, "stale", testutil.Metadata(0, "x"), "", now.Add(-time.Hour))
	later("stale", 820)
	time.Sleep(20 * time.Millisecond)
	testutil.SavePanes(t, m.info, "stale", layout)
	// One whose panes are not saved yet says nothing.
	testutil.SessionFiles(t, m.info, "young", testutil.Metadata(0, "x"), "", now.Add(-time.Hour))
	later("young", 830)
	if _, ok := zellij.Born(m.sockDir); !ok {
		t.Skip("this file system keeps no birth times")
	}
	got := map[string]inspect.Session{}
	for _, s := range m.gather(t, true, running("fresh"), running("back"), running("stale"), running("young")) {
		got[s.Name()] = s
	}
	for name, want := range map[string][2]bool{
		"fresh": {false, true},
		"back":  {true, false},
		"stale": {false, true},
		"young": {false, false},
	} {
		if s := got[name]; s.Resurrected != want[0] || s.MadeAnew != want[1] || s.Server == nil {
			t.Errorf("%s: resurrected %v, made anew %v, server %v; want %v", name, s.Resurrected, s.MadeAnew, s.Server, want)
		}
	}
}

func TestAServersHelpersAreNotPanes(t *testing.T) {
	m := newMachine(t)
	m.server(t, "s", "s", 100, testutil.Metadata(0, "x"), "")
	m.pane(t, 101, 100, "bash", []string{"-bash"}, now.Add(-3*time.Hour))
	// zellij saving its layout, and a plugin's command with its input piped.
	// Neither has a controlling terminal: the server has none to pass on.
	m.proc.Add(testutil.Proc{PID: 102, PPID: 100, Comm: "ps", Argv: []string{"ps", "-ao", "ppid,args"}, Stdin: "/dev/null"})
	m.proc.Add(testutil.Proc{PID: 103, PPID: 100, Comm: "wl-copy", Argv: []string{"wl-copy"}, Stdin: "pipe:[77]"})
	got := m.gather(t, false, running("s"))
	if len(got[0].Panes) != 1 || got[0].Facts.BusyWith != "" {
		t.Errorf("helpers taken for panes: %+v, busy with %q", got[0].Panes, got[0].Facts.BusyWith)
	}
	// zellij's ps caught as it exits, its input no longer readable: still a
	// helper. A ps in a pane has the pane's terminal, and is the pane's.
	m.proc.Add(testutil.Proc{PID: 105, PPID: 100, Comm: "ps", Argv: []string{"ps", "-ao", "ppid,args"}})
	if got := m.gather(t, false, running("s")); len(got[0].Panes) != 1 || got[0].Facts.BusyWith != "" {
		t.Errorf("an exiting ps taken for a pane: %+v, busy with %q", got[0].Panes, got[0].Facts.BusyWith)
	}
	m.proc.Add(testutil.Proc{PID: 106, PPID: 100, Comm: "ps", Argv: []string{"ps", "aux"}, Stdin: "/dev/pts/3", CTTY: 34819})
	if got := m.gather(t, false, running("s")); got[0].Facts.BusyWith != "ps aux" {
		t.Errorf("a pane running ps: busy with %q", got[0].Facts.BusyWith)
	}
	m.proc.Remove(106)
	// A child whose input cannot be read still counts: it might be a pane.
	m.proc.Add(testutil.Proc{PID: 104, PPID: 100, Comm: "htop", Argv: []string{"htop"}})
	if got := m.gather(t, false, running("s")); got[0].Facts.BusyWith != "htop" {
		t.Errorf("unreadable input: busy with %q", got[0].Facts.BusyWith)
	}
}

func TestAJobWithItsInputRedirectedIsStillAPane(t *testing.T) {
	// `nohup sleep 99999` and `exec sleep 1 </dev/null` in a command pane: real
	// jobs, whose input is not the terminal. The terminal stays their controlling
	// terminal, which is what tells them from a helper.
	for name, stdin := range map[string]string{"nohup": "/dev/null", "piped": "pipe:[77]"} {
		m := newMachine(t)
		m.server(t, "s", "s", 100, testutil.Metadata(0, "x"), "")
		m.pane(t, 101, 100, "bash", []string{"-bash"}, now.Add(-3*time.Hour))
		m.proc.Add(testutil.Proc{PID: 102, PPID: 100, Comm: "sleep", Argv: []string{"sleep", "99999"}, Stdin: stdin, CTTY: 34816})
		got := m.gather(t, false, running("s"))
		if len(got[0].Panes) != 2 || got[0].Facts.BusyWith != "sleep 99999" {
			t.Errorf("%s: panes %+v, busy with %q", name, got[0].Panes, got[0].Facts.BusyWith)
		}
	}
}

func TestProtectedCommands(t *testing.T) {
	m := newMachine(t)
	// The agent as its own process, as Claude Code's native binary runs.
	m.server(t, "native", "native", 100, testutil.Metadata(0, "x"), "")
	m.pane(t, 101, 100, "bash", []string{"-bash"}, now)
	m.proc.Add(testutil.Proc{PID: 102, PPID: 101, Comm: "claude", Argv: []string{"claude"}})
	// Through node, as the npm package runs.
	m.server(t, "node", "node", 200, testutil.Metadata(0, "x"), "")
	m.pane(t, 201, 200, "node", []string{"node", "/usr/lib/node_modules/@anthropic-ai/claude-code/cli.js"}, now)
	// Only in the layout: the command pane's program has finished and zellij
	// holds the pane to run it again, so no process is left to find.
	// heldPane is session metadata with a shell and a command pane zellij
	// holds, its command ended (exited true) or not run yet (exited false).
	heldPane := func(exited bool) string {
		return "panes {\n    pane {\n        is_plugin false\n        title \"-bash\"\n        exited false\n        is_held false\n    }\n" +
			fmt.Sprintf("    pane {\n        is_plugin false\n        title \"agent\"\n        exited %t\n        is_held true\n    }\n}\n", exited)
	}
	m.server(t, "layout", "layout", 300, heldPane(true), "layout {\n    pane command=\"codex\" {\n    }\n}\n")
	m.pane(t, 301, 300, "bash", []string{"-bash"}, now)
	// A word that only contains the name is not the program.
	m.server(t, "lookalike", "lookalike", 400, testutil.Metadata(0, "x"), "")
	m.pane(t, 401, 400, "bash", []string{"-bash"}, now)
	m.proc.Add(testutil.Proc{PID: 402, PPID: 401, Comm: "vim", Argv: []string{"vim", "claudette.txt"}})
	// The agent quit and its shell is all that is left. zellij saved the
	// layout while the agent ran and saves no layout of one plain shell, so the
	// file still names it: the process tree shows nothing runs.
	m.server(t, "quit", "quit", 500, testutil.Metadata(0, ""), "layout {\n    pane command=\"claude\" {\n        args \"--resume\"\n    }\n}\n")
	m.pane(t, 501, 500, "bash", []string{"/bin/bash"}, now)
	// No pane process in sight: the layout is all there is to go by.
	m.server(t, "unseen", "unseen", 600, testutil.Metadata(0, "x"), "layout {\n    pane command=\"claude\" {\n    }\n}\n")
	// A command pane that waits for its first run: a layout's start_suspended
	// pane, or the agent of a session zellij brought back.
	m.server(t, "suspended", "suspended", 700, heldPane(false), "layout {\n    pane\n    pane command=\"claude\" {\n        args \"--resume\"\n    }\n}\n")
	m.pane(t, 701, 700, "bash", []string{"-bash"}, now)
	// No pane states written to tell a held pane by: the layout counts.
	m.server(t, "nometa", "nometa", 800, "", "layout {\n    pane command=\"claude\" {\n    }\n}\n")
	m.pane(t, 801, 800, "bash", []string{"-bash"}, now)

	got := m.gather(t, true, running("native"), running("node"), running("layout"), running("lookalike"), running("quit"), running("unseen"),
		running("suspended"), running("nometa"))
	want := []string{"claude", "claude", "codex", "", "", "claude", "claude", "claude"}
	for i, s := range got {
		if s.Facts.ProtectedCommand != want[i] {
			t.Errorf("%s: protected command %q, want %q", s.Name(), s.Facts.ProtectedCommand, want[i])
		}
	}
}

func TestAttachChecks(t *testing.T) {
	m := newMachine(t)
	m.server(t, "meta", "meta", 100, testutil.Metadata(2, "x"), "")
	m.pane(t, 101, 100, "bash", []string{"-bash"}, now)
	m.server(t, "listed", "listed", 200, testutil.Metadata(0, "x"), "")
	m.pane(t, 201, 200, "bash", []string{"-bash"}, now)
	m.server(t, "alone", "alone", 300, testutil.Metadata(0, "x"), "")
	m.pane(t, 301, 300, "bash", []string{"-bash"}, now)
	m.server(t, "silent", "silent", 400, testutil.Metadata(0, "x"), "")
	m.pane(t, 401, 400, "bash", []string{"-bash"}, now)
	m.clients["listed"] = 1
	m.clients["alone"] = 0
	m.clients["silent"] = errors.New("no answer within 10s")
	// The metadata only counts when the server does not answer.
	m.clients["meta"] = errors.New("no answer within 10s")

	got := m.gather(t, false, running("meta"), running("listed"), running("alone"), running("silent"))
	want := []policy.Tri{policy.Yes, policy.Yes, policy.No, policy.Unknown}
	for i, s := range got {
		if s.Facts.Attached != want[i] {
			t.Errorf("%s: attached %v (%s), want %v", s.Name(), s.Facts.Attached, s.Facts.AttachDetail, want[i])
		}
	}
	if got[0].Clients != 2 || got[2].Clients != 0 || got[3].Clients != -1 {
		t.Errorf("client counts: %d %d %d", got[0].Clients, got[2].Clients, got[3].Clients)
	}
}

// attachedVia builds a session whose server holds its listening socket and one
// accepted connection, as the kernel's table shows them.
func attachedVia(t *testing.T, m *machine, peerListed bool) {
	t.Helper()
	sock := testutil.Socket(t, m.sockDir, "s")
	ino, dev, _ := procfs.FileID(sock)
	// The server holds its listening socket (1000) and one accepted
	// connection (4001) whose other end (5001) a client process holds.
	m.proc.Add(testutil.Proc{PID: 100, PPID: 1, Comm: "zellij", Argv: []string{"/usr/bin/zellij", "--server", sock}, Sockets: []uint32{1000, 4001}})
	m.pane(t, 101, 100, "bash", []string{"-bash"}, now)
	m.proc.Add(testutil.Proc{PID: 900, PPID: 1, Comm: "zellij", Argv: []string{"zellij", "attach", "s"}, Sockets: []uint32{5001}})
	m.socks = []procfs.UnixSocket{
		{Inode: 1000, State: 10, Name: sock, VFSIno: ino, VFSDev: dev},
		{Inode: 4001, State: 1, Name: sock, Peer: 5001},
	}
	if peerListed {
		m.socks = append(m.socks, procfs.UnixSocket{Inode: 5001, State: 1, Peer: 4001})
	}
	testutil.SessionFiles(t, m.info, "s", testutil.Metadata(0, "x"), "", now)
}

func TestTheSocketTableAnswersWithoutAsking(t *testing.T) {
	m := newMachine(t)
	attachedVia(t, m, true)
	// list-clients would say something else; it must not be asked.
	m.clients["s"] = errors.New("asked anyway")
	got := m.gather(t, true, running("s"))
	if got[0].Facts.Attached != policy.Yes || got[0].Clients != 1 {
		t.Errorf("a client in the table: %v, %d (%s)", got[0].Facts.Attached, got[0].Clients, got[0].Facts.AttachDetail)
	}
	if got[0].Facts.AttachDetail != "1 client(s) attached" {
		t.Errorf("the log's words changed: %s", got[0].Facts.AttachDetail)
	}
	// A server with only its listening socket: nobody is attached, and nobody
	// was asked.
	m = newMachine(t)
	m.server(t, "s", "s", 100, testutil.Metadata(0, "x"), "")
	m.pane(t, 101, 100, "bash", []string{"-bash"}, now)
	m.clients["s"] = errors.New("asked anyway")
	got = m.gather(t, true, running("s"))
	if got[0].Facts.Attached != policy.No || got[0].Clients != 0 {
		t.Errorf("no connection: %v, %d (%s)", got[0].Facts.Attached, got[0].Clients, got[0].Facts.AttachDetail)
	}
}

func TestAConnectionNobodyCanSeeIsAskedAbout(t *testing.T) {
	// The other end is not in this table: a client leaving, whose end has closed.
	// list-clients decides, and failing that nothing can tell.
	m := newMachine(t)
	attachedVia(t, m, false)
	m.clients["s"] = 0
	got := m.gather(t, true, running("s"))
	if got[0].Facts.Attached != policy.No {
		t.Errorf("server says nobody: %v (%s)", got[0].Facts.Attached, got[0].Facts.AttachDetail)
	}
	m.clients["s"] = 1
	got = m.gather(t, true, running("s"))
	if got[0].Facts.Attached != policy.Yes {
		t.Errorf("server says one: %v (%s)", got[0].Facts.Attached, got[0].Facts.AttachDetail)
	}
	m.clients["s"] = errors.New("no answer within 10s")
	got = m.gather(t, true, running("s"))
	if got[0].Facts.Attached != policy.Unknown || got[0].Clients != -1 {
		t.Errorf("no answer: %v, %d (%s)", got[0].Facts.Attached, got[0].Clients, got[0].Facts.AttachDetail)
	}
}

func TestAClientFromAnotherNetworkNamespaceIsAskedAbout(t *testing.T) {
	// The kernel lists such a connection only in that namespace: this table shows
	// the server listening and no connection, and the server holds a socket the
	// table does not list. That must not read as "nobody attached".
	m := newMachine(t)
	sock := testutil.Socket(t, m.sockDir, "s")
	ino, dev, _ := procfs.FileID(sock)
	m.proc.Add(testutil.Proc{PID: 100, PPID: 1, Comm: "zellij", Argv: []string{"/usr/bin/zellij", "--server", sock}, Sockets: []uint32{1000, 4001}})
	m.pane(t, 101, 100, "bash", []string{"-bash"}, now)
	m.socks = []procfs.UnixSocket{{Inode: 1000, State: 10, Name: sock, VFSIno: ino, VFSDev: dev}}
	testutil.SessionFiles(t, m.info, "s", testutil.Metadata(0, "x"), "", now)
	m.clients["s"] = 1
	got := m.gather(t, true, running("s"))
	if got[0].Facts.Attached != policy.Yes || got[0].Clients != 1 {
		t.Errorf("a client the table cannot see: %v, %d (%s)", got[0].Facts.Attached, got[0].Clients, got[0].Facts.AttachDetail)
	}
	if tri, detail := inspect.ListenerClients(procTable(t, m), 100, m.socks); tri != policy.Unknown {
		t.Errorf("recover would call it %v (%s)", tri, detail)
	}
}

func TestABrowserClientCountsWithNoConnection(t *testing.T) {
	// The table shows the server listening and nothing connected; zellij's file
	// counts a browser client. It counts whichever way the rest is read.
	m := newMachine(t)
	m.server(t, "web", "web", 100, testutil.Metadata(0, "x")+"web_client_count 1\n", "")
	m.pane(t, 101, 100, "bash", []string{"-bash"}, now)
	for _, withSocks := range []bool{true, false} {
		got := m.gather(t, withSocks, running("web"))
		if got[0].Facts.Attached != policy.Yes || got[0].Clients != 1 {
			t.Errorf("browser client, table %v: %v, %d", withSocks, got[0].Facts.Attached, got[0].Clients)
		}
	}
}

// procTable reads a fake machine's process table.
func procTable(t *testing.T, m *machine) *procfs.Table {
	t.Helper()
	table, err := procfs.Read(m.proc.Root)
	if err != nil {
		t.Fatal(err)
	}
	return table
}

// overlaps fails a test when two list-clients calls run at once.
type overlaps struct {
	t       *testing.T
	running atomic.Int32
}

func (o *overlaps) ListClients(context.Context, string) ([]zellij.ClientRow, error) {
	if o.running.Add(1) > 1 {
		o.t.Error("list-clients calls overlap, which makes zellij 0.44.2 answer nothing")
	}
	defer o.running.Add(-1)
	time.Sleep(5 * time.Millisecond)
	return nil, nil
}

func TestServersAreAskedOneAtATime(t *testing.T) {
	m := newMachine(t)
	var listed []zellij.Listed
	for i, name := range []string{"a", "b", "c", "d", "e", "f"} {
		pid := 100 + 10*i
		m.server(t, name, name, pid, testutil.Metadata(0, "x"), "")
		m.pane(t, pid+1, pid, "bash", []string{"-bash"}, now)
		listed = append(listed, running(name))
	}
	src := inspect.Sources{ProcRoot: m.proc.Root, InfoDir: m.info, SocketDirs: []string{m.sockDir}, UID: -1, Clients: &overlaps{t: t}, Now: time.Now}
	if _, err := inspect.Gather(context.Background(), src, inspect.Rules{}, listed); err != nil {
		t.Fatal(err)
	}
}

func TestRenamedSessionFindsItsServer(t *testing.T) {
	// After `rename-session`, the socket file has the new name but the
	// server's command line still has the first one.
	m := newMachine(t)
	m.server(t, "renamed", "original", 100, testutil.Metadata(0, "x"), "")
	m.pane(t, 101, 100, "bash", []string{"-bash"}, now)
	got := m.gather(t, true, running("renamed"))
	if got[0].Facts.ServerPID != 100 || got[0].ServerMatch != "socket file" {
		t.Errorf("with sock_diag: server %d via %q", got[0].Facts.ServerPID, got[0].ServerMatch)
	}
	// Without sock_diag the command line is all there is, and it names the
	// old session: the server is not found and the session is kept.
	got = m.gather(t, false, running("renamed"))
	if got[0].Facts.ServerPID != 0 {
		t.Errorf("without sock_diag: matched server %d by a stale command line", got[0].Facts.ServerPID)
	}
	if v := policy.Decide(got[0].Facts, policy.Thresholds{}, now); v.Code != policy.NoServer {
		t.Errorf("verdict without a server: %s", v.Code)
	}
}

func TestASessionRenamedIntoAnothersFirstNameIsNotJudgedByIt(t *testing.T) {
	// Without sock_diag. bar was renamed baz, and later foo was renamed bar:
	// the file bar is foo's server's now, while bar's first server still has
	// bar on its command line. Matched by that, bar (busy) would be judged by
	// the other server's idle pane, and reaped.
	m := newMachine(t)
	m.server(t, "baz", "bar", 100, testutil.Metadata(0, "x"), "")
	m.pane(t, 101, 100, "bash", []string{"-bash"}, now.Add(-5*time.Hour))
	m.server(t, "bar", "foo", 200, testutil.Metadata(0, "x"), "")
	m.pane(t, 201, 200, "htop", []string{"htop"}, now)
	got := m.gather(t, false, running("bar"), running("baz"))
	for _, s := range got {
		if s.Facts.ServerPID != 0 {
			t.Errorf("%s matched to server %d by a command line a rename made wrong", s.Name(), s.Facts.ServerPID)
		}
		if v := policy.Decide(s.Facts, policy.Thresholds{}, now); v.Code != policy.NoServer {
			t.Errorf("%s: %s", s.Name(), v.Code)
		}
	}
	// With nothing renamed the command line is right, and is used.
	m = newMachine(t)
	m.server(t, "plain", "plain", 300, testutil.Metadata(0, "x"), "")
	m.pane(t, 301, 300, "bash", []string{"-bash"}, now)
	if got := m.gather(t, false, running("plain")); got[0].Facts.ServerPID != 300 || got[0].ServerMatch != "command line" {
		t.Errorf("never renamed: server %d via %q", got[0].Facts.ServerPID, got[0].ServerMatch)
	}
}

func TestAnExitedSessionWithItsServerUpIsKeptAfterARename(t *testing.T) {
	// Without sock_diag, and with a rename showing, a running session is not
	// matched by its command line. An exited one still is: zellij lists it as
	// exited while its server still serves the socket, and a server found
	// only keeps it, where a server missed would have its files deleted.
	m := newMachine(t)
	m.server(t, "renamed", "original", 100, testutil.Metadata(0, "x"), "")
	m.server(t, "old", "old", 200, testutil.Metadata(0, "x"), "")
	got := m.gather(t, false, running("renamed"), zellij.Listed{Name: "old", Exited: true})
	if got[1].Facts.ServerPID != 200 {
		t.Errorf("the exited session's server: %d", got[1].Facts.ServerPID)
	}
	if v := policy.Decide(got[1].Facts, policy.Thresholds{}, now); v.Code != policy.ExitedLive {
		t.Errorf("verdict: %s", v.Code)
	}
}

func TestExitedAndMissing(t *testing.T) {
	m := newMachine(t)
	testutil.SessionFiles(t, m.info, "gone", testutil.Metadata(0, "x"), "layout {\n}\n", now.Add(-50*time.Hour))
	got := m.gather(t, true, zellij.Listed{Name: "gone", Exited: true}, running("nofiles"), running("keep"))
	g := got[0].Facts
	if !g.HasInfo || g.ActivitySource != "session files" || now.Sub(g.LastActive) < 49*time.Hour {
		t.Errorf("exited: %+v", g)
	}
	if got[1].Facts.HasInfo || got[1].Facts.SocketOK {
		t.Errorf("nothing on disk: %+v", got[1].Facts)
	}
	if !got[2].Facts.Protected || got[2].Facts.ProtectedBy != "protected list" {
		t.Errorf("protected: %+v", got[2].Facts)
	}
}

func TestEveryKnownShellSaysNothingAsATitle(t *testing.T) {
	// The shells a pane can be idle in are the titles that name nothing.
	for _, shell := range inspect.KnownShells {
		in := rename.Input{Titles: []string{shell}, Cwd: "/srv/web-app"}
		if got := rename.Suggest(in, rename.MaxBase); got != "web-app" {
			t.Errorf("%s: got %q", shell, got)
		}
	}
}

func TestASessionKeptByIDIsFoundByItsID(t *testing.T) {
	m := newMachine(t)
	// zellij 0.46: socket, directory and command line carry the id, and the
	// environment the server started with has the name it started under.
	m.server(t, "0a1b2c3d4e5f", "0a1b2c3d4e5f", 100, testutil.Metadata(0, "Pane #1"), "")
	m.proc.SetEnv(100, "ZELLIJ=0", "ZELLIJ_SESSION_NAME=quiet-magpie")
	// Its panes were opened after the rename, so they have the new name: the
	// first one, which had the first, is gone.
	m.proc.Add(testutil.Proc{PID: 101, PPID: 100, Comm: "bash", Argv: []string{"-bash"}, Started: 2 * time.Second,
		Stdin: testutil.TTY(t, m.ttys, "first", now.Add(-3*time.Hour)), Env: []string{"ZELLIJ_SESSION_NAME=notes"}})
	m.proc.Add(testutil.Proc{PID: 102, PPID: 100, Comm: "bash", Argv: []string{"-bash"}, Started: 9 * time.Second,
		Stdin: testutil.TTY(t, m.ttys, "second", now.Add(-2*time.Hour)), Env: []string{"ZELLIJ_SESSION_NAME=notes"}})
	// A server whose environment cannot say: its pane's name is not taken
	// for the one the session started under.
	m.server(t, "aabbccddeeff", "aabbccddeeff", 200, testutil.Metadata(0, "Pane #1"), "")
	m.proc.Add(testutil.Proc{PID: 201, PPID: 200, Comm: "bash", Argv: []string{"-bash"},
		Stdin: testutil.TTY(t, m.ttys, "third", now.Add(-time.Hour)), Env: []string{"ZELLIJ_SESSION_NAME=lucky-duck"}})
	// An exited session's directory is named by its id too.
	testutil.SessionFiles(t, m.info, "ffeeddccbbaa", "", "layout {\n}\n", now.Add(-100*time.Hour))
	// zellij lists this one as exited, and a server still listens on its
	// socket: the session is not gone.
	m.server(t, "112233445566", "112233445566", 300, "", "layout {\n}\n")
	idx := zellij.NewIndex(map[string]string{"notes": "0a1b2c3d4e5f", "old-work": "ffeeddccbbaa", "half-gone": "112233445566", "lucky-duck": "aabbccddeeff"})
	m.idx = &idx
	out := m.gather(t, true, running("notes"), zellij.Listed{Name: "old-work", Exited: true}, zellij.Listed{Name: "half-gone", Exited: true}, running("lucky-duck"))
	s := out[0]
	if !s.ByID || s.ID != "0a1b2c3d4e5f" || !s.Files.Exists || s.Server == nil || len(s.Panes) != 2 {
		t.Fatalf("running session: %+v", s)
	}
	if s.StartedAs() != "quiet-magpie" {
		t.Errorf("started as %q, want the server's quiet-magpie", s.StartedAs())
	}
	if u := out[3]; !u.ByID || u.Server == nil || u.StartedAs() != "" {
		t.Errorf("a server that cannot say: started as %q, want none: %+v", u.StartedAs(), u)
	}
	// Judged by its panes: idle for two hours, not unknown.
	if got := s.Facts.LastActive; !got.Equal(now.Add(-2*time.Hour).Truncate(time.Second)) && got.Before(now.Add(-2*time.Hour-time.Second)) {
		t.Errorf("last active %v", got)
	}
	e := out[1]
	if !e.ByID || !e.Files.Exists || !e.Files.HasLayout || e.Facts.LastActive.After(now.Add(-99*time.Hour)) {
		t.Errorf("exited session: %+v", e)
	}
	if h := out[2]; h.Server == nil || h.Server.PID != 300 {
		t.Errorf("an exited session with a live server: %+v", h)
	}
}

func TestASessionIsJudgedByTheServerZellijListsIt(t *testing.T) {
	// Two servers in two socket directories, each with a session "work": the
	// lower pid is an older zellij's, idle for hours, and the one zellij
	// lists runs a job. A delete by name would end the one with the job.
	m := newMachine(t)
	old := &machine{proc: m.proc, sockDir: testutil.SocketDir(t), info: m.info, ttys: m.ttys}
	old.server(t, "work", "work", 100, testutil.Metadata(0, "x"), "")
	old.pane(t, 101, 100, "bash", []string{"-bash"}, now.Add(-5*time.Hour))
	m.server(t, "work", "work", 200, testutil.Metadata(0, "x"), "")
	m.pane(t, 201, 200, "sleep", []string{"sleep", "99"}, now.Add(-5*time.Hour))
	m.socks = append(m.socks, old.socks...)
	for _, withSocks := range []bool{true, false} {
		if s := m.gather(t, withSocks, running("work"))[0]; s.Server == nil || s.Server.PID != 200 || s.Facts.BusyWith != "sleep 99" {
			t.Errorf("socket table %v: judged by %+v, busy with %q", withSocks, s.Server, s.Facts.BusyWith)
		}
	}
	// Where zellij lists from is not known, or holds no such session: one
	// elsewhere is taken alone, and of two none is.
	src := inspect.Sources{ProcRoot: m.proc.Root, InfoDir: m.info, SocketDirs: []string{t.TempDir()}, UID: osUID(), Clients: m.clients,
		Sockets: func() ([]procfs.UnixSocket, error) { return m.socks, nil }}
	gather := func(l zellij.Listed) inspect.Session {
		t.Helper()
		out, err := inspect.Gather(t.Context(), src, inspect.Rules{}, []zellij.Listed{l})
		if err != nil {
			t.Fatal(err)
		}
		return out[0]
	}
	if s := gather(running("work")); s.Server != nil || s.Facts.SocketOK {
		t.Errorf("two elsewhere: judged by %+v", s.Server)
	}
	// Listed as exited, any server of that name keeps it.
	if s := gather(zellij.Listed{Name: "work", Exited: true}); s.Facts.ServerPID == 0 {
		t.Error("exited, with two servers of its name: no server found")
	}
	old.server(t, "solo", "solo", 300, testutil.Metadata(0, "x"), "")
	m.socks = append(m.socks, old.socks[len(old.socks)-1])
	if s := gather(running("solo")); s.Server == nil || s.Server.PID != 300 {
		t.Errorf("one elsewhere: judged by %+v", s.Server)
	}
}

func TestAServerWithNothingUnderItIsChildless(t *testing.T) {
	m := newMachine(t)
	// Every command ended; one of them waits to be collected.
	m.server(t, "ended", "ended", 100, testutil.Metadata(0, "x"), "")
	m.proc.Add(testutil.Proc{PID: 101, PPID: 100, Comm: "make", State: "Z"})
	// A child told from a pane by signs alone: not enough to say nothing runs.
	m.server(t, "helper", "helper", 200, testutil.Metadata(0, "x"), "")
	m.proc.Add(testutil.Proc{PID: 201, PPID: 200, Comm: "sync", Argv: []string{"sync"}, Stdin: "/dev/null"})
	m.server(t, "shell", "shell", 300, testutil.Metadata(0, "x"), "")
	m.pane(t, 301, 300, "bash", []string{"-bash"}, now)
	// A job its command left behind, under process 1 by now, writes to the
	// pane: the server holds the terminal for it.
	m.server(t, "job", "job", 400, testutil.Metadata(0, "x"), "")
	if err := os.Symlink("/dev/pts/ptmx", filepath.Join(m.proc.Root, "400", "fd", "20")); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"ended": true, "helper": false, "shell": false, "job": false, "missing": false}
	for _, s := range m.gather(t, true, running("ended"), running("helper"), running("shell"), running("job"), running("missing")) {
		if s.Facts.Childless != want[s.Name()] {
			t.Errorf("%s: childless %v, panes %d", s.Name(), s.Facts.Childless, s.Facts.PaneCount)
		}
	}
}

func TestAProgramThisUserCannotSeeIsBusy(t *testing.T) {
	// On a machine that hides other users' processes, a job run with sudo is
	// only a number among its shell's children, and a pane that runs one
	// itself only one among the server's.
	m := newMachine(t)
	m.server(t, "typed", "typed", 100, testutil.Metadata(0, "x"), "")
	m.proc.Add(testutil.Proc{PID: 101, PPID: 100, Comm: "bash", Argv: []string{"-bash"}, Unseen: []int{150}})
	m.server(t, "ran", "ran", 200, testutil.Metadata(0, "x"), "")
	m.pane(t, 201, 200, "bash", []string{"-bash"}, now.Add(-5*time.Hour))
	m.proc.Add(testutil.Proc{PID: 200, PPID: 1, Comm: "zellij", Argv: []string{"/usr/bin/zellij", "--server", filepath.Join(m.sockDir, "ran")}, Unseen: []int{201, 250}})
	m.proc.AddSocket(200, 2000)
	busy := func(name string) string { return m.gather(t, true, running(name))[0].Facts.BusyWith }
	for _, name := range []string{"typed", "ran"} {
		if got := busy(name); got != "another user's program" {
			t.Errorf("%s: busy with %q", name, got)
		}
	}
	// Where every process is in sight, one that is not is gone.
	m.proc.Add(testutil.Proc{PID: 1, Comm: "init"})
	for _, name := range []string{"typed", "ran"} {
		if got := busy(name); got != "" {
			t.Errorf("%s, all in sight: busy with %q", name, got)
		}
	}
}

func TestStillTheSame(t *testing.T) {
	// survey is a machine with one session, as a survey saw it.
	survey := func(t *testing.T) (*machine, inspect.Sources, inspect.Session) {
		m := newMachine(t)
		m.server(t, "work", "work", 100, testutil.Metadata(0, "x"), "")
		m.pane(t, 101, 100, "bash", []string{"-bash"}, now)
		src := inspect.Sources{ProcRoot: m.proc.Root, InfoDir: m.info, SocketDirs: []string{m.sockDir}}
		return m, src, m.gather(t, true, running("work"))[0]
	}
	for _, c := range []struct {
		what   string
		change func(t *testing.T, m *machine, src *inspect.Sources)
		same   bool
	}{
		{"nothing changed", func(*testing.T, *machine, *inspect.Sources) {}, true},
		{"its server is gone", func(_ *testing.T, m *machine, _ *inspect.Sources) { m.proc.Remove(100) }, false},
		{"another process has its server's pid", func(_ *testing.T, m *machine, _ *inspect.Sources) {
			m.proc.Remove(100)
			m.proc.Add(testutil.Proc{PID: 100, PPID: 1, Comm: "zellij", Argv: []string{"zellij", "--server", "x"}, Started: time.Hour})
		}, false},
		{"its socket is gone", func(t *testing.T, m *machine, _ *inspect.Sources) {
			if err := os.Remove(filepath.Join(m.sockDir, "work")); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"it was renamed, and another made under its name", func(t *testing.T, m *machine, _ *inspect.Sources) {
			if err := os.Rename(filepath.Join(m.sockDir, "work"), filepath.Join(m.sockDir, "moved")); err != nil {
				t.Fatal(err)
			}
			testutil.Socket(t, m.sockDir, "work")
		}, false},
		{"one of its name came up where zellij lists from", func(t *testing.T, _ *machine, src *inspect.Sources) {
			src.SocketDirs = []string{testutil.SocketDir(t)}
			testutil.Socket(t, src.SocketDirs[0], "work")
		}, false},
	} {
		t.Run(c.what, func(t *testing.T) {
			m, src, s := survey(t)
			c.change(t, m, &src)
			if same, why := src.StillTheSame(s); same != c.same || same == (why != "") {
				t.Errorf("same %v (%s), want %v", same, why, c.same)
			}
		})
	}
}
