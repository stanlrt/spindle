//go:build !unix

package runbind

// checkOwnersDir does nothing where there are no unix permission bits.
func checkOwnersDir(string) error { return nil }
