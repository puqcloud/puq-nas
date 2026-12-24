// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"fmt"
	"strings"
)

// NormalizeComposeServiceName returns the canonical Compose service name <project>_<service>.
// It is idempotent: names that already start with <project>_ are returned unchanged.
func NormalizeComposeServiceName(project, service string) string {
	p := sanitizeCMName(project)
	s := sanitizeCMName(service)
	if s == "" {
		return ""
	}
	if p == "" {
		return s
	}
	prefix := p + "_"
	if strings.HasPrefix(s, prefix) {
		return s
	}
	return prefix + s
}

// NormalizeVisualModelServiceNames normalizes all service names and service references
// (depends_on, network_mode: service:..., container_name) in a visual Compose model.
func NormalizeVisualModelServiceNames(projectName string, model CMVisualModel) (CMVisualModel, map[string]string, error) {
	pname := sanitizeCMName(projectName)
	if pname == "" {
		pname = sanitizeCMName(model.Name)
	}
	if pname == "" {
		return model, nil, nil
	}
	mapping := make(map[string]string, len(model.Services))
	seen := make(map[string]string, len(model.Services))
	for _, svc := range model.Services {
		oldName := strings.TrimSpace(svc.Name)
		newName := NormalizeComposeServiceName(pname, oldName)
		if newName == "" {
			return model, nil, fmt.Errorf("service name %q is empty or invalid", oldName)
		}
		if prev, exists := seen[newName]; exists && prev != oldName {
			return model, nil, fmt.Errorf("service name conflict: %q and %q both normalize to %q", prev, oldName, newName)
		}
		seen[newName] = oldName
		mapping[oldName] = newName
	}

	out := model
	out.Services = make([]CMVisualService, len(model.Services))
	for i, svc := range model.Services {
		oldName := strings.TrimSpace(svc.Name)
		newName := mapping[oldName]
		svc.Name = newName
		if strings.TrimSpace(svc.ContainerName) != "" {
			// Normalize a manually configured container_name to the canonical service name.
			svc.ContainerName = newName
		}
		if strings.HasPrefix(strings.TrimSpace(svc.NetworkMode), "service:") {
			ref := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(svc.NetworkMode), "service:"))
			if nn, ok := mapping[ref]; ok && nn != "" {
				svc.NetworkMode = "service:" + nn
			}
		}
		if len(svc.DependsOn) > 0 {
			deps := make([]CMVisualDependsOn, len(svc.DependsOn))
			copy(deps, svc.DependsOn)
			for j := range deps {
				if nn, ok := mapping[strings.TrimSpace(deps[j].Service)]; ok && nn != "" {
					deps[j].Service = nn
				}
			}
			svc.DependsOn = deps
		}
		out.Services[i] = svc
	}
	return out, mapping, nil
}

// NormalizeComposeYAMLServiceNames rewrites service keys and service references in a raw
// compose.yaml to the canonical <project>_<service> form while preserving formatting,
// comments, x-* extension fields and unknown keys.
func NormalizeComposeYAMLServiceNames(projectName, raw string) (string, map[string]string, error) {
	pname := sanitizeCMName(projectName)
	if pname == "" || strings.TrimSpace(raw) == "" {
		return raw, nil, nil
	}
	normalizedRaw := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(normalizedRaw, "\n")
	start := -1
	for i, ln := range lines {
		if yamlIndent(ln) == 0 && isYAMLServicesHeader(ln) {
			start = i
			break
		}
	}
	if start < 0 {
		return raw, nil, nil
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		ln := lines[i]
		trimmed := strings.TrimSpace(stripYAMLComment(ln))
		if trimmed == "" {
			continue
		}
		if yamlIndent(ln) == 0 {
			end = i
			break
		}
	}
	svcIndent := -1
	for i := start + 1; i < end; i++ {
		ln := lines[i]
		if strings.TrimSpace(stripYAMLComment(ln)) == "" {
			continue
		}
		if ind := yamlIndent(ln); ind > 0 {
			svcIndent = ind
			break
		}
	}
	if svcIndent <= 0 {
		return raw, nil, nil
	}

	mapping := make(map[string]string)
	seen := make(map[string]string)
	lineOld := make(map[int]string)
	lineNew := make(map[int]string)
	for i := start + 1; i < end; i++ {
		ln := lines[i]
		if strings.TrimSpace(stripYAMLComment(ln)) == "" || yamlIndent(ln) != svcIndent {
			continue
		}
		keyRaw, _, ok := splitYAMLKeyValue(strings.TrimSpace(ln))
		if !ok {
			continue
		}
		oldName := strings.TrimSpace(unquoteYAML(keyRaw))
		if oldName == "" {
			continue
		}
		newName := NormalizeComposeServiceName(pname, oldName)
		if newName == "" {
			return raw, nil, fmt.Errorf("service name %q is empty or invalid", oldName)
		}
		if prev, exists := seen[newName]; exists && prev != oldName {
			return raw, nil, fmt.Errorf("service name conflict: %q and %q both normalize to %q", prev, oldName, newName)
		}
		seen[newName] = oldName
		mapping[oldName] = newName
		lineOld[i] = oldName
		lineNew[i] = newName
	}
	if len(mapping) == 0 {
		return raw, nil, nil
	}

	currentOld := ""
	currentNew := ""
	propIndent := -1
	currentProp := ""
	for i := start + 1; i < end; i++ {
		ln := lines[i]
		trimmed := strings.TrimSpace(stripYAMLComment(ln))
		if trimmed == "" {
			continue
		}
		indent := yamlIndent(ln)
		if indent == svcIndent {
			if newName, ok := lineNew[i]; ok {
				currentOld = lineOld[i]
				currentNew = newName
				propIndent = -1
				currentProp = ""
				if newName != currentOld {
					colonPos := findYAMLColon(ln)
					if colonPos >= 0 {
						lines[i] = ln[:indent] + newName + ln[colonPos:]
					}
				}
			}
			continue
		}
		if indent <= svcIndent || currentNew == "" {
			continue
		}
		if propIndent < 0 {
			propIndent = indent
		}
		if indent == propIndent {
			keyRaw, rest, ok := splitYAMLKeyValue(strings.TrimSpace(ln))
			if !ok || strings.HasPrefix(strings.TrimSpace(ln), "-") {
				continue
			}
			propKey := strings.TrimSpace(unquoteYAML(keyRaw))
			currentProp = propKey
			switch propKey {
			case "container_name":
				val, comment := splitYAMLValueComment(rest)
				v := strings.TrimSpace(unquoteYAML(strings.TrimSpace(val)))
				if v != "" && !strings.Contains(v, "$") && v != currentNew {
					lines[i] = rewriteYAMLValueOnLine(ln, currentNew, comment)
				}
			case "network_mode":
				val, comment := splitYAMLValueComment(rest)
				v := strings.TrimSpace(unquoteYAML(strings.TrimSpace(val)))
				if strings.HasPrefix(v, "service:") {
					ref := strings.TrimSpace(strings.TrimPrefix(v, "service:"))
					if nn, ok := mapping[ref]; ok && nn != "" && nn != ref {
						lines[i] = rewriteYAMLValueOnLine(ln, "service:"+nn, comment)
					}
				}
			}
			continue
		}
		if propIndent > 0 && indent > propIndent {
			trimmedNoComment := strings.TrimSpace(stripYAMLComment(ln))
			if strings.HasPrefix(trimmedNoComment, "- ") {
				valRaw := strings.TrimSpace(strings.TrimPrefix(trimmedNoComment, "- "))
				val, comment := splitYAMLValueComment(valRaw)
				token := strings.TrimSpace(unquoteYAML(strings.TrimSpace(val)))
				if newToken, changed := rewriteComposeRefToken(currentProp, token, mapping); changed {
					lines[i] = ln[:indent] + "- " + yamlQuoteIfNeeded(newToken) + comment
				}
				continue
			}
			keyRaw, rest, ok := splitYAMLKeyValue(trimmedNoComment)
			if !ok {
				continue
			}
			key := strings.TrimSpace(unquoteYAML(keyRaw))
			switch currentProp {
			case "depends_on":
				if nn, ok := mapping[key]; ok && nn != "" && nn != key {
					colonPos := findYAMLColon(ln)
					if colonPos >= 0 {
						lines[i] = ln[:indent] + nn + ln[colonPos:]
					}
				}
			case "extends":
				if key == "service" {
					val, comment := splitYAMLValueComment(rest)
					v := strings.TrimSpace(unquoteYAML(strings.TrimSpace(val)))
					if nn, ok := mapping[v]; ok && nn != "" && nn != v {
						lines[i] = rewriteYAMLValueOnLine(ln, nn, comment)
					}
				}
			}
		}
	}

	out := strings.Join(lines, "\n")
	if strings.Contains(raw, "\r\n") {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	return out, mapping, nil
}

func rewriteComposeRefToken(prop, token string, mapping map[string]string) (string, bool) {
	token = strings.TrimSpace(token)
	if token == "" {
		return token, false
	}
	switch prop {
	case "links":
		svc, rest, hasRest := strings.Cut(token, ":")
		if nn, ok := mapping[svc]; ok && nn != "" && nn != svc {
			if hasRest {
				return nn + ":" + rest, true
			}
			return nn, true
		}
	case "volumes_from":
		if strings.HasPrefix(token, "container:") {
			return token, false
		}
		svc, rest, hasRest := strings.Cut(token, ":")
		if nn, ok := mapping[svc]; ok && nn != "" && nn != svc {
			if hasRest {
				return nn + ":" + rest, true
			}
			return nn, true
		}
	case "extends", "depends_on":
		if nn, ok := mapping[token]; ok && nn != "" && nn != token {
			return nn, true
		}
	}
	return token, false
}

func yamlIndent(line string) int {
	n := 0
	for n < len(line) && line[n] == ' ' {
		n++
	}
	return n
}

func stripYAMLComment(s string) string {
	inSingle, inDouble := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\'' && !inDouble {
			inSingle = !inSingle
			continue
		}
		if c == '"' && !inSingle {
			if i == 0 || s[i-1] != '\\' {
				inDouble = !inDouble
			}
			continue
		}
		if c == '#' && !inSingle && !inDouble && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t') {
			return strings.TrimRight(s[:i], " \t")
		}
	}
	return strings.TrimRight(s, " \t")
}

func isYAMLServicesHeader(line string) bool {
	trimmed := strings.TrimSpace(stripYAMLComment(line))
	return trimmed == "services:" || trimmed == "services: {}"
}

func findYAMLColon(line string) int {
	inSingle, inDouble := false, false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if c == '\'' && !inDouble {
			inSingle = !inSingle
			continue
		}
		if c == '"' && !inSingle {
			if i == 0 || line[i-1] != '\\' {
				inDouble = !inDouble
			}
			continue
		}
		if c == ':' && !inSingle && !inDouble {
			return i
		}
	}
	return -1
}

func splitYAMLKeyValue(trimmed string) (keyRaw, rest string, ok bool) {
	if trimmed == "" || strings.HasPrefix(trimmed, "-") || strings.HasPrefix(trimmed, "#") {
		return "", "", false
	}
	colonPos := findYAMLColon(trimmed)
	if colonPos <= 0 {
		return "", "", false
	}
	keyRaw = strings.TrimSpace(trimmed[:colonPos])
	if keyRaw == "" {
		return "", "", false
	}
	rest = trimmed[colonPos+1:]
	return keyRaw, rest, true
}

func splitYAMLValueComment(s string) (value, comment string) {
	s = strings.TrimLeft(s, " \t")
	inSingle, inDouble := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\'' && !inDouble {
			inSingle = !inSingle
			continue
		}
		if c == '"' && !inSingle {
			if i == 0 || s[i-1] != '\\' {
				inDouble = !inDouble
			}
			continue
		}
		if c == '#' && !inSingle && !inDouble && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t') {
			return strings.TrimRight(s[:i], " \t"), " " + strings.TrimLeft(s[i:], " \t")
		}
	}
	return strings.TrimRight(s, " \t"), ""
}

func rewriteYAMLValueOnLine(line, newValue, comment string) string {
	colonPos := findYAMLColon(line)
	if colonPos < 0 {
		return line
	}
	return line[:colonPos+1] + " " + yamlQuoteIfNeeded(newValue) + comment
}
