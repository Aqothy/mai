package claude

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/model"
)

// The sessions are where Claude Code keeps them.
func TestWhere(t *testing.T) {
	t.Parallel()
	const session = "3f0c9a52-6d0e-4b0b-8a55-0c1d2e3f4a5b"
	at := t.TempDir()
	for i, folder := range []string{"home/.claude", "config", "project/relative"} {
		sessions := filepath.Join(at, folder, "projects", "made-up")
		if err := os.MkdirAll(sessions, 0o700); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(at, folder, "projects", ".DS_Store"), nil, 0o600) // which isn't a project's
		line := `{"type":"user","uuid":"` + uuidOf(model.DeliveryID(i+1)) + `"}`
		if err := os.WriteFile(filepath.Join(sessions, session+".jsonl"), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env := []string{"HOME=" + filepath.Join(at, "home"), "PWD=" + filepath.Join(at, "project")}
	for i, config := range []string{"", filepath.Join(at, "config"), "relative"} {
		got, err := readTranscript(append(env, "CLAUDE_CONFIG_DIR="+config), session)
		if err != nil || !got.resumable || len(got.has) != 1 || !got.has[model.DeliveryID(i+1)] {
			t.Errorf("with its folder %q it has %+v, %v", config, got, err)
		}
	}
	if got, err := readTranscript([]string{"HOME=" + at}, session); err != nil || got.resumable {
		t.Errorf("before its first session it has %+v, %v", got, err)
	}
}

// A session that is there and can't be read isn't taken for one that has gone, or a new one would take its place.
func TestUnreadable(t *testing.T) {
	config := t.TempDir()
	if err := os.MkdirAll(filepath.Join(config, "projects", "made-up", "s.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	var said []adapter.Says
	c := &chat{asked: map[string]func(response){}, out: stream(func(ev adapter.Event) { said = append(said, ev.Says) })}
	c.process.Env = []string{"CLAUDE_CONFIG_DIR=" + config}
	c.opens(1, adapter.Open{How: adapter.OpenResume, Session: "s"})
	if len(said) != 1 {
		t.Fatalf("it says %+v", said)
	}
	if x, failed := said[0].(adapter.Failed); !failed || !strings.HasPrefix(x.Why, "its session can't be read: ") || len(c.asked) > 0 {
		t.Errorf("it says %+v", said)
	}
}

// The bench reads a transcript in which Claude Code was killed in a turn that it began by itself, before it kept any of
// it. The next message has a turn of its own.
func TestDiedInOwnTurn(t *testing.T) {
	s := session(t, []byte(strings.Join([]string{
		`{"type":"user","uuid":"n","promptId":"p1","origin":{"kind":"task-notification"},"message":{"content":"<task-notification>"}}`,
		`{"type":"assistant","uuid":"a","message":{"id":"s","model":"<synthetic>","content":[{"type":"text","text":"No response requested."}]}}`,
		`{"type":"user","uuid":"` + uuidOf(25) + `","promptId":"p2","message":{"content":[{"type":"text","text":"hello"}]}}`,
	}, "\n")))
	if len(s.Turns) != 2 || len(s.Turns[1].Read) != 1 {
		t.Errorf("it has the turns %+v", s.Turns)
	}
}

// BenchmarkTranscript is a session of 16 MB, which is read before it is resumed.
func BenchmarkTranscript(b *testing.B) {
	config := b.TempDir()
	folder := filepath.Join(config, "projects", "made-up")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		b.Fatal(err)
	}
	entry := `{"type":"user","uuid":"` + uuidOf(1) + `","message":{"content":"` + strings.Repeat("0123456789abcde\\n", 1<<10) + `"}}` + "\n"
	text := bytes.Repeat([]byte(entry), 1<<24/len(entry))
	if err := os.WriteFile(filepath.Join(folder, "s.jsonl"), text, 0o600); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(text)))
	b.ReportAllocs()
	for b.Loop() {
		if got, err := readTranscript([]string{"CLAUDE_CONFIG_DIR=" + config}, "s"); err != nil || !got.has[1] {
			b.Fatal(got, err)
		}
	}
}
