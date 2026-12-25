package virsh

import (
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Maruqes/512SvMan/logger"
	libvirt "libvirt.org/go/libvirt"
)

const (
	sysNUMANodeRoot   = "/sys/devices/system/node"
	libvirtQEMURunDir = "/run/libvirt/qemu"

	numaStatusAvailable = "available"
	numaStatusOff       = "off"
	numaStatusNotNeeded = "not_needed"
)

// numaNode is one host NUMA node as the running kernel reports it.
type numaNode struct {
	ID          int
	CPUs        []int
	TotalKB     int64
	AvailableKB int64 // free plus reclaimable, outside the hugepage pools
	FreeHugeKB  int64 // free memory inside the hugepage pools
}

// readNUMANodes reads every node below root, sorted by ID. A kernel without
// NUMA support has no such directory, which is reported as no nodes.
func readNUMANodes(root string) ([]numaNode, error) {
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read NUMA nodes: %w", err)
	}

	var nodes []numaNode
	for _, entry := range entries {
		idStr, ok := strings.CutPrefix(entry.Name(), "node")
		if !ok {
			continue
		}
		id, err := strconv.Atoi(idStr)
		if err != nil {
			continue
		}
		node := numaNode{ID: id}
		dir := filepath.Join(root, entry.Name())

		cpuList, err := os.ReadFile(filepath.Join(dir, "cpulist"))
		if err != nil {
			return nil, fmt.Errorf("read NUMA node %d cpulist: %w", id, err)
		}
		if list := strings.TrimSpace(string(cpuList)); list != "" {
			if node.CPUs, err = expandCPUList(list); err != nil {
				return nil, fmt.Errorf("parse NUMA node %d cpulist: %w", id, err)
			}
		}

		meminfo, err := os.ReadFile(filepath.Join(dir, "meminfo"))
		if err != nil {
			return nil, fmt.Errorf("read NUMA node %d meminfo: %w", id, err)
		}
		node.TotalKB, node.AvailableKB = parseNodeMeminfo(string(meminfo))

		pools, err := filepath.Glob(filepath.Join(dir, "hugepages", "hugepages-*kB"))
		if err != nil {
			return nil, fmt.Errorf("list NUMA node %d hugepages: %w", id, err)
		}
		for _, pool := range pools {
			sizeStr := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(pool), "hugepages-"), "kB")
			sizeKB, err := strconv.ParseInt(sizeStr, 10, 64)
			if err != nil {
				continue
			}
			free, err := readIntFromFile(filepath.Join(pool, "free_hugepages"))
			if err != nil {
				return nil, fmt.Errorf("read NUMA node %d free hugepages: %w", id, err)
			}
			node.FreeHugeKB += int64(free) * sizeKB
		}
		nodes = append(nodes, node)
	}
	slices.SortFunc(nodes, func(a, b numaNode) int { return a.ID - b.ID })
	return nodes, nil
}

// parseNodeMeminfo reads lines such as "Node 0 MemTotal:  32849620 kB".
// Missing fields count as zero.
func parseNodeMeminfo(raw string) (totalKB, availableKB int64) {
	values := make(map[string]int64)
	for line := range strings.Lines(raw) {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		if v, err := strconv.ParseInt(fields[3], 10, 64); err == nil {
			values[strings.TrimSuffix(fields[2], ":")] = v
		}
	}
	// Shmem is counted in FilePages but cannot be reclaimed.
	fileCache := max(values["FilePages"]-values["Shmem"], 0)
	return values["MemTotal"], values["MemFree"] + fileCache + values["SReclaimable"]
}

// numaLayout says whether memory can be bound per socket and, when it can,
// which nodes with memory belong to each socket.
func numaLayout(sockets []CPUSocket, nodes []numaNode) (string, map[int][]numaNode) {
	if len(sockets) < 2 {
		return numaStatusNotNeeded, nil
	}
	cores := mapCPUsToCores(sockets)
	bySocket := make(map[int][]numaNode)
	for _, node := range nodes {
		owner, found := 0, false
		for _, cpu := range node.CPUs {
			core, ok := cores[cpu]
			if !ok {
				continue
			}
			if found && core.SocketID != owner {
				return numaStatusOff, nil
			}
			owner, found = core.SocketID, true
		}
		if found && node.TotalKB > 0 {
			bySocket[owner] = append(bySocket[owner], node)
		}
	}
	for _, sock := range sockets {
		if len(bySocket[sock.SocketID]) == 0 {
			return numaStatusOff, nil
		}
	}
	return numaStatusAvailable, bySocket
}

var numatuneRe = regexp.MustCompile(`(?s)\s*<numatune(?:\s*/>|\s*>.*?</numatune>)`)

// The exact form libvirt returns for the binding DedicateSocket writes.
var managedNumatuneRe = regexp.MustCompile(`\s*<numatune>\s*<memory mode=['"]strict['"] nodeset=['"][^'"]+['"]\s*/>\s*</numatune>`)

func removeManagedNumatune(xmlStr string) string {
	return managedNumatuneRe.ReplaceAllString(xmlStr, "")
}

// replaceNumatune drops any numatune and, when nodeset is not empty, binds the
// VM memory strictly to it.
func replaceNumatune(xmlStr, nodeset string) string {
	xmlStr = numatuneRe.ReplaceAllString(xmlStr, "")
	if nodeset == "" {
		return xmlStr
	}
	return insertCPUTuneBlock(xmlStr, fmt.Sprintf("  <numatune>\n    <memory mode='strict' nodeset='%s'/>\n  </numatune>", nodeset))
}

type domainMemoryBinding struct {
	Memory struct {
		Mode    string `xml:"mode,attr"`
		Nodeset string `xml:"nodeset,attr"`
	} `xml:"numatune>memory"`
	HugePages *struct{} `xml:"memoryBacking>hugepages"`
}

func (b domainMemoryBinding) strictNodeset() string {
	if b.Memory.Mode != "strict" {
		return ""
	}
	return strings.TrimSpace(b.Memory.Nodeset)
}

func parseDomainMemoryBinding(xmlDesc string) (domainMemoryBinding, error) {
	var binding domainMemoryBinding
	if err := xml.Unmarshal([]byte(xmlDesc), &binding); err != nil {
		return binding, fmt.Errorf("parse domain xml: %w", err)
	}
	return binding, nil
}

// checkBoundDomainMemory refuses to start a memory-bound VM whose nodes cannot
// hold it. With restarting set it must run before the VM is destroyed, and the
// memory the VM already holds on those nodes counts as available.
func checkBoundDomainMemory(dom *libvirt.Domain, name string, restarting bool) error {
	active, err := dom.IsActive()
	if err != nil || active != restarting {
		return nil // libvirt reports the wrong state itself
	}
	xmlDesc, err := dom.GetXMLDesc(libvirt.DOMAIN_XML_INACTIVE)
	if err != nil {
		// Unbound VMs must not get a new way to fail; libvirt still enforces a binding.
		logger.Warnf("numa: cannot read xml of vm %q, skipping the memory check: %v", name, err)
		return nil
	}
	runDir := ""
	if restarting {
		runDir = libvirtQEMURunDir
	}
	return checkBoundMemory(name, xmlDesc, sysNUMANodeRoot, runDir, "/proc")
}

// checkBoundMemory reads host state below the given roots. An empty runDir
// means the VM is off and holds no memory.
func checkBoundMemory(name, xmlDesc, nodeRoot, runDir, procRoot string) error {
	binding, err := parseDomainMemoryBinding(xmlDesc)
	if err != nil {
		logger.Warnf("numa: vm %q: %v; skipping the memory check", name, err)
		return nil
	}
	nodeset := binding.strictNodeset()
	if nodeset == "" {
		return nil
	}

	nodeIDs, err := expandCPUList(nodeset)
	if err != nil {
		return fmt.Errorf("vm %q has an invalid NUMA memory binding %q: %w", name, nodeset, err)
	}
	_, memoryMB, err := definedResourcesFromDomainXML(xmlDesc)
	if err != nil {
		return fmt.Errorf("read memory size of vm %q: %w", name, err)
	}
	nodes, err := readNUMANodes(nodeRoot)
	if err != nil {
		return fmt.Errorf("cannot check memory for vm %q, which is bound to NUMA node(s) %s: %w", name, nodeset, err)
	}

	huge := binding.HugePages != nil
	var availableKB int64
	for _, id := range nodeIDs {
		i := slices.IndexFunc(nodes, func(n numaNode) bool { return n.ID == id })
		if i < 0 || nodes[i].TotalKB == 0 {
			return fmt.Errorf("vm %q memory is bound to NUMA node %d, which has no memory on this host (NUMA may be turned off in the BIOS); turn NUMA on again, or remove CPU pinning from the VM", name, id)
		}
		if huge {
			// shortcut: sums all page sizes, match the VM's page size if hosts start mixing pools
			availableKB += nodes[i].FreeHugeKB
		} else {
			availableKB += nodes[i].AvailableKB
		}
	}

	if runDir != "" {
		pid, err := readIntFromFile(filepath.Join(runDir, name+".pid"))
		if err != nil {
			return fmt.Errorf("read process id of vm %q: %w", name, err)
		}
		numaMaps, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "numa_maps"))
		if err != nil {
			return fmt.Errorf("read NUMA memory use of vm %q: %w", name, err)
		}
		availableKB += heldMemoryKB(string(numaMaps), nodeIDs, huge)
	}

	if availableKB < int64(memoryMB)*1024 {
		kind := "memory"
		if huge {
			kind = "hugepage memory"
		}
		return fmt.Errorf("vm %q needs %d MB of %s on NUMA node(s) %s, but only %d MB is available there; free memory on that socket, reduce the VM memory, or remove CPU pinning from the VM",
			name, memoryMB, kind, nodeset, availableKB/1024)
	}
	return nil
}

// heldMemoryKB sums the pages a process has on the given nodes, from
// /proc/<pid>/numa_maps, counting either hugetlb pages or all others.
func heldMemoryKB(numaMaps string, nodeIDs []int, huge bool) int64 {
	var total int64
	for line := range strings.Lines(numaMaps) {
		var pages int64
		pageKB := int64(4)
		for _, field := range strings.Fields(line) {
			key, value, ok := strings.Cut(field, "=")
			if !ok {
				continue
			}
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				continue
			}
			if key == "kernelpagesize_kB" {
				pageKB = n
			} else if idStr, ok := strings.CutPrefix(key, "N"); ok {
				if id, err := strconv.Atoi(idStr); err == nil && slices.Contains(nodeIDs, id) {
					pages += n
				}
			}
		}
		if (pageKB > 4) == huge {
			total += pages * pageKB
		}
	}
	return total
}
