package usb

import "testing"

func TestParseDarwinIORegMultiHub(t *testing.T) {
	// Simulates a multi-port USB hub on macOS, including the last child branch whose
	// indented `+-o IOSerialBSDClient` has NO leading `| ` bar!
	sample := `
+-o USB3.1 Hub@00100000  <class IOUSBHostDevice, id 0x1000>
  {
    "idVendor" = 3034
    "idProduct" = 21521
  }
+-o USB JTAG/serial debug unit@00110000  <class IOUSBHostDevice, id 0x1001>
  {
    "idVendor" = 12346
    "idProduct" = 4097
    "USB Serial Number" = "1C:29:04:51:4A:6C"
  }
  | +-o IOUSBHostInterface@0  <class IOUSBHostInterface>
  | +-o IOUSBHostInterface@1  <class IOUSBHostInterface>
      +-o AppleUSBACMData  <class AppleUSBACMData>
        +-o IOSerialBSDClient  <class IOSerialBSDClient>
          {
            "IOCalloutDevice" = "/dev/cu.usbmodem1101"
          }
+-o USB JTAG/serial debug unit@00120000  <class IOUSBHostDevice, id 0x1002>
  {
    "idVendor" = 12346
    "idProduct" = 4097
    "kUSBSerialNumberString" = "AA:BB:CC:DD:EE:01"
  }
    +-o IOSerialBSDClient  <class IOSerialBSDClient>
      {
        "IOCalloutDevice" = "/dev/cu.usbmodem1201"
      }
+-o NullTracker@00130000  <class IOUSBHostDevice, id 0x1003>
  {
    "idVendor" = 515
    "idProduct" = 8256
    "USB Serial Number" = "AA:BB:CC:DD:EE:FF"
  }
`
	snap := ParseDarwinIOReg(sample, 0x0203, 0x2040)
	if len(snap.EspSerial) != 2 {
		t.Fatalf("expected 2 hub devices, got %+v", snap.EspSerial)
	}
	if snap.EspSerial[0].MAC != "1c2904514a6c" || snap.EspSerial[0].Port != "/dev/cu.usbmodem1101" {
		t.Fatalf("unexpected dev 0: %+v", snap.EspSerial[0])
	}
	if snap.EspSerial[1].MAC != "aabbccddee01" || snap.EspSerial[1].Port != "/dev/cu.usbmodem1201" {
		t.Fatalf("unexpected dev 1: %+v", snap.EspSerial[1])
	}
	if !snap.ProductMACs["aabbccddeeff"] {
		t.Fatalf("expected product MAC aabbccddeeff in %+v", snap.ProductMACs)
	}
}

func TestParseWindowsInstanceAndFriendlyCOM(t *testing.T) {
	if got := ParseWindowsInstanceMAC(`USB\VID_303A&PID_1001\1C:29:04:51:4A:6C`, 0x303A, 0x1001); got != "1c2904514a6c" {
		t.Fatalf("got %q", got)
	}
	if got := ParseWindowsInstanceMAC(`USB\VID_303A&PID_1001&MI_00\6&1A2B3C4D&0&0000`, 0x303A, 0x1001); got != "" {
		t.Fatalf("composite child should not return MAC, got %q", got)
	}
	if got := ParseWindowsInstanceMAC(`USB\VID_0203&PID_2040\1C2904514A6C`, 0x0203, 0x2040); got != "1c2904514a6c" {
		t.Fatalf("got %q", got)
	}
	if got := ParseWindowsFriendlyCOM("USB Serial Device (COM14)"); got != "COM14" {
		t.Fatalf("expected COM14, got %q", got)
	}
	if got := ParseWindowsFriendlyCOM("USB JTAG/serial debug unit"); got != "" {
		t.Fatalf("expected empty, got %q", got)
	}
}

func TestPortForRejectsDuplicates(t *testing.T) {
	snap := Snapshot{
		EspSerial: []SerialDevice{
			{MAC: "111111111111", Port: "COM7"},
			{MAC: "222222222222", Port: "COM7"},
		},
	}
	if got := snap.PortFor("111111111111"); got != "" {
		t.Fatalf("expected duplicate port collision to be rejected, got %q", got)
	}
	if warns := snap.ConflictDetails(); len(warns) == 0 {
		t.Fatalf("expected conflict warning for duplicate port")
	}

	// Duplicate MAC across two distinct USB Hub ports must NOT silently overwrite either entry.
	dupIOReg := `
+-o USB JTAG/serial debug unit@00110000  <class IOUSBHostDevice, id 0x1>
  {
    "idVendor" = 12346
    "idProduct" = 4097
    "USB Serial Number" = "1C:29:04:51:4A:6C"
  }
    +-o IOSerialBSDClient  <class IOSerialBSDClient>
      { "IOCalloutDevice" = "/dev/cu.usbmodem1101" }
+-o USB JTAG/serial debug unit@00120000  <class IOUSBHostDevice, id 0x2>
  {
    "idVendor" = 12346
    "idProduct" = 4097
    "USB Serial Number" = "1C:29:04:51:4A:6C"
  }
    +-o IOSerialBSDClient  <class IOSerialBSDClient>
      { "IOCalloutDevice" = "/dev/cu.usbmodem1201" }
`
	dupSnap := ParseDarwinIOReg(dupIOReg, 0x0203, 0x2040)
	if len(dupSnap.EspSerial) != 2 {
		t.Fatalf("expected both conflicting entries preserved, got %+v", dupSnap.EspSerial)
	}
	if got := dupSnap.PortFor("1c2904514a6c"); got != "" {
		t.Fatalf("expected duplicate MAC to be rejected, got %q", got)
	}
	if warns := dupSnap.ConflictDetails(); len(warns) != 1 {
		t.Fatalf("expected 1 duplicate-MAC warning, got %v", warns)
	}
}
