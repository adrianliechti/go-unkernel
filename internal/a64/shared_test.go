package a64

import "os"

// ROOMETTE_TEST_SHARED=1 runs every test as on one of several CPUs: with
// the host's atomic instructions for the guest's.
func init() { shareAll = os.Getenv("ROOMETTE_TEST_SHARED") != "" }
