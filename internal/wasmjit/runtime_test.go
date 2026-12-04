package wasmjit

import (
	"math/rand"
	"testing"
)

// TestPageHash checks that a change anywhere in a page changes its hash.
func TestPageHash(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	page := make([]byte, 4096)
	r.Read(page)
	h := PageHash(page)
	for range 1000 {
		i := r.Intn(4096)
		old := page[i]
		page[i] ^= byte(1 + r.Intn(255))
		if PageHash(page) == h {
			t.Fatalf("a change at %d keeps the hash", i)
		}
		page[i] = old
	}
	if PageHash(page) != h {
		t.Fatal("the hash is not a function of the contents")
	}
}
