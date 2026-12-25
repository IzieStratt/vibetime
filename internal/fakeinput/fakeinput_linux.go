package fakeinput

import "os"

func startHook() {}

func systemSnapshot() (Snapshot, error) {
	f, err := os.Open("/proc/bus/input/devices")
	if err != nil {
		return Snapshot{}, err
	}
	defer f.Close()
	return Snapshot{Devices: parseInputDevices(f)}, nil
}
