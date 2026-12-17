package fakeinput

import (
	"bytes"
	"os/exec"
)

func startHook() {}

func systemSnapshot() (Snapshot, error) {
	out, err := exec.Command("ioreg", "-a", "-r", "-c", "IOHIDDevice", "-d", "1").Output()
	if err != nil {
		return Snapshot{}, err
	}
	devs, err := parseIoregHID(bytes.NewReader(out))
	return Snapshot{Devices: devs}, err
}
