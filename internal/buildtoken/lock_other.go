//go:build !unix

package buildtoken

// LockFile is a no-op on platforms without flock; a caller's own in-process
// mutex (codegen's tryLockBuildDir) is the only guard there.
func LockFile(path string) (unlock func(), ok bool) {
	return func() {}, true
}
