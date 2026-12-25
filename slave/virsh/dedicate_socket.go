package virsh

import (
	"encoding/xml"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/Maruqes/512SvMan/logger"
	libvirt "libvirt.org/go/libvirt"
)

// dedicateHostReserveMB stays free on the bound node(s) for QEMU and the host.
const dedicateHostReserveMB = 2048

// pinningMu serializes pinning changes, so two requests cannot both pass the
// overlap check and claim the same cores.
var pinningMu sync.Mutex

type cpuCoreLocation struct {
	SocketID  int
	CoreIndex int
}

func mapCPUsToCores(sockets []CPUSocket) map[int]cpuCoreLocation {
	cores := make(map[int]cpuCoreLocation)
	for _, sock := range sockets {
		for _, core := range GetPhysicalCores(sock) {
			for _, cpu := range core.Siblings {
				cores[cpu] = cpuCoreLocation{SocketID: sock.SocketID, CoreIndex: core.CoreIndex}
			}
		}
	}
	return cores
}

func cpusOverlap(a, b []int) bool {
	return slices.ContainsFunc(a, func(cpu int) bool { return slices.Contains(b, cpu) })
}

func isolatedCores(socket CPUSocket, activeCPUs []int) []PhysicalCore {
	var cores []PhysicalCore
	for _, core := range GetPhysicalCores(socket) {
		if !slices.ContainsFunc(core.Siblings, func(cpu int) bool { return !slices.Contains(activeCPUs, cpu) }) {
			cores = append(cores, core)
		}
	}
	return cores
}

func coreCPUs(cores []PhysicalCore) []int {
	var cpus []int
	for _, core := range cores {
		cpus = append(cpus, core.Siblings...)
	}
	slices.Sort(cpus)
	return cpus
}

// dedicateBlockedReason returns why no VM can be given the socket now, or "".
func dedicateBlockedReason(sockets []CPUSocket, socket CPUSocket, activeCPUs []int, rebootRequired bool) string {
	if len(sockets) < 2 {
		return "dedicating a socket needs a machine with at least 2 CPU sockets"
	}
	if rebootRequired {
		return "core isolation changed and is not active yet; reboot the machine first"
	}
	cores := isolatedCores(socket, activeCPUs)
	if len(cores) == 0 {
		return fmt.Sprintf("socket %d has no isolated cores; isolate cores on it and reboot first", socket.SocketID)
	}
	// Possible only with isolation saved before CPU 0 was reserved, or set by hand.
	if slices.Contains(coreCPUs(cores), 0) {
		return "the core holding CPU 0 is isolated but must stay with the host; save core isolation without it and reboot"
	}
	return ""
}

// buildDedicatedSocketPlan gives the guest every isolated core of the socket and
// puts the emulator on all CPUs that are not isolated.
func buildDedicatedSocketPlan(sockets []CPUSocket, socket CPUSocket, activeCPUs []int) (*cpupinningPlan, error) {
	cores := isolatedCores(socket, activeCPUs)
	if len(cores) == 0 {
		return nil, fmt.Errorf("socket %d has no isolated cores", socket.SocketID)
	}

	var hostCPUs []int
	for _, sock := range sockets {
		for _, cpu := range sock.CPUs {
			if !slices.Contains(activeCPUs, cpu.CPUID) {
				hostCPUs = append(hostCPUs, cpu.CPUID)
			}
		}
	}
	if len(hostCPUs) == 0 {
		return nil, fmt.Errorf("no CPU is left for the host; reduce core isolation")
	}

	plan := &cpupinningPlan{
		GuestPins:          buildPinsFromPhysicalCores(cores, true),
		EmulatorCPUs:       uniqueSortedInts(hostCPUs),
		GuestPhysicalCores: len(cores),
		ThreadsPerCore:     len(cores[0].Siblings),
	}
	// A core with an offline sibling cannot be described by one threads value.
	if plan.GuestPhysicalCores*plan.ThreadsPerCore != len(plan.GuestPins) ||
		slices.ContainsFunc(cores, func(c PhysicalCore) bool { return len(c.Siblings) != plan.ThreadsPerCore }) {
		plan.GuestPhysicalCores, plan.ThreadsPerCore = len(plan.GuestPins), 1
	}
	return plan, nil
}

// emulatorOnReservedCore reports whether the emulator sits on the core right
// after the last vCPU core, which is where normal pinning reserves it.
func emulatorOnReservedCore(cores map[int]cpuCoreLocation, vcpuCPUs, emulatorCPUs []int) bool {
	if len(vcpuCPUs) == 0 || len(emulatorCPUs) == 0 {
		return false
	}
	emulator, ok := cores[emulatorCPUs[0]]
	if !ok {
		return false
	}
	for _, cpu := range emulatorCPUs {
		if loc, ok := cores[cpu]; !ok || loc != emulator {
			return false
		}
	}
	last := -1
	for _, cpu := range vcpuCPUs {
		loc, ok := cores[cpu]
		if !ok || loc.SocketID != emulator.SocketID {
			return false
		}
		last = max(last, loc.CoreIndex)
	}
	return emulator.CoreIndex == last+1
}

// hasDedicatedPins recognizes a socket-dedicated VM from its pins alone, so it
// stays protected after isolation changes: all vCPUs on one socket and the
// emulator elsewhere, including CPU 0, which is never isolated. Normal pinning
// either shares the vCPU cores with the emulator or uses the next higher core.
func hasDedicatedPins(cores map[int]cpuCoreLocation, vcpuCPUs, emulatorCPUs []int) bool {
	if len(vcpuCPUs) == 0 || len(emulatorCPUs) == 0 || cpusOverlap(vcpuCPUs, emulatorCPUs) || !slices.Contains(emulatorCPUs, 0) {
		return false
	}
	first, ok := cores[vcpuCPUs[0]]
	if !ok {
		return false
	}
	for _, cpu := range vcpuCPUs {
		if loc, ok := cores[cpu]; !ok || loc.SocketID != first.SocketID {
			return false
		}
	}
	return true
}

// ownsIsolatedSocket reports whether the pins are the ones DedicateSocket
// writes for the isolation that is active now. An emulator left on cores that
// were isolated later makes it false, so the socket can be dedicated again.
func ownsIsolatedSocket(sockets []CPUSocket, vcpuCPUs, emulatorCPUs, activeCPUs []int) bool {
	if !hasDedicatedPins(mapCPUsToCores(sockets), vcpuCPUs, emulatorCPUs) || cpusOverlap(emulatorCPUs, activeCPUs) {
		return false
	}
	return slices.ContainsFunc(sockets, func(sock CPUSocket) bool {
		return slices.Equal(coreCPUs(isolatedCores(sock, activeCPUs)), vcpuCPUs)
	})
}

// vmCPUPins holds host CPUs from one XML of a VM. A running VM yields two
// entries, because its live and saved pins can differ.
type vmCPUPins struct {
	Name         string
	VCPUCPUs     []int
	EmulatorCPUs []int
}

func parseVMCPUPins(name, xmlDesc string) (vmCPUPins, error) {
	var dom struct {
		VCPU struct {
			CPUSet string `xml:"cpuset,attr"`
			Count  string `xml:",chardata"`
		} `xml:"vcpu"`
		Pins []struct {
			CPUSet string `xml:"cpuset,attr"`
		} `xml:"cputune>vcpupin"`
		Emulator struct {
			CPUSet string `xml:"cpuset,attr"`
		} `xml:"cputune>emulatorpin"`
	}
	pins := vmCPUPins{Name: name}
	if err := xml.Unmarshal([]byte(xmlDesc), &dom); err != nil {
		return pins, fmt.Errorf("parse xml of vm %q: %w", name, err)
	}

	var cpusets []string
	for _, pin := range dom.Pins {
		cpusets = append(cpusets, pin.CPUSet)
	}
	// <vcpu cpuset> applies to the vCPUs that have no vcpupin of their own.
	if count, _ := strconv.Atoi(strings.TrimSpace(dom.VCPU.Count)); dom.VCPU.CPUSet != "" && len(dom.Pins) < count {
		cpusets = append(cpusets, dom.VCPU.CPUSet)
	}
	for _, cpuset := range cpusets {
		cpus, err := expandCPUList(cpuset)
		if err != nil {
			return pins, fmt.Errorf("parse vcpu pins of vm %q: %w", name, err)
		}
		pins.VCPUCPUs = append(pins.VCPUCPUs, cpus...)
	}
	pins.VCPUCPUs = uniqueSortedInts(pins.VCPUCPUs)

	if dom.Emulator.CPUSet != "" {
		cpus, err := expandCPUList(dom.Emulator.CPUSet)
		if err != nil {
			return pins, fmt.Errorf("parse emulator pin of vm %q: %w", name, err)
		}
		pins.EmulatorCPUs = uniqueSortedInts(cpus)
	}
	return pins, nil
}

// listVMCPUPins reads the pins of every defined or running VM. It fails if any
// VM cannot be read, since a missing VM would hide an overlap.
func listVMCPUPins(conn *libvirt.Connect) ([]vmCPUPins, error) {
	doms, err := conn.ListAllDomains(0)
	if err != nil {
		return nil, fmt.Errorf("list vms: %w", err)
	}
	defer func() {
		for i := range doms {
			doms[i].Free()
		}
	}()

	var all []vmCPUPins
	for i := range doms {
		pins, err := readVMCPUPins(&doms[i])
		if isNoDomainError(err) {
			continue // deleted since it was listed
		}
		if err != nil {
			return nil, err
		}
		all = append(all, pins...)
	}
	return all, nil
}

func readVMCPUPins(dom *libvirt.Domain) ([]vmCPUPins, error) {
	name, err := dom.GetName()
	if err != nil {
		return nil, fmt.Errorf("get vm name: %w", err)
	}
	active, err := dom.IsActive()
	if err != nil {
		return nil, fmt.Errorf("get state of vm %q: %w", name, err)
	}
	flags := []libvirt.DomainXMLFlags{libvirt.DOMAIN_XML_INACTIVE}
	if active {
		flags = append(flags, 0)
	}
	var all []vmCPUPins
	for _, flag := range flags {
		xmlDesc, err := dom.GetXMLDesc(flag)
		if err != nil {
			return nil, fmt.Errorf("get xml of vm %q: %w", name, err)
		}
		pins, err := parseVMCPUPins(name, xmlDesc)
		if err != nil {
			return nil, err
		}
		all = append(all, pins)
	}
	return all, nil
}

func isNoDomainError(err error) bool {
	var libvirtErr libvirt.Error
	return errors.As(err, &libvirtErr) && libvirtErr.Code == libvirt.ERR_NO_DOMAIN
}

// vmsPinnedTo returns the names of the VMs pinned to any of the CPUs. The
// emulator of a dedicated VM is ignored: its host-wide set can be older than the
// isolation, and two such VMs would block each other from being refreshed.
func vmsPinnedTo(sockets []CPUSocket, all []vmCPUPins, cpus []int) []string {
	cores := mapCPUsToCores(sockets)
	var names []string
	for _, vm := range all {
		if cpusOverlap(vm.VCPUCPUs, cpus) ||
			cpusOverlap(vm.EmulatorCPUs, cpus) && !hasDedicatedPins(cores, vm.VCPUCPUs, vm.EmulatorCPUs) {
			names = append(names, vm.Name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// checkDedicatedOverlap refuses a normal pinning range on cores that belong to
// another, socket-dedicated VM. Other overlaps are allowed.
func checkDedicatedOverlap(vmName string, config CPUPinningConfig, sockets []CPUSocket, all []vmCPUPins) error {
	socket, err := getSocketByID(sockets, config.SocketID)
	if err != nil {
		return err
	}
	selected := coreCPUs(GetPhysicalCores(socket)[config.RangeStart : config.RangeEnd+1])
	cores := mapCPUsToCores(sockets)
	for _, vm := range all {
		if vm.Name != vmName && hasDedicatedPins(cores, vm.VCPUCPUs, vm.EmulatorCPUs) && cpusOverlap(vm.VCPUCPUs, selected) {
			return fmt.Errorf("the selected cores on socket %d are dedicated to vm %q; choose other cores or remove its CPU pinning first", config.SocketID, vm.Name)
		}
	}
	return nil
}

// dedicatedMemoryNodeset returns the nodes to bind the VM memory to, or "" when
// the host does not split memory per socket.
func dedicatedMemoryNodeset(xmlDesc string, sockets []CPUSocket, socketID int, nodes []numaNode) (string, error) {
	status, bySocket := numaLayout(sockets, nodes)
	if status != numaStatusAvailable {
		return "", nil
	}
	_, memoryMB, err := definedResourcesFromDomainXML(xmlDesc)
	if err != nil {
		return "", fmt.Errorf("read vm memory size: %w", err)
	}
	if memoryMB <= 0 {
		return "", fmt.Errorf("vm memory size not found in domain xml")
	}
	var ids []int
	var totalKB int64
	for _, node := range bySocket[socketID] {
		ids = append(ids, node.ID)
		totalKB += node.TotalKB
	}
	if (int64(memoryMB)+dedicateHostReserveMB)*1024 > totalKB {
		return "", fmt.Errorf("vm memory (%d MB) plus %d MB for the host does not fit in the %d MB of socket %d; reduce the VM memory",
			memoryMB, dedicateHostReserveMB, totalKB/1024, socketID)
	}
	return compressCPUList(ids), nil
}

func rewriteDedicatedSocketInDomainXML(xmlDesc string, plan *cpupinningPlan, nodeset string) (string, error) {
	updatedXML, err := rewriteCPUPinningPlanInDomainXML(xmlDesc, plan)
	if err != nil {
		return "", err
	}
	return replaceNumatune(updatedXML, nodeset), nil
}

// DedicateSocket gives a shut-off VM every isolated core of a socket and, when
// the host splits memory per socket, binds the VM memory to that socket.
func DedicateSocket(vmName string, socketID int) error {
	vmName = strings.TrimSpace(vmName)
	if vmName == "" {
		return fmt.Errorf("vm name is empty")
	}
	pinningMu.Lock()
	defer pinningMu.Unlock()

	sockets, err := GetCPUSockets()
	if err != nil {
		return fmt.Errorf("get cpu topology: %w", err)
	}
	socket, err := getSocketByID(sockets, socketID)
	if err != nil {
		return err
	}
	isolation, err := GetHostCoreIsolation()
	if err != nil {
		return fmt.Errorf("get core isolation: %w", err)
	}
	if reason := dedicateBlockedReason(sockets, socket, isolation.ActiveCPUs, isolation.RebootRequired); reason != "" {
		return errors.New(reason)
	}
	plan, err := buildDedicatedSocketPlan(sockets, socket, isolation.ActiveCPUs)
	if err != nil {
		return err
	}
	nodes, err := readNUMANodes(sysNUMANodeRoot)
	if err != nil {
		return err
	}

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
		return fmt.Errorf("vm %q must be shut off before dedicating a socket", vmName)
	}

	all, err := listVMCPUPins(conn)
	if err != nil {
		return fmt.Errorf("check cpu pinning of other vms: %w", err)
	}
	all = slices.DeleteFunc(all, func(vm vmCPUPins) bool { return vm.Name == vmName })
	if names := vmsPinnedTo(sockets, all, collectAllCPUs(plan.GuestPins)); len(names) > 0 {
		return fmt.Errorf("isolated cores of socket %d are already pinned to: %s; remove their CPU pinning first", socketID, strings.Join(names, ", "))
	}

	xmlDesc, err := getDomainDefinitionXML(dom)
	if err != nil {
		return err
	}
	nodeset, err := dedicatedMemoryNodeset(xmlDesc, sockets, socketID, nodes)
	if err != nil {
		return err
	}
	updatedXML, err := rewriteDedicatedSocketInDomainXML(xmlDesc, plan, nodeset)
	if err != nil {
		return err
	}
	newDom, err := conn.DomainDefineXML(updatedXML)
	if err != nil {
		return fmt.Errorf("define xml: %w", err)
	}
	defer newDom.Free()

	logger.Debugf("cpu_pinning: dedicated socket %d to vm %q (%d vcpus, memory nodes %q)", socketID, vmName, len(plan.GuestPins), nodeset)
	return nil
}

// socketUsage is the live state GetCPUTopology adds to the CPU layout.
type socketUsage struct {
	NUMAStatus     string
	NodesBySocket  map[int][]numaNode
	ActiveCPUs     []int
	RebootRequired bool
	VMs            []vmCPUPins
	Err            error // first thing that could not be read
}

// readSocketUsage never fails: the CPU layout stays useful when part of the
// live state cannot be read, and blockedReason reports the problem.
func readSocketUsage(sockets []CPUSocket) socketUsage {
	var usage socketUsage
	fail := func(what string, err error) {
		logger.Warnf("cpu_pinning: %s: %v", what, err)
		if usage.Err == nil {
			usage.Err = fmt.Errorf("%s: %w", what, err)
		}
	}

	nodes, err := readNUMANodes(sysNUMANodeRoot)
	if err != nil {
		fail("cannot read NUMA nodes", err)
	}
	usage.NUMAStatus, usage.NodesBySocket = numaLayout(sockets, nodes)

	if usage.ActiveCPUs, err = getActiveIsolatedCPUs(); err != nil {
		fail("cannot read active core isolation", err)
	}
	if len(sockets) > 1 { // only dedicating needs the slower configured state
		if isolation, err := GetHostCoreIsolation(); err != nil {
			fail("cannot read core isolation", err)
		} else {
			usage.RebootRequired = isolation.RebootRequired
		}
	}

	conn, err := libvirt.NewConnect("qemu:///system")
	if err != nil {
		fail("cannot connect to libvirt", err)
		return usage
	}
	defer conn.Close()
	if usage.VMs, err = listVMCPUPins(conn); err != nil {
		fail("cannot read cpu pinning of vms", err)
	}
	return usage
}

func (u socketUsage) pinnedVMs(sockets []CPUSocket, socket CPUSocket) []string {
	return vmsPinnedTo(sockets, u.VMs, coreCPUs(isolatedCores(socket, u.ActiveCPUs)))
}

func (u socketUsage) blockedReason(sockets []CPUSocket, socket CPUSocket) string {
	if len(sockets) > 1 && u.Err != nil {
		return u.Err.Error()
	}
	return dedicateBlockedReason(sockets, socket, u.ActiveCPUs, u.RebootRequired)
}
