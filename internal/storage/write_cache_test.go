// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import "testing"

func TestParseWriteCacheOutputs(t *testing.T) {
	if sup, en := parseHdparmWriteCache("\n/dev/sda:\n write-caching =  1 (on)\n"); !sup || !en {
		t.Fatalf("expected hdparm supported+enabled, got sup=%v en=%v", sup, en)
	}
	if sup, en := parseHdparmWriteCache("\n/dev/sda:\n write-caching =  0 (off)\n"); !sup || en {
		t.Fatalf("expected hdparm supported+disabled, got sup=%v en=%v", sup, en)
	}
	if sup, _ := parseHdparmWriteCache(" write-caching = not supported\n"); sup {
		t.Fatalf("expected hdparm unsupported")
	}

	if sup, en := parseSdparmWCE("    /dev/sdb: HGST ...\n    WCE           1  [cha: y, def:  1, sav:  1]\n"); !sup || !en {
		t.Fatalf("expected sdparm supported+enabled, got sup=%v en=%v", sup, en)
	}
	if sup, en := parseSdparmWCE("    WCE           0  [cha: y, def:  1, sav:  0]\n"); !sup || en {
		t.Fatalf("expected sdparm supported+disabled, got sup=%v en=%v", sup, en)
	}

	if sup, en := parseNVMeVWC("get-feature:0x06 (Volatile Write Cache), Current value:0x000001\n"); !sup || !en {
		t.Fatalf("expected nvme supported+enabled, got sup=%v en=%v", sup, en)
	}
	if sup, en := parseNVMeVWC("get-feature:0x06 (Volatile Write Cache), Current value:0x000000\n"); !sup || en {
		t.Fatalf("expected nvme supported+disabled, got sup=%v en=%v", sup, en)
	}
}
