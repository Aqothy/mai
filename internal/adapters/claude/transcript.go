package claude

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Aqothy/maiD/internal/core/model"
)

// transcript is what is asked of a session that Claude Code keeps.
type transcript struct {
	resumable bool // it has a message. Claude Code exits if it is to resume one that hasn't
	has       map[model.DeliveryID]bool
}

// readTranscript looks for the messages in asks. There may be no such session: Claude Code writes one with its first
// message, and deletes it after 30 days.
func readTranscript(env []string, session string) (t transcript, err error) {
	t.has = map[model.DeliveryID]bool{}
	config, _ := lookup(env, "CLAUDE_CONFIG_DIR")
	if config == "" {
		home, _ := lookup(env, "HOME")
		config = filepath.Join(home, ".claude")
	}
	if !filepath.IsAbs(config) {
		project, _ := lookup(env, "PWD")
		config = filepath.Join(project, config)
	}
	gone := func() bool { return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) }
	// The folder in between is named after the project's, by rules of Claude Code's own.
	projects, err := os.ReadDir(filepath.Join(config, "projects"))
	var file *os.File
	for _, p := range projects {
		if file, err = os.Open(filepath.Join(config, "projects", p.Name(), session+".jsonl")); !gone() {
			break
		}
	}
	switch {
	case err == nil && file != nil:
		defer file.Close()
	case err == nil || gone():
		return t, nil
	default:
		return t, err
	}
	for lines := bufio.NewReader(file); err == nil; {
		var line []byte
		line, err = lines.ReadBytes('\n')
		var entry struct {
			Type       string   `json:"type"`
			UUID       string   `json:"uuid"`
			Merged     []string `json:"mergedSendUuids"` // the messages that it read together with this one, as one
			Attachment struct {
				UUID string `json:"source_uuid"` // one that a running turn read
			} `json:"attachment"`
		}
		if json.Unmarshal(line, &entry) != nil {
			continue // it was cut
		}
		t.resumable = t.resumable || entry.Type == "user"
		for _, id := range append(entry.Merged, entry.UUID, entry.Attachment.UUID) {
			if d, ok := deliveryOf(id); ok {
				t.has[d] = true
			}
		}
	}
	if err == io.EOF {
		err = nil
	}
	return t, err
}

// lookup finds a variable. The last of a name counts.
func lookup(env []string, name string) (value string, ok bool) {
	for _, v := range env {
		if x, is := strings.CutPrefix(v, name+"="); is {
			value, ok = x, true
		}
	}
	return value, ok
}
