package models

import (
	"path"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/nginxalias"
)

// IsAliasRule reports whether nginx serves the rule's target as a folder.
func IsAliasRule(t string) bool { return nginxalias.IsAliasRule(t) }

// PathUnder reports whether p is dir or inside it after cleaning both paths.
func PathUnder(p, dir string) bool { return nginxalias.PathUnder(p, dir) }

// AliasTargetInside reports whether the alias keeps every request inside home.
func AliasTargetInside(target, home string) bool { return nginxalias.TargetInside(target, home) }

// WithAliasesMoved moves aliases with their folder, preserving the trailing
// slash nginx uses when joining a request path. Only aliases in home stay.
func (n NginxRules) WithAliasesMoved(from, to, home string) (kept, removed NginxRules) {
	kept, idx := n.moveAliases(from, to, home)
	for _, i := range idx {
		removed = append(removed, n[i])
	}
	return kept, removed
}

// WithoutAliasesOutside returns the filtered rules and the original indexes
// of aliases outside home. An unknown home drops all aliases.
func (n NginxRules) WithoutAliasesOutside(home string) (kept NginxRules, removedIdx []int) {
	return n.moveAliases("", "", home)
}

func (n NginxRules) moveAliases(from, to, home string) (kept NginxRules, removedIdx []int) {
	if from != "" {
		from, to = path.Clean(from), path.Clean(to)
	}
	if home != "" {
		home = path.Clean(home)
	}
	kept = make(NginxRules, 0, len(n))
	for i, r := range n {
		if IsAliasRule(r.Type) {
			if from != "" && PathUnder(r.Target, from) {
				target := path.Join(to, strings.TrimPrefix(path.Clean(r.Target), from))
				if strings.HasSuffix(r.Target, "/") && target != "/" {
					target += "/"
				}
				r.Target = target
			}
			if !AliasTargetInside(r.Target, home) {
				removedIdx = append(removedIdx, i)
				continue
			}
		}
		kept = append(kept, r)
	}
	return kept, removedIdx
}
