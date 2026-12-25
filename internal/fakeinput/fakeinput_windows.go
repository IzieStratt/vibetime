package fakeinput

import (
	"runtime"
	"sync"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32                    = windows.NewLazySystemDLL("user32.dll")
	hid                       = windows.NewLazySystemDLL("hid.dll")
	procSetWindowsHookEx      = user32.NewProc("SetWindowsHookExW")
	procCallNextHookEx        = user32.NewProc("CallNextHookEx")
	procGetMessage            = user32.NewProc("GetMessageW")
	procGetRawInputDeviceList = user32.NewProc("GetRawInputDeviceList")
	procGetRawInputDeviceInfo = user32.NewProc("GetRawInputDeviceInfoW")
	procHidDGetProductString  = hid.NewProc("HidD_GetProductString")
)

const (
	whMouseLL            = 14
	wmMouseMove          = 0x0200
	llmhfInjected        = 0x1
	llmhfLowerILInjected = 0x2
	rimTypeMouse         = 0
	ridiDeviceName       = 0x20000007
)

// msllHookStruct is MSLLHOOKSTRUCT. Only flags is read; the position is never looked at.
type msllHookStruct struct {
	X, Y      int32
	MouseData uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

type msg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      [2]int32
	Private uint32
}

var (
	injected, physical atomic.Int64
	hooked             atomic.Bool
	hookOnce           sync.Once
)

func hookProc(nCode, wParam, lParam uintptr) uintptr {
	if int32(nCode) >= 0 && wParam == wmMouseMove && lParam != 0 {
		h := (*msllHookStruct)(unsafe.Add(unsafe.Pointer(nil), lParam))
		if h.Flags&(llmhfInjected|llmhfLowerILInjected) != 0 {
			injected.Add(1)
		} else {
			physical.Add(1)
		}
	}
	r, _, _ := procCallNextHookEx.Call(0, nCode, wParam, lParam)
	return r
}

// startHook counts mouse moves on a thread of its own: a low-level mouse hook needs a message
// loop on the thread that set it.
func startHook() {
	hookOnce.Do(func() {
		go func() {
			runtime.LockOSThread()
			var mod windows.Handle
			if err := windows.GetModuleHandleEx(0, nil, &mod); err != nil {
				return
			}
			h, _, _ := procSetWindowsHookEx.Call(whMouseLL, windows.NewCallback(hookProc), uintptr(mod), 0)
			if h == 0 {
				return
			}
			hooked.Store(true)
			var m msg
			for {
				r, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
				if int32(r) <= 0 {
					hooked.Store(false)
					return
				}
			}
		}()
	})
}

type rawInputDeviceList struct {
	Device windows.Handle
	Type   uint32
}

func deviceName(h windows.Handle) string {
	var n uint32
	procGetRawInputDeviceInfo.Call(uintptr(h), ridiDeviceName, 0, uintptr(unsafe.Pointer(&n)))
	if n == 0 {
		return ""
	}
	buf := make([]uint16, n+1)
	if r, _, _ := procGetRawInputDeviceInfo.Call(uintptr(h), ridiDeviceName, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n))); int32(r) <= 0 {
		return ""
	}
	return windows.UTF16ToString(buf)
}

func productString(path string) string {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return ""
	}
	f, err := windows.CreateFile(p, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(f)
	var buf [128]uint16
	if r, _, _ := procHidDGetProductString.Call(uintptr(f), uintptr(unsafe.Pointer(&buf[0])), unsafe.Sizeof(buf)); r == 0 {
		return ""
	}
	return windows.UTF16ToString(buf[:])
}

func systemSnapshot() (Snapshot, error) {
	var s Snapshot
	if hooked.Load() {
		s.Injected, s.Physical, s.HaveMoves = injected.Swap(0), physical.Swap(0), true
	}
	size := unsafe.Sizeof(rawInputDeviceList{})
	var n uint32
	if r, _, err := procGetRawInputDeviceList.Call(0, uintptr(unsafe.Pointer(&n)), size); int32(r) == -1 {
		return s, err
	}
	if n == 0 {
		return s, nil
	}
	list := make([]rawInputDeviceList, n)
	r, _, err := procGetRawInputDeviceList.Call(uintptr(unsafe.Pointer(&list[0])), uintptr(unsafe.Pointer(&n)), size)
	if int32(r) == -1 {
		return s, err
	}
	for _, d := range list[:int(r)] {
		if d.Type != rimTypeMouse {
			continue
		}
		name := deviceName(d.Device)
		if name == "" {
			continue
		}
		if dev, err := parseWinDeviceName(name, productString(name)); err == nil || dev.Virtual {
			s.Devices = append(s.Devices, dev)
		}
	}
	return s, nil
}
