package claudecode

// SetMaxLine sets the longest output line read, for a test, and returns
// the function putting it back.
func SetMaxLine(n int) func() {
	old := maxLine
	maxLine = n
	return func() { maxLine = old }
}
