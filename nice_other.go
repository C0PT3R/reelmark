//go:build !unix

package reelmark

// lower does nothing where priorities aren't set this way.
func lower(pid, nice int) {}
