package supervisor

import (
	"bytes"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// stat reads what /proc/<pid>/stat says (proc(5)), from the state on.
func stat(pid int) ([]string, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return nil, err
	}
	// The program's name comes before, in parentheses, and may contain anything.
	return strings.Fields(string(b[bytes.LastIndexByte(b, ')')+1:])), nil
}

// identify returns what doesn't change about a process, but for its parent. An id is the PID with the time the
// process started, in clock ticks since the computer did, and stands for a version too.
func identify(pid int) (proc, error) {
	f, err := stat(pid)
	if err != nil {
		return proc{}, err
	}
	ppid, err := strconv.Atoi(f[1])
	if err != nil {
		return proc{}, err
	}
	var parent proc
	if ppid > 1 {
		if parent, err = identify(ppid); err != nil {
			return proc{}, err
		}
	}
	ticks, err := strconv.ParseUint(f[19], 10, 64)
	id := ticks<<22 | uint64(pid) // a PID has 22 bits at most
	return proc{pid: pid, id: id, version: id, parent: parent.id, starter: parent.id}, err
}

// sameMoment is what doesn't count in an id for which process started first.
const sameMoment = 1<<22 - 1

// agentOf reports whether the daemon with this id can have started p as an agent. Which daemon that was, Linux
// has forgotten once it is gone.
func (p proc) agentOf(uint64) bool { return p.session == p.pid }

// bootID is another after every start of the computer.
func bootID() (string, error) {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(b)), err
}

// list returns everyone's processes but the OS itself. gone are the PIDs of those that have exited, some since
// the list was begun. One that is started meanwhile is in it, as PIDs count up. A parent is the one a process has
// now: what the agent started in another session isn't found by it once the agent has exited.
func list() (all []proc, gone []int, err error) {
	dirs, err := os.ReadDir("/proc")
	if err != nil {
		return nil, nil, err
	}
	for _, d := range dirs {
		pid, err := strconv.Atoi(d.Name())
		if err != nil || pid <= 1 {
			continue
		}
		p, err := identify(pid)
		f, err2 := stat(pid)
		if err != nil || err2 != nil || f[0] == "Z" || f[0] == "X" {
			gone = append(gone, pid)
			continue
		}
		if p.session, err = strconv.Atoi(f[3]); err != nil {
			return nil, nil, err
		}
		p.stopped = f[0] == "T" || f[0] == "t"
		all = append(all, p)
	}
	return all, gone, nil
}
