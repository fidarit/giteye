package config

import (
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestMCPEnabledToolsConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name string
		yaml string
		want []string
	}{
		{name: "omitted", yaml: "url: https://mcp.example.test\n", want: nil},
		{name: "empty", yaml: "enabled_tools: []\n", want: []string{}},
		{name: "names", yaml: "enabled_tools: [get_file_contents, issue_read]\n", want: []string{"get_file_contents", "issue_read"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var config MCP
			if err := yaml.Unmarshal([]byte(tc.yaml), &config); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(config.EnabledTools, tc.want) {
				t.Fatalf("EnabledTools = %#v, want %#v", config.EnabledTools, tc.want)
			}
		})
	}
}

func TestMCPEnabledToolsEnvironmentOverride(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  []string
	}{
		{value: "", want: []string{}},
		{value: " get_file_contents, issue_read ", want: []string{"get_file_contents", "issue_read"}},
	} {
		t.Run(tc.value, func(t *testing.T) {
			t.Setenv("MCP_ENABLED_TOOLS", tc.value)
			config := Config{MCP: MCP{EnabledTools: []string{"other"}}}
			if err := applyEnv(&config); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(config.MCP.EnabledTools, tc.want) {
				t.Fatalf("EnabledTools = %#v, want %#v", config.MCP.EnabledTools, tc.want)
			}
		})
	}
}
