package adaptertest

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
)

// Published is what tools/published.sh fetched for an adapter's test: a provider's own description of its protocol,
// and which version of it that is.
func Published(t *testing.T, name string) (version, content string) {
	data, err := os.ReadFile("../../../build/published/" + name)
	if errors.Is(err, fs.ErrNotExist) {
		t.Skip("run `make published`, with the agent installed")
	} else if err != nil {
		t.Fatal(err)
	}
	version, content, _ = strings.Cut(string(data), "\n")
	return version, content
}

// Features compares an adapter's list of its provider's messages with those the provider publishes, so an update
// that adds or drops one is noticed. The list has them indented under what they are used for, or why they are
// skipped:
//
//	used: a reply, from its message to its end
//	    turn/start
//	    turn/completed
//
//	skipped: voice, a product of its own
//	    thread/realtime/start
func Features(list string, published []string) error {
	undecided := map[string]bool{}
	for _, name := range published {
		undecided[name] = true
	}
	var wrong []error
	report := func(line int, format string, args ...any) {
		wrong = append(wrong, fmt.Errorf("line %d: "+format, append([]any{line}, args...)...))
	}
	listed := map[string]bool{}
	under := false
	n := 0
	for line := range strings.Lines(list) {
		n++
		name := strings.TrimSpace(line)
		switch {
		case name == "" || line[0] == '#':
		case line[0] != ' ':
			under = true
			what, why, _ := strings.Cut(name, ":")
			if what != "used" && what != "skipped" {
				report(n, "%q is neither used nor skipped", name)
			} else if strings.TrimSpace(why) == "" {
				report(n, "say what for, or why not")
			}
		case !under:
			report(n, "%s is neither used nor skipped", name)
			delete(undecided, name)
		case listed[name]:
			report(n, "%s is listed twice", name)
		case !undecided[name]:
			report(n, "%s is no longer published", name)
		default:
			listed[name] = true
			delete(undecided, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(undecided)) {
		wrong = append(wrong, fmt.Errorf("%s is published but not listed: decide whether maiD uses it", name))
	}
	return errors.Join(wrong...)
}
