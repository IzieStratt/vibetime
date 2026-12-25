//go:build !unix && !windows

package client

import "os"

// No advisory locking on this platform: appends still use O_APPEND.
func lockFile(*os.File) error   { return nil }
func unlockFile(*os.File) error { return nil }
