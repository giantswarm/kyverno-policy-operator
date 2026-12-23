package utils

import (
	"slices"
	"strings"
)

// ParseNamespaces splits a comma-separated list of namespaces. Spaces around entries and empty
// entries are dropped, and duplicates are kept once, in their first position.
func ParseNamespaces(list string) []string {
	var namespaces []string
	for _, ns := range strings.Split(list, ",") {
		ns = strings.TrimSpace(ns)
		if ns != "" && !slices.Contains(namespaces, ns) {
			namespaces = append(namespaces, ns)
		}
	}
	return namespaces
}
