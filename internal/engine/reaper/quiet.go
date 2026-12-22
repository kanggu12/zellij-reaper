package reaper

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kanggu12/zellij-reaper/internal/core/policy"
	"github.com/kanggu12/zellij-reaper/internal/engine/inspect"
)

// Idle time comes from a session's terminals. Where none can be read, which is
// every session on Windows (a console has no terminal file), zellij's session
// files alone cannot stand in for them: they change with what zellij keeps
// track of (clients attaching and leaving, tabs, titles), not with what a pane
// prints. A detached session whose job ran for hours and just ended would look
// idle since it was detached, and go at once, where on Linux its terminal says
// the job just printed. Such a session is idle from the later of the first
// pass that found it quiet (no client attached, every pane at a prompt), so a
// job a pass saw running starts the wait over, and the last change of the
// session's metadata file, so a client that came and left between two passes
// does too.
//
// A pass changes that file itself: asked for the list of sessions, or a
// session for its clients, zellij writes it anew within a second or so
// (measured on 0.44.3 and 0.45.1). Taken for a client's, that would start the
// wait over at every pass, and with a pass an hour and a wait of twelve no such
// session would ever go. So a pass notes when it last asked zellij something,
// and looks at the file's time before it asks anything: a file no newer than
// that note tells of no client. Whatever else asks zellij, such as plan, an open
// dashboard or list-sessions typed by hand, still counts as a use, which only
// keeps a session longer.
//
// Passes run once an interval, so a session can go up to one interval late. A
// session none of whose panes has a process, and so no terminal, because their
// commands ended (policy.Facts.Childless), is timed the same way. A pass writes
// these times down; plan and the dashboard only read them.

// sourceQuiet is the activity source of a time taken from the book.
const sourceQuiet = "quiet"

// quietBook holds, per session, when a pass first found it quiet. A session
// is its name and its server's process ID, so a new server under an old name
// starts over.
type quietBook struct {
	path string
	at   map[string]time.Time
	// asked is when the last pass that wrote the book was done asking zellij.
	asked time.Time
	// changed is true when this survey added, moved or dropped an entry.
	changed bool
}

// askedKey is the book's line for asked: an entry of no session and no
// process, which a version from before it drops.
const askedKey = "\t"

// askedLag is how long after a question zellij may still write the file.
const askedLag = 5 * time.Second

// loadQuiet reads the book. A missing or unreadable one is empty: at worst a
// session's idle time starts over, which only keeps it longer.
func loadQuiet(path string) *quietBook {
	q := &quietBook{path: path, at: map[string]time.Time{}}
	if path == "" {
		return q
	}
	f, err := os.Open(path)
	if err != nil {
		return q
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		// name <TAB> server pid <TAB> unix seconds
		parts := strings.Split(sc.Text(), "\t")
		if len(parts) != 3 {
			continue
		}
		secs, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil {
			continue
		}
		q.at[parts[0]+"\t"+parts[1]] = time.Unix(secs, 0)
	}
	q.asked = q.at[askedKey]
	delete(q.at, askedKey)
	return q
}

// quietKey names a session in the book.
func quietKey(s inspect.Session) string {
	return s.Name() + "\t" + strconv.Itoa(s.Facts.ServerPID)
}

// apply sets the last activity of every running session whose terminals could
// not be read, and notes in the book what this survey saw: a session found
// quiet for the first time from now, a session no longer quiet or gone
// dropped. The last activity is the later of the first quiet pass and the last
// change of its metadata file that no pass caused: zellij rewrites it when a
// client attaches and when it leaves (measured on 0.44.3 and 0.45.1), so a
// session used between two passes, which no pass saw attached, starts its wait
// over when it was left. written holds the files' times from before this survey
// asked zellij anything (zellij.MetadataTimes).
func (q *quietBook) apply(sessions []inspect.Session, written map[string]time.Time, now time.Time) {
	seen := map[string]bool{}
	for i := range sessions {
		s := &sessions[i]
		if s.Listed.Exited || s.Facts.ActivitySource != "session files" || s.Facts.ServerPID == 0 {
			continue
		}
		k := quietKey(*s)
		seen[k] = true
		quiet := s.Facts.Attached == policy.No && s.Facts.BusyWith == ""
		since, known := q.at[k]
		switch {
		case !quiet:
			// In use now: when it goes quiet again, it starts over.
			if known {
				delete(q.at, k)
				q.changed = true
			}
			continue
		case !known:
			since = now.Truncate(time.Second)
			q.at[k] = since
			q.changed = true
			s.QuietFromNow = true
		default:
			// A client left after the first quiet pass: the wait starts over
			// there, and stays there once later passes write the file.
			if at := written[s.ID].Truncate(time.Second); at.After(q.asked.Add(askedLag)) && at.After(since) {
				since = at
				q.at[k] = since
				q.changed = true
			}
		}
		s.Facts.LastActive, s.Facts.ActivitySource = since, sourceQuiet
	}
	for k := range q.at {
		if !seen[k] {
			delete(q.at, k)
			q.changed = true
		}
	}
}

// forget drops a session, which a pass deleted.
func (q *quietBook) forget(s inspect.Session) {
	if q == nil {
		return
	}
	if _, ok := q.at[quietKey(s)]; ok {
		delete(q.at, quietKey(s))
		q.changed = true
	}
}

// save writes the book when this survey changed it, or it holds a session,
// whose file this pass made zellij write: now is when it was done asking.
func (q *quietBook) save(now time.Time) error {
	if q == nil || q.path == "" || (!q.changed && len(q.at) == 0) {
		return nil
	}
	// The book names sessions: for this user only, as the log is.
	if err := os.MkdirAll(filepath.Dir(q.path), 0o700); err != nil {
		return err
	}
	keys := make([]string, 0, len(q.at))
	for k := range q.at {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	fmt.Fprintf(&b, "%s\t%d\n", askedKey, now.Unix())
	for _, k := range keys {
		fmt.Fprintf(&b, "%s\t%d\n", k, q.at[k].Unix())
	}
	tmp := q.path + ".new"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, q.path)
}
