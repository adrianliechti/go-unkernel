package a64

// translatesFPExtension: the interpreter runs the extensions on x86-64.
func translatesFPExtension(uint32) bool { return false }

// fallbackExpected: every form is the interpreter's on x86-64.
func fallbackExpected(uint32, uint32) bool { return true }
