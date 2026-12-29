package app

import "testing"

func TestTemplateMatchesPlatform(t *testing.T) {
	tests := []struct {
		name      string
		platforms []string
		targetOS  string
		want      bool
	}{
		{name: "no platform restriction", platforms: nil, targetOS: "", want: true},
		{name: "unknown OS excludes linux-only", platforms: []string{"linux"}, targetOS: "", want: false},
		{name: "unknown OS excludes windows-only", platforms: []string{"windows"}, targetOS: "", want: false},
		{name: "unknown OS keeps dual-OS template", platforms: []string{"linux", "windows"}, targetOS: "", want: true},
		{name: "windows matches windows template", platforms: []string{"windows"}, targetOS: "windows", want: true},
		{name: "windows excludes linux-only", platforms: []string{"linux"}, targetOS: "windows", want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := templateMatchesPlatform(tc.platforms, tc.targetOS); got != tc.want {
				t.Fatalf("templateMatchesPlatform(%v, %q) = %v, want %v", tc.platforms, tc.targetOS, got, tc.want)
			}
		})
	}
}
