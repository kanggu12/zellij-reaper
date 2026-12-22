# zellij-reaper internals

How the code is laid out, how it reads the machine, why it reads what it reads, and how it is tested. For what a pass
does from the outside, see [how it decides](how-it-decides.md).

## Layout

The packages sit in layers, and an import goes down the layers, never up. `internal/layers_test.go` fails on an import
that goes up, on I/O in the core layer, and on a folder that belongs to no layer. `internal/version` and
`internal/testutil` sit outside the layers: anyone may import them, and they import nothing of ours.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/layers-dark.svg">
  <img alt="The packages under internal/ in layers, highest first. front holds cli, tui, ui and i18n. app wires the rest. engine holds reaper, inspect, repair, resize and timers. settings holds config and protect. machine holds zellij, procfs, repo, sqlite, lock and logfile. core holds policy, rename, visible and duration, and does no I/O. An import goes down the layers, never up, and internal/layers_test.go fails otherwise." src="assets/layers-light.svg">
</picture>

| Package | Holds |
|:---|:---|
| `internal/core/policy` | `Decide(facts, thresholds, now)`: the rules; every rule is a row in a table test |
| `internal/core/rename` | names from what a session shows, within the socket path's byte budget |
| `internal/core/duration` | the durations of the settings and the log, `1d12h` |
| `internal/core/visible` | text from other programs, safe to show: a control character a terminal acts on is written out (`\x1b`) |
| `internal/machine/procfs` | one read of the process table (`/proc` on Linux, sysctl and lsof on macOS, Toolhelp on Windows), the kernel's Unix socket table over netlink (sock_diag, Linux), and which server a socket file belongs to |
| `internal/machine/zellij` | zellij's command line (`list-sessions`, `list-clients`, `delete-session`, rename) and its session files |
| `internal/machine/lock`, `logfile` | the pass lock (`flock`, `LockFileEx` on Windows), the decision log |
| `internal/machine/repo` | the git repository a directory is in, and whether a folder is a folder of projects, read from the file system without running git |
| `internal/machine/sqlite` | the rows of one table of an SQLite file, read-only and without SQLite: zellij 0.46's session index |
| `internal/settings/config`, `protect` | settings and their paths on each system, the protected list |
| `internal/engine/inspect` | the facts for every listed session, from one snapshot |
| `internal/engine/reaper` | `Plan`, the survey alone, and `Run`, the pass that acts on it |
| `internal/engine/repair`, `resize` | `recover` and `resize` |
| `internal/engine/timers` | the timers behind one interface: systemd units, launch agents, scheduled tasks; and moving the shell scripts over |
| `internal/app` | builds the pieces once from the settings |
| `internal/front/cli`, `tui` | the commands, the dashboard |
| `internal/front/ui`, `i18n` | colors, the session table and the words for verdicts, shared by both; English and Korean |
| `internal/version` | the version, commit and date the build stamps in |
| `internal/testutil` | fake machines for tests: a `/proc`, terminals with chosen times, real Unix sockets, session files |

## Reading the machine

A pass reads what it needs and changes a few of its own files; the only sessions it touches go through zellij's own
commands. `recover` alone goes around zellij, because it is for sessions zellij can no longer reach.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/touches-dark.svg">
  <img alt="A pass reads the system's processes and terminals, Linux's socket table, zellij's list and session files, your settings and its lists of names. It changes sessions only through zellij's own commands, and otherwise writes only its own files: its log and its lock, the list of names it gave, and its books of quiet sessions, agents' projects and the names sessions had. The protect and keep-name commands change the name lists too, install writes the settings and the timers, and setup can add a prompt hook to your shell's startup file. Only recover goes around zellij: it clears a broken session's files and can stop orphan servers." src="assets/touches-light.svg">
</picture>

`reaper.Plan` and `reaper.Run` share one survey: list the sessions, take one snapshot of `/proc` and one of the
socket table, read each session's files, tell who is attached, then decide. `/proc` is read while `zellij list-sessions`
runs, which is about half of a pass, and in part: every process's `stat`, which gives the tree, and the uid, command
line and fd 0 only of zellij's processes and what runs under them. The socket table is read after the list, because
listing connects to every server and those connections would count as clients. On a machine with 166 processes,
`plan` went from 40.2 ms to 31.0 ms with both; `version` alone takes 4.4 ms. `policy.Decide` returns the action, a code,
the evidence, how long the session still has to wait, and the checks in the order they ran, ending with the one that
decided. The log, `plan --json` and the dashboard each put that one verdict into their own words.

`zellij-reaper here` needs less: it walks up from its own process to the session's server, then matches the server's
listening socket to a file in the socket directory through the socket table, which stays right after a rename while
the server's command line keeps the first name. That is about a millisecond past start-up, and starts no zellij
process, so a prompt hook can run it every time.

| Fact | Read from | Why there |
|:---|:---|:---|
| sessions, exited or not | `zellij list-sessions --no-formatting` | zellij's own list; a name is everything before ` [Created`, so names with spaces survive |
| server and socket | the socket file's inode in the socket table, then `/proc/*/fd` | finds renamed sessions ([below](#renamed-sessions)) |
| panes | the server's child processes that read a terminal | zellij forks one process per pane, and runs helpers like `ps` that read none |
| busy | a pane process that is not a shell at its prompt, or a shell with a child | [below](#busy-panes) |
| last use | the newest read or write time of the panes' terminals | [below](#last-use) |
| attached | the socket table, then `zellij action list-clients` | [below](#attached-clients) |
| protected program | every process under the server; the saved layout only while a command pane waits to run (first, or again after it ended), or when no pane process is in sight or no pane states can be read | an agent runs as `claude`, `node .../claude-code/cli.js`, or a script; zellij leaves in the layout an agent that has quit |
| exited time | the newest modification time in the session's `session_info` directory | frozen when the server ended |

## Decisions

### Fail closed

Every check keeps the session when its fact is missing or uncertain: no session directory, no socket, no server, an
attach check that failed, no pane processes. The rules delete only when every check passed on a fact that could be read.

### Last use

The time of last use is the newest read or write time of the panes' terminals, which the kernel moves on input and
output only. zellij's session files are a poor clock for a running session: zellij 0.43 rewrites `session-metadata.kdl`
every second, and later releases whenever a client comes or goes or zellij is asked for its sessions, which every pass
does, so every session once looked used "0h" ago. They are the clock for exited sessions, whose files stop changing when
the server ends. Where a running session has no terminal to read (`reaper/quiet.go`: every session on Windows, and one
whose commands have all ended), a pass writes down when it first found it quiet and when it was done asking zellij, and
reads the time of `session-metadata.kdl` before it asks anything: a write no later than five seconds after the last pass
was done is that pass's, and any later one is a use, which starts the wait over. The saved layout does not count: zellij
saves it up to a minute after a pass asked.

Which terminals are the session's is read from its panes' processes, and on Linux also from the server, which holds the
master end of each (`/proc/<pid>/fdinfo` has its number): a job that a pane's command left behind when it ended still
prints there, and no pane has a process to show it.

### Attached clients

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/clients-dark.svg">
  <img alt="How a pass tells whether a client is attached. The kernel's socket table answers first: a connection with an open other end means attached, no connection means no client. When the table cannot tell, zellij's list-clients is asked, one session at a time. When that gives no answer, zellij's count in its metadata file can add a client. When nothing can tell, the session is kept as uncertain. A delete asks list-clients again first, and so does a rename with auto_rename_attached = false." src="assets/clients-light.svg">
</picture>

A client holds a connection to its server's socket, and the kernel's socket table shows it: the server's end carries the
listening socket's name and file, which the socket pairs a server keeps for itself do not, and the other end is open. On
zellij 0.43.1, 0.44.2, 0.44.3 and 0.45.1, with zero, one and two clients and on renamed sessions, counting those gives
the same number as `list-clients`.

The table comes first because it is one read for the whole pass and needs no process per session. Asking every server
was slower everywhere and unreliable on one release: zellij 0.44.2 answers `list-clients` calls that overlap with
nothing at all after a second, exit status 0, even when they go to different servers. `plan --json` over ten sessions,
300 times per release in the integration container:

| zellij | Asking every server, four at a time | The socket table first |
|:---:|---:|---:|
| 0.43.1 | 100 ms | 24 ms |
| 0.44.2 | 1125 ms, up to 5 s; 19% of verdicts `attach-unknown` | 26 ms |
| 0.44.3 | 123 ms | 27 ms |
| 0.45.1 | 104 ms | 26 ms |

`list-clients` stays for what the table cannot tell (no `unix_diag`, a client in another network namespace, whose
connection only that namespace lists, so the server holds a socket this table does not show; a connection whose other
end nobody can see), one session at a time, and for the second look before a delete, and before a rename with
`auto_rename_attached = false`: it asks the server about this very moment. An answer with nothing in it is asked again,
and so is one naming a client, because zellij 0.43 names the client that created a background session the first time it
is asked, and a real client is still there the second time.

Asking also changes something on 0.43.1: a background session asked early never saves its layout, so it would not show
as exited after a crash. That is one more reason for a pass to ask only what the table cannot tell.

The count in `session-metadata.kdl` lags: in the integration containers, a session made with `attach --create-background`
still had `connected_clients 1` ten seconds later on 0.45.1, and on 0.43.1 kept it until something else happened in the
session. It can only add a client, when the server does not answer. Browser clients are counted from the file as well,
so a session open in a browser is never taken for an idle one.

### Renamed sessions

When a session is renamed, zellij renames its socket file but keeps the server's command line (`--server
<first-name>`), and the kernel keeps the path the socket was bound to. Matching servers by command line, as the
shell scripts did, loses every renamed session: six months of the author's shell-version log hold 929
`server PID not found` verdicts on sessions it had renamed itself, none of which could ever be deleted.

The socket file's inode follows the rename. sock_diag (what `ss -x` reads) reports for each listening socket the inode
of its file (`UNIX_DIAG_VFS`), and `/proc/<pid>/fd` shows which process holds the socket. `internal/machine/procfs` asks
the kernel over netlink, so `ss` is not needed. The device number in `UNIX_DIAG_VFS` uses the kernel's own encoding
(`major << 20 | minor`), not the one `stat(2)` returns. On btrfs it is another number altogether: `stat` gives each
subvolume one of its own, and `UNIX_DIAG_VFS` the file system's, so there the device is read from the file's mount
(`procfs.FileID`: `statx`'s mount id, then `/proc/self/mountinfo`). Taken from `stat`, no renamed session had a server
on btrfs, and `recover --aggressive` took every server for an orphan. Without `unix_diag` the command line is the
fallback, and only while no session has been renamed: a rename moves the socket file and leaves the command line, so
after one, the name on a server's command line can be the file another session moved there. A command line naming no
socket file, or a socket file no command line names, turns the fallback off, and the running sessions are kept as
`no-server`.

The same matching lets `recover` tell a real orphan (a server whose socket file is gone) from a renamed session. The
shell version's `recover --aggressive` took every server whose first name had no file for an orphan, which includes
every renamed session. An orphan is still stopped only when no client is connected to it, no pane is busy, and
neither a protected program nor a protected name keeps it.

### Busy panes

A pane is idle when its process is a known shell by both its kernel name and its executable, started without a
script, with no child process. The shell scripts checked only for children, so a pane that runs a program directly
(`zellij run -- htop`, a command pane from a layout, where the program is the pane's process) looked idle. A script
started from its shebang has the script's name as its kernel name, so it is not taken for a shell either.

Not every child of a server is a pane. zellij runs `ps -ao ppid,args` to save its layouts, and plugins run commands of
their own; caught in the few milliseconds they live, those made an idle session look busy for that pass (a few verdicts
in every thousand with layouts saved once a second). A helper has no controlling terminal, because the server has none to
pass on, and every pane has one, whatever its input was pointed at afterwards: `nohup sleep 9` and `exec sleep 9
</dev/null` in a command pane are real jobs and stay panes. So a child with no controlling terminal and no terminal for
input is left out.

A `/proc` mounted with `hidepid` shows a user their own processes only. `sudo make` at a prompt is then a shell with no
child in sight. The kernel still lists the child's number among its parent's (`/proc/<pid>/task/*/children`), so where
process 1 is not in sight, each shell's list and the server's are read too (`procfs.Table.HiddenChild`).

A command pane whose command ended has no process at all, and a server with no child looks the same while it starts.
What tells a session where nothing runs any more is that the server has no child and holds no terminal's master end
(`procfs.Table.Terminals`), pass after pass for the whole wait: it holds one for as long as anything has the pane
open, a job the command left behind under process 1 among them (measured on 0.43.1, 0.44.3 and 0.45.1). Only Linux tells
which files a process holds that cheaply, so elsewhere such a session stays.

### zellij's directories

zellij 0.44 moved its socket and data directories from a version-named one (`0.43.1`) to `contract_version_1`. The
version from `zellij --version` picks the directory, taking the highest `contract_version_N` present for later
releases. Servers of the version before go on running in the other socket directory after an upgrade, and so does one
started without `XDG_RUNTIME_DIR`, and each can have a session of a name the listed ones have too. A delete goes by
name, to the session zellij lists, so a session is judged by the socket in the directory zellij lists from
(`inspect.listedSocket`); the directories running servers name on their command lines are looked in after it.

### Names

A name someone chose stays, and zellij leaves a way to tell: a server's command line keeps the name its session started
under through every rename. A session that still has that name was never renamed, so the only name to replace is one
zellij made up. zellij's own word lists tell such a name, since `web-app` has the same shape as `brave-peach`. A session
with another name was renamed, by a pass or by someone. A pass writes the names it gives in the list of given names, so
it can follow what the session shows next. The shell version and releases before 0.2.0 wrote no list but stamped every
name with the time of last use (`_1104-0931`), so that stamp tells their names. It has to be a real date and time:
`report_2025-2026` has its shape, and there is no month 20. Before 0.3.0, the only way to keep a name was the protected
list, which keeps the session from being reaped as well. Without it, the demo's `agent-refactor` became `claude`.

The list holds names, not sessions, and an entry can outlive its session for up to one pass. The command line is what
keeps that from costing anyone a name: a session someone starts under a name on the list still has the name it started
under. The decision log is no help here. It says which name a pass gave, not to which session, and zellij gives a name
out again once its session is gone; 0.3.2 read it, and replaced names people chose.

A session zellij brought back from exited, after a restart say, starts under the name it had, so its command line says
nothing of who gave that name. The panes zellij saved for it do: zellij needs them to bring a session back, keeps them
in `session-layout.kdl`, and writes that same file over, so for a session brought back the file is older than the new
server's socket, by their birth times (`zellij.Born`: `statx` on Linux, the birth time on macOS; none are read
elsewhere). A pass renames such a session again when the list of given names holds its name. Until zellij has saved the
panes, and where no birth times are read, the command line alone decides, as before 0.14.1.

A new session gets the file a while after its socket (60 seconds by default), and so does one started in a folder a
session left: a session deleted or stopped before zellij saved its panes can leave its metadata alone, which zellij does
not list. A folder with saved panes lists as exited, and `zellij -s` refuses its name, while `zellij attach -c` brings
that session back. A session made anew under a name on the list is someone's choice, and the next pass that sees it
takes the name off the list (`forgetChosen`), so the session keeps its name when zellij brings it back later.

zellij keeps nothing that tells a name it made up from the same words typed by a person: a session started either way,
in a terminal or in the background, has the same server command line, environment and files. So a person keeps such a
name once for each session: `r`, Tab and Enter in the dashboard, or `zellij-reaper keep-name NAME`. The name goes on
the list of kept names, which every pass reads first. A pass that cannot read that list renames nothing.

A name has to stay put to be useful, so it changes only when what the session shows changes, or the project its agent
works in. The shell version added the time of last use to every name, which renamed a session in use on every pass:
20,536 of the 20,839 renames in its author's log moved nothing but the time. `auto_rename_stamp` brings the stamp back
for those who want it, by the day or the minute.

A pass renames sessions someone is attached to as well: on a machine whose sessions stay attached, renaming only the
others left nothing to rename. The person in such a session sees its name change, and its panes keep the old name in
`ZELLIJ_SESSION_NAME`, so a `zellij` command run there without `--session` waits for a session by that name while any
other session runs. The prompt hook (`shell-hook`) keeps that variable current. `auto_rename_attached = false` renames
only the sessions nobody is attached to.

In a session where a coding agent runs, `inspect` finds the agent under each pane, and takes each child of an agent's
process for a command, with what runs under it, the newest first. A command works in the repository its processes name
most in their command lines, and else in the one most of them run in; a tie among the named goes to the one of them the
processes run in, else counts for none (`commandPlace`). A named path is an absolute or `~/` one within the command's
reach: under the home, under a directory one of its processes runs in, or beside the repository one runs in, unless that
folder is right under the root (`/opt` holds Homebrew's prefix), and not in the home's hidden folders. A command line is
read as commands, the shell's way (`commandPaths`): each one's first word is its program, no work, and so are what
`sudo`, `env`, `timeout` or `xargs` run and a script `source` or `.` reads (Claude Code sources a snapshot of its
settings before each command); an option's value (`sudo -u postgres`, `bash -o pipefail -c`) is neither. The code `eval`
and a shell's `-c` run is read the same way, quotes and all, so a quoted path with blanks is one path; a part in
brackets, braces or backquotes is commands of its own, after which the command around it goes on; a heredoc's lines are
what its command reads, code when that is a shell; arithmetic (`$((1<<20))`) is no code. A path in the agent's own
settings folder is a tool's too, wherever it is kept (`CLAUDE_CONFIG_DIR`, `CODEX_HOME` in the agent's environment): its
status line and hooks run from there; one that holds the home or the folder the agent was started in holds projects, and
is not left out. A path in a `bin` or `sbin` folder is a program's too (`python3 /opt/homebrew/bin/pytest`; Homebrew's
prefix on Apple silicon is a git checkout), and so are the `bin` folders on a `PATH`; npm's `.bin` is in the project
that installed it, and counts. It lists the projects the commands work in, each with the start of its newest command
there (`procfs.StartMarkOf`, the start the macOS and Windows readers give, or `stat` on Linux). A loop that starts a
process every few seconds is one command that way, and so is a language server. An agent that starts itself again as its
only child, as Gemini CLI does for more memory, works through that child. An agent is a program by its own name, or a
script an interpreter runs, by the script's file name or the npm package it is in, whose name has the agent's as a word
(`node .../claude-code/cli.js`); a folder of someone's own with an agent's name in its path, or another program's
argument, names nothing. `repo.Finder` walks up from a process's directory to a `.git`, without running git, counting a
worktree as the repository it was made from, a bare repository's too (git gives a worktree's git folder a `commondir`
file, and a submodule's none), and the home directory, also through a link, as no project; every folder a walk passes
keeps its answer for the rest of the survey, so the files of one folder cost one walk.

An agent started in a folder of projects (`workspaceOf`: the home, a folder named for holding them, `repo.IsHolder`,
or one with a repository in it or a level further down, `repo.Finder.IsWorkspace`) works outside any repository in a
project folder: each path a command runs in or names stands for the first folder on the way down from there that is
not a folder of projects itself (`workFolder`), and these are counted as repositories are (`pick`), so every folder of
a project, however deep, stands for it. A path names its folder when it is one (`repo.Finder.IsDir`), else the one it
is in. A hidden folder, one whose name begins with `_` and one named for what it holds (`repo.IsPart`: `notes`,
`output`, `6-backup`...) met on the way are the folder of projects' own, and name nothing, as a toolchain's folder in
the home does (`IsHomeOwn`: `~/go`), and an agent started in a folder of its own has no such folders: they are its
parts. A folder that does not exist names nothing either: a command line can spell one on another machine (`ssh`), in a
container or with a variable in it (`$d/notes.md`). `IsWorkspace` reads at most 64 folders of one, by name, and 1,024 a
level down in all, and leaves out the parts, so a clone in a project's `vendor` or `_scratch` does not make it a folder
of projects. It follows no link and enters no mount from elsewhere (`awayMounts`, told by the kernel's list of mounts),
since either may lead to a server that hangs. A home reached through a link has two spellings, and a named path is
tried under both (`below`). A project folder is called by its name, after the folder holding it too three levels or
more down (`folderName`), unless the two together are too long (`rename.Suggest`): its sighting carries that name, and
the book keeps it with the project.

A pass keeps a book of what it settled on (`reaper/projects.go`, the `projects` state file), keyed by the server's pid
and start and the name or id it started under, which a rename does not change: the place of the newest command, a
repository or a folder, when it started after the last one counted and ran in the same place as that one, becomes the
project, which `rename.Suggest` takes before any title; once commands settled one, moving it takes four in a row in one
other place (`leaveCount`), while the repository the agent was started in, which names the session until then, moves in
two. The agent the book counted for speaks for the session while it runs, whatever starts in its other panes. The book
keeps the project between commands, starts afresh for the next agent once that one ends, forgets it when no agent runs,
and drops a session no pass has seen for a day.

`rename.Suggest` looks at the focused pane first, then at the other panes that are still running. Once nobody is
attached zellij marks no tab active, so a pass starts from the first tab's focused pane. A title with something to say
becomes the name once the terminal noise is out of it: spinners and emoji, a command line's flags, the directories of
its paths, a URL's scheme, an ssh target's user. A shell's own title gives its directory, or the machine when it is
another one. A title that only names the program (`Claude Code` before its first task, `nvim`) goes after the directory
the first pane works in now, read from `/proc`, which follows a `cd` where the session's layout does not. A session with
no title to go by takes the program and the plain words after it, stopping at the first flag: a command line is not on
the screen the way a title is, and its arguments can hold a password. A metadata file caught while zellij rewrites it
gives no name at all. A name holds only English letters, digits, `-`, `_` and `.`: a word in another writing system, or
with an accent, is left out whole. Names stop at 32 characters, at the end of a word.

Two sessions showing one title get a `-2` tail, which then stays: the shell version compared names without it and
swapped such sessions between `-2` and `-3` on every pass. zellij 0.44 and 0.45 also refuse a session a name it has had
before, for as long as its server runs: the server keeps the names in memory, nothing on disk does, and another session
may take such a name (0.43 and the main branch give it back). With a client attached the refusal goes to that client,
which only writes it to zellij's log, and the command that asked exits 0 with the old name kept; `zellij.CLI.Rename`
sees the session still running under it (`ErrKept`). With no client attached, zellij says the name exists, though it did
not list it a moment before, and `Rename` returns `ErrHad`. What the two mean is the session's server's to say
(`zellij.RefusedBySession`), since an upgrade leaves the old servers running under a newer zellij: one named by id is
0.46 or later, a socket in a folder named after a version is that version's, and one in a contract folder is 0.44 or
0.45. From a server that gives names back, a kept name is a server that did not act on the rename, and a name said to
exist is taken (`GivenBack`). So with those versions a pass keeps a book of the names it saw each running session under
(`reaper/former.go`, the `former` state file, keyed as the project book is), and a session coming back to one of them
gets the tail straight away. A name the book did not know, one a session had before this version, say, the pass learns
from either refusal and asks for the next; a kept name costs a wait, so one rename moves past up to three of those
(`maxKept`) and fails at the fourth, and the next pass goes on from what it learned.

zellij does not protect a name that is taken. Since 0.44, `rename-session` exits 0 and moves the session's socket file
over the other session's, which leaves that other server running with no way to reach it. `zellij.CLI.Rename` looks at
the list first and refuses, then waits until zellij lists the new name before calling the rename done. A pass and the
dashboard also refuse a name whose socket file is already there, listed or not: zellij has left a session out of its
list for a moment right after renaming it. When zellij took the request and the new name does not show in time, the
dashboard keeps both names on the protected list, since the session may have either.

### Names and the socket path

A session's name is part of its socket path, and Linux caps a socket path at 107 bytes, macOS at 103. Early shell
versions cut names at 50 characters, which is 150 bytes for a title of three-byte characters; renamed past the limit, a
session kept a server no command could reach. Names are now cut by bytes, at a character boundary, to what the session's
own socket directory leaves, with room for a stamp and a collision suffix. `recover` repairs sessions broken the old
way.

### The log

People grep months of the log, so its words stay. The verdict texts (`REAP IDLE`, `SKIP client attached`,
...) and the `=== reaper start/end ===` lines stay fixed; new kinds of lines may be added. The log rotates by
renaming at the start of a pass, under the lock, so a pass is never split across the two files, and a rename that
fails is written into the log instead of stopping the pass. Whatever changes a session writes a line there: a pass, an
action by hand from the dashboard or a command, and `recover`, which writes each step as it takes it, so a repair cut
short has put down what it got done. A line that cannot be written stops none of them.

### One lock, and a second look

The timer, `zellij-reaper run`, `recover` and the dashboard's actions take the same `flock`; a pass that cannot get it
within 30 seconds (one for a names pass; five for an action by hand, in the dashboard or with `delete`, `rename` and
`keep-name`, and for the other commands) leaves the work to the one that holds it. A pass gathers every fact first and
then acts one session at a time, and each delete can take a moment, so it asks again just before each delete and, with
`auto_rename_attached = false`, each rename. The dashboard asks too before a delete by hand. Someone who attached in
between keeps the session. Last, before a delete or a rename by a pass, it looks whether the name still leads to the
session it judged (`inspect.Sources.StillTheSame`): the same id in zellij's index, the same socket file, and the same
server by pid and start. A session deleted meanwhile and made again under its name would otherwise go with the job in
it, since the old server's panes are gone and show nothing.

### The dashboard

The model holds the last plan and draws from it; every five seconds it asks its `Backend` for a new one. All I/O sits
behind `tui.Backend`, so the tests drive the real model with a fake backend.

## How fast a pass is

A pass reads the machine once, decides every session and exits; nothing stays running between passes.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/speed-dark.svg">
  <img alt="How long one pass takes and how much memory it uses, by the number of sessions: 13 sessions in 25.5 ms and 11.5 MB, 25 in 38.6 ms and 11.5 MB, 50 in 63.4 ms and 12.3 MB, 100 in 112.6 ms and 13.1 MB. The median of 40 runs of plan each, in a container on a Ryzen 9 9950X with zellij 0.45.1." src="assets/speed-light.svg">
</picture>

## Tests

A change comes with a test that fails without it. A bug report becomes a test first: a row in the policy table, a fake
machine in `inspect` or `reaper`, a dashboard state, or an integration scenario.

| Level | Where | What it shows |
|:---|:---|:---|
| Layers | `internal/layers_test.go` | no import goes up a layer, no I/O in the core layer, no folder outside the layers |
| Rules | `internal/core/policy` | every code, the order, the waits at their boundary, force, clock skew |
| Names | `internal/core/rename` | every kind of title, what says nothing, words in other writing systems, cuts at a word and by bytes, stamps, collision tails; fuzzing of names and tails |
| Parsers | `internal/machine/zellij`, `internal/machine/logfile`, `internal/settings/config` | `list-sessions`, `list-clients`, metadata and layout files recorded from zellij 0.44.2 and 0.45.1 (`testdata/`), fuzzed from those, KDL strings, log lines, settings and their errors |
| The kernel | `internal/machine/procfs` | `/proc` parsing on a fake tree, sock_diag against a real socket, matching a socket file to its server by start time |
| Repositories | `internal/machine/repo` | checkouts, nested ones, worktrees, submodules, a home kept in git, a linked `.git`, folders of projects |
| Facts | `internal/engine/inspect` | each kind of pane, a server's helpers, protected programs, the three sources of clients, renamed and exited sessions, the project an agent's commands work in, a repository or a folder, on fake machines |
| Passes | `internal/engine/reaper` | what is deleted and renamed, dry runs, force, the protected list, the lock, the log's exact lines |
| Setup | `internal/engine/timers` | unit files, a fresh install, moving the shell scripts over, the timer's status, uninstall |
| Dashboard | `internal/front/tui` | every state at five sizes in English and Korean, each frame exactly the terminal's size; every action |
| Real zellij | `test/integration` | every scenario on real sessions in every state, on each [tested release](setup.md#zellij-versions) and on arm64, in throwaway containers; weekly on zellij's newest release and its main branch (`.github/workflows/canary.yml`) |
| macOS and Windows | `test/native`, `.github/workflows/platforms.yml` | the unit tests on both, and real sessions on the runner itself: idle and busy panes, `here`, a rename, the timers, a pass that reaps; on Windows in a console of its own |

```sh
make check                               # gofmt, go vet, staticcheck, shellcheck, go test -race ./...
make integration                         # each tested zellij release in Docker; the sessions run with no network
make integration ZELLIJ_VERSIONS=0.45.1  # one release
make fuzz                                # every fuzz target, 30s each (FUZZTIME=10s for less)
make demo                                # the dashboard on demo sessions in a container, to try by hand
```

The integration scenarios make sessions in a container:

- idle sessions, with their terminals' times moved back
- busy ones: a shell running a command, a command pane, a stand-in coding agent
- a client attached through `script(1)`
- exited sessions, their server killed after zellij saved the layout
- a renamed one, a protected one, and two showing the same title
- titles to name: a long one, one with words in other writing systems, one that gives a name with a dot in it
- names: one zellij made up, and names people chose by starting a session or by renaming one, some of them two words
  from zellij's lists or in the shape of a stamp

Then they check `plan`, a dry run, a pass, a forced pass, `auto_rename`, `recover` and the other commands against what
zellij lists afterwards. A check that fails prints the plan, what zellij listed and the last pass in the log, so a rare
failure leaves its evidence in the test output.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/release-dark.svg">
  <img alt="From a change to a release. make check runs gofmt, go vet, staticcheck, shellcheck, the unit tests and the layers test. make integration compares each tested zellij release's word lists, then runs real sessions on it in throwaway containers. CI runs both, fuzzing, a release build and the macOS and Windows checks on every push to main and pull request. A vX.Y.Z tag runs all of CI on Linux, macOS and Windows, then builds the archives, installers and demo image, and installs the release to check the installers." src="assets/release-light.svg">
</picture>

**CI** (`.github/workflows/ci.yml`) runs `make check`, the integration scenarios once per zellij release, and a snapshot
release build on every push to `main` and every pull request; `.github/workflows/platforms.yml` runs the unit tests and
real sessions on macOS and Windows alongside. A new zellij release joins the matrix, and
`default_versions` in `test/integration/run.sh`, once it passes.

**A release** is a `vX.Y.Z` tag, a `## [X.Y.Z]` section in `CHANGELOG.md`, and a README release badge and install
commands naming it. `make badges` writes the badges, which are files since GitHub shows an image from another site
through a proxy that gives up after about four seconds, which shields.io often takes, and puts the release in the install
commands and file names of `README.md` and `docs/setup.md`; CI checks that both name the newest section.
`.github/workflows/release.yml` runs all of CI and the macOS and Windows checks on the tagged commit. Then GoReleaser
builds the archives and the checksums from `.github/goreleaser.yaml`, every archive named
`zellij-reaper-X.Y.Z-<system>-<machine>` (the version without its v; `x64` or `arm64`) and each archive holding a folder
of that name. Before it builds, `scripts/installers.sh` writes the release into copies of `scripts/install.sh` and
`scripts/install.ps1`, which go out as `zellij-reaper-X.Y.Z-linux-installer.sh` and `-macos-installer.sh` (the same
script) and `-windows-installer.ps1`, and install that release. The changelog section is the release notes; the demo
image goes to ghcr.io for amd64 and arm64; and `.github/workflows/installers.yml` runs the published scripts as the
README gives them, on Linux, macOS and Windows, and checks they installed that release.

**Not covered:** a timer firing (the containers and runners run zellij-reaper directly; the systemd units and their
install steps are tested against a stand-in `systemctl`, the launch agents and tasks are installed and read back on the
runners), distributions other than the Debian-based test image, WSL 2, macOS on Intel (the runner is Apple silicon),
Windows on arm64, how terminal emulators draw the dashboard, and zellij releases outside the matrix.
