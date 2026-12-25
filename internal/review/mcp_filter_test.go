package review

import "testing"

func TestMCPToolSelection(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled map[string]struct{}
		tool    string
		want    bool
	}{
		{name: "omitted filter", tool: "anything", want: true},
		{name: "empty filter", enabled: map[string]struct{}{}, tool: "anything"},
		{name: "selected", enabled: map[string]struct{}{"issue_read": {}}, tool: "issue_read", want: true},
		{name: "not selected", enabled: map[string]struct{}{"issue_read": {}}, tool: "commit_read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := mcpToolSelected(tc.tool, tc.enabled); got != tc.want {
				t.Fatalf("mcpToolSelected(%q) = %v, want %v", tc.tool, got, tc.want)
			}
		})
	}
}
