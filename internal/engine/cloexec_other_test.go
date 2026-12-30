//go:build !unix

package engine

// markTestFdsCloseOnExec is a no-op where descriptors have no exec flag here.
func markTestFdsCloseOnExec() {}
