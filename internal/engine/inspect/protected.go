package inspect

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/kanggu12/zellij-reaper/internal/machine/procfs"
	"github.com/kanggu12/zellij-reaper/internal/machine/zellij"
)

// protectedCommand finds a protected program in a running session: in its
// process tree, or, where the process tree cannot tell, in its saved layout.
//
// The layout only speaks for what the process tree cannot show. zellij saves
// in it the program each pane runs at that moment, `claude` typed at a shell
// included, and stops saving once the session is down to one plain shell: the
// file can name an agent that quit hours ago. So when the tree shows the
// session's panes (panes > 0), the layout counts only while zellij holds a
// command pane that waits to run, first or again, which has no process to
// find; or while zellij has written no pane states to tell that by.
func protectedCommand(t *procfs.Table, server *procfs.Server, panes int, f zellij.Files, protect []string) string {
	if len(protect) == 0 {
		return ""
	}
	if server != nil {
		if want := ProtectedProgram(t, server.PID, protect); want != "" {
			return want
		}
		// The panes are in sight and none runs a protected program; a saved
		// command still matters for a pane zellij holds with no process, and
		// when the metadata that would show one is not there to read.
		if panes > 0 && len(f.Metadata.Panes) > 0 && !f.Metadata.HasHeldPane() {
			return ""
		}
	}
	for _, want := range protect {
		for _, c := range f.Layout.Commands {
			if filepath.Base(c) == want || wordMatch(c, want) {
				return want
			}
		}
		for _, args := range f.Layout.Args {
			for _, a := range args {
				if wordMatch(a, want) {
					return want
				}
			}
		}
	}
	return ""
}

// ProtectedProgram finds a protected program running under a server, by the
// names a pass recognizes it by; "" when none runs.
func ProtectedProgram(t *procfs.Table, server int, protect []string) string {
	for _, p := range t.Descendants(server, 512) {
		for _, want := range protect {
			if slices.Contains(p.Names(), want) {
				return want
			}
			// An interpreter running a script from a package named after
			// the program ("node .../claude-code/cli.js").
			if len(p.Argv) > 1 && !strings.HasPrefix(p.Argv[1], "-") && wordMatch(p.Argv[1], want) {
				return want
			}
		}
	}
	return ""
}

// wordMatch reports whether word appears in s as a whole word: not preceded or
// followed by a letter, a digit or "_" ("claude-code" contains "claude",
// "claudette" does not).
func wordMatch(s, word string) bool {
	isWord := func(b byte) bool {
		return b == '_' || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
	}
	for i := 0; ; {
		j := strings.Index(s[i:], word)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(word)
		if (start == 0 || !isWord(s[start-1])) && (end == len(s) || !isWord(s[end])) {
			return true
		}
		i = start + 1
	}
}
