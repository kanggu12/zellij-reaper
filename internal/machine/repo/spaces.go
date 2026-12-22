package repo

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// partFolders are folder names that say what a folder holds, not what it is
// for: notes, output, scripts or scratch. Compared as kindOf gives them.
var partFolders = map[string]bool{
	"lib": true, "libs": true, "pkg": true, "internal": true, "cmd": true, "bin": true, "build": true,
	"builds": true, "dist": true, "out": true, "output": true, "outputs": true, "target": true,
	"assets": true, "static": true, "public": true, "files": true, "data": true, "docs": true, "doc": true,
	"notes": true, "tmp": true, "temp": true, "cache": true, "logs": true, "log": true, "test": true,
	"tests": true, "spec": true, "specs": true, "scripts": true, "tools": true, "examples": true,
	"example": true, "vendor": true, "node_modules": true, "drafts": true, "draft": true, "archive": true,
	"backup": true, "backups": true, "images": true, "img": true, "icons": true, "media": true,
	"fonts": true, "styles": true, "css": true, "js": true, "screenshots": true,
}

// holderFolders are folder names that say a folder holds projects (~/src,
// ~/Documents). Compared as kindOf gives them.
var holderFolders = map[string]bool{
	"src": true, "source": true, "sources": true, "code": true, "dev": true, "projects": true,
	"repos": true, "repositories": true, "work": true, "workspace": true, "workspaces": true,
	"documents": true, "desktop": true, "downloads": true,
}

// homeFolders are folders that systems and toolchains make right in the home
// directory: a compiler's command line names files in ~/go, an app's in
// ~/Library. Only there: a folder called go elsewhere is someone's project.
var homeFolders = map[string]bool{
	"go": true, "sdk": true, "snap": true, "android": true, "library": true, "applications": true,
	"miniconda": true, "miniconda3": true, "anaconda": true, "anaconda3": true, "miniforge3": true,
	"mambaforge": true, "google-cloud-sdk": true, "perl5": true,
	"music": true, "pictures": true, "videos": true, "movies": true, "templates": true,
}

// orderRe is the number people put before a folder's name to order a list:
// "6-backup", "01_docs", "2. Projects".
var orderRe = regexp.MustCompile(`^[0-9]+[-_. ]+`)

// kindOf is a folder's name as the lists above have it: in lower case, without
// a number that orders it.
func kindOf(name string) string {
	return orderRe.ReplaceAllString(strings.ToLower(name), "")
}

// IsPart reports whether a folder's name says it is a part of the folder it is
// in, no project of its own: a hidden one, one whose name begins with "_"
// (_scratch), or one named for what it holds (partFolders).
func IsPart(name string) bool {
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || partFolders[kindOf(name)]
}

// IsHolder reports whether a folder's name says it holds projects.
func IsHolder(name string) bool { return holderFolders[kindOf(name)] }

// IsHomeOwn reports whether dir is a folder a system or a toolchain made right
// in the home directory (homeFolders).
func (f *Finder) IsHomeOwn(dir string) bool {
	return f.homes()[filepath.Dir(dir)] && homeFolders[strings.ToLower(filepath.Base(dir))]
}

// maxFolderEntries bounds how many entries of a folder a look reads, and
// maxFolderDirs how many of its folders it looks into; maxDeepLooks, how many
// folders a level further down one look goes through in all. A folder of
// projects shows itself in its first few, and one that holds a million files,
// or sits on a slow drive (a Windows drive under WSL), must not take the
// pass's time.
const (
	maxFolderEntries = 256
	maxFolderDirs    = 64
	maxDeepLooks     = 1024
)

// folders lists the folders right in dir that can be projects or hold them, by
// name, at most maxFolderDirs of them: in an order of the file system's own, a
// folder made or removed could change which ones a look reaches, and with that
// a session's name. A part of dir (IsPart) is none of its projects: a clone in
// a project's vendor or _scratch does not make the project a folder of
// projects. A link is left out, followed nowhere, and so is a mount of
// something away from this machine (awayMounts): either may lead to a server
// that hangs, and with it every pass. The entries' types come with the
// listing, so nothing here stats an entry.
func (f *Finder) folders(dir string) []string {
	d, err := os.Open(dir)
	if err != nil {
		return nil
	}
	entries, _ := d.ReadDir(maxFolderEntries)
	d.Close()
	if f.away == nil {
		f.away = awayMounts()
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() || IsPart(e.Name()) {
			continue
		}
		if sub := filepath.Join(dir, e.Name()); !f.away[sub] {
			out = append(out, sub)
		}
	}
	sort.Strings(out)
	return out[:min(len(out), maxFolderDirs)]
}

// IsWorkspace reports whether dir is a folder of projects: a repository is
// right in it, or one level further down (~/work/clients/acme). An agent
// started in one is pointed at many things, and what it works on is one of
// them; one started in a folder that is not, such as a thesis kept out of git,
// works on that folder as a whole.
func (f *Finder) IsWorkspace(dir string) bool {
	if w, ok := f.spaces[dir]; ok {
		return w
	}
	if f.spaces == nil {
		f.spaces = map[string]bool{}
	}
	f.spaces[dir] = f.holdsRepository(dir)
	return f.spaces[dir]
}

// holdsRepository looks for a repository right in dir, then a level down.
func (f *Finder) holdsRepository(dir string) bool {
	subs := f.folders(dir)
	for _, sub := range subs {
		if _, ok := topOf(sub); ok {
			return true
		}
	}
	left := maxDeepLooks
	for _, sub := range subs {
		for _, deep := range f.folders(sub) {
			if left == 0 {
				return false
			}
			left--
			if _, ok := topOf(deep); ok {
				return true
			}
		}
	}
	return false
}
