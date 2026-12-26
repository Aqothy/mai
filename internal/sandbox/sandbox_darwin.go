// Package sandbox is for tests whose bugs, or those of what they test, could harm the person's own programs and files.
package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

const in = "MAID_TEST_SANDBOXED"

// folder is the variable that has a confined program's folder.
const folder = "MAID_TEST_FOLDER"

// Enter starts the program over in a sandbox from which a signal reaches only what was started in it. A confined one
// also writes nothing outside Folder, and connects to nothing but this computer. It is for the init of a test. A fuzz
// test keeps what it finds where go test has it do so.
func Enter(confined bool) {
	if os.Getenv(in) != "" {
		return
	}
	self, err := os.Executable()
	if err != nil {
		panic(err)
	}
	// A sandbox refuses to start a program that runs as root, unless that one is let out of it.
	profile := `(version 1)(allow default)(deny signal)(allow signal (target same-sandbox))
		(allow process-exec (literal "/bin/ps") (literal "/usr/bin/top") (with no-sandbox))`
	env := append(os.Environ(), in+"=1")
	if confined {
		temp, err := os.MkdirTemp("", "sandbox")
		if err != nil {
			panic(err)
		}
		if temp, err = filepath.EvalSymlinks(temp); err != nil {
			panic(err)
		}
		built, err := filepath.EvalSymlinks(filepath.Dir(self)) // go test has it write its log there
		if err != nil {
			panic(err)
		}
		profile += fmt.Sprintf(`(deny file-write*)(allow file-write* (subpath %q) (subpath %q) (subpath "/dev"))
			(deny network*)(allow network-bind network-inbound (local ip "localhost:*") (local unix))
			(allow network-outbound (remote ip "localhost:*") (remote unix))`, temp, built)
		for _, arg := range os.Args {
			if cache, fuzzes := strings.CutPrefix(arg, "-test.fuzzcachedir="); fuzzes {
				here, err := os.Getwd()
				if err != nil {
					panic(err)
				}
				for _, dir := range []string{cache, filepath.Join(here, "testdata")} {
					if err := os.MkdirAll(dir, 0o755); err != nil {
						panic(err)
					}
					if dir, err = filepath.EvalSymlinks(dir); err != nil {
						panic(err)
					}
					profile += fmt.Sprintf(`(allow file-write* (subpath %q))`, dir)
				}
			}
		}
		// A second one of a name wouldn't count.
		env = slices.DeleteFunc(env, func(v string) bool { return strings.HasPrefix(v, "TMPDIR=") })
		env = append(env, "TMPDIR="+temp, folder+"="+temp)
	}
	args := append([]string{"sandbox-exec", "-p", profile, self}, os.Args[1:]...)
	panic(syscall.Exec("/usr/bin/sandbox-exec", args, env))
}

// Folder is where the temporary files of a confined program are, which removes it at its end.
func Folder() string {
	if os.Getenv(in) == "" || os.Getenv(folder) == "" {
		panic("this program isn't confined, so it has no folder of its own")
	}
	return os.Getenv(folder)
}
