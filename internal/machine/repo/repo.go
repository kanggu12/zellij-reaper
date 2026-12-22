// Package repo finds the git repository a directory belongs to: the project a
// program working there works on. It reads the file system only, and runs no
// git: a pass reads the directories of every process under a coding agent, and
// a git process for each would cost more than the pass itself.
package repo

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Finder finds repositories, and remembers what it found for the directories
// it was asked about, for one survey: the processes of one agent often share a
// directory.
type Finder struct {
	// Home is this user's home. A home kept in git (dotfiles) is no project:
	// every directory under it would belong to it.
	Home string
	// roots holds the answer for each directory asked about.
	roots map[string]string
	// home holds Home as given and where its links lead: a process's
	// directory is read with its links resolved (/proc/<pid>/cwd).
	home map[string]bool
	// dirs holds, for each path asked about, whether it is a directory.
	dirs map[string]bool
	// holds holds, for each folder asked about, whether a repository is
	// right in it; spaces, whether it is a folder of projects (IsWorkspace).
	holds, spaces map[string]bool
}

// IsDir reports whether p is a directory, as one look for the whole survey: a
// command line names many files of one folder.
func (f *Finder) IsDir(p string) bool {
	if f.dirs == nil {
		f.dirs = map[string]bool{}
	}
	if d, ok := f.dirs[p]; ok {
		return d
	}
	info, err := os.Stat(p)
	d := err == nil && info.IsDir()
	f.dirs[p] = d
	return d
}

// maxFolderEntries bounds how many entries of a folder a look reads, and
// maxFolderDirs how many of its folders it looks into, maxDeepDirs a level
// further down: a folder of projects shows itself in its first few, and one
// that holds a million files, or sits on a slow drive (a Windows drive under
// WSL), must not take the pass's time.
const (
	maxFolderEntries = 256
	maxFolderDirs    = 64
	maxDeepDirs      = 16
)

// folders lists the folders right in dir, at most most of them. A link is
// left out, followed nowhere: it may lead to another disk, a network mount
// that hangs. The entries' types come with the listing, so nothing here stats
// an entry.
func folders(dir string, most int) []string {
	d, err := os.Open(dir)
	if err != nil {
		return nil
	}
	entries, _ := d.ReadDir(maxFolderEntries)
	d.Close()
	var out []string
	for _, e := range entries {
		if len(out) == most {
			break
		}
		if e.IsDir() {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

// holdsRepositories reports whether a repository is right in dir, as one of
// its folders: dir is then a folder of projects (~/src, ~/work), not one.
func (f *Finder) holdsRepositories(dir string) bool {
	if f.holds == nil {
		f.holds = map[string]bool{}
	}
	if h, ok := f.holds[dir]; ok {
		return h
	}
	h := false
	for _, sub := range folders(dir, maxFolderDirs) {
		if _, ok := topOf(sub); ok {
			h = true
			break
		}
	}
	f.holds[dir] = h
	return h
}

// IsWorkspace reports whether dir is a folder of projects: a repository is
// right in it, or one level further down (~/work/clients/acme). An agent
// started in one is pointed at many things, and what it works on is one of
// them; one started in a folder that is not, such as a thesis kept out of git,
// works on that folder as a whole. The look a level down reads maxDeepDirs
// folders of maxDeepDirs folders at most.
func (f *Finder) IsWorkspace(dir string) bool {
	if f.spaces == nil {
		f.spaces = map[string]bool{}
	}
	if w, ok := f.spaces[dir]; ok {
		return w
	}
	w := f.holdsRepositories(dir)
	for _, sub := range folders(dir, maxDeepDirs) {
		if w {
			break
		}
		for _, deep := range folders(sub, maxDeepDirs) {
			if _, ok := topOf(deep); ok {
				w = true
				break
			}
		}
	}
	f.spaces[dir] = w
	return w
}

// homes is the home directory as given and as its links resolve, worked out
// once per Finder.
func (f *Finder) homes() map[string]bool {
	if f.home != nil || f.Home == "" {
		return f.home
	}
	f.home = map[string]bool{filepath.Clean(f.Home): true}
	if real, err := filepath.EvalSymlinks(f.Home); err == nil {
		f.home[filepath.Clean(real)] = true
	}
	return f.home
}

// Homes is the home directory as given and as its links resolve, in order.
func (f *Finder) Homes() []string {
	var out []string
	for h := range f.homes() {
		out = append(out, h)
	}
	sort.Strings(out)
	return out
}

// Root is the top of the repository dir is in, "" when it is in none. A git
// worktree counts as the repository it was made from: `git worktree add` puts
// a checkout of the same project somewhere else. The home directory and the
// file system's root are no project, and neither is a relative path.
func (f *Finder) Root(dir string) string {
	// Only an absolute path names one place: a relative one depends on where
	// the reader stands.
	if dir == "" || !filepath.IsAbs(dir) {
		return ""
	}
	return f.find(filepath.Clean(dir))
}

// find walks up from dir to the first directory holding a .git entry. Every
// directory it passes on the way has the same answer, and keeps it for the
// rest of the survey: a command line names many files of one folder, and on a
// slow file system (a Windows drive under WSL, a network mount) each look
// costs.
func (f *Finder) find(dir string) string {
	if f.roots == nil {
		f.roots = map[string]string{}
	}
	homes := f.homes()
	var passed []string
	root := ""
	for d := dir; ; d = filepath.Dir(d) {
		// Asked before in this survey, on its own or on the way up from
		// another: the same answer.
		if r, ok := f.roots[d]; ok {
			root = r
			break
		}
		passed = append(passed, d)
		// The home directory and the root say nothing about a project, and
		// a repository above them would hold every project.
		if homes[d] || d == filepath.Dir(d) {
			break
		}
		if top, ok := topOf(d); ok {
			root = top
			break
		}
	}
	for _, d := range passed {
		f.roots[d] = root
	}
	return root
}

// topOf reports whether d is the top of a checkout, and of which repository:
// d itself, or for a worktree the repository it was made from.
func topOf(d string) (string, bool) {
	gitPath := filepath.Join(d, ".git")
	// Followed if it is a link: a .git linked to the data elsewhere is a
	// checkout all the same.
	info, err := os.Stat(gitPath)
	if err != nil {
		return "", false
	}
	// A directory: an ordinary checkout.
	if info.IsDir() {
		return d, true
	}
	// A file: a worktree or a submodule, which says where its git data is.
	if !info.Mode().IsRegular() {
		return "", false
	}
	b, err := readSmall(gitPath)
	if err != nil {
		// A .git that cannot be read still marks a checkout.
		return d, true
	}
	gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir:")
	if !ok {
		return d, true
	}
	gitdir = strings.TrimSpace(gitdir)
	// A relative gitdir is relative to the checkout.
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(d, gitdir)
	}
	gitdir = filepath.Clean(gitdir)
	// git gives a worktree's gitdir a commondir file, the way to the git
	// data of the repository it was made from ("../.."): the project is that
	// repository. A submodule's gitdir has none, whatever its path, and the
	// submodule is a project of its own.
	common, err := readSmall(filepath.Join(gitdir, "commondir"))
	if err != nil {
		return d, true
	}
	data := strings.TrimSpace(string(common))
	if data == "" {
		return d, true
	}
	// A relative commondir is relative to the worktree's gitdir.
	if !filepath.IsAbs(data) {
		data = filepath.Join(gitdir, data)
	}
	data = filepath.Clean(data)
	// The data is a checkout's .git, or a bare repository kept in a hidden
	// folder of the project's (.bare, next to its worktrees): the folder
	// that holds it is the repository. A bare repository on its own
	// (billing.git) is the repository itself; its name loses .git when the
	// session is named (rename.Suggest).
	if strings.HasPrefix(filepath.Base(data), ".") {
		return filepath.Dir(data), true
	}
	return data, true
}

// maxGitFile is the most of a .git file read: one line, "gitdir: <path>".
const maxGitFile = 4096

// readSmall reads the start of a small file, so a .git that is something
// else cannot take the pass's memory.
func readSmall(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b := make([]byte, maxGitFile)
	n, err := f.Read(b)
	if n > 0 {
		return b[:n], nil
	}
	return nil, err
}
