//go:build race

package roomette

// raceEnabled says that the race detector watches: the guest's CPUs then
// run the guest's code one at a time, whose accesses to its memory are not
// the detector's to judge.
const raceEnabled = true
