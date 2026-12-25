package tools

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Stand-ins for the programs that published.sh asks. What each gives names the version it is of.
var programs = map[string]string{
	"codex": `[ "$1" = --version ] && { echo "$CODEX"; exit; }
while [ "$1" != --out ]; do shift; done
mkdir "$2" && echo "schema of $CODEX" >"$2/codex_app_server_protocol.schemas.json"`,
	"claude": `[ -n "$CLAUDE" ] && echo "$CLAUDE (Claude Code)"`,
	"curl": `[ -z "$OFFLINE" ] || exit 7
while [ "$1" != -o ]; do shift; done
case $3 in
*/claude-agent-sdk-0.3.*.tgz)
	n=${3##*.3.} n=${n%.tgz} dir=$(mktemp -d) && mkdir "$dir/package"
	echo "types of $n" >"$dir/package/sdk.d.ts"
	echo "\"claudeCodeVersion\": \"${SDK_FOR:-2.1.$n}\"" >"$dir/package/package.json"
	tar -czf "$2" -C "$dir" package && rm -r "$dir" ;;
*) echo "schema at $3" >"$2" ;;
esac`,
	// SLOW holds up the last step of a run until its stdin closes, as it also does if the test dies.
	"mv": `[ -z "$SLOW" ] || { echo waiting; read -r; }
exec /bin/mv "$@"`,
}

func TestPublished(t *testing.T) {
	t.Parallel()
	script, err := os.ReadFile("published.sh")
	if err != nil {
		t.Fatal(err)
	}
	folder, bin := t.TempDir(), t.TempDir()
	for name, does := range programs {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/bash\n"+does+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	command := func(env ...string) *exec.Cmd {
		c := exec.CommandContext(t.Context(), "/bin/bash", "-c", string(script), "published.sh", "1.5.0")
		c.Dir = folder
		c.Env = append([]string{"PATH=" + bin + ":/usr/bin:/bin", "CODEX=codex 7", "CLAUDE=2.1.8"}, env...)
		return c
	}
	run := func(want string, env ...string) {
		t.Helper()
		out, err := command(env...).CombinedOutput()
		if (err != nil) != (want != "") || !strings.Contains(string(out), want) {
			t.Fatalf("%v: %v, %s, want %q", env, err, out, want)
		}
	}
	has := func(name, want string) {
		t.Helper()
		got, err := os.ReadFile(filepath.Join(folder, "build/published", name))
		if err != nil && want != "" || string(got) != want {
			t.Fatalf("%s: got %q, %v, want %q", name, got, err, want)
		}
	}

	run("")
	has("codex.json", "codex 7\nschema of codex 7\n")
	has("claude.d.ts", "2.1.8\ntypes of 8\n")
	has("acp.json", "1.5.0\nschema at https://github.com/agentclientprotocol/agent-client-protocol/releases/download/schema-v1.5.0/schema.unstable.json\n")
	run("", "OFFLINE=1") // nothing to fetch

	// What can't be had is a failure, and what was there isn't taken for it.
	run("can't get the types of Claude Code 2.1.9", "CLAUDE=2.1.9", "OFFLINE=1")
	run("isn't made for Claude Code 2.1.9", "CLAUDE=2.1.9", "SDK_FOR=2.1.4")
	run("claude doesn't say its version", "CLAUDE=")
	has("claude.d.ts", "2.1.8\ntypes of 8\n")
	run("", "CLAUDE=2.1.9")
	has("claude.d.ts", "2.1.9\ntypes of 9\n")

	// Codex is updated while another run is about to put the old one in place.
	slow := command("CODEX=codex 6", "CLAUDE=2.1.9", "SLOW=1")
	input, err := slow.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := slow.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := slow.Start(); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(output).ReadString('\n'); line != "waiting\n" {
		t.Fatalf("the slow run said %q, %v", line, err)
	}
	run("", "CODEX=codex 10", "CLAUDE=2.1.9")
	has("codex.json", "codex 10\nschema of codex 10\n")
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	if err := slow.Wait(); err != nil {
		t.Fatal(err)
	}
	has("codex.json", "codex 6\nschema of codex 6\n")
	run("", "CODEX=codex 10", "CLAUDE=2.1.9")
	has("codex.json", "codex 10\nschema of codex 10\n")

	if err := os.Remove(filepath.Join(bin, "codex")); err != nil {
		t.Fatal(err)
	}
	out, err := command("CLAUDE=2.1.9").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "Codex isn't installed: its feature list isn't checked") {
		t.Fatalf("%v, %s", err, out)
	}
	has("codex.json", "")
}
