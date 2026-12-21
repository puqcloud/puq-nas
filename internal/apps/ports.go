// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"fmt"
	"net"
	"strconv"
	"strings"
)

// AssignedPort records an allocated external port mapping for a PUQ App.
type AssignedPort struct {
	ID            string `json:"id"`
	Protocol      string `json:"protocol"` // "tcp" | "udp"
	ContainerPort int    `json:"container_port"`
	HostPort      int    `json:"host_port"`
	Description   string `json:"description,omitempty"`
}

var reservedHostPorts = map[int]bool{
	22:    true, // SSH
	53:    true, // DNS
	111:   true, // rpcbind
	123:   true, // NTP
	139:   true, // SMB
	161:   true, // SNMP
	445:   true, // SMB
	2049:  true, // NFS
	2222:  true, // SFTP
	3035:  true, // PUQ-NAS Web UI
	20051: true, // lockd
}

// AllocateAppPorts validates or allocates requested external ports for an app.
func AllocateAppPorts(specs []PortSpec, requested map[string]int, usedByOtherApps map[int]string) (map[string]AssignedPort, error) {
	return AllocateAppPortsWithOwned(specs, requested, usedByOtherApps, nil)
}

// AllocateAppPortsWithOwned validates or allocates external ports, allowing ports already bound by this app.
func AllocateAppPortsWithOwned(specs []PortSpec, requested map[string]int, usedByOtherApps map[int]string, ownedBySelf map[string]int) (map[string]AssignedPort, error) {
	out := make(map[string]AssignedPort, len(specs))
	usedLocally := make(map[string]bool)

	for _, sp := range specs {
		hostPort := sp.DefaultHostPort
		if reqPort, ok := requested[sp.ID]; ok && reqPort > 0 {
			if !sp.Configurable && reqPort != sp.DefaultHostPort {
				return nil, fmt.Errorf("port %q is not configurable", sp.ID)
			}
			hostPort = reqPort
		}
		if hostPort < 1 || hostPort > 65535 {
			return nil, fmt.Errorf("port %q value %d out of range", sp.ID, hostPort)
		}
		if reservedHostPorts[hostPort] {
			return nil, fmt.Errorf("port %d is reserved by PUQ-NAS system services", hostPort)
		}
		if owner, busy := usedByOtherApps[hostPort]; busy {
			return nil, fmt.Errorf("port %d is already assigned to app %q", hostPort, owner)
		}
		localKey := sp.Protocol + ":" + strconv.Itoa(hostPort)
		if usedLocally[localKey] {
			return nil, fmt.Errorf("duplicate port allocation %s", localKey)
		}
		if ownedBySelf[sp.ID] != hostPort && !isHostPortFree(sp.Protocol, hostPort) {
			return nil, fmt.Errorf("host %s port %d is already in use on the system", strings.ToUpper(sp.Protocol), hostPort)
		}
		usedLocally[localKey] = true
		out[sp.ID] = AssignedPort{
			ID:            sp.ID,
			Protocol:      sp.Protocol,
			ContainerPort: sp.ContainerPort,
			HostPort:      hostPort,
			Description:   sp.Description,
		}
	}
	return out, nil
}

func isHostPortFree(proto string, port int) bool {
	addr := fmt.Sprintf(":%d", port)
	if proto == "udp" {
		pc, err := net.ListenPacket("udp", addr)
		if err != nil {
			return false
		}
		_ = pc.Close()
		return true
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}
