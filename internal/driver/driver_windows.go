package driver

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows has no power request list readable without admin rights, so only processes count.
func systemSnapshot() (Snapshot, error) {
	h, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return Snapshot{}, err
	}
	defer windows.CloseHandle(h)
	var s Snapshot
	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	for err = windows.Process32First(h, &pe); err == nil; err = windows.Process32Next(h, &pe) {
		s.Processes = append(s.Processes, windows.UTF16ToString(pe.ExeFile[:]))
	}
	return s, nil
}
