// Package unkernel runs a Linux guest inside an embedded WebAssembly kernel.
package unkernel

import (
	_ "embed"
	"strings"
)

//go:embed bundle/release.txt
var releasePin string

// Release returns the upstream kernel tag and SHA-256 of its matching debian.erofs.
func Release() (tag, debianSHA256 string) {
	tag, debianSHA256, _ = strings.Cut(strings.TrimSpace(releasePin), " ")
	return
}
