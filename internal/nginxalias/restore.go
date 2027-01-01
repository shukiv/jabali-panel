package nginxalias

import (
	"encoding/json"
	"fmt"
)

// FilterRestoredRules keeps the original fields of a system backup's rules,
// including those the restore process does not interpret.
func FilterRestoredRules(raw, home string) (string, int, error) {
	var rules []json.RawMessage
	if err := json.Unmarshal([]byte(raw), &rules); err != nil {
		return "", 0, fmt.Errorf("read nginx rules: %w", err)
	}
	kept := rules[:0]
	for _, data := range rules {
		var rule struct{ Type, Target string }
		if err := json.Unmarshal(data, &rule); err != nil {
			return "", 0, fmt.Errorf("read nginx rule: %w", err)
		}
		if !IsAliasRule(rule.Type) || TargetInside(rule.Target, home) {
			kept = append(kept, data)
		}
	}
	removed := len(rules) - len(kept)
	if removed == 0 {
		return raw, 0, nil
	}
	out, err := json.Marshal(kept)
	if err != nil {
		return "", 0, fmt.Errorf("encode nginx rules: %w", err)
	}
	return string(out), removed, nil
}
