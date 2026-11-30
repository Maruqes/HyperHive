package virsh

import (
	"strings"
	"testing"
)

const tpmTestDomain = `<domain type="kvm"><name>vm</name><os><type arch="x86_64" machine="pc-q35-8.2">hvm</type></os><devices><disk type="file"/><tpm model="tpm-tis"><backend type="emulator" version="2.0"/></tpm><video/></devices></domain>`

func TestTPMRewrite(t *testing.T) {
	out, err := rewriteTPMInDomainXML(tpmTestDomain, false, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if has, _ := extractTPMFromDomainXML(out); has || !strings.Contains(out, "<disk") || !strings.Contains(out, "<video") {
		t.Fatalf("remove failed: %s", out)
	}
	out, err = rewriteTPMInDomainXML(out, true, "tpm-crb", true)
	if err != nil {
		t.Fatal(err)
	}
	if has, model := extractTPMFromDomainXML(out); !has || model != "tpm-crb" || !strings.Contains(out, `persistent_state="yes"`) {
		t.Fatalf("add failed: %s", out)
	}
	out, _ = rewriteTPMInDomainXML(out, true, "tpm-crb", false)
	if strings.Count(out, "<tpm") != 1 || strings.Contains(out, "persistent_state") {
		t.Fatalf("re-add must replace, not duplicate: %s", out)
	}
}

func TestTPMModelForMachine(t *testing.T) {
	for m, want := range map[string]string{"pc-q35-8.2": "tpm-crb", "q35": "tpm-crb", "pc-i440fx-8.2": "tpm-tis", "pc": "tpm-tis", "": "tpm-crb"} {
		if got := tpmModelForMachine(m); got != want {
			t.Errorf("%q: got %s want %s", m, got, want)
		}
	}
}

func TestDomainCapsSupportTPMEmulator(t *testing.T) {
	ok := `<domainCapabilities><devices><tpm supported="yes"><enum name="model"><value>tpm-crb</value></enum><enum name="backendModel"><value>passthrough</value><value>emulator</value></enum></tpm></devices></domainCapabilities>`
	if !domainCapsSupportTPMEmulator(ok) {
		t.Fatal("expected support")
	}
	if domainCapsSupportTPMEmulator(strings.Replace(ok, "<value>emulator</value>", "", 1)) {
		t.Fatal("expected no support")
	}
}
