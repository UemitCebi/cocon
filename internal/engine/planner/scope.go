package planner

import (
	"fmt"
	"strconv"
	"strings"
)

// Scopes identify loop iterations (ENGINE.md §2.3): "" is the top level,
// "L#3" the 3rd iteration of loop L, "L#3/M#1" the 1st iteration of loop M
// inside it. A scope has one segment per enclosing loop.

// IterScope returns the scope of iteration k of loop loopID started in parent.
func IterScope(parent, loopID string, k int) string {
	seg := loopID + "#" + strconv.Itoa(k)
	if parent == "" {
		return seg
	}
	return parent + "/" + seg
}

// segments splits a scope into its segments.
func segments(scope string) []string {
	if scope == "" {
		return nil
	}
	return strings.Split(scope, "/")
}

// prefix returns the first depth segments of scope.
func prefix(scope string, depth int) string {
	segs := segments(scope)
	if depth >= len(segs) {
		return scope
	}
	return strings.Join(segs[:depth], "/")
}

// parseSegment splits "L#3" into ("L", 3).
func parseSegment(seg string) (string, int, error) {
	i := strings.LastIndexByte(seg, '#')
	if i <= 0 {
		return "", 0, fmt.Errorf("planner: invalid scope segment %q", seg)
	}
	k, err := strconv.Atoi(seg[i+1:])
	if err != nil || k < 1 {
		return "", 0, fmt.Errorf("planner: invalid iteration in scope segment %q", seg)
	}
	return seg[:i], k, nil
}

// compareScopes orders scopes by depth, then segment by segment with numeric
// iteration order ("L#2" before "L#10").
func compareScopes(a, b string) int {
	sa, sb := segments(a), segments(b)
	if len(sa) != len(sb) {
		return len(sa) - len(sb)
	}
	for i := range sa {
		la, ka, _ := parseSegment(sa[i])
		lb, kb, _ := parseSegment(sb[i])
		if c := strings.Compare(la, lb); c != 0 {
			return c
		}
		if ka != kb {
			return ka - kb
		}
	}
	return 0
}
