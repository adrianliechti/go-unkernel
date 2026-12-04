package roomette

import (
	"bytes"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// A file that os opens does its I/O synchronously, so that requests go to
// it with ReadFile and WriteFile at their offsets, not through ReadAt.
func TestSynchronousHandle(t *testing.T) {
	f := tempDisk(t, nil)
	c, err := f.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var sync bool
	c.Control(func(fd uintptr) { sync = synchronous(windows.Handle(fd)) })
	if !sync {
		t.Fatal("a file that os opened does not do its I/O synchronously")
	}
}

// A sparse file gives back a discarded range, which reads as zeros.
func TestPunchHoleSparse(t *testing.T) {
	const size = 4 << 20
	f := tempDisk(t, bytes.Repeat([]byte{1}, size))
	if err := punchHole(f, 1<<20, 1<<20); err != errNoPunch {
		t.Fatalf("a file that is not sparse: %v", err)
	}
	c, err := f.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var sparse error
	var info windows.ByHandleFileInformation
	c.Control(func(fd uintptr) {
		var returned uint32
		set := byte(1) // FILE_SET_SPARSE_BUFFER
		if sparse = windows.DeviceIoControl(windows.Handle(fd), windows.FSCTL_SET_SPARSE, (*byte)(unsafe.Pointer(&set)), 1, nil, 0, &returned, nil); sparse == nil {
			sparse = windows.GetFileInformationByHandle(windows.Handle(fd), &info)
		}
	})
	if sparse != nil || info.FileAttributes&windows.FILE_ATTRIBUTE_SPARSE_FILE == 0 {
		t.Skipf("the file system keeps no sparse files: %v", sparse)
	}
	if err := punchHole(f, 1<<20, 1<<20); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, size)
	if _, err := f.ReadAt(got, 0); err != nil {
		t.Fatal(err)
	}
	want := bytes.Repeat([]byte{1}, size)
	clear(want[1<<20 : 2<<20])
	if !bytes.Equal(got, want) {
		t.Fatal("the discarded range does not read as zeros, or more was cleared")
	}
}
