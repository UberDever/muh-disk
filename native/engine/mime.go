package engine

import (
	"fmt"
	"slices"
	"strings"

	"github.com/UberDever/muh-disk/native/catalog"
)

// Do holds the per-repository operation lock for the entire read/modify/write.
func (e *Engine) mime(action string, args []string) (string, error) {
	if action == "defaults" {
		if len(args) != 0 {
			return "", fmt.Errorf("mime set-defaults accepts no arguments")
		}
		if err := e.update(func(s *record) {
			s.Rules.Reclassify = true
			s.Rules.MIME = catalog.DefaultRules().MIME
		}); err != nil {
			return "", err
		}
		return "Restored default blob MIME rules. Run repo commit to apply them to files on this device.", nil
	}
	rules, err := catalog.MIMERules(e.view().Rules.MIME)
	if err != nil {
		return "", err
	}
	if action == "list" && len(args) == 0 {
		return strings.Join(rules, "\n"), nil
	}
	want := 1
	if action == "update" {
		want = 2
	}
	if action == "list" || len(args) != want {
		return "", fmt.Errorf("incorrect arguments to mime %s", action)
	}
	rule, err := catalog.MIMETypeRule(args[0])
	if err != nil {
		return "", err
	}
	idx := slices.Index(rules, rule)
	if action == "create" {
		if idx >= 0 {
			return "", fmt.Errorf("MIME rule %q already exists", rule)
		}
		rules = append(rules, rule)
	} else {
		if idx < 0 {
			return "", fmt.Errorf("unknown MIME rule %q", rule)
		}
		if action == "delete" {
			rules = slices.Delete(rules, idx, idx+1)
		} else {
			next, err := catalog.MIMETypeRule(args[1])
			if err != nil {
				return "", err
			}
			if dup := slices.Index(rules, next); dup >= 0 && dup != idx {
				return "", fmt.Errorf("MIME rule %q already exists", next)
			}
			rules[idx] = next
		}
	}
	if err := e.update(func(s *record) {
		s.Rules.Reclassify = true
		s.Rules.MIME = strings.Join(rules, ",")
	}); err != nil {
		return "", err
	}
	return "Updated blob MIME rules", nil
}
