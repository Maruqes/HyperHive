package btrfs

import (
	"encoding/json"
	"testing"
)

func TestParseBoolJSON(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want bool
	}{
		{"json true", `true`, true},
		{"json false", `false`, false},
		{"number 1", `1`, true},
		{"number 0", `0`, false},
		{"string true", `"true"`, true},
		{"string false", `"false"`, false},
		{"string 1", `"1"`, true},
		{"string 0", `"0"`, false},
		{"string yes", `" yes "`, true},
		{"empty", ``, false},
		{"null", `null`, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseBoolJSON(json.RawMessage(tc.raw)); got != tc.want {
				t.Fatalf("parseBoolJSON(%s) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestMountHelpers(t *testing.T) {
	if got := firstMountTarget("/mnt/pool\n/mnt/512SvMan/shared/x\n"); got != "/mnt/pool" {
		t.Fatalf("firstMountTarget = %q", got)
	}
	if got := unescapeMountField(`/mnt/my\040pool`); got != "/mnt/my pool" {
		t.Fatalf("unescapeMountField = %q", got)
	}
	if _, err := GetMountPointFromUUID(" "); err == nil {
		t.Fatal("empty uuid accepted")
	}
	var info FilesystemDF
	if err := json.Unmarshal([]byte(`{"filesystem-df":[{"bg-type":"Data","bg-profile":"single","total":100},{"bg-type":"Metadata","bg-profile":"DUP","total":10}]}`), &info); err != nil {
		t.Fatal(err)
	}
	if got := extractMetadataProfile(&info); got != "dup" {
		t.Fatalf("metadata profile = %q", got)
	}
}
