package settingsops

import (
	"fmt"
	"net"
	"strings"
	"unicode"
)

// NormalizePanelExtraHostnames validates and canonicalizes the optional panel
// hostnames used by a proxy or tunnel.
func NormalizePanelExtraHostnames(raw, mainHostname string) (string, error) {
	seen := make(map[string]struct{})
	names := make([]string, 0)
	for _, item := range strings.Split(raw, ",") {
		name := strings.ToLower(strings.TrimSpace(item))
		name = strings.TrimSuffix(name, ".")
		if name == "" {
			continue
		}
		bad := strings.Contains(name, "://") || strings.ContainsAny(name, ":/*")
		for _, r := range name {
			if unicode.IsSpace(r) {
				bad = true
				break
			}
		}
		if bad || net.ParseIP(name) != nil || !strings.Contains(name, ".") || !isValidHostname(name) {
			return "", fmt.Errorf("invalid hostname %q", item)
		}
		if strings.EqualFold(name, mainHostname) {
			return "", fmt.Errorf("hostname %q matches the main hostname", item)
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		names = append(names, name)
		if len(names) > 5 {
			return "", fmt.Errorf("more than 5 hostnames (including %q)", item)
		}
	}
	result := strings.Join(names, ",")
	if len(result) > 1024 {
		return "", fmt.Errorf("hostnames exceed 1024 characters near %q", names[len(names)-1])
	}
	return result, nil
}

// ParsePanelExtraHostnames returns the canonical names stored in settings.
func ParsePanelExtraHostnames(stored string) []string {
	var names []string
	for _, name := range strings.Split(stored, ",") {
		if name = strings.ToLower(strings.TrimSpace(name)); name != "" {
			names = append(names, name)
		}
	}
	return names
}
