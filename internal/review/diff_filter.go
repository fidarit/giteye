package review

import (
	"strconv"
	"strings"
)

func diffForPath(diff, path string) string {
	if path == "" {
		return ""
	}

	var filtered strings.Builder
	var section strings.Builder
	sectionPath := ""
	flush := func() {
		if sectionPath == path {
			filtered.WriteString(section.String())
		}
		section.Reset()
		sectionPath = ""
	}
	for _, line := range strings.SplitAfter(diff, "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			flush()
		}
		section.WriteString(line)
		switch {
		case strings.HasPrefix(line, "--- "):
			if sectionPath == "" {
				sectionPath = diffHeaderPath(strings.TrimSpace(strings.TrimPrefix(line, "--- ")), "a/")
			}
		case strings.HasPrefix(line, "+++ "):
			if newPath := diffHeaderPath(strings.TrimSpace(strings.TrimPrefix(line, "+++ ")), "b/"); newPath != "" {
				sectionPath = newPath
			}
		}
	}
	flush()
	return filtered.String()
}

func diffHeaderPath(header, prefix string) string {
	if header == "/dev/null" {
		return ""
	}
	if strings.HasPrefix(header, `"`) {
		if unquoted, err := strconv.Unquote(header); err == nil {
			header = unquoted
		}
	}
	return strings.TrimPrefix(header, prefix)
}
