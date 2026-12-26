package supervisor

import (
	"context"
	"errors"
	"log"
	"os"
	"os/exec"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// On Windows a scope is a Job Object. A process that one in a job starts is in it from the beginning, a
// daemonized one too, and the whole job ends when its last handle closes, which happens when the daemon ends,
// however it does (https://learn.microsoft.com/windows/win32/procthread/job-objects). So there is no reaper,
// and there are no records.
//
// This file is only vetted. It has not run.
type host struct{}

func newHost(string, string) (*host, error) { return &host{}, nil }

func (*host) close() {}
func (*host) sweep() {}

func (*host) environment(context.Context) ([]string, error) { return os.Environ(), nil }

func lookPath(name string, _ []string) (string, error) { return exec.LookPath(name) }

// Reexec has to be the first thing main does.
func Reexec() {}

type scope struct{ job windows.Handle }

func (*scope) look() {}

// start starts cmd suspended, so that it is in the job before it can start anything.
func (*host) start(cmd *exec.Cmd, late bool) (*scope, error) {
	if late {
		return nil, errors.New("an agent can't start late on Windows yet")
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	s := &scope{}
	if err := s.contain(uint32(cmd.Process.Pid)); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = windows.CloseHandle(s.job)
		return nil, err
	}
	return s, nil
}

func (s *scope) contain(pid uint32) (err error) {
	if s.job, err = windows.CreateJobObject(nil, nil); err != nil {
		return err
	}
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(s.job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return err
	}
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return err
	}
	defer func() { _ = windows.CloseHandle(process) }()
	if err := windows.AssignProcessToJobObject(s.job, process); err != nil {
		return err
	}
	return resume(pid)
}

// resume lets a suspended process run. os/exec doesn't say which thread is its first, so all are resumed.
func resume(pid uint32) error {
	threads, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer func() { _ = windows.CloseHandle(threads) }()
	var t windows.ThreadEntry32
	t.Size = uint32(unsafe.Sizeof(t))
	for err = windows.Thread32First(threads, &t); err == nil; err = windows.Thread32Next(threads, &t) {
		if t.OwnerProcessID != pid {
			continue
		}
		thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, t.ThreadID)
		if err != nil {
			return err
		}
		_, err = windows.ResumeThread(thread)
		_ = windows.CloseHandle(thread)
		if err != nil {
			return err
		}
	}
	return nil
}

// end gives the agent its grace after the end of its stdin, unless hurry is closed, and then ends the job.
// There is no SIGTERM.
func (*host) end(a *agent, hurry <-chan struct{}) {
	a.input.Close()
	select {
	case <-a.exited:
	case <-hurry:
	case <-time.After(grace):
	}
	if err := windows.TerminateJobObject(a.job, 1); err != nil {
		log.Print(err)
	}
	<-a.exited
	_ = windows.CloseHandle(a.job)
}

// output is an agent's stdout. Nothing outlives the job to hold it open.
type output struct{ file *os.File }

func (o *output) Read(p []byte) (int, error) { return o.file.Read(p) }
func (o *output) Close()                     { o.file.Close() }
