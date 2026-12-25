package supervisor

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// procInfo is the system call under libproc, which x/sys has nothing of. What it is asked for here it tells of
// everyone's processes (proc_pidinfo in xnu's bsd/kern/proc_info.c).
func procInfo[T any](call, pid, flavor, arg uintptr, out []T) (n int, err error) {
	size := unsafe.Sizeof(out[0])
	got, _, errno := syscall.Syscall6(syscall.SYS_PROC_INFO, call, pid, flavor, arg, uintptr(unsafe.Pointer(&out[0])), size*uintptr(len(out)))
	if errno != 0 {
		return 0, errno
	}
	return int(got / size), nil
}

// The calls and flavors, of bsd/sys/proc_info.h and proc_info_private.h.
const (
	listPIDs           = 1
	allPIDs            = 1
	pidInfo            = 2
	shortBSDInfo       = 13
	uniqIdentifierInfo = 17
)

// identify returns what doesn't change about a process, or about one that has exited and that its parent hasn't
// waited for yet. The numbers count up from the start of the computer. The parent is a debugger's only if the
// process becomes another program while that is attached, and launchd if it does so once its own has exited
// (pinsertchild in bsd/kern/kern_proc.c). The starter stays (forkproc in kern_fork.c).
func identify(pid int) (proc, error) {
	var x [1]struct { // proc_uniqidentifierinfo
		_                [16]byte
		id, parent       uint64
		version, starter uint32
		_                [2]uint64
	}
	const zombiesToo = 1
	_, err := procInfo(pidInfo, uintptr(pid), uniqIdentifierInfo, zombiesToo, x[:])
	return proc{pid: pid, id: x[0].id, version: uint64(x[0].version), parent: x[0].parent, starter: uint64(x[0].starter)}, err
}

// sameMoment is what doesn't count in an id for which process started first.
const sameMoment = 0

// agentOf reports whether the daemon, by its version, can have started p as an agent.
func (p proc) agentOf(daemon uint64) bool { return p.starter == daemon }

// bootID is another after every start of the computer.
func bootID() (string, error) { return unix.Sysctl("kern.bootsessionuuid") }

// list returns everyone's processes: one that runs as root, such as top, may be the person's to end, or have
// started one that is. gone are the PIDs of those that have exited, some since the list was begun. The PIDs are
// all of one moment. The OS itself is left out: launchd is every app's parent and session, and kill takes PID 0
// for a whole group.
func list() (all []proc, gone []int, err error) {
	pids := make([]int32, 1<<12)
	for {
		n, err := procInfo(listPIDs, allPIDs, 0, 0, pids)
		if err != nil {
			return nil, nil, err
		}
		if n < len(pids) {
			pids = pids[:n]
			break
		}
		pids = make([]int32, 2*n)
	}
	for _, pid := range pids {
		if pid <= 1 {
			continue
		}
		p, err := identify(int(pid))
		var state [1]struct { // proc_bsdshortinfo
			_      [3]uint32
			status uint32
			_      [12]uint32
		}
		_, err2 := procInfo(pidInfo, uintptr(pid), shortBSDInfo, 0, state[:])
		session, err3 := unix.Getsid(int(pid))
		if err != nil || err2 != nil || err3 != nil {
			gone = append(gone, int(pid))
			continue
		}
		const stopped = 4 // SSTOP of bsd/sys/proc.h
		p.session, p.stopped = session, state[0].status == stopped
		all = append(all, p)
	}
	return all, gone, nil
}
