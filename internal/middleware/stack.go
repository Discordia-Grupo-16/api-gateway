package middleware

import "runtime"

// maxStackSize bounds the stack trace captured when recovering from a panic.
const maxStackSize = 8 << 10

// stack returns the current goroutine's stack trace, truncated to a size that
// is safe to keep in a log line.
func stack() []byte {
	buffer := make([]byte, maxStackSize)
	return buffer[:runtime.Stack(buffer, false)]
}
