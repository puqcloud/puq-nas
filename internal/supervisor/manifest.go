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
	StartupPriority  int               `json:"startup_priority,omitempty"`
	Nice             int               `json:"nice,omitempty"`
	IOClass          string            `json:"io_class,omitempty"`
	IOPriority       int               `json:"io_priority,omitempty"`
	OOMScoreAdj      int               `json:"oom_score_adj,omitempty"`
	GOMEMLIMIT       string            `json:"gomemlimit,omitempty"`
	MemoryLimitPct   int               `json:"memory_limit_pct,omitempty"`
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
		if m.Nice < -20 || m.Nice > 19 {
			return nil, fmt.Errorf("manifest %q has invalid nice %d (want -20..19)", m.ID, m.Nice)
		}
		m.IOClass = strings.ToLower(strings.TrimSpace(m.IOClass))
		switch m.IOClass {
		case "", "realtime", "best-effort", "idle":
		default:
			return nil, fmt.Errorf("manifest %q has invalid io_class %q", m.ID, m.IOClass)
		}
		if m.IOPriority < 0 || m.IOPriority > 7 {
			return nil, fmt.Errorf("manifest %q has invalid io_priority %d (want 0..7)", m.ID, m.IOPriority)
		}
		if m.OOMScoreAdj < -1000 || m.OOMScoreAdj > 1000 {
			return nil, fmt.Errorf("manifest %q has invalid oom_score_adj %d (want -1000..1000)", m.ID, m.OOMScoreAdj)
		}
		if _, dup := byID[m.ID]; dup {
			return nil, fmt.Errorf("duplicate service manifest id %q", m.ID)
		}
		byID[m.ID] = m
		inputOrder = append(inputOrder, m.ID)
	}

	inDegree := make(map[string]int, len(byID))
	dependents := make(map[string][]string, len(byID))
	for _, id := range inputOrder {
		inDegree[id] = 0
	}
	for _, id := range inputOrder {
		m := byID[id]
		seenDep := make(map[string]bool, len(m.DependsOn))
		for _, dep := range m.DependsOn {
			if dep == id {
				return nil, fmt.Errorf("service %q cannot depend on itself", id)
			}
			if _, ok := byID[dep]; !ok {
				return nil, fmt.Errorf("service %q depends on unknown service %q", id, dep)
			}
			if !seenDep[dep] {
				seenDep[dep] = true
				inDegree[id]++
				dependents[dep] = append(dependents[dep], id)
			}
		}
	}

	var ready []string
	for _, id := range inputOrder {
		if inDegree[id] == 0 {
			ready = append(ready, id)
		}
	}
	sortReady := func() {
		sort.Slice(ready, func(i, j int) bool {
			mi, mj := byID[ready[i]], byID[ready[j]]
			if mi.Stage != mj.Stage {
				return mi.Stage < mj.Stage
			}
			if mi.StartupPriority != mj.StartupPriority {
				return mi.StartupPriority < mj.StartupPriority
			}
			return mi.ID < mj.ID
		})
	}

	ordered := make([]Manifest, 0, len(manifests))
	for len(ready) > 0 {
		sortReady()
		cur := ready[0]
		ready = ready[1:]
		ordered = append(ordered, byID[cur])
		for _, nextID := range dependents[cur] {
			inDegree[nextID]--
			if inDegree[nextID] == 0 {
				ready = append(ready, nextID)
			}
		}
	}
	if len(ordered) != len(manifests) {
		for _, id := range inputOrder {
			if inDegree[id] > 0 {
				return nil, fmt.Errorf("dependency cycle involving service %q", id)
			}
		}
		return nil, fmt.Errorf("dependency cycle detected")
	}
	return ordered, nil
}
