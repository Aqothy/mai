package claude

import (
	"cmp"
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

type (
	// update is a change to its permissions that Claude Code suggests (sdk.d.ts, PermissionUpdate).
	update struct {
		Type     string   `json:"type"`
		Behavior string   `json:"behavior"`
		For      string   `json:"destination"`
		Mode     string   `json:"mode"`
		Folders  []string `json:"directories"`
		Rules    []rule   `json:"rules"`
	}
	rule struct {
		Tool    string `json:"toolName"`
		Content string `json:"ruleContent"`
	}
)

// lasting is the text of a button that takes what Claude Code suggests, or "" if there is nothing to take or no text that
// says all it would allow. The texts are claude-agent-acp's (src/permissions/options), which has them from Claude Code.
func (q request) lasting() string {
	if len(q.AskRule) > 0 || q.NoRule || q.Unchecked {
		return "" // it would ask again all the same, allow more than this, or drop it
	}
	var updates []update
	_ = json.Unmarshal(q.Suggests, &updates)
	var rules []rule
	var folders []string
	edits, session := false, true
	for _, u := range updates {
		session = session && u.For == "session"
		switch {
		case u.Type == "setMode" && u.Mode == "acceptEdits":
			edits = true
		case u.Type == "addDirectories" && u.For == "session":
			folders = append(folders, u.Folders...)
		case u.Type == "addRules" && u.Behavior == "allow":
			rules = append(rules, u.Rules...)
		default:
			return ""
		}
	}
	switch q.Tool {
	case "Edit", "Write", "NotebookEdit":
		if session {
			return q.editing(rules, folders, edits)
		}
	case "Bash", "PowerShell":
		// A folder lets it write there only once it may write at all, and nothing makes it ask less for what is unsafe.
		if !edits && len(q.Unsafe) == 0 && (q.writes || len(folders) == 0) {
			return q.running(rules, folders)
		}
	case "Read":
		if session && !edits && len(folders) == 0 {
			return reading(rules)
		}
	default:
		if !edits && len(folders) == 0 {
			return q.using(rules)
		}
	}
	return ""
}

func (q request) running(rules []rule, folders []string) string {
	var commands, reads []string
	for _, r := range rules {
		switch {
		case r.Content == "":
			return ""
		case r.Tool == "Read":
			reads = append(reads, folder(r))
		case r.Tool != q.Tool:
			return ""
		default:
			if c := strings.TrimSuffix(r.Content, ":*"); !slices.Contains(commands, c) {
				commands = append(commands, c)
			}
		}
	}
	run := and(commands)
	if utf8.RuneCountInString(run) > 200 {
		return "" // nobody would read that in a button
	}
	switch at := append(folders, reads...); {
	case len(at) == 0 && len(commands) == 0:
		return ""
	case len(at) == 0:
		return "Yes, and don't ask again for " + run + " commands"
	case len(commands) == 0 && len(folders) == 0:
		return "Yes, allow reading from " + places(at) + " from this project"
	case len(commands) == 0:
		return "Yes, and always allow access to " + places(at) + " from this project"
	case len(at) == 1 && len(commands) == 1:
		return "Yes, and allow access to " + places(at) + " and " + run + " commands"
	default:
		return "Yes, and allow " + places(at) + " access and " + run + " commands"
	}
}

func (q request) editing(rules []rule, folders []string, edits bool) string {
	if len(rules) == 0 && len(q.Unsafe) > 0 {
		return "" // of a folder such as .git: it asks again all the same
	}
	own := 0
	for _, r := range rules {
		switch {
		case r.Tool != "Edit" || r.Content == "":
			return ""
		case strings.Contains(r.Content, "/.claude/"):
			own++
		default:
			folders = append(folders, folder(r))
		}
	}
	switch {
	case own > 0 && len(folders) == 0 && !edits:
		return "Yes, and allow Claude to edit its own settings for this session"
	case own > 0:
		return ""
	case len(folders) > 0:
		return "Yes, allow all edits in " + places(folders) + " during this session"
	case edits:
		return "Yes, allow all edits during this session"
	}
	return ""
}

func reading(rules []rule) string {
	var folders []string
	for _, r := range rules {
		if r.Tool != "Read" || r.Content == "" {
			return ""
		}
		folders = append(folders, folder(r))
	}
	if len(folders) == 0 {
		return ""
	}
	return "Yes, allow reading from " + places(folders) + " during this session"
}

// using is for any other tool: all that it does, or one thing, as a skill or the pages of a host.
func (q request) using(rules []rule) string {
	if len(rules) != 1 || rules[0].Tool != q.Tool {
		return ""
	}
	if one := rules[0].Content; one != "" {
		return "Yes, and don't ask again for " + strings.TrimPrefix(one, "domain:")
	}
	name := cmp.Or(q.Display, q.Tool)
	if q.Server.Name != "" { // another one can have a tool of that name, and so can Claude Code
		name = q.Server.Name + " - " + name
	}
	return "Yes, and don't ask again for " + name + " commands"
}

// folder is what a rule for all that is in one is about. The rule is a pattern, as a .gitignore has them.
func folder(r rule) string {
	return escaped.ReplaceAllString(strings.TrimSuffix(r.Content, "/**"), "$1")
}

var escaped = regexp.MustCompile(`\\(.)`)

// places names folders, each by no more of its path than tells it from the others.
func places(folders []string) string {
	var all []string
	for _, f := range folders {
		if f = path.Clean(f); !slices.Contains(all, f) {
			all = append(all, f)
		}
	}
	// /etc, /tmp and /var are in /private on a Mac, and Claude Code names both.
	all = slices.DeleteFunc(all, func(f string) bool {
		short, ok := strings.CutPrefix(f, "/private/")
		return ok && slices.Contains(all, "/"+short)
	})
	end := func(f string, n int) string {
		parts := strings.Split(f, "/")
		return strings.Join(parts[max(0, len(parts)-n):], "/")
	}
	var names []string
	for _, f := range all {
		name := f
		for n := range strings.Count(f, "/") {
			short := end(f, n+1)
			if !slices.ContainsFunc(all, func(other string) bool { return other != f && end(other, n+1) == short }) {
				name = short
				break
			}
		}
		names = append(names, name+"/")
	}
	return and(names)
}

func and(list []string) string {
	switch n := len(list); n {
	case 0:
		return ""
	case 1:
		return list[0]
	case 2:
		return list[0] + " and " + list[1]
	default:
		return strings.Join(list[:n-1], ", ") + ", and " + list[n-1]
	}
}
