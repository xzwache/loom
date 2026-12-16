package permission

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

//go:embed hard_limits.json
var builtinHardLimits []byte

type HardLimits struct {
	BlockedCommands []BlockedCommand `json:"blocked_commands,omitempty"`
	// ProtectedPaths may not be deleted with rm -r.
	ProtectedPaths []string `json:"protected_paths,omitempty"`
	// DevicePrefixes may not be written with dd or a redirect.
	DevicePrefixes []string `json:"device_prefixes,omitempty"`
	// PrivateDirs are out of reach for read, edit and write, and for shell
	// commands that name them. loom sets them itself. A program that opens the
	// files by itself, such as a test run by go test, still gets through.
	PrivateDirs []string `json:"-"`
}

// BlockedCommand uses the same command syntax as a Bash rule.
type BlockedCommand struct {
	Command string `json:"command"`
	Reason  string `json:"reason"`
}

type hardLimits struct {
	blocked   []blockedCommand
	protected map[string]bool
	devices   []string
	private   []string
}

type blockedCommand struct {
	pattern *regexp.Regexp
	reason  string
}

var forkBomb = regexp.MustCompile(`(\w+|:)\s*\(\s*\)\s*\{[^}]*(\w+|:)\s*\|\s*(\w+|:)\s*&`)

func newHardLimits(extra HardLimits) (*hardLimits, error) {
	var rules HardLimits
	if err := json.Unmarshal(builtinHardLimits, &rules); err != nil {
		return nil, fmt.Errorf("built-in hard limits: %w", err)
	}
	limits := &hardLimits{protected: map[string]bool{}}
	for _, b := range slices.Concat(rules.BlockedCommands, extra.BlockedCommands) {
		if strings.TrimSpace(b.Command) == "" {
			return nil, errors.New("hard limit with an empty command")
		}
		reason := b.Reason
		if reason == "" {
			reason = "matches hard limit " + b.Command
		}
		limits.blocked = append(limits.blocked, blockedCommand{pattern: commandPattern(b.Command), reason: reason})
	}
	for _, p := range slices.Concat(rules.ProtectedPaths, extra.ProtectedPaths) {
		limits.protected[p] = true
	}
	limits.devices = slices.Concat(rules.DevicePrefixes, extra.DevicePrefixes)
	for _, dir := range extra.PrivateDirs {
		dir = filepath.Clean(dir)
		limits.private = append(limits.private, filepath.ToSlash(dir), filepath.ToSlash(realPath(dir)))
	}
	return limits, nil
}

// check returns why src must never run, or "" when it may.
func (limits *hardLimits) check(src string, cmds []command) string {
	if forkBomb.MatchString(src) {
		return "fork bomb"
	}
	for _, c := range cmds {
		for _, t := range c.writes {
			if limits.isDevice(t) {
				return "writes to a disk device"
			}
		}
		words := stripWrappers(stripPrivilege(c.words))
		if len(words) == 0 {
			continue
		}
		text := strings.Join(words, " ")
		// /usr/bin/security is matched as security too.
		byName := strings.Join(append([]string{path.Base(words[0])}, words[1:]...), " ")
		for _, b := range limits.blocked {
			if b.pattern.MatchString(text) || b.pattern.MatchString(byName) {
				return b.reason
			}
		}
		name, args := words[0], words[1:]
		switch {
		case name == "rm" && recursive(args) && limits.anyProtected(args):
			return "recursive delete of a protected directory"
		case name == "dd" && limits.anyDevice(args):
			return "writes to a disk device"
		}
	}
	return ""
}

func stripPrivilege(words []string) []string {
	for len(words) > 0 {
		switch words[0] {
		case "sudo", "doas":
			words = skipOptions(words[1:], "-u", "-g", "-C", "-D", "-h", "-p", "-r", "-t", "-U")
		case "env":
			words = skipOptions(words[1:], "-u", "-C", "-S")
			for len(words) > 0 && strings.Contains(words[0], "=") {
				words = words[1:]
			}
		default:
			return words
		}
	}
	return words
}

func recursive(args []string) bool {
	for _, a := range args {
		if a == "--recursive" || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsAny(a, "rR")) {
			return true
		}
	}
	return false
}

func (limits *hardLimits) anyProtected(args []string) bool {
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}
		if limits.protected[a] || (strings.HasPrefix(a, "/") && limits.protected[path.Clean(a)]) {
			return true
		}
	}
	return false
}

func (limits *hardLimits) anyDevice(args []string) bool {
	for _, a := range args {
		if target, ok := strings.CutPrefix(a, "of="); ok && limits.isDevice(target) {
			return true
		}
	}
	return false
}

func (limits *hardLimits) isDevice(target string) bool {
	for _, p := range limits.devices {
		if strings.HasPrefix(target, p) {
			return true
		}
	}
	return false
}
