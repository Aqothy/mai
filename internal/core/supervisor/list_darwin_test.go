package supervisor

import (
	"os"
	"os/exec"
	"slices"
	"testing"
)

// top runs as root, whoever starts it, and is theirs to end.
func TestRootsAreListed(t *testing.T) {
	t.Parallel()
	top := exec.Command("top", "-l", "2", "-s", "1")
	if err := top.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = top.Wait() }()
	self, err := identify(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	all, _, err := list()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(all, func(p proc) bool { return p.pid == top.Process.Pid && p.starter == self.version }) {
		t.Error("it isn't")
	}
	if slices.ContainsFunc(all, func(p proc) bool { return p.pid <= 1 }) {
		t.Error("launchd is")
	}
}
