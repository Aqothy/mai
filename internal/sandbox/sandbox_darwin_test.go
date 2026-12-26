package sandbox

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func init() { Enter(true) }

func TestConfined(t *testing.T) {
	defer os.RemoveAll(Folder())
	if os.TempDir() != Folder() || !strings.HasPrefix(t.TempDir(), Folder()) {
		t.Errorf("temporary files go to %s, not to %s", os.TempDir(), Folder())
	}
	if err := os.WriteFile(filepath.Join(Folder(), "mine"), nil, 0o600); err != nil {
		t.Error(err)
	}
	// Here is outside of it. None of these does harm if it works after all.
	if os.WriteFile("made-up", nil, 0o600) == nil {
		t.Error("it can write outside its folder")
		os.Remove("made-up")
	}
	if now := time.Now(); os.Chtimes("sandbox_darwin_test.go", now, now) == nil {
		t.Error("it can change what is outside its folder")
	}
	if err := syscall.Kill(os.Getppid(), syscall.SIGWINCH); err != syscall.EPERM {
		t.Errorf("a signal reaches a program outside: %v", err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if c, err := net.Dial("tcp", l.Addr().String()); err != nil {
		t.Errorf("it can't reach this computer: %v", err)
	} else {
		c.Close()
	}
	// Nobody has this address: it is for examples (RFC 5737).
	if _, err := net.DialTimeout("tcp", "192.0.2.1:80", time.Second); err == nil || !strings.Contains(err.Error(), "not permitted") {
		t.Errorf("it can reach other computers: %v", err)
	}
}
