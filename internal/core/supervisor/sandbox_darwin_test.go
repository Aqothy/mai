package supervisor

import (
	"os"
	"syscall"
)

// These tests end processes, and a bug in what they test would end the person's own programs. So the test
// binary starts over in a sandbox from which a signal reaches only what was started in it.
func init() {
	const in = "MAID_TEST_SANDBOXED"
	if os.Getenv(in) != "" {
		return
	}
	self, err := os.Executable()
	if err != nil {
		panic(err)
	}
	// A sandbox refuses to start a program that runs as root, unless that one is let out of it.
	const profile = `(version 1)(allow default)(deny signal)(allow signal (target same-sandbox))
		(allow process-exec (literal "/bin/ps") (literal "/usr/bin/top") (with no-sandbox))`
	args := append([]string{"sandbox-exec", "-p", profile, self}, os.Args[1:]...)
	panic(syscall.Exec("/usr/bin/sandbox-exec", args, append(os.Environ(), in+"=1")))
}
