package permission

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

const privateReason = "loom keeps its credentials there"

// treeCommands print the files of whole folders, some only with -r.
var treeCommands = map[string]func(args []string) bool{
	"grep": recursive, "egrep": recursive, "fgrep": recursive, "diff": recursive, "rg": anyArgs,
}

// namesPrivateDir reports whether a command names a private folder, or
// searches a folder that holds one. It follows cd, but not variables, and it
// cannot see what a script or program opens by itself.
func (g bashGuard) namesPrivateDir(cmds []command) bool {
	ws := g.ws
	for _, cmd := range cmds {
		for _, text := range slices.Concat(cmd.assigns, cmd.words, cmd.reads, cmd.writes) {
			for _, name := range ws.pathsIn(text) {
				if g.limits.isPrivate(ws.file(name)) {
					return true
				}
			}
		}
		words := stripWrappers(stripPrivilege(cmd.words))
		if len(words) == 0 {
			continue
		}
		name, args := words[0], words[1:]
		if printsTree, ok := treeCommands[name]; ok && printsTree(args) {
			for _, folder := range ws.searched(args) {
				if g.limits.holdsPrivate(ws.file(folder)) {
					return true
				}
			}
		}
		if name == "cd" || name == "pushd" {
			folder := ws.home
			if len(args) > 0 {
				folder = ws.expandHome(args[len(args)-1])
			}
			ws.dir = ws.file(folder).forms[0].abs
		}
	}
	return false
}

// pathsIn returns everything in text that may be a path: the text itself, and
// its parts, as in --file=path, -fpath, {path,path} and open('path').
func (ws workspace) pathsIn(text string) []string {
	text = ws.expandHome(text)
	paths := []string{text}
	for _, part := range strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune(" \t\n={},:;'\"`()<>|&", r) }) {
		if i := strings.IndexAny(part, "/."); i >= 0 && strings.HasPrefix(part, "-") {
			part = part[i:]
		}
		paths = append(paths, part)
	}
	return paths
}

// expandHome also drops double quotes, which stay in words with a variable.
func (ws workspace) expandHome(text string) string {
	text = strings.ReplaceAll(text, `"`, "")
	if ws.home == "" {
		return text
	}
	if text == "~" {
		return ws.home
	}
	return strings.NewReplacer("~/", ws.home+"/", "${HOME}", ws.home, "$HOME", ws.home).Replace(text)
}

// searched returns the folders a search command looks in. The pattern is an
// argument too, so a folder is one that exists or has wildcards. Without one
// that exists, the command may search the current folder.
func (ws workspace) searched(args []string) []string {
	var folders []string
	current := true
	for _, arg := range args {
		arg = ws.expandHome(arg)
		if strings.HasPrefix(arg, "-") {
			continue
		}
		_, err := os.Stat(ws.file(arg).forms[0].abs)
		if err == nil {
			current = false
		}
		if err == nil || strings.ContainsAny(arg, wildcards) {
			folders = append(folders, arg)
		}
	}
	if current {
		folders = append(folders, ".")
	}
	return folders
}

// isPrivate reports whether file is a private folder or something in it.
func (limits *hardLimits) isPrivate(file fileTarget) bool {
	return limits.anyPrivate(file, func(file, private []string) bool { return len(file) >= len(private) })
}

// holdsPrivate reports whether a private folder is somewhere below file.
func (limits *hardLimits) holdsPrivate(file fileTarget) bool {
	return limits.anyPrivate(file, func(file, private []string) bool { return len(file) < len(private) })
}

// anyPrivate compares the path elements that both paths have, then asks fits.
// It ignores case on every system: on macOS another spelling of the path opens
// the same file.
func (limits *hardLimits) anyPrivate(file fileTarget, fits func(file, private []string) bool) bool {
	for _, form := range file.forms {
		elements := pathElements(form.abs)
		for _, dir := range limits.private {
			private := pathElements(dir)
			if sameStart(elements, private) && fits(elements, private) {
				return true
			}
		}
	}
	return false
}

func pathElements(abs string) []string {
	return strings.Split(strings.TrimSuffix(strings.ToLower(filepath.ToSlash(abs)), "/"), "/")
}

// sameStart compares as many elements as both have. Those of pattern may hold
// wildcards.
func sameStart(pattern, name []string) bool {
	for i := range min(len(pattern), len(name)) {
		matched, err := path.Match(strings.ReplaceAll(pattern[i], "[!", "[^"), name[i])
		if pattern[i] != name[i] && (err != nil || !matched) {
			return false
		}
	}
	return true
}
