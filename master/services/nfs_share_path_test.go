package services

import "testing"

func TestOnShare(t *testing.T) {
	const target = "/mnt/512SvMan/shared/m_iso"
	for path, want := range map[string]bool{
		target + "/a.iso":      true,
		target + "/vm/d.qcow2": true,
		target + "2/a.iso":     false,
		target:                 false,
		"":                     false,
	} {
		if got := onShare(path, target); got != want {
			t.Errorf("onShare(%q) = %v, want %v", path, got, want)
		}
	}
}
