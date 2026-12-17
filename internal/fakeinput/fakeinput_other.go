//go:build !darwin && !windows && !linux

package fakeinput

import "errors"

func startHook() {}

func systemSnapshot() (Snapshot, error) { return Snapshot{}, errors.New("unsupported OS") }
