package virsh

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"os/exec"
	"strings"

	libvirt "libvirt.org/go/libvirt"
)

// libvirt 9.0 is the first release whose emulator backend accepts persistent_state.
const libvirtTPMPersistentStateVersion = uint32(9_000_000)

// GetTPM reports whether the domain has a <tpm> device and its model.
func GetTPM(vmName string) (bool, string, error) {
	vmName = strings.TrimSpace(vmName)
	if vmName == "" {
		return false, "", fmt.Errorf("vm name is empty")
	}
	vmXML, err := GetVMXML(vmName)
	if err != nil {
		return false, "", err
	}
	enabled, model := extractTPMFromDomainXML(vmXML)
	return enabled, model, nil
}

// SetTPM adds or removes an emulated TPM 2.0. The VM must be shut off.
// Disabling never deletes the swtpm state directory.
func SetTPM(vmName string, enabled bool) (bool, string, error) {
	vmName = strings.TrimSpace(vmName)
	if vmName == "" {
		return false, "", fmt.Errorf("vm name is empty")
	}
	currentXML, err := getVMDefinitionXML(vmName)
	if err != nil {
		return false, "", err
	}
	if has, model := extractTPMFromDomainXML(currentXML); has == enabled {
		return has, model, nil
	}

	model := ""
	persistent := false
	if enabled {
		if persistent, err = checkTPMPrerequisites(currentXML); err != nil {
			return false, "", err
		}
		model = tpmModelForMachine(extractMachineTypeFromDomainXML(currentXML))
	}

	updatedXML, err := rewriteTPMInDomainXML(currentXML, enabled, model, persistent)
	if err != nil {
		return false, "", err
	}
	if err := UpdateVMXml(vmName, updatedXML); err != nil {
		return false, "", err
	}
	return enabled, model, nil
}

// checkTPMPrerequisites fails closed when swtpm or the emulator backend is missing.
// It returns whether persistent_state is supported.
func checkTPMPrerequisites(domainXML string) (bool, error) {
	if _, err := exec.LookPath("swtpm"); err != nil {
		return false, fmt.Errorf("swtpm is not installed on this host")
	}
	request, err := extractHyperVCapabilityRequestFromDomainXML(domainXML)
	if err != nil {
		return false, err
	}
	conn, err := libvirt.NewConnect("qemu:///system")
	if err != nil {
		return false, fmt.Errorf("connect to libvirt for TPM capabilities: %w", err)
	}
	defer conn.Close()

	capsXML, err := conn.GetDomainCapabilities(request.Emulator, request.Arch, request.Machine, request.VirtType, 0)
	if err != nil {
		return false, fmt.Errorf("get domain capabilities for TPM: %w", err)
	}
	if !domainCapsSupportTPMEmulator(capsXML) {
		return false, fmt.Errorf("libvirt on this host does not support the emulator TPM backend")
	}
	version, err := conn.GetLibVersion()
	if err != nil {
		return false, fmt.Errorf("get libvirt version for TPM: %w", err)
	}
	return version >= libvirtTPMPersistentStateVersion, nil
}

func domainCapsSupportTPMEmulator(capsXML string) bool {
	var parsed struct {
		Devices struct {
			TPM struct {
				Supported string `xml:"supported,attr"`
				Enums     []struct {
					Name   string   `xml:"name,attr"`
					Values []string `xml:"value"`
				} `xml:"enum"`
			} `xml:"tpm"`
		} `xml:"devices"`
	}
	if err := xml.Unmarshal([]byte(capsXML), &parsed); err != nil {
		return false
	}
	if !isEnabledXMLState(parsed.Devices.TPM.Supported) {
		return false
	}
	for _, enum := range parsed.Devices.TPM.Enums {
		if enum.Name != "backendModel" {
			continue
		}
		for _, v := range enum.Values {
			if strings.TrimSpace(v) == "emulator" {
				return true
			}
		}
	}
	return false
}

// tpmModelForMachine picks CRB for q35 and TIS for legacy i440fx ("pc-*"/"pc").
func tpmModelForMachine(machine string) string {
	m := strings.ToLower(strings.TrimSpace(machine))
	if m == "pc" || strings.HasPrefix(m, "pc-i440fx") || strings.HasPrefix(m, "pc-0") || strings.HasPrefix(m, "pc-1") {
		return "tpm-tis"
	}
	return "tpm-crb"
}

func extractTPMFromDomainXML(domainXML string) (bool, string) {
	var parsed struct {
		Devices struct {
			TPM []struct {
				Model string `xml:"model,attr"`
			} `xml:"tpm"`
		} `xml:"devices"`
	}
	if err := xml.Unmarshal([]byte(domainXML), &parsed); err != nil || len(parsed.Devices.TPM) == 0 {
		return false, ""
	}
	return true, parsed.Devices.TPM[0].Model
}

func rewriteTPMInDomainXML(domainXML string, enabled bool, model string, persistent bool) (string, error) {
	domainXML = strings.TrimSpace(domainXML)
	if domainXML == "" {
		return "", fmt.Errorf("domain XML is empty")
	}
	decoder := xml.NewDecoder(strings.NewReader(domainXML))
	var buf bytes.Buffer
	encoder := xml.NewEncoder(&buf)

	depth := 0
	skipDepth := 0
	inserted := false
	for {
		tok, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		if skipDepth > 0 {
			switch tok.(type) {
			case xml.StartElement:
				skipDepth++
			case xml.EndElement:
				skipDepth--
			}
			continue
		}
		switch t := tok.(type) {
		case xml.StartElement:
			// depth 2 = direct child of <devices>; drop every existing <tpm>.
			if depth == 2 && strings.EqualFold(t.Name.Local, "tpm") {
				skipDepth = 1
				continue
			}
			if err := encoder.EncodeToken(t); err != nil {
				return "", err
			}
			depth++
		case xml.EndElement:
			if enabled && depth == 2 && strings.EqualFold(t.Name.Local, "devices") {
				if err := writeTPMBlock(encoder, model, persistent); err != nil {
					return "", err
				}
				inserted = true
			}
			if err := encoder.EncodeToken(t); err != nil {
				return "", err
			}
			depth--
		default:
			if err := encoder.EncodeToken(tok); err != nil {
				return "", err
			}
		}
	}
	if enabled && !inserted {
		return "", fmt.Errorf("domain XML has no <devices> element to insert <tpm>")
	}
	if err := encoder.Flush(); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func writeTPMBlock(encoder *xml.Encoder, model string, persistent bool) error {
	tpm := xml.StartElement{
		Name: xml.Name{Local: "tpm"},
		Attr: []xml.Attr{{Name: xml.Name{Local: "model"}, Value: model}},
	}
	backendAttrs := []xml.Attr{
		{Name: xml.Name{Local: "type"}, Value: "emulator"},
		{Name: xml.Name{Local: "version"}, Value: "2.0"},
	}
	if persistent {
		backendAttrs = append(backendAttrs, xml.Attr{Name: xml.Name{Local: "persistent_state"}, Value: "yes"})
	}
	backend := xml.StartElement{Name: xml.Name{Local: "backend"}, Attr: backendAttrs}
	for _, tok := range []xml.Token{tpm, backend, backend.End(), tpm.End()} {
		if err := encoder.EncodeToken(tok); err != nil {
			return err
		}
	}
	return nil
}
