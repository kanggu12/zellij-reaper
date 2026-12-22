// Package inspect gathers the facts the policy decides on: for every session
// zellij lists, its files, its server, its panes and what runs in them, whether
// a client is attached, and when it was last used.
package inspect

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"time"

	"github.com/kanggu12/zellij-reaper/internal/core/policy"
	"github.com/kanggu12/zellij-reaper/internal/machine/procfs"
	"github.com/kanggu12/zellij-reaper/internal/machine/repo"
	"github.com/kanggu12/zellij-reaper/internal/machine/zellij"
)

// KnownShells are the programs that count as a prompt waiting for input.
var KnownShells = append([]string{
	"sh", "bash", "zsh", "fish", "dash", "ash", "ksh", "mksh", "oksh", "pdksh", "yash",
	"csh", "tcsh", "nu", "elvish", "xonsh", "pwsh", "ion", "osh", "oil", "hush", "rc", "es", "murex",
}, windowsShells()...)

// windowsShells are Windows's own shells, on Windows only: elsewhere a program
// called cmd is as likely a build of someone's ./cmd, which must not pass for
// a prompt.
func windowsShells() []string {
	if runtime.GOOS == "windows" {
		return []string{"powershell", "cmd"}
	}
	return nil
}

// ClientLister asks a running session for its attached clients.
type ClientLister interface {
	ListClients(ctx context.Context, name string) ([]zellij.ClientRow, error)
}

// Sources are where the facts come from. Tests point them at a fake /proc
// tree, a fake socket table and a fake zellij.
type Sources struct {
	// ProcRoot is the /proc directory.
	ProcRoot string
	// InfoDir is zellij's session_info directory.
	InfoDir string
	// SocketDirs are where zellij lists the sessions from, as far as it can be
	// worked out. The directories running servers name on their command lines
	// come after them (listedSocket).
	SocketDirs []string
	// UID is the user whose sessions are inspected.
	UID int
	// Clients asks sessions which clients are attached.
	Clients ClientLister
	// Sockets lists the kernel's Unix sockets (procfs.UnixSockets).
	Sockets func() ([]procfs.UnixSocket, error)
	// Now is the clock.
	Now func() time.Time
	// Index maps session names to the ids zellij 0.46 and later name their
	// sockets and directories by. Nil reads zellij's own, next to InfoDir;
	// LoadIndex reads it once for a survey.
	Index *zellij.Index
	// IndexErr is why LoadIndex could not read the index, nil when it could
	// or when there is none.
	IndexErr error
}

// LoadIndex reads zellij's session index into src.Index, once for a whole
// survey. When it cannot be read, no session's name can be told for sure:
// zellij, which cannot read it either, lists the sessions it keeps by id under
// their ids. Every session is then kept (policy.NameUnknown), and the error
// says why.
func (src *Sources) LoadIndex() error {
	x, err := zellij.ReadIndex(src.InfoDir)
	src.Index, src.IndexErr = &x, err
	return err
}

// index is the session index to judge by.
func (src Sources) index() zellij.Index {
	if src.Index != nil {
		return *src.Index
	}
	x, _ := zellij.ReadIndex(src.InfoDir)
	return x
}

// Rules are the settings that shape the facts.
type Rules struct {
	// Protected reports whether a name is protected, and by what.
	Protected func(name string) (bool, string)
	// ProtectCommands are programs that keep a running session.
	ProtectCommands []string
	// Shells are extra prompt programs (config.Shells).
	Shells []string
	// Agents are the coding agents (config.DefaultProtectCommands): a survey
	// notes where one works, for a pass to name its session after the project.
	Agents []string
	// Home is this user's home, which stands for no project.
	Home string
}

// Pane is one pane process of a running session.
type Pane struct {
	// PID is the pane's process, a child of the server.
	PID int
	// Command is what the pane runs ("bash", "htop", "claude --resume").
	Command string
	// Prompt is true when the pane is a shell waiting at its prompt.
	Prompt bool
	// Busy is what keeps the pane busy, empty when it is at a prompt.
	Busy string
	// TTY is the terminal the pane reads, and LastIO its last read or write
	// (the later of its atime and mtime).
	TTY    string
	LastIO time.Time
	// Cwd is the directory the pane works in, "" when it cannot be read.
	Cwd string
}

// Session is everything known about one listed session.
type Session struct {
	// Listed is zellij's own line for it.
	Listed zellij.Listed
	// ID is what its socket and its directory under session_info are called:
	// since zellij 0.46 an id that stays through renames (ByID), before that
	// its name.
	ID   string
	ByID bool
	// StartName is the name a session named by id started under, from the
	// environment its server started with; "" when it cannot be read.
	StartName string
	// Files are its directory under session_info.
	Files zellij.Files
	// Socket is the socket file of a running session ("" if not found), and
	// socket that file as it was when it was looked at (StillTheSame).
	Socket string
	socket socketID
	// Server is its server process (nil if none was found).
	Server *procfs.Server
	// ServerMatch says how the server was found: "socket file" (sock_diag)
	// or "command line".
	ServerMatch string
	// Panes are the pane processes of a running session.
	Panes []Pane
	// Clients is the number of attached clients, or -1 when unknown.
	Clients int
	// ServerSilent is set when the server did not answer list-clients: what
	// is known of its clients came from elsewhere, if from anywhere.
	ServerSilent bool
	// Facts is what the policy reads.
	Facts policy.Facts
	// Agents are the coding agents in the session, the first under each
	// pane, in the panes' order, and where each works as its commands show
	// now; none when no agent runs.
	Agents []AgentWork
	// Resurrected is true when zellij brought the session back from exited,
	// after a restart say: the file of panes it saved (zellij.Files.
	// LayoutBorn), which it needs to bring a session back, is older than the
	// socket the server made when it started. A new session gets that file a
	// while after its socket. MadeAnew is the other case. Both are false
	// until zellij has saved the panes, when the socket or the file cannot
	// be read, and where the file system or the system (Windows) does not
	// say when the two were made.
	Resurrected, MadeAnew bool
	// ServerStart is when its server started (procfs.StartMark), which tells
	// it from a later server that got the same pid, after a reboot say; 0
	// when it could not be read.
	ServerStart int64
	// Project is the project (a repository, or a folder in none) a pass
	// settled on for the session's agent from what it saw over several
	// surveys (reaper's project book), which auto_rename names the session
	// after; "" when it has none.
	Project string
	// ProjectName is what Project is called when it is a folder
	// (Sighting.Name), "" for a repository.
	ProjectName string
	// Former are the names the session had, as passes saw it (reaper's book
	// of former names): zellij 0.44 and 0.45 refuse a session a name it had
	// before, so auto_rename gives it a tail instead of asking.
	Former []string
	// QuietFromNow is set when the quiet book saw this session quiet for the
	// first time in this survey. A plan does not write the book, so a pass
	// later on is the first to record it, and its wait starts then.
	QuietFromNow bool
}

// Name is the session's name.
func (s Session) Name() string { return s.Listed.Name }

// StartedAs is the name the session's server was started under, which its command
// line keeps through every rename; "" when its server was not found. A session
// named by id has the id on its command line instead: the environment its
// server started with keeps the name.
func (s Session) StartedAs() string {
	if s.ByID {
		return s.StartName
	}
	if s.Server == nil || s.Server.Socket == "" {
		return ""
	}
	return filepath.Base(s.Server.Socket)
}

// Titles returns the session's terminal pane titles.
func (s Session) Titles() []string { return s.Files.Metadata.TerminalTitles() }

// WorkDir is the directory the session works in: where its first pane is now,
// which follows a cd, else where the session was started.
func (s Session) WorkDir() string {
	for _, p := range s.Panes {
		if p.Cwd != "" {
			return p.Cwd
		}
	}
	return s.Files.Layout.Cwd
}

// Gather inspects every listed session with one snapshot of /proc and of the
// kernel's socket table, so every session is judged against the same moment.
func Gather(ctx context.Context, src Sources, rules Rules, listed []zellij.Listed) ([]Session, error) {
	table, err := ReadProcesses(src)
	if err != nil {
		return nil, err
	}
	return GatherFrom(ctx, src, rules, listed, table)
}

// ReadProcesses takes the snapshot of /proc a survey judges by.
func ReadProcesses(src Sources) (*procfs.Table, error) {
	table, err := procfs.ReadSessions(src.ProcRoot)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", src.ProcRoot, err)
	}
	return table, nil
}

// GatherFrom is Gather with the snapshot of /proc already taken. The kernel's
// socket table is still read here, after zellij listed the sessions: listing
// connects to every session's socket, and a table read meanwhile would count
// those connections as clients.
func GatherFrom(ctx context.Context, src Sources, rules Rules, listed []zellij.Listed, table *procfs.Table) ([]Session, error) {
	servers := table.Servers(src.UID)
	// sock_diag can fail on kernels without unix_diag: fall back to matching
	// servers by command line, which works for sessions never renamed.
	var socks []procfs.UnixSocket
	if src.Sockets != nil {
		socks, _ = src.Sockets()
	}
	v := snapshot{
		src:     src,
		rules:   rules,
		table:   table,
		servers: servers,
		// The directory zellij lists from, then whatever running servers use.
		dirs:   socketDirs(servers, src.SocketDirs),
		socks:  socks,
		owners: socketOwners(table, servers),
		shells: shellSet(rules.Shells),
		idx:    src.index(),
		repos:  &repo.Finder{Home: rules.Home},
	}
	v.byCmdline = cmdlineTrusted(servers, v.dirs)
	out := make([]Session, len(listed))
	for i, l := range listed {
		out[i] = v.session(l)
	}
	attachChecks(ctx, src, out, socks, v.owners)
	for i := range out {
		out[i].Facts.Clients = out[i].Clients
	}
	return out, nil
}

// snapshot is what a survey read once, for all its sessions to be judged by.
type snapshot struct {
	src     Sources
	rules   Rules
	table   *procfs.Table
	servers []procfs.Server
	dirs    []string
	socks   []procfs.UnixSocket
	owners  map[uint32]int
	shells  map[string]bool
	idx     zellij.Index
	// byCmdline is whether a server may be found by the socket its command
	// line names: only while no session has been renamed (cmdlineTrusted).
	byCmdline bool
	// repos finds the repositories of the directories agents work in, each
	// directory once for the whole survey.
	repos *repo.Finder
}

// session gathers the facts of one listed session.
func (v snapshot) session(l zellij.Listed) Session {
	s := Session{Listed: l, Clients: -1, ID: v.idx.ID(l.Name)}
	s.ByID = s.ID != l.Name
	s.Facts.Name, s.Facts.Exited = l.Name, l.Exited
	if v.rules.Protected != nil {
		s.Facts.Protected, s.Facts.ProtectedBy = v.rules.Protected(l.Name)
	}
	// Measured on zellij's main branch with its index broken: zellij listed
	// the sessions by their ids, and a session protected by name would have
	// been judged as one nobody protects.
	s.Facts.NameUnknown = v.src.IndexErr != nil
	files, err := zellij.ReadFiles(v.src.InfoDir, s.ID)
	if err != nil {
		// An unreadable directory is treated like a missing one: kept.
		files = zellij.Files{Dir: filepath.Join(v.src.InfoDir, s.ID)}
	}
	s.Files = files
	s.Facts.HasInfo = files.Exists
	if l.Exited {
		v.exited(&s)
		return s
	}
	v.running(&s)
	return s
}

// exited fills in a session whose server is gone: its files stopped changing
// when the server died, which is a fair "last used" time.
func (v snapshot) exited(s *Session) {
	s.Facts.LastActive, s.Facts.ActivitySource = s.Files.Newest, "session files"
	// A socket file can outlive a server that was killed; only a server still
	// listening on it means the session is not gone. A server found by its
	// command line only keeps the session here, so that match counts after a
	// rename too: wrong, it keeps one more session, where missing a server
	// would delete the files of one that still runs.
	// So does one in any directory: its files may be this session's too.
	for _, sock := range socketsNamed(v.dirs, s.ID) {
		if srv, _ := findServer(sock, v.servers, v.socks, v.owners, true); srv != nil {
			s.Socket, s.Server = sock, srv
			s.Facts.ServerPID = srv.PID
			break
		}
	}
}

// running fills in a session with a server: its socket, its panes and what
// runs in them, and when they were last used.
func (v snapshot) running(s *Session) {
	s.Socket = listedSocket(v.dirs, v.src.SocketDirs, s.ID)
	s.Facts.SocketOK = s.Socket != ""
	if s.Socket != "" {
		s.socket = socketIDOf(s.Socket)
		s.Server, s.ServerMatch = findServer(s.Socket, v.servers, v.socks, v.owners, v.byCmdline)
	}
	if s.Server != nil {
		s.Facts.ServerPID = s.Server.PID
		s.Panes = panes(v.table, s.Server.PID, v.shells)
		if s.ByID {
			s.StartName = startName(v.table, s.Server.PID)
		}
	}
	s.Facts.PaneCount = len(s.Panes)
	for _, p := range s.Panes {
		if p.Busy != "" {
			s.Facts.BusyWith = p.Busy
			break
		}
	}
	// Last activity: the newest read or write on any pane's terminal. The
	// session files change with what zellij keeps track of (clients, tabs,
	// titles), not with what a pane prints, so they are only a fallback when
	// no terminal can be read.
	for _, p := range s.Panes {
		if p.LastIO.After(s.Facts.LastActive) {
			s.Facts.LastActive, s.Facts.ActivitySource = p.LastIO, "pane terminals"
		}
	}
	// The terminals the server holds are the panes', and one more where a
	// command ended and a job it left behind goes on printing: that pane has
	// no process to read the terminal from.
	if s.Server != nil {
		ttys, known := v.table.Terminals(s.Server.PID)
		for _, tty := range ttys {
			if at := procfs.LastIO(tty); at.After(s.Facts.LastActive) {
				s.Facts.LastActive, s.Facts.ActivitySource = at, "pane terminals"
			}
		}
		s.Facts.Childless = childless(v.table, s.Server.PID, ttys, known)
	}
	if s.Facts.LastActive.IsZero() {
		s.Facts.LastActive, s.Facts.ActivitySource = s.Files.Newest, "session files"
	}
	s.Facts.ProtectedCommand = protectedCommand(v.table, s.Server, len(s.Panes), s.Files, v.rules.ProtectCommands)
	s.Agents = agentsAt(v.table, s.Panes, v.rules.Agents, v.repos, v.src.ProcRoot)
	if s.Socket != "" && !s.Files.LayoutBorn.IsZero() {
		if sock, ok := zellij.Born(s.Socket); ok {
			s.Resurrected = s.Files.LayoutBorn.Before(sock)
			s.MadeAnew = !s.Resurrected
		}
	}
	if s.Server != nil {
		if p := v.table.ByPID[s.Server.PID]; p != nil {
			s.ServerStart, _ = procfs.StartMarkOf(v.src.ProcRoot, p)
		}
	}
}

// now reads the clock, the real one when none was set.
func (s Sources) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}
