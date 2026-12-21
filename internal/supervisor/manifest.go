// SPDX-License-Identifier: GPL-3.0-or-later

package supervisor

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Restart policy constants for supervised service manifests.
const (
	RestartAlways    = "always"
	RestartOnFailure = "on-failure"
	RestartNever     = "never"
)

// Manifest declares how a supervised PUQ-NAS service binary is configured and monitored.
type Manifest struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	Description   string            `json:"description,omitempty"`
	Binary        string            `json:"binary"`
	Args          []string          `json:"args,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
	Stage         int               `json:"stage"`
	Critical      bool              `json:"critical"`
	DependsOn     []string          `json:"depends_on,omitempty"`
	SocketPath       string            `json:"socket_path,omitempty"`
	HealthURL        string            `json:"health_url,omitempty"`
	RestartPolicy    string            `json:"restart_policy"`
	Enabled          *bool             `json:"enabled,omitempty"`
	MemlockUnlimited bool              `json:"memlock_unlimited,omitempty"`
}

// IsEnabled reports whether the manifest is enabled (defaults to true when omitted).
func (m Manifest) IsEnabled() bool {
	if m.Enabled == nil {
		return true
	}
	return *m.Enabled
}

// LoadManifests reads and validates all *.json service manifests in dir in topological order.
func LoadManifests(dir string) ([]Manifest, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		names = append(names, ent.Name())
	}
	sort.Strings(names)

	manifests := make([]Manifest, 0, len(names))
	for _, name := range names {
		path := filepath.Join(dir, name)
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read manifest %s: %w", path, err)
		}
		var m Manifest
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("parse manifest %s: %w", path, err)
		}
		manifests = append(manifests, m)
	}
	return ValidateAndSort(manifests)
}

// ValidateAndSort normalizes defaults, checks dependencies/cycles, and returns manifests in dependency order.
func ValidateAndSort(manifests []Manifest) ([]Manifest, error) {
	if len(manifests) == 0 {
		return nil, nil
	}
	byID := make(map[string]Manifest, len(manifests))
	inputOrder := make([]string, 0, len(manifests))

	for i := range manifests {
		m := manifests[i]
		m.ID = strings.TrimSpace(m.ID)
		m.Name = strings.TrimSpace(m.Name)
		m.Binary = strings.TrimSpace(m.Binary)
		m.RestartPolicy = strings.TrimSpace(m.RestartPolicy)
		if m.ID == "" {
			return nil, fmt.Errorf("manifest at index %d has empty id", i)
		}
		if m.Binary == "" {
			return nil, fmt.Errorf("manifest %q has empty binary", m.ID)
		}
		if m.Name == "" {
			m.Name = m.ID
		}
		if m.Stage <= 0 {
			m.Stage = 1
		}
		if m.RestartPolicy == "" {
			m.RestartPolicy = RestartAlways
		}
		switch m.RestartPolicy {
		case RestartAlways, RestartOnFailure, RestartNever:
		default:
			return nil, fmt.Errorf("manifest %q has invalid restart_policy %q", m.ID, m.RestartPolicy)
		}
		if m.Enabled == nil {
			enabled := true
			m.Enabled = &enabled
		}
		if _, dup := byID[m.ID]; dup {
			return nil, fmt.Errorf("duplicate service manifest id %q", m.ID)
		}
		byID[m.ID] = m
		inputOrder = append(inputOrder, m.ID)
	}

	for _, id := range inputOrder {
		m := byID[id]
		for _, dep := range m.DependsOn {
			if dep == id {
				return nil, fmt.Errorf("service %q cannot depend on itself", id)
			}
			if _, ok := byID[dep]; !ok {
				return nil, fmt.Errorf("service %q depends on unknown service %q", id, dep)
			}
		}
	}

	state := make(map[string]int, len(byID)) // 0=unvisited, 1=visiting, 2=visited
	ordered := make([]Manifest, 0, len(manifests))

	var visit func(id string) error
	visit = func(id string) error {
		switch state[id] {
		case 1:
			return fmt.Errorf("dependency cycle involving service %q", id)
		case 2:
			return nil
		}
		state[id] = 1
		m := byID[id]
		for _, dep := range m.DependsOn {
			if err := visit(dep); err != nil {
				return err
			}
		}
		state[id] = 2
		ordered = append(ordered, m)
		return nil
	}

	for _, id := range inputOrder {
		if err := visit(id); err != nil {
			return nil, err
		}
	}
	return ordered, nil
}
