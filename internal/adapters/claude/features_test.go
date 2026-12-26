package claude_test

import (
	_ "embed"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/Aqothy/maiD/internal/adapter/adaptertest"
)

//go:embed features.txt
var features string

// TestFeatures compares the list with the types of the Agent SDK made for the installed Claude Code: all that it
// declares Claude Code to write, and the requests that either side sends.
func TestFeatures(t *testing.T) {
	_, types := adaptertest.Published(t, "claude.d.ts")
	published, err := messages(types, "StdoutMessage")
	if err != nil {
		t.Fatal(err)
	}
	if err := adaptertest.Features(features, published); err != nil {
		t.Error(err)
	}
}

// The SDK's file is generated: a union of names is on one line, and the fields of an object are four spaces in.
// Should that change, names are missing or wrong, and the list doesn't match.
var (
	union  = regexp.MustCompile(`(?m)^(?:export )?declare type (\w+) = ([\w.| ]+);$`)
	object = regexp.MustCompile(`(?ms)^(?:export )?declare type (\w+) = \{\n(.*?)^\};$`)
	field  = regexp.MustCompile(`(?m)^    (type|subtype|request)\b(.+);$`)
	word   = regexp.MustCompile(`\w+`)
)

// messages names every message that a type can be: its type, with its subtype after a slash.
func messages(source, root string) ([]string, error) {
	source = strings.ReplaceAll(source, "\r\n", "\n")
	unions, objects := map[string]string{}, map[string]string{}
	for _, m := range union.FindAllStringSubmatch(source, -1) {
		unions[m[1]] = m[2]
	}
	for _, m := range object.FindAllStringSubmatch(source, -1) {
		objects[m[1]] = m[2]
	}
	var named func(name string) ([]string, error)
	named = func(name string) ([]string, error) {
		name = name[strings.LastIndex(name, ".")+1:] // without its namespace
		if members, ok := unions[name]; ok {
			var found []string
			for member := range strings.SplitSeq(members, " | ") {
				names, err := named(member)
				if err != nil {
					return nil, err
				}
				found = append(found, names...)
			}
			return found, nil
		}
		fields, ok := objects[name]
		if !ok {
			return nil, fmt.Errorf("can't read the type %s", name)
		}
		found := []string{""}
		for _, f := range field.FindAllStringSubmatch(fields, -1) {
			values := word.FindAllString(f[2], -1)
			if f[1] == "request" {
				var err error
				if values, err = named(values[0]); err != nil {
					return nil, err
				}
			}
			var longer []string
			for _, start := range found {
				for _, value := range values {
					longer = append(longer, strings.TrimPrefix(start+"/"+value, "/"))
				}
			}
			found = longer
		}
		return found, nil
	}
	return named(root)
}
