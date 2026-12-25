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

// Select a hunk only when the original snippet occurs unchanged in exactly one
// current hunk; otherwise preserve the complete file diff.
func diffForFinding(fileDiff, originalHunk string) string {
	var snippet strings.Builder
	hasContent := false
	for _, line := range strings.SplitAfter(originalHunk, "\n") {
		if line == "" || strings.HasPrefix(line, "@@ ") || strings.HasPrefix(line, "\\") {
			continue
		}
		if line[0] != ' ' && line[0] != '+' && line[0] != '-' {
			return fileDiff
		}
		if strings.TrimSpace(line[1:]) != "" {
			hasContent = true
		}
		snippet.WriteString(line)
	}
	if !hasContent || snippet.Len() == 0 {
		return fileDiff
	}
	if !strings.HasSuffix(snippet.String(), "\n") {
		snippet.WriteByte('\n')
	}

	lines := strings.SplitAfter(fileDiff, "\n")
	first := 0
	for first < len(lines) && !strings.HasPrefix(lines[first], "@@ ") {
		first++
	}
	prefix := strings.Join(lines[:first], "")
	var matched string
	for i := first; i < len(lines); {
		start := i
		i++
		for i < len(lines) && !strings.HasPrefix(lines[i], "@@ ") {
			i++
		}
		hunk := strings.Join(lines[start:i], "")
		if strings.Contains(hunk, "\n"+snippet.String()) {
			if matched != "" {
				return fileDiff
			}
			matched = hunk
		}
	}
	if matched == "" {
		return fileDiff
	}
	return prefix + matched
}
