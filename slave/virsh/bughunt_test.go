package virsh

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	libvirt "libvirt.org/go/libvirt"
)

func TestDomainDefinitionXMLReadsSecrets(t *testing.T) {
	fake := &snapshotFake{}
	_, _ = getDomainDefinitionXML(fake)
	want := libvirt.DOMAIN_XML_SECURE | libvirt.DOMAIN_XML_INACTIVE
	if len(fake.flags) != 1 || fake.flags[0] != want {
		t.Fatalf("flags = %v, want %v", fake.flags, want)
	}
}

func TestRestoringNoVNCKeepsPassword(t *testing.T) {
	in := `<domain><devices><graphics type='vnc' port='-1' passwd='s3cret'/></devices></domain>`
	out, _, _, err := rewriteNoVNCManagedDevicesInDomainXML(in, true)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := vncPasswordFromDomainXML(out); err != nil || got != "s3cret" {
		t.Fatalf("password = %q, %v in %s", got, err, out)
	}
}

func TestNetworkChangeKeepsMAC(t *testing.T) {
	in := "<domain><devices>\n  <interface type='network'>\n    <mac address='52:54:00:aa:bb:cc'/>\n    <source network='default'/>\n  </interface>\n</devices></domain>"
	out, err := updateNetworkInXML(in, "512rede")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "<mac address='52:54:00:aa:bb:cc'/>") {
		t.Fatalf("mac lost: %s", out)
	}
}

func TestEnsureDomainXMLUUIDReplacesWithoutDuplicating(t *testing.T) {
	out, err := ensureDomainXMLUUID("<domain><name>a</name><uuid>old</uuid></domain>", "new")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(out, "<uuid>") != 1 || !strings.Contains(out, "<uuid>new</uuid>") {
		t.Fatalf("unexpected xml: %s", out)
	}
}

func TestRemoveVMFilesKeepsSharedFolder(t *testing.T) {
	for _, tc := range []struct {
		folder string
		keeps  bool
	}{{"shared", true}, {"vm1", false}} {
		dir := filepath.Join(t.TempDir(), tc.folder)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		disk, other := filepath.Join(dir, "vm1.qcow2"), filepath.Join(dir, "other.qcow2")
		for _, p := range []string{disk, other} {
			if err := os.WriteFile(p, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := removeVMFiles("vm1", disk); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(disk); !os.IsNotExist(err) {
			t.Fatalf("%s: disk not removed: %v", tc.folder, err)
		}
		if _, err := os.Stat(other); (err == nil) != tc.keeps {
			t.Fatalf("%s: other disk kept = %v, want %v", tc.folder, err == nil, tc.keeps)
		}
	}
}
