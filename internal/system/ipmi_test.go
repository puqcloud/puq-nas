// SPDX-License-Identifier: GPL-3.0-or-later

package system

import "testing"

func TestParseIPMISDRList(t *testing.T) {
	sample := `
Inlet Temp       | 04h | ok  |  7.1 | 23 degrees C
Exhaust Temp     | 01h | ok  |  7.1 | 34 degrees C
Temp             | 0Eh | ok  |  3.1 | 51 degrees C
Temp             | 0Fh | ns  |  3.2 | Disabled
Fan1 RPM         | 30h | ok  |  7.1 | 1080 RPM
Fan2 RPM         | 31h | ok  |  7.1 | 840 RPM
Fan3 RPM         | 32h | cr  |  7.1 | 0 RPM
Pwr Consumption  | 77h | ok  |  7.1 | 140 Watts
PS1 Voltage 1    | 60h | ok  | 10.1 | 232 Volts
PS1 Status       | 64h | ok  | 10.1 | Presence detected
`
	recs := ParseIPMISDRList(sample)
	if len(recs) != 10 {
		t.Fatalf("expected 10 SDR records, got %d", len(recs))
	}
	if recs[0].SensorID != "ipmi:Inlet_Temp" || !recs[0].HasNumeric || recs[0].Value != 23 || recs[0].Unit != "C" || recs[0].Category != "temperature" {
		t.Fatalf("unexpected Inlet Temp record: %+v", recs[0])
	}
	if recs[2].SensorID != "ipmi:Temp" || recs[3].SensorID != "ipmi:Temp_2" || recs[3].HasNumeric || recs[3].Status != "ns" {
		t.Fatalf("unexpected duplicate/ns Temp records: %+v / %+v", recs[2], recs[3])
	}
	if recs[4].Category != "fan" || recs[4].Value != 1080 || recs[4].Unit != "RPM" {
		t.Fatalf("unexpected Fan1 record: %+v", recs[4])
	}
	if recs[6].Status != "critical" || recs[6].Value != 0 {
		t.Fatalf("expected critical status for stopped fan: %+v", recs[6])
	}
	if recs[7].Category != "power" || recs[7].Value != 140 || recs[7].Unit != "W" {
		t.Fatalf("unexpected power record: %+v", recs[7])
	}
	if recs[8].Category != "voltage" || recs[8].Value != 232 || recs[8].Unit != "V" {
		t.Fatalf("unexpected voltage record: %+v", recs[8])
	}
	if recs[9].Category != "psu" || recs[9].HasNumeric || recs[9].RawValue != "Presence detected" {
		t.Fatalf("unexpected PSU record: %+v", recs[9])
	}
}

func TestParseIPMIMcAndLanAndSEL(t *testing.T) {
	mcOut := `
Device ID                 : 32
Firmware Revision         : 2.65
Manufacturer Name         : Dell Inc.
Product Name              : PowerEdge T320
`
	lanOut := `
IP Address Source       : DHCP Address
IP Address              : 192.168.131.50
MAC Address             : d0:67:e5:11:22:33
`
	bmc := ParseIPMIMcInfo(mcOut)
	ParseIPMILanPrint(lanOut, &bmc)
	if !bmc.Available || bmc.FirmwareVersion != "2.65" || bmc.IPAddress != "192.168.131.50" || bmc.ProductName != "PowerEdge T320" {
		t.Fatalf("unexpected BMCInfo: %+v", bmc)
	}

	selOut := `
   1 | 12/25/2026 | 10:00:00 | System Board | Power Supply AC lost | Asserted
   2 | 12/25/2026 | 10:05:00 | Fan1 RPM | Lower Critical going low | Deasserted
`
	sel := ParseIPMISEL(selOut, 100)
	if len(sel) != 2 {
		t.Fatalf("expected 2 SEL entries, got %d", len(sel))
	}
	if sel[0].ID != "2" || sel[0].Severity != "info" {
		t.Fatalf("expected newest-first deasserted entry first, got %+v", sel[0])
	}
	if sel[1].ID != "1" || sel[1].Severity != "critical" {
		t.Fatalf("expected AC lost asserted entry as critical, got %+v", sel[1])
	}
}

func TestIPMIDevicePresent(t *testing.T) {
	if IPMIDevicePresent(t.TempDir()) {
		t.Fatalf("expected false in empty temp dir")
	}
}

func TestParseIPMIDCMIPowerAndFallbackPriority(t *testing.T) {
	dcmiSample := `
    Instantaneous power reading:                    79 Watts
    Minimum during sampling period:                 70 Watts
    Maximum during sampling period:                104 Watts
    Average power reading over sample period:       77 Watts
    IPMI timestamp:                           Sun Dec 27 14:42:00 2026
    Sampling period:                          00000001 Seconds
    Power reading state is:                   activated
    Power Management / Monitoring:            Active
`
	inst, avg, ts, ok := ParseIPMIDCMIPower(dcmiSample)
	if !ok || inst != 79 || avg != 77 || ts == "" {
		t.Fatalf("unexpected ParseIPMIDCMIPower result: inst=%v avg=%v ts=%q ok=%v", inst, avg, ts, ok)
	}

	inactiveSample := `
    Instantaneous power reading:                     0 Watts
    Power Management / Monitoring:            Inactive
`
	if _, _, _, ok := ParseIPMIDCMIPower(inactiveSample); ok {
		t.Fatal("expected inactive DCMI reading to return ok=false")
	}

	var snap SensorsSnapshot
	snap.Power = []SensorReading{
		{ID: "rapl:pkg", Name: "RAPL package-0", Source: "rapl", Chip: "intel_rapl", SourceDetail: "Intel RAPL", Unit: "W", Value: 25, HasNumeric: true},
		{ID: "ipmi:Pwr_Consumption", Name: "IPMI Pwr Consumption", Source: "ipmi", Chip: "ipmi_sdr", SourceDetail: "IPMI SDR", Unit: "W", Value: 70, HasNumeric: true},
		{ID: "ipmi:dcmi_power", Name: "System Power (IPMI DCMI)", Source: "ipmi", Chip: "ipmi_dcmi", SourceDetail: "IPMI DCMI", Unit: "W", Value: 79, HasNumeric: true},
	}
	computeSensorSummary(&snap)
	if snap.Summary.TotalPowerW == nil || *snap.Summary.TotalPowerW != 79 || snap.Summary.PowerSource != "IPMI DCMI" {
		t.Fatalf("expected IPMI DCMI 79W priority, got %+v", snap.Summary)
	}

	var emptySnap SensorsSnapshot
	computeSensorSummary(&emptySnap)
	if emptySnap.Summary.TotalPowerW != nil {
		t.Fatalf("expected nil TotalPowerW when no readings exist, got %v", *emptySnap.Summary.TotalPowerW)
	}
}
