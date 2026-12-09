//go:build windows

package usb

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"unsafe"
)

var (
	modSetupAPI                        = syscall.NewLazyDLL("setupapi.dll")
	procSetupDiGetClassDevsW           = modSetupAPI.NewProc("SetupDiGetClassDevsW")
	procSetupDiEnumDeviceInfo          = modSetupAPI.NewProc("SetupDiEnumDeviceInfo")
	procSetupDiGetDeviceInstanceIdW    = modSetupAPI.NewProc("SetupDiGetDeviceInstanceIdW")
	procSetupDiOpenDevRegKey           = modSetupAPI.NewProc("SetupDiOpenDevRegKey")
	procSetupDiGetDeviceRegistryPropW  = modSetupAPI.NewProc("SetupDiGetDeviceRegistryPropertyW")
	procSetupDiDestroyDeviceInfo       = modSetupAPI.NewProc("SetupDiDestroyDeviceInfoList")

	modCfgMgr32        = syscall.NewLazyDLL("cfgmgr32.dll")
	procCMGetParent    = modCfgMgr32.NewProc("CM_Get_Parent")
	procCMGetDeviceIDW = modCfgMgr32.NewProc("CM_Get_Device_IDW")

	modAdvapi32       = syscall.NewLazyDLL("advapi32.dll")
	procRegQueryValEx = modAdvapi32.NewProc("RegQueryValueExW")
	procRegCloseKey   = modAdvapi32.NewProc("RegCloseKey")
)

const (
	digcfPresent      = 0x00000002
	digcfAllClasses   = 0x00000004
	dicsFlagGlobal    = 0x00000001
	diregDev          = 0x00000001
	keyRead           = 0x00020019
	spdrpFriendlyName = 0x0000000C
	invalidHandle     = ^uintptr(0)
)

type spDevInfoData struct {
	CbSize    uint32
	ClassGuid [16]byte
	DevInst   uint32
	Reserved  uintptr
}

var comPortRe = regexp.MustCompile(`(?i)^COM\d+$`)

func Scan(productVid, productPid int) Snapshot {
	snap := Snapshot{ProductMACs: map[string]bool{}}
	if productVid == 0 {
		productVid = DefaultProdVID
	}
	if productPid == 0 {
		productPid = DefaultProdPID
	}

	enumPtr, err := syscall.UTF16PtrFromString("USB")
	if err != nil {
		return snap
	}
	hDevInfo, _, _ := procSetupDiGetClassDevsW.Call(
		0,
		uintptr(unsafe.Pointer(enumPtr)),
		0,
		digcfPresent|digcfAllClasses,
	)
	if hDevInfo == 0 || hDevInfo == invalidHandle {
		snap.ScanFailed = true
		return snap
	}
	defer procSetupDiDestroyDeviceInfo.Call(hDevInfo)

	espNeedle := fmt.Sprintf("VID_%04X&PID_%04X", EspressifVID, Esp32S3JtagPID)
	prodNeedle := fmt.Sprintf("VID_%04X&PID_%04X", productVid, productPid)
	seenPair := map[string]bool{}

	var idBuf [512]uint16

	for idx := uint32(0); ; idx++ {
		var data spDevInfoData
		data.CbSize = uint32(unsafe.Sizeof(data))
		r1, _, _ := procSetupDiEnumDeviceInfo.Call(
			hDevInfo,
			uintptr(idx),
			uintptr(unsafe.Pointer(&data)),
		)
		if r1 == 0 {
			break
		}
		ok, _, _ := procSetupDiGetDeviceInstanceIdW.Call(
			hDevInfo,
			uintptr(unsafe.Pointer(&data)),
			uintptr(unsafe.Pointer(&idBuf[0])),
			uintptr(len(idBuf)),
			0,
		)
		if ok == 0 {
			continue
		}
		instID := syscall.UTF16ToString(idBuf[:])
		upper := strings.ToUpper(instID)

		if strings.Contains(upper, prodNeedle) {
			if mac := resolveParentMAC(data.DevInst, instID, productVid, productPid); mac != "" {
				snap.ProductMACs[mac] = true
			}
			continue
		}

		if strings.Contains(upper, espNeedle) {
			port := readDevicePortName(hDevInfo, &data)
			if !comPortRe.MatchString(port) {
				// Fallback for third-party Windows CDC drivers that expose COMx via FriendlyName.
				port = ParseWindowsFriendlyCOM(readFriendlyName(hDevInfo, &data))
			}
			if !comPortRe.MatchString(port) {
				continue
			}
			mac := resolveParentMAC(data.DevInst, instID, EspressifVID, Esp32S3JtagPID)
			if mac != "" {
				normPort := strings.ToUpper(port)
				pairKey := mac + "|" + normPort
				if !seenPair[pairKey] {
					seenPair[pairKey] = true
					snap.EspSerial = append(snap.EspSerial, SerialDevice{
						MAC:  mac,
						Port: normPort,
						VID:  EspressifVID,
						PID:  Esp32S3JtagPID,
					})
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

// resolveParentMAC walks up to 6 parent USB devnodes to obtain the composite parent's serial MAC.
func resolveParentMAC(devInst uint32, currentID string, vid, pid int) string {
	if mac := ParseWindowsInstanceMAC(currentID, vid, pid); mac != "" {
		return mac
	}
	node := devInst
	var buf [512]uint16
	for depth := 0; depth < 6; depth++ {
		var parent uint32
		r1, _, _ := procCMGetParent.Call(uintptr(unsafe.Pointer(&parent)), uintptr(node), 0)
		if r1 != 0 || parent == 0 {
			break
		}
		r2, _, _ := procCMGetDeviceIDW.Call(uintptr(parent), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0)
		if r2 != 0 {
			break
		}
		parentID := syscall.UTF16ToString(buf[:])
		if mac := ParseWindowsInstanceMAC(parentID, vid, pid); mac != "" {
			return mac
		}
		node = parent
	}
	return ""
}

func readDevicePortName(hDevInfo uintptr, data *spDevInfoData) string {
	hKey, _, _ := procSetupDiOpenDevRegKey.Call(
		hDevInfo,
		uintptr(unsafe.Pointer(data)),
		dicsFlagGlobal,
		0,
		diregDev,
		keyRead,
	)
	if hKey == 0 || hKey == invalidHandle {
		return ""
	}
	defer procRegCloseKey.Call(hKey)

	valName, err := syscall.UTF16PtrFromString("PortName")
	if err != nil {
		return ""
	}
	var valType uint32
	var buf [128]uint16
	bufBytes := uint32(len(buf) * 2)
	r1, _, _ := procRegQueryValEx.Call(
		hKey,
		uintptr(unsafe.Pointer(valName)),
		0,
		uintptr(unsafe.Pointer(&valType)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&bufBytes)),
	)
	if r1 != 0 {
		return ""
	}
	return strings.TrimSpace(syscall.UTF16ToString(buf[:]))
}

func readFriendlyName(hDevInfo uintptr, data *spDevInfoData) string {
	var regType uint32
	var buf [256]uint16
	var reqBytes uint32
	r1, _, _ := procSetupDiGetDeviceRegistryPropW.Call(
		hDevInfo,
		uintptr(unsafe.Pointer(data)),
		spdrpFriendlyName,
		uintptr(unsafe.Pointer(&regType)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)*2),
		uintptr(unsafe.Pointer(&reqBytes)),
	)
	if r1 == 0 {
		return ""
	}
	return strings.TrimSpace(syscall.UTF16ToString(buf[:]))
}
