//go:build !windows

package cli

import "os"

func enableANSI(*os.File) bool { return true }
