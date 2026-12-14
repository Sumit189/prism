package main

// Small string helpers shared across the package: prompt templating and clipping.

import (
	"regexp"
	"strings"
)

var htmlComment = regexp.MustCompile(`(?s)<!--.*?-->`)

func stripComments(s string) string { return htmlComment.ReplaceAllString(s, "") }

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n] + "\n…[truncated]"
	}
	return s
}

func orNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(none)"
	}
	return s
}

// nonNil keeps an empty list [] rather than null in JSON.
func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

var fillVar = regexp.MustCompile(`\{\{(\w+)\}\}`)

// fill puts vars into a prompt's {{name}} placeholders; an unknown name becomes "".
func fill(tpl string, vars map[string]string) string {
	return fillVar.ReplaceAllStringFunc(tpl, func(m string) string { return vars[m[2:len(m)-2]] })
}
