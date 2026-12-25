package fakeinput

import (
	"bufio"
	"encoding/xml"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// plistValue decodes the next value from a property list (XML) token stream.
func plistValue(d *xml.Decoder, start xml.StartElement) (any, error) {
	switch start.Name.Local {
	case "dict":
		m := map[string]any{}
		var key string
		for {
			tok, err := d.Token()
			if err != nil {
				return nil, err
			}
			switch t := tok.(type) {
			case xml.StartElement:
				if t.Name.Local == "key" {
					var k string
					if err := d.DecodeElement(&k, &t); err != nil {
						return nil, err
					}
					key = k
					continue
				}
				v, err := plistValue(d, t)
				if err != nil {
					return nil, err
				}
				m[key] = v
			case xml.EndElement:
				return m, nil
			}
		}
	case "array":
		var a []any
		for {
			tok, err := d.Token()
			if err != nil {
				return nil, err
			}
			switch t := tok.(type) {
			case xml.StartElement:
				v, err := plistValue(d, t)
				if err != nil {
					return nil, err
				}
				a = append(a, v)
			case xml.EndElement:
				return a, nil
			}
		}
	case "true", "false":
		if err := d.Skip(); err != nil {
			return nil, err
		}
		return start.Name.Local == "true", nil
	case "integer":
		var s string
		if err := d.DecodeElement(&s, &start); err != nil {
			return nil, err
		}
		n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		if err != nil {
			return int64(0), nil // ioreg can print unsigned values past int64: not ones we read
		}
		return n, nil
	default: // string, data, date, real
		var s string
		if err := d.DecodeElement(&s, &start); err != nil {
			return nil, err
		}
		return s, nil
	}
}

func plistInt(m map[string]any, k string) int64  { n, _ := m[k].(int64); return n }
func plistStr(m map[string]any, k string) string { s, _ := m[k].(string); return s }

// isPointer reports whether a HID device's usages include a pointer or mouse
// (Generic Desktop page 1, usage 1 or 2).
func isPointer(m map[string]any) bool {
	if plistInt(m, "PrimaryUsagePage") == 1 && (plistInt(m, "PrimaryUsage") == 1 || plistInt(m, "PrimaryUsage") == 2) {
		return true
	}
	pairs, _ := m["DeviceUsagePairs"].([]any)
	for _, p := range pairs {
		if pm, ok := p.(map[string]any); ok && plistInt(pm, "DeviceUsagePage") == 1 {
			if u := plistInt(pm, "DeviceUsage"); u == 1 || u == 2 {
				return true
			}
		}
	}
	return false
}

// parseIoregHID reads `ioreg -a -r -c IOHIDDevice` (an array of device dictionaries) and
// returns the pointing devices. Child entries are searched too.
func parseIoregHID(r io.Reader) ([]Device, error) {
	d := xml.NewDecoder(r)
	d.Strict = false
	for {
		tok, err := d.Token()
		if err != nil {
			return nil, err
		}
		if t, ok := tok.(xml.StartElement); ok && (t.Name.Local == "array" || t.Name.Local == "dict") {
			v, err := plistValue(d, t)
			if err != nil {
				return nil, err
			}
			var out []Device
			var walk func(any)
			walk = func(v any) {
				switch x := v.(type) {
				case []any:
					for _, e := range x {
						walk(e)
					}
				case map[string]any:
					if _, hid := x["PrimaryUsagePage"]; hid && isPointer(x) {
						tr := strings.ToLower(plistStr(x, "Transport"))
						out = append(out, Device{
							Vendor:  uint16(plistInt(x, "VendorID")),
							Product: uint16(plistInt(x, "ProductID")),
							Name:    plistStr(x, "Product"),
							Virtual: tr == "virtual" || plistStr(x, "IOClass") == "IOHIDUserDevice",
						})
					}
					if c, ok := x["IORegistryEntryChildren"]; ok {
						walk(c)
					}
				}
			}
			walk(v)
			return out, nil
		}
	}
}

var (
	linuxInfoRe = regexp.MustCompile(`Vendor=([0-9a-fA-F]{4})\s+Product=([0-9a-fA-F]{4})`)
	linuxNameRe = regexp.MustCompile(`^N: Name="(.*)"\s*$`)
)

// parseInputDevices reads Linux /proc/bus/input/devices and returns the pointing devices
// (those with a mouse handler). A device under /devices/virtual was made by software (uinput).
func parseInputDevices(r io.Reader) []Device {
	var out []Device
	var cur Device
	var mouse bool
	flush := func() {
		if mouse {
			out = append(out, cur)
		}
		cur, mouse = Device{}, false
	}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), " \r")
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, "I: "):
			if m := linuxInfoRe.FindStringSubmatch(line); m != nil {
				v, _ := strconv.ParseUint(m[1], 16, 16)
				p, _ := strconv.ParseUint(m[2], 16, 16)
				cur.Vendor, cur.Product = uint16(v), uint16(p)
			}
		case strings.HasPrefix(line, "N: "):
			if m := linuxNameRe.FindStringSubmatch(line); m != nil {
				cur.Name = m[1]
			}
		case strings.HasPrefix(line, "S: Sysfs="):
			cur.Virtual = strings.HasPrefix(strings.TrimPrefix(line, "S: Sysfs="), "/devices/virtual/")
		case strings.HasPrefix(line, "H: Handlers="):
			for _, h := range strings.Fields(strings.TrimPrefix(line, "H: Handlers=")) {
				if strings.HasPrefix(h, "mouse") {
					mouse = true
				}
			}
		}
	}
	flush()
	return out
}

var winIDRe = regexp.MustCompile(`(?i)VID_([0-9a-f]{4})&PID_([0-9a-f]{4})`)

// parseWinDeviceName reads a Windows raw input device path such as
// `\\?\HID#VID_046D&PID_C077#7&1a2b&0&0000#{...}`. Root-enumerated devices (`\\?\Root#...`)
// were made by software.
func parseWinDeviceName(name, product string) (Device, error) {
	d := Device{Name: product}
	rest := strings.TrimPrefix(strings.TrimPrefix(name, `\\?\`), `\??\`)
	if strings.HasPrefix(strings.ToLower(rest), "root#") {
		d.Virtual = true
		return d, nil
	}
	m := winIDRe.FindStringSubmatch(name)
	if m == nil {
		return d, errors.New("no vendor and product id")
	}
	v, _ := strconv.ParseUint(m[1], 16, 16)
	p, _ := strconv.ParseUint(m[2], 16, 16)
	d.Vendor, d.Product = uint16(v), uint16(p)
	return d, nil
}
