//go:build !darwin && !windows && !linux

package driver

import "errors"

func systemSnapshot() (Snapshot, error) { return Snapshot{}, errors.New("unsupported OS") }
