// SPDX-License-Identifier: GPL-3.0-or-later

package svc

// HealthPayload defines the standard /healthz response contract for supervised services.
type HealthPayload struct {
	Status    string `json:"status"`
	Service   string `json:"service"`
	Version   string `json:"version,omitempty"`
	Commit    string `json:"commit,omitempty"`
	UptimeSec int64  `json:"uptime_sec"`
	Detail    string `json:"detail,omitempty"`
}
