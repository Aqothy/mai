package adaptertest_test

import (
	"testing"

	"github.com/Aqothy/maiD/internal/adapter/adaptertest"
)

func TestFeatures(t *testing.T) {
	const list = `# A comment

used: a reply
    turn/start
    turn/end

skipped: voice
    voice/start
`
	for _, c := range []struct {
		name, list string
		published  []string
		want       string
	}{
		{"complete", list, []string{"voice/start", "turn/end", "turn/start"}, ""},
		{"published twice", list, []string{"voice/start", "turn/end", "turn/start", "turn/end"}, ""},
		{"new", list, []string{"voice/start", "turn/end", "turn/start", "turn/pause", "a/b"},
			"a/b is published but not listed: decide whether maiD uses it\n" +
				"turn/pause is published but not listed: decide whether maiD uses it"},
		{"gone", list, []string{"voice/start", "turn/start"}, "line 5: turn/end is no longer published"},
		{"twice", list + "    turn/end\n", []string{"voice/start", "turn/end", "turn/start"},
			"line 9: turn/end is listed twice"},
		{"no reason", "used: x\n    a\nskipped:\n    b\n", []string{"a", "b"}, "line 3: say what for, or why not"},
		{"neither used nor skipped", "used: x\n    a\nlater: y\n    b\n", []string{"a", "b"},
			`line 3: "later: y" is neither used nor skipped`},
		{"under nothing", "    a\nused: x\n    b\n", []string{"a", "b"}, "line 1: a is neither used nor skipped"},
		{"under a wrong line", "used: x\n    a\nmaybe\n    b\n", []string{"a", "b"},
			`line 3: "maybe" is neither used nor skipped`},
		{"not one name", "used: x\n    a b\n", []string{"a"},
			"line 2: a b is no longer published\na is published but not listed: decide whether maiD uses it"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := ""
			if err := adaptertest.Features(c.list, c.published); err != nil {
				got = err.Error()
			}
			if got != c.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, c.want)
			}
		})
	}
}
