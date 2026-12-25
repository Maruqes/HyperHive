package virsh

import (
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// smtMachine numbers CPUs like Linux on Intel: first threads of all cores,
// socket by socket, then the second threads in the same order.
func smtMachine(coresPerSocket ...int) []CPUSocket {
	total := 0
	for _, n := range coresPerSocket {
		total += n
	}
	var sockets []CPUSocket
	cpu := 0
	for id, n := range coresPerSocket {
		sock := CPUSocket{SocketID: id}
		for range n {
			sibs := []int{cpu, cpu + total}
			sock.CPUs = append(sock.CPUs, CPUInfo{CPUID: cpu, Siblings: sibs}, CPUInfo{CPUID: cpu + total, Siblings: sibs})
			cpu++
		}
		sockets = append(sockets, sock)
	}
	return sockets
}

func intRange(from, to int) []int {
	var out []int
	for i := from; i <= to; i++ {
		out = append(out, i)
	}
	return out
}

func mustCPUs(t *testing.T, list string) []int {
	t.Helper()
	cpus, err := expandCPUList(list)
	if err != nil {
		t.Fatal(err)
	}
	return cpus
}

func TestHostIsolationLimits(t *testing.T) {
	tests := []struct {
		name      string
		sockets   []CPUSocket
		total     int
		perSocket []int
	}{
		{"1x1", smtMachine(1), 0, []int{0}},
		{"1x2", smtMachine(2), 1, []int{1}},
		{"1x4", smtMachine(4), 3, []int{3}},
		{"2x14", smtMachine(14, 14), 21, []int{13, 14}},
		{"2x20", smtMachine(20, 20), 30, []int{19, 20}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := maxIsolatableHostCores(tt.sockets); got != tt.total {
				t.Errorf("total = %d, want %d", got, tt.total)
			}
			for i, state := range buildHostCoreIsolationSocketStates(tt.sockets, nil) {
				if state.MaxIsolatableCores != tt.perSocket[i] {
					t.Errorf("socket %d max = %d, want %d", i, state.MaxIsolatableCores, tt.perSocket[i])
				}
				if hasReserved := slices.Equal(state.ReservedCoreIndices, []int{0}); hasReserved != (i == 0) {
					t.Errorf("socket %d reserved = %v", i, state.ReservedCoreIndices)
				}
			}
		})
	}
}

func TestHostIsolationValidation(t *testing.T) {
	sel := func(id int, cores []int) HostCoreIsolationSocketSelection {
		return HostCoreIsolationSocketSelection{SocketID: id, CoreIndices: cores}
	}
	tests := []struct {
		name    string
		sockets []CPUSocket
		sel     []HostCoreIsolationSocketSelection
		want    string
		wantErr string
	}{
		{"whole second socket", smtMachine(14, 14), []HostCoreIsolationSocketSelection{sel(1, intRange(0, 13))}, "14-27,42-55", ""},
		{"at the limit", smtMachine(20, 20), []HostCoreIsolationSocketSelection{sel(0, intRange(10, 19)), sel(1, intRange(0, 19))}, "10-39,50-79", ""},
		{"over the limit", smtMachine(20, 20), []HostCoreIsolationSocketSelection{sel(0, intRange(9, 19)), sel(1, intRange(0, 19))}, "", "max allowed is 30"},
		{"core of CPU 0", smtMachine(20, 20), []HostCoreIsolationSocketSelection{sel(0, []int{0, 1})}, "", "holds CPU 0"},
		{"single socket", smtMachine(4), []HostCoreIsolationSocketSelection{sel(0, []int{1, 2, 3})}, "1-3,5-7", ""},
		{"single core", smtMachine(1), []HostCoreIsolationSocketSelection{sel(0, []int{0})}, "", "holds CPU 0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cpus, err := buildValidatedHostIsolationCPUSet(HostCoreIsolationRequest{Sockets: tt.sel}, tt.sockets)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || compressCPUList(cpus) != tt.want {
				t.Fatalf("got %q, %v; want %q", compressCPUList(cpus), err, tt.want)
			}
		})
	}
}

func TestDedicateBlockedReason(t *testing.T) {
	two := smtMachine(4, 4) // socket 1 = CPUs 4-7,12-15
	tests := []struct {
		name    string
		sockets []CPUSocket
		socket  int
		active  string
		reboot  bool
		want    string
	}{
		{"ok", two, 1, "4-7,12-15", false, ""},
		{"one socket", smtMachine(4), 0, "1-3,5-7", false, "at least 2"},
		{"nothing isolated there", two, 0, "4-7,12-15", false, "no isolated cores"},
		{"only half a core isolated", two, 0, "1", false, "no isolated cores"},
		{"reboot pending", two, 1, "4-7,12-15", true, "reboot"},
		{"old isolation with CPU 0", two, 0, "0-1,8-9", false, "CPU 0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := dedicateBlockedReason(tt.sockets, tt.sockets[tt.socket], mustCPUs(t, tt.active), tt.reboot)
			if (tt.want == "") != (got == "") || !strings.Contains(got, tt.want) {
				t.Fatalf("reason = %q, want %q", got, tt.want)
			}
		})
	}
	usage := socketUsage{ActiveCPUs: mustCPUs(t, "4-7,12-15"), Err: fmt.Errorf("libvirt is down")}
	if got := usage.blockedReason(two, two[1]); got != "libvirt is down" {
		t.Fatalf("read failure reason = %q", got)
	}
}

func TestBuildDedicatedSocketPlan(t *testing.T) {
	sockets := smtMachine(20, 20)

	plan, err := buildDedicatedSocketPlan(sockets, sockets[0], mustCPUs(t, "1-19,41-59"))
	if err != nil {
		t.Fatal(err)
	}
	if plan.GuestPhysicalCores != 19 || plan.ThreadsPerCore != 2 || len(plan.GuestPins) != 38 {
		t.Fatalf("socket 0 plan = %+v", plan)
	}
	if got := formatCPUSet(plan.EmulatorCPUs); got != "0,20-40,60-79" {
		t.Fatalf("socket 0 emulator = %q", got)
	}
	for i := 0; i < len(plan.GuestPins); i += 2 {
		a, b := plan.GuestPins[i], plan.GuestPins[i+1]
		if a.VCPU != i || b.VCPU != i+1 || mustCPUs(t, b.CPUSet)[0]-mustCPUs(t, a.CPUSet)[0] != 40 {
			t.Fatalf("vCPUs %d and %d are not SMT siblings: %+v %+v", i, i+1, a, b)
		}
	}

	plan, err = buildDedicatedSocketPlan(sockets, sockets[1], mustCPUs(t, "20-39,60-79"))
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.GuestPins) != 40 || formatCPUSet(plan.EmulatorCPUs) != "0-19,40-59" {
		t.Fatalf("socket 1 plan = %+v", plan)
	}

	noSMT := []CPUSocket{
		{SocketID: 0, CPUs: []CPUInfo{{0, []int{0}}, {1, []int{1}}}},
		{SocketID: 1, CPUs: []CPUInfo{{2, []int{2}}, {3, []int{3}}}},
	}
	plan, err = buildDedicatedSocketPlan(noSMT, noSMT[1], []int{2, 3})
	if err != nil || plan.GuestPhysicalCores != 2 || plan.ThreadsPerCore != 1 || len(plan.GuestPins) != 2 {
		t.Fatalf("plan without SMT = %+v, %v", plan, err)
	}

	offlineSibling := smtMachine(2, 2)
	offlineSibling[1].CPUs = []CPUInfo{{2, []int{2, 6}}, {6, []int{2, 6}}, {3, []int{3}}}
	plan, err = buildDedicatedSocketPlan(offlineSibling, offlineSibling[1], []int{2, 3, 6})
	if err != nil || plan.GuestPhysicalCores != 3 || plan.ThreadsPerCore != 1 || len(plan.GuestPins) != 3 {
		t.Fatalf("plan with an offline sibling = %+v, %v", plan, err)
	}
}

// Every range normal pinning can write must stay outside the dedicated rule.
func TestNormalPinningIsNeverDedicated(t *testing.T) {
	sockets := smtMachine(8, 8)
	cores := mapCPUsToCores(sockets)
	for socketID := range sockets {
		for start := range 8 {
			for end := start; end < 8; end++ {
				for _, ht := range []bool{false, true} {
					config := CPUPinningConfig{SocketID: socketID, RangeStart: start, RangeEnd: end, HyperThreading: ht}
					plan, err := buildCPUPinningPlan(config, sockets)
					if err != nil {
						t.Fatal(err)
					}
					cpus := collectAllCPUs(plan.GuestPins)
					if hasDedicatedPins(cores, cpus, plan.EmulatorCPUs) {
						t.Fatalf("%+v looks dedicated", config)
					}
					// Even when isolation happens to match the vCPU cores.
					if ownsIsolatedSocket(sockets, cpus, plan.EmulatorCPUs, cpus) {
						t.Fatalf("%+v owns an isolated socket", config)
					}
					domainXML, err := rewriteCPUPinningPlanInDomainXML(testDomainXMLWithIOThreads(), plan)
					if err != nil {
						t.Fatal(err)
					}
					got, err := parseCPUPinningFromXML(domainXML, sockets, nil)
					if err != nil || got.SocketID != socketID || got.RangeStart != start || got.RangeEnd != end {
						t.Fatalf("%+v reported as socket %d cores %d-%d, %v", config, got.SocketID, got.RangeStart, got.RangeEnd, err)
					}
				}
			}
		}
	}
}

func dedicatedXML(t *testing.T, base string, sockets []CPUSocket, socketID int, active, nodeset string) string {
	t.Helper()
	plan, err := buildDedicatedSocketPlan(sockets, sockets[socketID], mustCPUs(t, active))
	if err != nil {
		t.Fatal(err)
	}
	out, err := rewriteDedicatedSocketInDomainXML(base, plan, nodeset)
	if err != nil {
		t.Fatal(err)
	}
	var any struct{}
	if err := xml.Unmarshal([]byte(out), &any); err != nil {
		t.Fatalf("invalid XML: %v\n%s", err, out)
	}
	return out
}

func TestDedicatedPinningRoundTrip(t *testing.T) {
	sockets := smtMachine(4, 4)
	tests := []struct {
		name       string
		socket     int
		active     string
		start, end int
	}{
		{"whole socket 1", 1, "4-7,12-15", 0, 3},
		{"socket 0 without its first core", 0, "1-3,9-11", 1, 3},
		// The host keeps cores of socket 0 only, so the emulator is on the VM's own socket.
		{"emulator on the same socket", 0, "2-7,10-15", 2, 3},
		{"cores with a gap", 0, "1,3,9,11", 1, 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			domainXML := dedicatedXML(t, testDomainXMLWithIOThreads(), sockets, tt.socket, tt.active, "1")
			got, err := parseCPUPinningFromXML(domainXML, sockets, mustCPUs(t, tt.active))
			if err != nil {
				t.Fatal(err)
			}
			if !got.SocketDedicated || got.SocketID != tt.socket || got.RangeStart != tt.start || got.RangeEnd != tt.end || got.MemoryNodeset != "1" || !got.HyperThreading {
				t.Fatalf("got %+v", got)
			}

			// After isolation changes it no longer owns the isolated socket, but stays protected.
			got, err = parseCPUPinningFromXML(domainXML, sockets, nil)
			if err != nil || got.SocketDedicated || got.SocketID != tt.socket {
				t.Fatalf("without isolation: %+v, %v", got, err)
			}
			pins, err := parseVMCPUPins("vm", domainXML)
			if err != nil || !hasDedicatedPins(mapCPUsToCores(sockets), pins.VCPUCPUs, pins.EmulatorCPUs) {
				t.Fatalf("pins %+v are not protected, %v", pins, err)
			}
		})
	}
}

func TestPinningOverlap(t *testing.T) {
	sockets := smtMachine(8, 8)
	dedicated, err := parseVMCPUPins("big", dedicatedXML(t, testDomainXMLWithIOThreads(), sockets, 1, "8-15,24-31", ""))
	if err != nil {
		t.Fatal(err)
	}
	normalXML, err := rewriteCPUPinningInDomainXML(testDomainXMLWithIOThreads(), CPUPinningConfig{SocketID: 0, RangeStart: 2, RangeEnd: 6}, sockets)
	if err != nil {
		t.Fatal(err)
	}
	normal, err := parseVMCPUPins("small", normalXML)
	if err != nil {
		t.Fatal(err)
	}
	all := []vmCPUPins{dedicated, normal, normal}

	check := func(vm string, socket int) error {
		return checkDedicatedOverlap(vm, CPUPinningConfig{SocketID: socket, RangeStart: 2, RangeEnd: 3}, sockets, all)
	}
	if err := check("new", 1); err == nil || !strings.Contains(err.Error(), `"big"`) {
		t.Errorf("overlap with a dedicated VM: %v", err)
	}
	if err := check("big", 1); err != nil {
		t.Errorf("the dedicated VM itself: %v", err)
	}
	if err := check("new", 0); err != nil {
		t.Errorf("overlap with a normal VM: %v", err)
	}
	if got := vmsPinnedTo(sockets, all, []int{2, 8}); !slices.Equal(got, []string{"big", "small"}) {
		t.Errorf("pinned VMs = %v", got)
	}
	// A normal VM's emulator core counts: the socket would not be exclusive.
	if got := vmsPinnedTo(sockets, all, []int{6}); len(got) == 0 {
		t.Error("emulator core of a normal VM ignored")
	}
}

// Isolating socket 1 after dedicating socket 0 leaves the first VM's emulator on
// socket 1. It must not block that socket, and the first VM must be refreshable.
func TestDedicatedAfterIsolationGrows(t *testing.T) {
	sockets := smtMachine(20, 20)
	before := mustCPUs(t, "10-19,50-59")
	after := mustCPUs(t, "10-39,50-79")
	plan, err := buildDedicatedSocketPlan(sockets, sockets[0], before)
	if err != nil {
		t.Fatal(err)
	}
	win11 := vmCPUPins{Name: "win11", VCPUCPUs: collectAllCPUs(plan.GuestPins), EmulatorCPUs: plan.EmulatorCPUs}
	if !ownsIsolatedSocket(sockets, win11.VCPUCPUs, win11.EmulatorCPUs, before) {
		t.Error("not reported as dedicated before isolation grows")
	}
	if ownsIsolatedSocket(sockets, win11.VCPUCPUs, win11.EmulatorCPUs, after) {
		t.Error("stale emulator pins still reported as dedicated")
	}
	if got := vmsPinnedTo(sockets, []vmCPUPins{win11}, mustCPUs(t, "20-39,60-79")); len(got) != 0 {
		t.Errorf("stale emulator pins block socket 1: %v", got)
	}
	if err := checkDedicatedOverlap("new", CPUPinningConfig{RangeStart: 10, RangeEnd: 12, SocketID: 0}, sockets, []vmCPUPins{win11}); err == nil {
		t.Error("dedicated cores lost their protection")
	}
}

func TestParseVMCPUPins(t *testing.T) {
	tests := []struct {
		name, xml, want string
		wantErr         bool
	}{
		{"unpinned", `<domain><vcpu>4</vcpu></domain>`, "", false},
		{"vcpu cpuset", `<domain><vcpu cpuset='4-5'>4</vcpu></domain>`, "4-5", false},
		{"vcpu cpuset for the rest", `<domain><vcpu cpuset='4-5'>2</vcpu><cputune><vcpupin vcpu='0' cpuset='9'/></cputune></domain>`, "4-5,9", false},
		{"vcpu cpuset unused", `<domain><vcpu cpuset='4-5'>1</vcpu><cputune><vcpupin vcpu='0' cpuset='9'/></cputune></domain>`, "9", false},
		{"bad cpuset", `<domain><cputune><vcpupin vcpu='0' cpuset='x'/></cputune></domain>`, "", true},
		{"bad xml", `<domain>`, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pins, err := parseVMCPUPins("vm", tt.xml)
			if (err != nil) != tt.wantErr || compressCPUList(pins.VCPUCPUs) != tt.want {
				t.Fatalf("got %v, %v", pins, err)
			}
		})
	}
}

func TestNumatuneRewrite(t *testing.T) {
	sockets := smtMachine(4, 4)
	withNumatune := func(numatune string) string {
		return strings.Replace(testDomainXMLWithIOThreads(), "  <cpu ", "  "+numatune+"\n  <cpu ", 1)
	}
	const (
		managed   = "<numatune>\n    <memory mode='strict' nodeset='0'/>\n  </numatune>"
		preferred = "<numatune>\n    <memory mode='preferred' nodeset='0'/>\n  </numatune>"
		memnode   = "<numatune>\n    <memory mode='strict' nodeset='0'/>\n    <memnode cellid='0' mode='strict' nodeset='0'/>\n  </numatune>"
	)

	for _, old := range []string{"", managed, preferred, memnode, "<numatune/>"} {
		for _, nodeset := range []string{"", "1"} {
			got := dedicatedXML(t, withNumatune(old), sockets, 1, "4-7,12-15", nodeset)
			want := 0
			if nodeset != "" {
				want = 1
			}
			if strings.Count(got, "<numatune") != want || strings.Contains(got, "memnode") || strings.Contains(got, "nodeset='0'") {
				t.Fatalf("dedicate with nodeset %q over %q:\n%s", nodeset, old, got)
			}
			if want == 1 && !strings.Contains(got, "<memory mode='strict' nodeset='1'/>") {
				t.Fatalf("binding missing:\n%s", got)
			}
			if !strings.Contains(got, "<memory unit='KiB'>1048576</memory>") || !strings.Contains(got, "<topology sockets='1' cores='4' threads='2'/>") {
				t.Fatalf("rest of the domain changed:\n%s", got)
			}
		}
	}

	dedicated := dedicatedXML(t, testDomainXMLWithIOThreads(), sockets, 1, "4-7,12-15", "1")
	normal, err := rewriteCPUPinningInDomainXML(dedicated, CPUPinningConfig{RangeEnd: 1}, sockets)
	if err != nil || strings.Contains(normal, "numatune") {
		t.Fatalf("normal pinning kept the binding: %v\n%s", err, normal)
	}
	if removed := removeCPUPinningFromDomainXML(dedicated); strings.Contains(removed, "numatune") || strings.Contains(removed, "cputune") {
		t.Fatalf("removal left tuning:\n%s", removed)
	}
	// Also without cputune, and without touching the CPU topology.
	if removed := removeCPUPinningFromDomainXML(withNumatune(managed)); strings.Contains(removed, "numatune") || !strings.Contains(removed, "cores='2' threads='1'") {
		t.Fatalf("leftover binding:\n%s", removed)
	}
	for _, user := range []string{preferred, memnode} {
		in := withNumatune(user)
		if removeCPUPinningFromDomainXML(in) != in {
			t.Fatalf("user numatune changed: %s", user)
		}
	}
}

type fakeNode struct {
	cpus              string
	totalMB, freeMB   int64
	freeHugepages2048 int64
}

func writeFakeNodes(t *testing.T, nodes map[int]fakeNode) string {
	t.Helper()
	root := t.TempDir()
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, "online"), "0\n")
	for id, n := range nodes {
		dir := filepath.Join(root, fmt.Sprintf("node%d", id))
		write(filepath.Join(dir, "cpulist"), n.cpus+"\n")
		write(filepath.Join(dir, "meminfo"), fmt.Sprintf("Node %d MemTotal: %d kB\nNode %d MemFree: %d kB\nNode %d HugePages_Free: 0\n", id, n.totalMB*1024, id, n.freeMB*1024, id))
		write(filepath.Join(dir, "hugepages", "hugepages-2048kB", "free_hugepages"), fmt.Sprintln(n.freeHugepages2048))
	}
	return root
}

func TestNUMALayout(t *testing.T) {
	two := smtMachine(4, 4) // socket 0 = 0-3,8-11, socket 1 = 4-7,12-15
	tests := []struct {
		name    string
		sockets []CPUSocket
		nodes   map[int]fakeNode
		status  string
		socket1 []int
	}{
		{"one socket", smtMachine(4), map[int]fakeNode{0: {cpus: "0-7", totalMB: 1}}, numaStatusNotNeeded, nil},
		{"one node per socket", two, map[int]fakeNode{0: {cpus: "0-3,8-11", totalMB: 1}, 1: {cpus: "4-7,12-15", totalMB: 1}}, numaStatusAvailable, []int{1}},
		{"cluster on die", two, map[int]fakeNode{
			0: {cpus: "0-1,8-9", totalMB: 1}, 1: {cpus: "2-3,10-11", totalMB: 1},
			2: {cpus: "4-5,12-13", totalMB: 1}, 10: {cpus: "6-7,14-15", totalMB: 1},
		}, numaStatusAvailable, []int{2, 10}},
		{"interleaved in BIOS", two, map[int]fakeNode{0: {cpus: "0-15", totalMB: 1}}, numaStatusOff, nil},
		{"socket without memory", two, map[int]fakeNode{0: {cpus: "0-3,8-11", totalMB: 1}, 1: {cpus: "4-7,12-15"}}, numaStatusOff, nil},
		{"memory only node", two, map[int]fakeNode{0: {cpus: "0-3,8-11", totalMB: 1}, 1: {cpus: "4-7,12-15", totalMB: 1}, 2: {totalMB: 1}}, numaStatusAvailable, []int{1}},
		{"empty node on a socket", two, map[int]fakeNode{0: {cpus: "0-3,8-11", totalMB: 1}, 1: {cpus: "4-5,12-13", totalMB: 1}, 2: {cpus: "6-7,14-15"}}, numaStatusAvailable, []int{1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			nodes, err := readNUMANodes(writeFakeNodes(t, tt.nodes))
			if err != nil {
				t.Fatal(err)
			}
			status, bySocket := numaLayout(tt.sockets, nodes)
			var ids []int
			for _, n := range bySocket[1] {
				ids = append(ids, n.ID)
			}
			if status != tt.status || !slices.Equal(ids, tt.socket1) {
				t.Fatalf("got %s %v, want %s %v", status, ids, tt.status, tt.socket1)
			}
		})
	}

	nodes, err := readNUMANodes(filepath.Join(t.TempDir(), "missing"))
	if err != nil || nodes != nil {
		t.Fatalf("missing directory = %v, %v", nodes, err)
	}
	if status, _ := numaLayout(two, nodes); status != numaStatusOff {
		t.Fatalf("no nodes = %s", status)
	}
}

func TestParseNodeMeminfo(t *testing.T) {
	total, available := parseNodeMeminfo("Node 0 MemTotal: 1000 kB\nNode 0 MemFree: 100 kB\nNode 0 FilePages: 300 kB\nNode 0 Shmem: 50 kB\nNode 0 SReclaimable: 20 kB\n")
	if total != 1000 || available != 370 {
		t.Fatalf("got %d, %d", total, available)
	}
	if total, available = parseNodeMeminfo("Node 0 MemTotal: 1000 kB\nNode 0 MemFree: 100 kB\n"); total != 1000 || available != 100 {
		t.Fatalf("missing fields: got %d, %d", total, available)
	}
}

func TestReadCPUSockets(t *testing.T) {
	root := t.TempDir()
	for cpu, topo := range map[int][2]string{0: {"0", "0,2"}, 1: {"1", "1,3"}, 2: {"0", "0,2"}, 3: {"1", "1,3"}} {
		dir := filepath.Join(root, fmt.Sprintf("cpu%d", cpu), "topology")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for i, file := range []string{"physical_package_id", "thread_siblings_list"} {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(topo[i]+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	sockets, err := readCPUSockets(root)
	if err != nil || len(sockets) != 2 {
		t.Fatalf("got %v, %v", sockets, err)
	}
	if cores := GetPhysicalCores(sockets[1]); len(cores) != 1 || !slices.Equal(cores[0].Siblings, []int{1, 3}) {
		t.Fatalf("socket 1 cores = %v", cores)
	}
}

func TestDedicatedMemoryNodeset(t *testing.T) {
	sockets := smtMachine(4, 4)
	node := func(id int, cpus string, totalMB int64) numaNode {
		return numaNode{ID: id, CPUs: mustCPUs(t, cpus), TotalKB: totalMB * 1024}
	}
	cod := []numaNode{node(0, "0-3,8-11", 8192), node(2, "4-5,12-13", 4096), node(3, "6-7,14-15", 4096)}
	ram := func(unit string, n int) string {
		return fmt.Sprintf("<domain><memory unit='%s'>%d</memory><vcpu>1</vcpu></domain>", unit, n)
	}
	tests := []struct {
		name, xml string
		nodes     []numaNode
		want      string
		wantErr   bool
	}{
		{"fits exactly in both nodes", ram("MiB", 6144), cod, "2-3", false},
		{"one MB too many", ram("MiB", 6145), cod, "", true},
		{"KiB", ram("KiB", 6144*1024), cod, "2-3", false},
		{"GiB too big", ram("GiB", 7), cod, "", true},
		{"NUMA off ignores size", ram("GiB", 700), []numaNode{node(0, "0-15", 16384)}, "", false},
		{"no memory element", "<domain/>", cod, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := dedicatedMemoryNodeset(tt.xml, sockets, 1, tt.nodes)
			if got != tt.want || (err != nil) != tt.wantErr {
				t.Fatalf("got %q, %v", got, err)
			}
		})
	}
}

func TestCheckBoundMemory(t *testing.T) {
	bound := func(nodeset, extra string) string {
		return fmt.Sprintf("<domain><memory unit='MiB'>1000</memory>%s<numatune><memory mode='strict' nodeset='%s'/></numatune></domain>", extra, nodeset)
	}
	const huge = "<memoryBacking><hugepages/></memoryBacking>"
	root := writeFakeNodes(t, map[int]fakeNode{
		0: {cpus: "0-3", totalMB: 4000, freeMB: 3000},
		1: {cpus: "4-7", totalMB: 4000, freeMB: 600, freeHugepages2048: 500},
		2: {cpus: "8-11", totalMB: 4000, freeMB: 400},
		3: {cpus: "12-15"},
	})
	// 450 MB in 4 kB pages on node 1, 1000 MB in 2 MB pages on node 2.
	runDir, procRoot := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(runDir, "vm.pid"), []byte("77\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(procRoot, "77"), 0o755); err != nil {
		t.Fatal(err)
	}
	maps := "7f01 bind:1 anon=115200 dirty=115200 N0=9 N1=115200 kernelpagesize_kB=4\n" +
		"7f02 bind:2 file=/memfd:ram huge dirty=500 N2=500 kernelpagesize_kB=2048\n"
	if err := os.WriteFile(filepath.Join(procRoot, "77", "numa_maps"), []byte(maps), 0o644); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name, xml, runDir, wantErr string
	}{
		{"unbound", "<domain><memory unit='MiB'>999999</memory></domain>", "", ""},
		{"unbound with other mode", strings.Replace(bound("1", ""), "strict", "preferred", 1), "", ""},
		{"unreadable xml", "<domain>", "", ""},
		{"fits", bound("0", ""), "", ""},
		{"too little", bound("1", ""), "", "only 600 MB"},
		{"two nodes together", bound("1-2", ""), "", ""},
		{"restart credits held memory", bound("1", ""), runDir, ""},
		{"restart ignores hugepages for normal memory", bound("2", ""), runDir, "only 400 MB"},
		{"hugepages come from the pool", bound("1", huge), "", ""},
		{"hugepage pool empty", bound("0", huge), "", "hugepage memory"},
		{"restart credits held hugepages", bound("2", huge), runDir, ""},
		{"node gone", bound("5", ""), "", "BIOS"},
		{"node without memory", bound("3", ""), "", "BIOS"},
		{"restart without a readable process", bound("0", ""), t.TempDir(), "process id"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkBoundMemory("vm", tt.xml, root, tt.runDir, procRoot)
			if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}
