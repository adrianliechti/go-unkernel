//go:build (arm64 || amd64) && !darwin && !linux && !windows

package jitmem

import (
	"errors"
	"unsafe"
)

const HostLSE = false

func Map(int) ([]byte, error)      { return nil, errors.New("jitmem: no executable memory on this system") }
func Unmap([]byte)                 {}
func BeginWrite()                  {}
func EndWrite(unsafe.Pointer, int) {}

func Reserve(uint64) ([]byte, error) {
	return nil, errors.New("jitmem: no address space to reserve on this system")
}
func Commit([]byte) error { return nil }
func Release([]byte)      {}
