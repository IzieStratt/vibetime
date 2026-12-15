package fakeinput

import (
	"strings"
	"testing"
)

const ioregSample = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<array>
	<dict>
		<key>IOClass</key><string>AppleUserHIDDevice</string>
		<key>Product</key><string>Apple Internal Keyboard / Trackpad</string>
		<key>PrimaryUsagePage</key><integer>1</integer>
		<key>PrimaryUsage</key><integer>6</integer>
		<key>VendorID</key><integer>1452</integer>
		<key>ProductID</key><integer>834</integer>
		<key>Transport</key><string>SPI</string>
		<key>DeviceUsagePairs</key>
		<array>
			<dict><key>DeviceUsagePage</key><integer>1</integer><key>DeviceUsage</key><integer>6</integer></dict>
			<dict><key>DeviceUsagePage</key><integer>1</integer><key>DeviceUsage</key><integer>2</integer></dict>
		</array>
		<key>Built-In</key><true/>
		<key>HIDDefaultBehavior</key><data>AA==</data>
		<key>SerialNumber</key><integer>18446744073709551615</integer>
	</dict>
	<dict>
		<key>IOClass</key><string>IOHIDUserDevice</string>
		<key>Product</key><string>Karabiner DriverKit VirtualHIDPointing</string>
		<key>PrimaryUsagePage</key><integer>1</integer>
		<key>PrimaryUsage</key><integer>2</integer>
		<key>VendorID</key><integer>0</integer>
	</dict>
	<dict>
		<key>Product</key><string>USB Receiver</string>
		<key>PrimaryUsagePage</key><integer>12</integer>
		<key>PrimaryUsage</key><integer>1</integer>
	</dict>
	<dict>
		<key>Product</key><string>Arduino Leonardo</string>
		<key>PrimaryUsagePage</key><integer>1</integer>
		<key>PrimaryUsage</key><integer>2</integer>
		<key>VendorID</key><integer>9025</integer>
		<key>ProductID</key><integer>32822</integer>
		<key>Transport</key><string>USB</string>
	</dict>
</array>
</plist>
`

func TestParseIoregHID(t *testing.T) {
	devs, err := parseIoregHID(strings.NewReader(ioregSample))
	if err != nil {
		t.Fatal(err)
	}
	if len(devs) != 3 {
		t.Fatalf("got %d pointing devices, want 3: %+v", len(devs), devs)
	}
	if devs[0].Vendor != 0x05ac || devs[0].Virtual {
		t.Errorf("trackpad = %+v", devs[0])
	}
	if !devs[1].Virtual {
		t.Errorf("virtual pointer not marked: %+v", devs[1])
	}
	if devs[2].Vendor != 0x2341 || devs[2].Product != 0x8036 || devs[2].Name != "Arduino Leonardo" {
		t.Errorf("arduino = %+v", devs[2])
	}
}

const procInputSample = `I: Bus=0019 Vendor=0000 Product=0001 Version=0000
N: Name="Power Button"
P: Phys=LNXPWRBN/button/input0
S: Sysfs=/devices/LNXSYSTM:00/LNXPWRBN:00/input/input0
H: Handlers=kbd event0
B: EV=3

I: Bus=0003 Vendor=046d Product=c077 Version=0111
N: Name="Logitech USB Optical Mouse"
P: Phys=usb-0000:00:14.0-2/input0
S: Sysfs=/devices/pci0000:00/0000:00:14.0/usb1/1-2/1-2:1.0/0003:046D:C077.0001/input/input5
H: Handlers=mouse0 event5
B: EV=17

I: Bus=0003 Vendor=0001 Product=0001 Version=0001
N: Name="py-evdev-uinput"
P: Phys=py-evdev-uinput
S: Sysfs=/devices/virtual/input/input23
H: Handlers=mouse2 event21
B: EV=7
`

func TestParseInputDevices(t *testing.T) {
	devs := parseInputDevices(strings.NewReader(procInputSample))
	if len(devs) != 2 {
		t.Fatalf("got %+v", devs)
	}
	if devs[0].Vendor != 0x046d || devs[0].Product != 0xc077 || devs[0].Virtual {
		t.Errorf("mouse = %+v", devs[0])
	}
	if devs[1].Name != "py-evdev-uinput" || !devs[1].Virtual {
		t.Errorf("uinput = %+v", devs[1])
	}
}

func TestParseWinDeviceName(t *testing.T) {
	d, err := parseWinDeviceName(`\\?\HID#VID_2E8A&PID_000A&MI_01#8&2b3a&0&0000#{378de44c-56ef-11d1-bc8c-00a0c91405dd}`, "Pico")
	if err != nil || d.Vendor != 0x2e8a || d.Product != 0x000a || d.Name != "Pico" {
		t.Errorf("got %+v, %v", d, err)
	}
	d, _ = parseWinDeviceName(`\\?\Root#RDP_MOU#0000#{378de44c-56ef-11d1-bc8c-00a0c91405dd}`, "")
	if !d.Virtual {
		t.Errorf("root device not virtual: %+v", d)
	}
	if _, err := parseWinDeviceName(`\\?\ACPI#PNP0F13#4&1bd7f811&0#{378de44c}`, ""); err == nil {
		t.Error("want an error for a device with no ids")
	}
}
