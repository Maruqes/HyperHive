package virsh

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/Maruqes/512SvMan/logger"
	libvirt "libvirt.org/go/libvirt"
)

// CPUInfo represents a logical CPU with its HT sibling pair
type CPUInfo struct {
	CPUID    int   // logical CPU id
	Siblings []int // list of sibling CPU ids (includes itself + HT pair)
}

// CPUSocket represents a physical CPU socket and all its cores
type CPUSocket struct {
	SocketID int
	CPUs     []CPUInfo
}

// GetCPUSockets reads /sys/devices/system/cpu to discover sockets,
// cores, and hyperthreading siblings. Returns a slice of CPUSocket
// sorted by SocketID, each containing its CPUs sorted by CPUID.
func GetCPUSockets() ([]CPUSocket, error) {
	return readCPUSockets("/sys/devices/system/cpu")
}

func readCPUSockets(basePath string) ([]CPUSocket, error) {
	entries, err := os.ReadDir(basePath)
	if err != nil {
		logger.Debugf("cpu_pinning: failed to read %s: %v", basePath, err)
		return nil, fmt.Errorf("failed to read cpu directory: %w", err)
	}

	// Map socket_id -> list of CPUInfo
	socketMap := make(map[int][]CPUInfo)

	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "cpu") {
			continue
		}
		cpuIDStr := strings.TrimPrefix(name, "cpu")
		cpuID, err := strconv.Atoi(cpuIDStr)
		if err != nil {
			continue // skip non-numeric entries like cpufreq, cpuidle
		}

		topologyPath := filepath.Join(basePath, name, "topology")

		// Read physical_package_id (socket)
		socketID, err := readIntFromFile(filepath.Join(topologyPath, "physical_package_id"))
		if err != nil {
			// CPU might be offline or topology not available
			continue
		}

		// Read thread_siblings_list to get HT pairs
		siblings, err := parseCPUList(filepath.Join(topologyPath, "thread_siblings_list"))
		if err != nil {
			// Fallback: just use the CPU itself
			siblings = []int{cpuID}
		}

		socketMap[socketID] = append(socketMap[socketID], CPUInfo{
			CPUID:    cpuID,
			Siblings: siblings,
		})
	}

	// Build sorted result
	var sockets []CPUSocket
	for sid, cpus := range socketMap {
		sort.Slice(cpus, func(i, j int) bool {
			return cpus[i].CPUID < cpus[j].CPUID
		})
		sockets = append(sockets, CPUSocket{
			SocketID: sid,
			CPUs:     cpus,
		})
	}
	sort.Slice(sockets, func(i, j int) bool {
		return sockets[i].SocketID < sockets[j].SocketID
	})

	logger.Debugf("cpu_pinning: found %d socket(s)", len(sockets))
	return sockets, nil
}

// PrintCPUSockets is a helper that prints the CPU topology in a readable format
func PrintCPUSockets(sockets []CPUSocket) {
	for _, s := range sockets {
		fmt.Printf("Socket %d:\n", s.SocketID)
		for _, cpu := range s.CPUs {
			sibStrs := make([]string, len(cpu.Siblings))
			for i, sib := range cpu.Siblings {
				sibStrs[i] = strconv.Itoa(sib)
			}
			fmt.Printf("  CPU %d → %s\n", cpu.CPUID, strings.Join(sibStrs, ","))
		}
	}
}

// readIntFromFile reads a file and parses its content as an integer
func readIntFromFile(path string) (int, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(data)))
}

// parseCPUList reads a file containing a CPU list (e.g. "0,28" or "0-3,8-11")
// and returns the individual CPU IDs
func parseCPUList(path string) ([]int, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return expandCPUList(strings.TrimSpace(string(data)))
}

// expandCPUList expands a CPU list string like "0,28" or "0-3,8-11" into
// individual CPU IDs
func expandCPUList(list string) ([]int, error) {
	var result []int
	parts := strings.Split(list, ",")
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if strings.Contains(part, "-") {
			rangeParts := strings.SplitN(part, "-", 2)
			start, err := strconv.Atoi(strings.TrimSpace(rangeParts[0]))
			if err != nil {
				return nil, fmt.Errorf("invalid range start: %s", part)
			}
			end, err := strconv.Atoi(strings.TrimSpace(rangeParts[1]))
			if err != nil {
				return nil, fmt.Errorf("invalid range end: %s", part)
			}
			for i := start; i <= end; i++ {
				result = append(result, i)
			}
		} else {
			val, err := strconv.Atoi(part)
			if err != nil {
				return nil, fmt.Errorf("invalid cpu id: %s", part)
			}
			result = append(result, val)
		}
	}
	sort.Ints(result)
	return result, nil
}

// ─── CPU Pinning ─────────────────────────────────────────────────────────────

// PhysicalCore represents a unique physical core and its HT sibling(s)
type PhysicalCore struct {
	CoreIndex  int   // index within the socket (0-based, sorted)
	PhysicalID int   // the lowest CPU ID in the sibling group (the "real" core)
	Siblings   []int // all CPU IDs sharing this core (physical + HT threads)
}

// CPUPinningConfig defines which physical cores to pin a VM to.
// RangeStart and RangeEnd refer to physical core indices (0-based),
// NOT logical CPU IDs. For example, if the socket has 28 physical cores,
// the valid range is 0..27. If HyperThreading is true, the HT siblings
// of each selected core are also included.
type CPUPinningConfig struct {
	RangeStart     int  `json:"range_start"`     // first physical core index (inclusive)
	RangeEnd       int  `json:"range_end"`       // last physical core index (inclusive)
	HyperThreading bool `json:"hyper_threading"` // include HT siblings
	SocketID       int  `json:"socket_id"`       // which socket (default 0)
}

// VCPUPin represents one vcpu→cpuset mapping for libvirt
type VCPUPin struct {
	VCPU   int    // virtual CPU index
	CPUSet string // host CPU set (e.g. "0,28" or "0")
}

// GetPhysicalCores extracts the unique physical cores from a CPUSocket,
// deduplicating by sibling group. Returns them sorted by the lowest
// CPU ID in each group.
func GetPhysicalCores(socket CPUSocket) []PhysicalCore {
	// Group CPUs by their sibling set (use the min sibling as key)
	seen := make(map[int]bool)
	var cores []PhysicalCore

	for _, cpu := range socket.CPUs {
		// The "physical" core is identified by the smallest sibling ID
		minSib := cpu.Siblings[0]
		for _, s := range cpu.Siblings {
			if s < minSib {
				minSib = s
			}
		}
		if seen[minSib] {
			continue
		}
		seen[minSib] = true

		sibs := make([]int, len(cpu.Siblings))
		copy(sibs, cpu.Siblings)
		sort.Ints(sibs)

		cores = append(cores, PhysicalCore{
			PhysicalID: minSib,
			Siblings:   sibs,
		})
	}

	// Sort by PhysicalID and assign CoreIndex
	sort.Slice(cores, func(i, j int) bool {
		return cores[i].PhysicalID < cores[j].PhysicalID
	})
	for i := range cores {
		cores[i].CoreIndex = i
	}

	return cores
}

// ValidateCPUPinningConfig checks that:
//   - The socket exists
//   - RangeStart <= RangeEnd
//   - RangeEnd < number of physical cores in the socket
//   - Each physical core has a valid HT sibling mapping
func ValidateCPUPinningConfig(config CPUPinningConfig, sockets []CPUSocket) error {
	if config.RangeStart < 0 {
		return fmt.Errorf("range_start must be >= 0, got %d", config.RangeStart)
	}
	if config.RangeEnd < config.RangeStart {
		return fmt.Errorf("range_end (%d) must be >= range_start (%d)", config.RangeEnd, config.RangeStart)
	}

	// Find the requested socket
	var found bool
	var socket CPUSocket
	for _, s := range sockets {
		if s.SocketID == config.SocketID {
			socket = s
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("socket %d not found (available: %v)", config.SocketID, socketIDs(sockets))
	}

	physCores := GetPhysicalCores(socket)
	physCount := len(physCores)

	if physCount == 0 {
		return fmt.Errorf("socket %d has no physical cores", config.SocketID)
	}

	if config.RangeEnd >= physCount {
		return fmt.Errorf("range_end (%d) exceeds physical core count (%d), max allowed is %d",
			config.RangeEnd, physCount, physCount-1)
	}

	// Validate HT sibling consistency
	if config.HyperThreading {
		for i := config.RangeStart; i <= config.RangeEnd; i++ {
			core := physCores[i]
			if len(core.Siblings) < 2 {
				return fmt.Errorf("physical core %d (CPU %d) has no HT sibling — HyperThreading requested but not available",
					i, core.PhysicalID)
			}
		}
	}

	return nil
}

// BuildVCPUPins creates the guest vcpu-to-cpuset mappings for the given config.
// Depending on VM size, the last physical core(s) in the selected range may be
// reserved for emulator threads and therefore omitted from the returned vCPU pins.
func BuildVCPUPins(config CPUPinningConfig, sockets []CPUSocket) ([]VCPUPin, error) {
	plan, err := buildCPUPinningPlan(config, sockets)
	if err != nil {
		return nil, err
	}
	return plan.GuestPins, nil
}

// VCPUCount returns the effective guest vCPU count for a given pinning config,
// after reserving physical core(s) for emulator threads when applicable.
func VCPUCount(config CPUPinningConfig) int {
	numCores := config.RangeEnd - config.RangeStart + 1
	if numCores <= 0 {
		return 0
	}
	numCores -= emulatorReservedPhysicalCoreCount(config, numCores)
	if numCores < 1 {
		numCores = 1
	}
	if config.HyperThreading {
		return numCores * 2
	}
	return numCores
}

// BuildCPUTopologyXML generates the guest <cpu> block with the correct <topology>
// after accounting for reserved emulator core(s).
func BuildCPUTopologyXML(config CPUPinningConfig, indent string) string {
	numCores := config.RangeEnd - config.RangeStart + 1
	if numCores <= 0 {
		numCores = 1
	}
	numCores -= emulatorReservedPhysicalCoreCount(config, numCores)
	if numCores < 1 {
		numCores = 1
	}
	threads := 1
	if config.HyperThreading {
		threads = 2
	}
	return buildCPUTopologyXML(numCores, threads, indent)
}

// BuildVCPUTagXML generates the <vcpu> tag for the given pinning config.
func BuildVCPUTagXML(config CPUPinningConfig, indent string) string {
	count := VCPUCount(config)
	return fmt.Sprintf("%s<vcpu placement='static'>%d</vcpu>", indent, count)
}

// BuildFullPinningXML generates the complete XML blocks needed for CPU pinning:
// <vcpu>, <cputune>, and <cpu> with <topology>.
// Useful for previewing what will be applied to a VM.
func BuildFullPinningXML(config CPUPinningConfig, sockets []CPUSocket, indent string) (string, error) {
	plan, err := buildCPUPinningPlan(config, sockets)
	if err != nil {
		return "", err
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("%s<vcpu placement='static'>%d</vcpu>", indent, len(plan.GuestPins)))
	sb.WriteString("\n")
	sb.WriteString(BuildCPUTuneXMLWithEmulatorPin(plan.GuestPins, plan.EmulatorCPUs, indent))
	sb.WriteString("\n")
	sb.WriteString(buildCPUTopologyXML(plan.GuestPhysicalCores, plan.ThreadsPerCore, indent))
	return sb.String(), nil
}

// BuildCPUTuneXML is a generic helper for prebuilt vcpu pins.
// It does not know the original physical-core range selected by the user.
// The main pinning flow (`ApplyCPUPinning` / `BuildFullPinningXML`) uses
// `buildCPUPinningPlan`, which reserves physical core(s) for emulator threads.
func BuildCPUTuneXML(pins []VCPUPin, indent string) string {
	return BuildCPUTuneXMLWithEmulatorPin(pins, defaultEmulatorPinCPUsFromPins(pins), indent)
}

// BuildCPUTuneXMLWithEmulatorPin generates the <cputune> XML block for libvirt.
// If emulatorCPUs is empty, the <emulatorpin> element is omitted.
func BuildCPUTuneXMLWithEmulatorPin(pins []VCPUPin, emulatorCPUs []int, indent string) string {
	return buildCPUTuneXML(pins, emulatorCPUs, nil, indent)
}

// BuildCPUTuneXMLWithEmulatorAndIOThreadPin generates the <cputune> XML block
// for libvirt, pinning IOThreads to the same CPU set used for QEMU emulator
// threads.
func BuildCPUTuneXMLWithEmulatorAndIOThreadPin(pins []VCPUPin, emulatorCPUs []int, ioThreadIDs []int, indent string) string {
	return buildCPUTuneXML(pins, emulatorCPUs, ioThreadIDs, indent)
}

func buildCPUTuneXML(pins []VCPUPin, emulatorCPUs []int, ioThreadIDs []int, indent string) string {
	var sb strings.Builder
	sb.WriteString(indent + "<cputune>\n")
	for _, pin := range pins {
		sb.WriteString(fmt.Sprintf("%s  <vcpupin vcpu='%d' cpuset='%s'/>\n", indent, pin.VCPU, pin.CPUSet))
	}

	if len(emulatorCPUs) > 0 {
		emulatorCPUSet := formatCPUSet(emulatorCPUs)
		sb.WriteString(fmt.Sprintf("%s  <emulatorpin cpuset='%s'/>\n", indent, emulatorCPUSet))
		for _, id := range ioThreadIDs {
			sb.WriteString(fmt.Sprintf("%s  <iothreadpin iothread='%d' cpuset='%s'/>\n", indent, id, emulatorCPUSet))
		}
	}

	sb.WriteString(indent + "</cputune>")
	return sb.String()
}

type cpupinningPlan struct {
	GuestPins          []VCPUPin
	EmulatorCPUs       []int
	GuestPhysicalCores int
	ThreadsPerCore     int
}

func buildCPUPinningPlan(config CPUPinningConfig, sockets []CPUSocket) (*cpupinningPlan, error) {
	if err := ValidateCPUPinningConfig(config, sockets); err != nil {
		return nil, err
	}

	socket, err := getSocketByID(sockets, config.SocketID)
	if err != nil {
		return nil, err
	}

	physCores := GetPhysicalCores(socket)
	selectedCores := physCores[config.RangeStart : config.RangeEnd+1]
	if len(selectedCores) == 0 {
		return nil, fmt.Errorf("no physical cores selected")
	}

	reserveCores := emulatorReservedPhysicalCoreCount(config, len(selectedCores))
	if reserveCores >= len(selectedCores) {
		reserveCores = len(selectedCores) - 1 // leave at least one core for the guest
	}
	if reserveCores < 0 {
		reserveCores = 0
	}

	guestCoreCount := len(selectedCores) - reserveCores
	if guestCoreCount <= 0 {
		return nil, fmt.Errorf("invalid pinning plan: guest would have no cores")
	}

	guestCores := selectedCores[:guestCoreCount]
	emulatorCores := selectedCores[guestCoreCount:]

	guestPins := buildPinsFromPhysicalCores(guestCores, config.HyperThreading)
	if len(guestPins) == 0 {
		return nil, fmt.Errorf("invalid pinning plan: no guest vcpu pins generated")
	}

	emulatorCPUs := buildEmulatorPinCPUsFromPhysicalCores(emulatorCores, config.HyperThreading)
	if len(emulatorCPUs) == 0 {
		// Tiny VM fallback: share the same cpuset.
		emulatorCPUs = collectAllCPUs(guestPins)
	}

	threadsPerCore := 1
	if config.HyperThreading {
		threadsPerCore = 2
	}

	return &cpupinningPlan{
		GuestPins:          guestPins,
		EmulatorCPUs:       emulatorCPUs,
		GuestPhysicalCores: guestCoreCount,
		ThreadsPerCore:     threadsPerCore,
	}, nil
}

func getSocketByID(sockets []CPUSocket, socketID int) (CPUSocket, error) {
	for _, s := range sockets {
		if s.SocketID == socketID {
			return s, nil
		}
	}
	return CPUSocket{}, fmt.Errorf("socket %d not found (available: %v)", socketID, socketIDs(sockets))
}

func buildPinsFromPhysicalCores(cores []PhysicalCore, hyperThreading bool) []VCPUPin {
	var pins []VCPUPin
	vcpuIdx := 0

	for _, core := range cores {
		if hyperThreading {
			for _, sib := range core.Siblings {
				pins = append(pins, VCPUPin{
					VCPU:   vcpuIdx,
					CPUSet: strconv.Itoa(sib),
				})
				vcpuIdx++
			}
			continue
		}

		pins = append(pins, VCPUPin{
			VCPU:   vcpuIdx,
			CPUSet: strconv.Itoa(core.PhysicalID),
		})
		vcpuIdx++
	}

	return pins
}

func buildEmulatorPinCPUsFromPhysicalCores(cores []PhysicalCore, hyperThreading bool) []int {
	if len(cores) == 0 {
		return nil
	}

	var cpus []int
	for _, core := range cores {
		if len(core.Siblings) == 0 {
			continue
		}
		if hyperThreading {
			cpus = append(cpus, core.Siblings...)
		} else {
			cpus = append(cpus, core.PhysicalID)
		}
	}
	sort.Ints(cpus)
	return dedupeSortedInts(cpus)
}

func emulatorReservedPhysicalCoreCount(_ CPUPinningConfig, selectedPhysicalCores int) int {
	if selectedPhysicalCores <= 1 {
		return 0
	}

	// Small VM allocations should not lose a whole physical core to QEMU
	// overhead. This is especially important with SMT enabled: stealing one
	// core from a 2-core HT allocation leaves the guest with only sibling
	// threads on a single physical core.
	if selectedPhysicalCores < 4 {
		return 0
	}

	// Reserve at most one physical core for emulator threads.
	// With HT enabled this corresponds to two logical CPUs.
	return 1
}

func buildCPUTopologyXML(numCores, threadsPerCore int, indent string) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("%s<cpu mode='host-passthrough' check='none' migratable='on'>\n", indent))
	sb.WriteString(fmt.Sprintf("%s  <topology sockets='1' cores='%d' threads='%d'/>\n", indent, numCores, threadsPerCore))
	sb.WriteString(fmt.Sprintf("%s</cpu>", indent))
	return sb.String()
}

// ApplyCPUPinning applies CPU pinning to a VM by modifying its libvirt XML definition.
// The VM must be shut off.
func ApplyCPUPinning(vmName string, config CPUPinningConfig) error {
	vmName = strings.TrimSpace(vmName)
	if vmName == "" {
		return fmt.Errorf("vm name is empty")
	}
	pinningMu.Lock()
	defer pinningMu.Unlock()

	// Get host topology
	sockets, err := GetCPUSockets()
	if err != nil {
		return fmt.Errorf("get cpu topology: %w", err)
	}

	// Build pin mappings and emulator pin plan (validates config internally)
	plan, err := buildCPUPinningPlan(config, sockets)
	if err != nil {
		return fmt.Errorf("build cpu pinning plan: %w", err)
	}
	pins := plan.GuestPins

	if len(pins) == 0 {
		return fmt.Errorf("no vcpu pins generated")
	}

	// Connect to libvirt
	conn, err := libvirt.NewConnect("qemu:///system")
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer conn.Close()

	dom, err := conn.LookupDomainByName(vmName)
	if err != nil {
		return fmt.Errorf("lookup vm %q: %w", vmName, err)
	}
	defer dom.Free()

	// Check VM is shut off
	state, _, err := dom.GetState()
	if err != nil {
		return fmt.Errorf("get state: %w", err)
	}
	if state != libvirt.DOMAIN_SHUTOFF {
		return fmt.Errorf("vm %q must be shut off before applying cpu pinning (current state: %d)", vmName, state)
	}

	others, err := listVMCPUPins(conn)
	if err != nil {
		return fmt.Errorf("check cpu pinning of other vms: %w", err)
	}
	if err := checkDedicatedOverlap(vmName, config, sockets, others); err != nil {
		return err
	}

	xmlDesc, err := getDomainDefinitionXML(dom)
	if err != nil {
		return err
	}

	updatedXML, err := rewriteCPUPinningPlanInDomainXML(xmlDesc, plan)
	if err != nil {
		return err
	}

	// Redefine the domain
	newDom, err := conn.DomainDefineXML(updatedXML)
	if err != nil {
		return fmt.Errorf("define xml: %w", err)
	}
	defer newDom.Free()

	logger.Debugf("cpu_pinning: applied %d vcpu pin(s) to vm %q (socket %d, cores %d-%d, ht=%v)",
		len(pins), vmName, config.SocketID, config.RangeStart, config.RangeEnd, config.HyperThreading)

	return nil
}

func rewriteCPUPinningInDomainXML(xmlDesc string, config CPUPinningConfig, sockets []CPUSocket) (string, error) {
	plan, err := buildCPUPinningPlan(config, sockets)
	if err != nil {
		return "", fmt.Errorf("build cpu pinning plan: %w", err)
	}
	return rewriteCPUPinningPlanInDomainXML(xmlDesc, plan)
}

func rewriteCPUPinningPlanInDomainXML(xmlDesc string, plan *cpupinningPlan) (string, error) {
	pins := plan.GuestPins
	if len(pins) == 0 {
		return "", fmt.Errorf("no vcpu pins generated")
	}

	// Update vcpu count to match pins (with HT: cores*2, without: cores)
	vcpuCount := len(pins)
	updatedXML, err := updateVcpuTag(xmlDesc, vcpuCount)
	if err != nil {
		return "", fmt.Errorf("update vcpu count: %w", err)
	}

	// Update CPU topology (threads='2' if HT, threads='1' otherwise)
	updatedXML, err = updateCPUTopologyForPinning(updatedXML, plan.GuestPhysicalCores, plan.ThreadsPerCore)
	if err != nil {
		return "", fmt.Errorf("update cpu topology: %w", err)
	}

	// Remove existing <cputune> if present
	updatedXML = removeCPUTuneBlock(updatedXML)

	// Insert new <cputune> block after </vcpu>.
	cputuneXML := BuildCPUTuneXMLWithEmulatorAndIOThreadPin(pins, plan.EmulatorCPUs, parseIOThreadIDsFromXML(xmlDesc), "  ")
	updatedXML = insertCPUTuneBlock(updatedXML, cputuneXML)

	// A memory binding left by DedicateSocket belongs to the old pinning.
	return removeManagedNumatune(updatedXML), nil
}

// RemoveCPUPinning removes the <cputune> block from a VM's XML definition, and
// the memory binding DedicateSocket adds.
func RemoveCPUPinning(vmName string) error {
	vmName = strings.TrimSpace(vmName)
	if vmName == "" {
		return fmt.Errorf("vm name is empty")
	}
	pinningMu.Lock()
	defer pinningMu.Unlock()

	conn, err := libvirt.NewConnect("qemu:///system")
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer conn.Close()

	dom, err := conn.LookupDomainByName(vmName)
	if err != nil {
		return fmt.Errorf("lookup vm %q: %w", vmName, err)
	}
	defer dom.Free()

	state, _, err := dom.GetState()
	if err != nil {
		return fmt.Errorf("get state: %w", err)
	}
	if state != libvirt.DOMAIN_SHUTOFF {
		return fmt.Errorf("vm %q must be shut off before removing cpu pinning", vmName)
	}

	xmlDesc, err := getDomainDefinitionXML(dom)
	if err != nil {
		return err
	}

	updatedXML := removeCPUPinningFromDomainXML(xmlDesc)
	if updatedXML == xmlDesc {
		return nil // nothing to remove
	}

	newDom, err := conn.DomainDefineXML(updatedXML)
	if err != nil {
		return fmt.Errorf("define xml: %w", err)
	}
	defer newDom.Free()

	logger.Debugf("cpu_pinning: removed cpu pinning from vm %q", vmName)
	return nil
}

func removeCPUPinningFromDomainXML(xmlDesc string) string {
	unboundXML := removeManagedNumatune(xmlDesc)
	updatedXML := removeCPUTuneBlock(unboundXML)
	if updatedXML == unboundXML {
		return updatedXML
	}

	// Reset topology threads back to 1, keeping current vcpu count as cores
	vcpuRe := regexp.MustCompile(`<vcpu[^>]*>(\d+)</vcpu>`)
	if m := vcpuRe.FindStringSubmatch(updatedXML); m != nil {
		vcpuCount, _ := strconv.Atoi(m[1])
		if vcpuCount > 0 {
			updatedXML, _ = updateCPUTopologyForPinning(updatedXML, vcpuCount, 1)
		}
	}
	return updatedXML
}

// CPUPinningResult holds the full parsed CPU pinning state from a VM's XML.
type CPUPinningResult struct {
	HasPinning     bool
	Pins           []VCPUPin
	EmulatorCPUSet string
	HyperThreading bool
	RangeStart     int
	RangeEnd       int
	SocketID       int

	SocketDedicated bool   // owns every actively isolated core of SocketID
	MemoryNodeset   string // host NUMA nodes the memory is bound to, or ""
}

// GetCPUPinning reads the current CPU pinning configuration from a VM's libvirt XML.
// Returns has_pinning=false if no <cputune> block is present.
func GetCPUPinning(vmName string) (*CPUPinningResult, error) {
	vmName = strings.TrimSpace(vmName)
	if vmName == "" {
		return nil, fmt.Errorf("vm name is empty")
	}

	conn, err := libvirt.NewConnect("qemu:///system")
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	defer conn.Close()

	dom, err := conn.LookupDomainByName(vmName)
	if err != nil {
		return nil, fmt.Errorf("lookup vm %q: %w", vmName, err)
	}
	defer dom.Free()

	xmlDesc, err := dom.GetXMLDesc(libvirt.DOMAIN_XML_INACTIVE)
	if err != nil {
		return nil, fmt.Errorf("get xml: %w", err)
	}

	sockets, err := GetCPUSockets()
	if err != nil {
		logger.Warnf("cpu_pinning: range of vm %q is unknown: %v", vmName, err)
	}
	activeCPUs, err := getActiveIsolatedCPUs()
	if err != nil {
		logger.Warnf("cpu_pinning: cannot tell if vm %q owns a socket: %v", vmName, err)
	}
	return parseCPUPinningFromXML(xmlDesc, sockets, activeCPUs)
}

// parseCPUPinningFromXML extracts vcpupin entries and topology info from a VM XML string.
func parseCPUPinningFromXML(xmlStr string, sockets []CPUSocket, activeCPUs []int) (*CPUPinningResult, error) {
	binding, err := parseDomainMemoryBinding(xmlStr)
	if err != nil {
		return nil, err
	}
	result := &CPUPinningResult{MemoryNodeset: binding.strictNodeset()}

	// Parse <cputune> pins
	cputuneRe := regexp.MustCompile(`(?ms)<cputune>(.*?)</cputune>`)
	match := cputuneRe.FindStringSubmatch(xmlStr)
	if match == nil {
		return result, nil
	}

	vcpupinRe := regexp.MustCompile(`<vcpupin\s+vcpu='(\d+)'\s+cpuset='([^']+)'/>`)
	pinMatches := vcpupinRe.FindAllStringSubmatch(match[1], -1)
	if len(pinMatches) == 0 {
		return result, nil
	}

	result.HasPinning = true
	result.Pins = make([]VCPUPin, 0, len(pinMatches))
	for _, pm := range pinMatches {
		vcpu, err := strconv.Atoi(pm[1])
		if err != nil {
			continue
		}
		result.Pins = append(result.Pins, VCPUPin{VCPU: vcpu, CPUSet: pm[2]})
	}

	// Parse optional <emulatorpin cpuset='...'/>
	emulatorpinRe := regexp.MustCompile(`<emulatorpin\s+cpuset='([^']+)'/?>`)
	if em := emulatorpinRe.FindStringSubmatch(match[1]); len(em) >= 2 {
		result.EmulatorCPUSet = strings.TrimSpace(em[1])
	}

	// Parse <topology sockets='...' cores='...' threads='...'/> to detect HT
	topoRe := regexp.MustCompile(`<topology\s+[^/]*threads='(\d+)'[^/]*/>`)
	topoMatch := topoRe.FindStringSubmatch(xmlStr)
	if topoMatch != nil {
		threads, _ := strconv.Atoi(topoMatch[1])
		result.HyperThreading = threads >= 2
	}

	// The range covers the vCPU cores plus the core normal pinning reserves for
	// the emulator. An emulator placed anywhere else is not part of the range.
	vcpuCPUs := collectAllCPUs(result.Pins)
	emulatorCPUs := parseCPUSetString(result.EmulatorCPUSet)
	result.SocketDedicated = ownsIsolatedSocket(sockets, vcpuCPUs, emulatorCPUs, activeCPUs)

	cpuToCore := mapCPUsToCores(sockets)
	rangeCPUs := vcpuCPUs
	if emulatorOnReservedCore(cpuToCore, vcpuCPUs, emulatorCPUs) {
		rangeCPUs = append(rangeCPUs, emulatorCPUs...)
	}
	minCore, maxCore := -1, -1
	for _, cpuID := range rangeCPUs {
		if loc, ok := cpuToCore[cpuID]; ok {
			if minCore == -1 || loc.CoreIndex < minCore {
				minCore = loc.CoreIndex
			}
			maxCore = max(maxCore, loc.CoreIndex)
			result.SocketID = loc.SocketID
		}
	}
	if minCore >= 0 {
		result.RangeStart = minCore
		result.RangeEnd = maxCore
	}

	return result, nil
}

func parseIOThreadIDsFromXML(xmlStr string) []int {
	explicitRe := regexp.MustCompile(`<iothread\s+[^>]*\bid=['"](\d+)['"][^>]*/?>`)
	explicitMatches := explicitRe.FindAllStringSubmatch(xmlStr, -1)
	if len(explicitMatches) > 0 {
		ids := make([]int, 0, len(explicitMatches))
		for _, match := range explicitMatches {
			if len(match) != 2 {
				continue
			}
			id, err := strconv.Atoi(match[1])
			if err != nil || id <= 0 {
				continue
			}
			ids = append(ids, id)
		}
		sort.Ints(ids)
		return dedupeSortedInts(ids)
	}

	countRe := regexp.MustCompile(`<iothreads\b[^>]*>\s*(\d+)\s*</iothreads>`)
	match := countRe.FindStringSubmatch(xmlStr)
	if len(match) != 2 {
		return nil
	}
	count, err := strconv.Atoi(match[1])
	if err != nil || count <= 0 {
		return nil
	}
	ids := make([]int, 0, count)
	for id := 1; id <= count; id++ {
		ids = append(ids, id)
	}
	return ids
}

// ─── Helpers ─────────────────────────────────────────────────────────────────

func socketIDs(sockets []CPUSocket) []int {
	ids := make([]int, len(sockets))
	for i, s := range sockets {
		ids[i] = s.SocketID
	}
	return ids
}

// updateCPUTopologyForPinning updates the <cpu><topology> block to match the pinning config.
// Sets sockets='1', cores=numCores, threads=threadsPerCore.
func updateCPUTopologyForPinning(xmlStr string, numCores, threadsPerCore int) (string, error) {
	vcpuCount := numCores * threadsPerCore

	// First try to update existing <topology> within <cpu> block
	cpuBlockPattern := regexp.MustCompile(`(?ms)([ \t]*)<cpu\b([^>]*)>.*?</cpu>`)
	if loc := cpuBlockPattern.FindStringIndex(xmlStr); loc != nil {
		block := xmlStr[loc[0]:loc[1]]

		// Replace topology attributes directly
		topologyPattern := regexp.MustCompile(`<topology\b[^/]*/>`)
		if topologyPattern.MatchString(block) {
			newTopology := fmt.Sprintf("<topology sockets='1' cores='%d' threads='%d'/>", numCores, threadsPerCore)
			updatedBlock := topologyPattern.ReplaceAllString(block, newTopology)
			return xmlStr[:loc[0]] + updatedBlock + xmlStr[loc[1]:], nil
		}

		// No topology line in cpu block — insert one before </cpu>
		closeCPU := strings.LastIndex(block, "</cpu>")
		if closeCPU >= 0 {
			indent := extractLeadingWhitespace(block)
			topologyLine := fmt.Sprintf("%s  <topology sockets='1' cores='%d' threads='%d'/>\n", indent, numCores, threadsPerCore)
			updatedBlock := block[:closeCPU] + topologyLine + block[closeCPU:]
			return xmlStr[:loc[0]] + updatedBlock + xmlStr[loc[1]:], nil
		}
	}

	// Handle self-closing <cpu .../>
	cpuSelfClosing := regexp.MustCompile(`(?m)([ \t]*)<cpu\b([^>]*)/>`)
	if loc := cpuSelfClosing.FindStringSubmatchIndex(xmlStr); loc != nil {
		indent := xmlStr[loc[2]:loc[3]]
		attrs := xmlStr[loc[4]:loc[5]]
		replacement := fmt.Sprintf("%s<cpu%s>\n%s  <topology sockets='1' cores='%d' threads='%d'/>\n%s</cpu>",
			indent, attrs, indent, numCores, threadsPerCore, indent)
		return xmlStr[:loc[0]] + replacement + xmlStr[loc[1]:], nil
	}

	// No <cpu> block at all — use the generic updateDomainCPUTopology as fallback
	return updateDomainCPUTopology(xmlStr, vcpuCount)
}

// removeCPUTuneBlock removes any existing <cputune>...</cputune> block from XML
func removeCPUTuneBlock(xmlStr string) string {
	// Match <cputune> ... </cputune> including newlines
	re := regexp.MustCompile(`(?ms)\s*<cputune>.*?</cputune>\s*`)
	return re.ReplaceAllString(xmlStr, "\n")
}

// insertCPUTuneBlock inserts the cputune XML block after the </vcpu> tag
func insertCPUTuneBlock(xmlStr string, cputuneXML string) string {
	// Try to insert after </vcpu>
	vcpuEnd := regexp.MustCompile(`(?m)(</vcpu>)`)
	if loc := vcpuEnd.FindStringIndex(xmlStr); loc != nil {
		return xmlStr[:loc[1]] + "\n" + cputuneXML + xmlStr[loc[1]:]
	}

	// Fallback: insert after <domain ...> opening tag
	domainTag := regexp.MustCompile(`(?m)(<domain[^>]*>)`)
	if loc := domainTag.FindStringIndex(xmlStr); loc != nil {
		return xmlStr[:loc[1]] + "\n" + cputuneXML + xmlStr[loc[1]:]
	}

	return xmlStr
}

// collectAllCPUs extracts all unique host CPU IDs from a set of VCPUPins
func collectAllCPUs(pins []VCPUPin) []int {
	seen := make(map[int]bool)
	for _, pin := range pins {
		cpus, err := expandCPUList(pin.CPUSet)
		if err != nil {
			parts := strings.Split(pin.CPUSet, ",")
			for _, p := range parts {
				if id, err := strconv.Atoi(strings.TrimSpace(p)); err == nil {
					seen[id] = true
				}
			}
			continue
		}
		for _, id := range cpus {
			seen[id] = true
		}
	}
	result := make([]int, 0, len(seen))
	for id := range seen {
		result = append(result, id)
	}
	sort.Ints(result)
	return result
}

// formatCPUSet formats a sorted list of CPU IDs into a compact cpuset string
// e.g. [0,1,2,3,28,29,30,31] → "0-3,28-31"
func formatCPUSet(cpus []int) string {
	if len(cpus) == 0 {
		return ""
	}

	var parts []string
	start := cpus[0]
	end := cpus[0]

	for i := 1; i < len(cpus); i++ {
		if cpus[i] == end+1 {
			end = cpus[i]
		} else {
			if start == end {
				parts = append(parts, strconv.Itoa(start))
			} else {
				parts = append(parts, fmt.Sprintf("%d-%d", start, end))
			}
			start = cpus[i]
			end = cpus[i]
		}
	}
	if start == end {
		parts = append(parts, strconv.Itoa(start))
	} else {
		parts = append(parts, fmt.Sprintf("%d-%d", start, end))
	}

	return strings.Join(parts, ",")
}

func defaultEmulatorPinCPUsFromPins(pins []VCPUPin) []int {
	cpus := collectAllCPUs(pins)
	if len(cpus) == 0 {
		return nil
	}

	// Generic fallback only: this helper does not know the original core range.
	// The real pinning flow reserves physical core(s) in buildCPUPinningPlan().
	target := 1
	switch {
	case len(cpus) > 2:
		target = 2
	}
	if target > len(cpus) {
		target = len(cpus)
	}
	return append([]int(nil), cpus[:target]...)
}

func parseCPUSetString(cpuset string) []int {
	cpuset = strings.TrimSpace(cpuset)
	if cpuset == "" {
		return nil
	}
	cpus, err := expandCPUList(cpuset)
	if err != nil {
		return nil
	}
	return cpus
}

func dedupeSortedInts(cpus []int) []int {
	if len(cpus) <= 1 {
		return cpus
	}
	out := cpus[:1]
	for _, v := range cpus[1:] {
		if v != out[len(out)-1] {
			out = append(out, v)
		}
	}
	return out
}
