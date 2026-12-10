package claudecode

import "time"

// SetMaxLine sets the longest output line read, for a test, and returns
// the function putting it back.
func SetMaxLine(n int) func() {
	old := maxLine
	maxLine = n
	return func() { maxLine = old }
}

// SetMachineRecheck sets how long the machine's sign-in is kept, for a
// test, and returns the function putting it back.
func SetMachineRecheck(d time.Duration) func() {
	old := machineRecheck
	machineRecheck = d
	return func() { machineRecheck = old }
}
