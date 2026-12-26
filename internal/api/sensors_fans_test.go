// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/puqcloud/puq-nas/internal/runtime"
	"github.com/puqcloud/puq-nas/internal/system"
	"github.com/puqcloud/puq-nas/internal/system/fancontrol"
)

func TestSensorsFansAndHardwarePowerHTTP(t *testing.T) {
	srv := NewRuntimeServer(":0", nil, runtime.NewManager(t.TempDir(), "slot-a"))
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/system/sensors", nil)
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated /api/v1/system/sensors, got %d", rr.Code)
	}

	rr2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/system/hardware-power", nil)
	srv.Handler().ServeHTTP(rr2, req2)
	if rr2.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated /api/v1/system/hardware-power, got %d", rr2.Code)
	}

	srvSys := NewSystemServiceServer(runtime.NewManager(t.TempDir(), "slot-a"))
	doAuth := func(method, path string, body any) *httptest.ResponseRecorder {
		var rdr *bytes.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			rdr = bytes.NewReader(raw)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Header.Set("X-PUQ-Auth-Source", "so_peercred")
		req.Header.Set("X-PUQ-User", "admin")
		req.Header.Set("X-PUQ-Role", "admin")
		req.Header.Set("X-PUQ-Is-Admin", "true")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		srvSys.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 1. GET /api/v1/system/sensors
	if res := doAuth(http.MethodGet, "/api/v1/system/sensors?history=1", nil); res.Code != http.StatusOK {
		t.Fatalf("expected 200 for /api/v1/system/sensors, got %d: %s", res.Code, res.Body.String())
	}

	// 2. POST /api/v1/system/fans/preset
	presetRes := doAuth(http.MethodPost, "/api/v1/system/fans/preset", map[string]string{"preset": "whisper_quiet"})
	if presetRes.Code != http.StatusOK {
		t.Fatalf("expected 200 for /api/v1/system/fans/preset, got %d: %s", presetRes.Code, presetRes.Body.String())
	}
	var presetOut struct {
		Config fancontrol.FanControlConfig `json:"config"`
	}
	if err := json.Unmarshal(presetRes.Body.Bytes(), &presetOut); err != nil {
		t.Fatalf("expected valid preset JSON, got %s: %v", presetRes.Body.String(), err)
	}

	// 3. GET /api/v1/system/fans/export
	if expRes := doAuth(http.MethodGet, "/api/v1/system/fans/export", nil); expRes.Code != http.StatusOK {
		t.Fatalf("expected 200 for /api/v1/system/fans/export, got %d", expRes.Code)
	}

	// 4. GET /api/v1/system/hardware-power
	if hpRes := doAuth(http.MethodGet, "/api/v1/system/hardware-power", nil); hpRes.Code != http.StatusOK {
		t.Fatalf("expected 200 for /api/v1/system/hardware-power, got %d: %s", hpRes.Code, hpRes.Body.String())
	}

	// 5. Dry-run simulator unit check.
	simReq := fancontrol.SimulateRequest{
		Config: &fancontrol.FanControlConfig{
			Enabled: true,
			Zones: []fancontrol.CoolingZone{
				{
					ID:     "z1",
					Name:   "Zone 1",
					Mode:   "curve",
					MinPWM: 15,
					MaxPWM: 90,
					Rules: []fancontrol.ZoneHeatRule{
						{
							ID:         "r1",
							Label:      "CPU",
							SourceType: "sensor",
							SensorID:   "hwmon:coretemp:temp1",
							Points:     []fancontrol.CurvePoint{{Value: 40, PWM: 20}, {Value: 80, PWM: 80}},
						},
					},
				},
			},
		},
		VirtualValues: map[string]float64{"hwmon:coretemp:temp1": 60},
	}
	resp := fancontrol.Simulate(*simReq.Config, system.SensorsSnapshot{}, simReq)
	if len(resp.Zones) != 1 || resp.Zones[0].TargetPWM != 50 {
		t.Fatalf("expected simulated target 50%%, got %+v", resp)
	}
}
