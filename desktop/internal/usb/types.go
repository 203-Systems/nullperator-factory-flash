// Package usb provides zero-CGO cross-platform USB discovery for ESP32-S3 and NullPerator devices.
package usb

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const (
	EspressifVID   = 0x303A
	Esp32S3JtagPID = 0x1001
	DefaultProdVID = 0x0203
	DefaultProdPID = 0x2040
)

type SerialDevice struct {
	MAC  string
	Port string
	VID  int
	PID  int
}

type Snapshot struct {
	EspSerial   []SerialDevice
	ProductMACs map[string]bool
	ScanFailed  bool
}

// ConflictDetails returns human-readable warnings if multiple ports share a MAC or vice versa.
func (s Snapshot) ConflictDetails() []string {
	macPorts := map[string][]string{}
	portMACs := map[string][]string{}
	for _, d := range s.EspSerial {
		mac := strings.ToLower(d.MAC)
		port := strings.ToLower(d.Port)
		if mac != "" {
			macPorts[mac] = append(macPorts[mac], d.Port)
		}
		if port != "" {
			portMACs[port] = append(portMACs[port], d.MAC)
		}
	}
	var out []string
	for mac, ports := range macPorts {
		if len(ports) > 1 {
			out = append(out, fmt.Sprintf("检测到重复 MAC (%s) 同时占用多个端口 %v，已安全拒绝烧录以防串台", mac, ports))
		}
	}
	for port, macs := range portMACs {
		if len(macs) > 1 {
			out = append(out, fmt.Sprintf("检测到端口 %s 映射到多个 MAC %v，已安全拒绝烧录", port, macs))
		}
	}
	sort.Strings(out)
	return out
}

// PortFor returns the unique port for mac, refusing ambiguous duplicate MAC or port mappings.
func (s Snapshot) PortFor(mac string) string {
	var matched string
	matches := 0
	for _, d := range s.EspSerial {
		if strings.EqualFold(d.MAC, mac) {
			matched = d.Port
			matches++
		}
	}
	if matches != 1 || matched == "" {
		return ""
	}
	portUsers := 0
	for _, d := range s.EspSerial {
		if strings.EqualFold(d.Port, matched) {
			portUsers++
		}
	}
	if portUsers != 1 {
		return ""
	}
	return matched
}

var hex12Re = regexp.MustCompile(`^[0-9a-f]{12}$`)

// NormalizeMAC converts "1C:29:04:51:4A:6C" or "1c-29-04-51-4a-6c" -> "1c2904514a6c".
func NormalizeMAC(raw string) string {
	cleaned := strings.ToLower(strings.TrimSpace(raw))
	cleaned = strings.NewReplacer(":", "", "-", "", " ", "").Replace(cleaned)
	if hex12Re.MatchString(cleaned) {
		return cleaned
	}
	return ""
}

// ParseWindowsInstanceMAC extracts a 12-hex MAC from a Win32 PnP ID like
// "USB\VID_303A&PID_1001\1C:29:04:51:4A:6C" (not MI_xx composite children).
func ParseWindowsInstanceMAC(instanceID string, vid, pid int) string {
	prefix := fmt.Sprintf(`USB\VID_%04X&PID_%04X\`, vid, pid)
	upper := strings.ToUpper(strings.TrimSpace(instanceID))
	if !strings.HasPrefix(upper, prefix) {
		return ""
	}
	tail := instanceID[len(prefix):]
	if idx := strings.IndexByte(tail, '\\'); idx >= 0 {
		tail = tail[:idx]
	}
	return NormalizeMAC(tail)
}

var friendlyComRe = regexp.MustCompile(`(?i)\((COM\d+)\)`)

// ParseWindowsFriendlyCOM extracts "COM12" from a Win32 FriendlyName like "USB Serial Device (COM12)".
func ParseWindowsFriendlyCOM(friendly string) string {
	m := friendlyComRe.FindStringSubmatch(friendly)
	if len(m) < 2 {
		return ""
	}
	return strings.ToUpper(m[1])
}

var (
	// Split ONLY at top-level IOUSBHostDevice roots so nested hub/interface/IOSerialBSDClient children
	// stay grouped with their owning device (even on the last branch of a multi-port USB hub!).
	ioregHostDevRe = regexp.MustCompile(`(?m)^\+-o\s+.*<class IOUSBHostDevice\b`)
	ioregVidRe     = regexp.MustCompile(`"idVendor"\s*=\s*(\d+)`)
	ioregPidRe     = regexp.MustCompile(`"idProduct"\s*=\s*(\d+)`)
	ioregSerialRe  = regexp.MustCompile(`"(?:kUSBSerialNumberString|USB Serial Number)"\s*=\s*"([^"]+)"`)
	ioregCalloutRe = regexp.MustCompile(`"IOCalloutDevice"\s*=\s*"(/dev/cu\.[^"]+)"`)
	ioregDialinRe  = regexp.MustCompile(`"IODialinDevice"\s*=\s*"(/dev/tty\.[^"]+)"`)
)

// ParseDarwinIOReg parses `ioreg -r -c IOUSBHostDevice -l -w 0` output safely for multi-port USB hubs.
func ParseDarwinIOReg(output string, productVid, productPid int) Snapshot {
	snap := Snapshot{ProductMACs: map[string]bool{}}
	if productVid == 0 {
		productVid = DefaultProdVID
	}
	if productPid == 0 {
		productPid = DefaultProdPID
	}

	locs := ioregHostDevRe.FindAllStringIndex(output, -1)
	if len(locs) == 0 {
		return snap
	}

	seenPair := map[string]bool{}
	for i, loc := range locs {
		start := loc[0]
		end := len(output)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		block := output[start:end]

		vm := ioregVidRe.FindStringSubmatch(block)
		pm := ioregPidRe.FindStringSubmatch(block)
		sm := ioregSerialRe.FindStringSubmatch(block)
		if len(vm) < 2 || len(pm) < 2 || len(sm) < 2 {
			continue
		}
		vid, err1 := strconv.Atoi(vm[1])
		pid, err2 := strconv.Atoi(pm[1])
		if err1 != nil || err2 != nil {
			continue
		}
		mac := NormalizeMAC(sm[1])
		if mac == "" {
			continue
		}

		if vid == productVid && pid == productPid {
			snap.ProductMACs[mac] = true
			continue
		}
		if vid == EspressifVID && pid == Esp32S3JtagPID {
			port := ""
			if cm := ioregCalloutRe.FindStringSubmatch(block); len(cm) >= 2 {
				port = cm[1]
			} else if dm := ioregDialinRe.FindStringSubmatch(block); len(dm) >= 2 {
				port = strings.Replace(dm[1], "/dev/tty.", "/dev/cu.", 1)
			}
			if port != "" {
				pairKey := mac + "|" + strings.ToLower(port)
				if !seenPair[pairKey] {
					seenPair[pairKey] = true
					snap.EspSerial = append(snap.EspSerial, SerialDevice{MAC: mac, Port: port, VID: vid, PID: pid})
				}
			}
		}
	}

	sort.Slice(snap.EspSerial, func(i, j int) bool {
		if snap.EspSerial[i].Port != snap.EspSerial[j].Port {
			return snap.EspSerial[i].Port < snap.EspSerial[j].Port
		}
		return snap.EspSerial[i].MAC < snap.EspSerial[j].MAC
	})
	return snap
}
