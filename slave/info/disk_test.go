package info

import "testing"

func TestBaseDevicePath(t *testing.T) {
	for in, want := range map[string]string{
		"/dev/sda":       "/dev/sda",
		"/dev/sda12":     "/dev/sda",
		"/dev/nvme0n1":   "/dev/nvme0n1",
		"/dev/nvme0n1p2": "/dev/nvme0n1",
		"/dev/mmcblk0":   "/dev/mmcblk0",
		"/dev/mmcblk0p1": "/dev/mmcblk0",
		"tmpfs":          "tmpfs",
	} {
		if got := baseDevicePath(in); got != want {
			t.Errorf("baseDevicePath(%q) = %q, want %q", in, got, want)
		}
	}
}
