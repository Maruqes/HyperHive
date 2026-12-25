package virsh

import (
	"context"
	"strconv"

	"slave/env512"

	grpcVirsh "github.com/Maruqes/512SvMan/api/proto/virsh"
)

type SlaveVirshService struct {
	grpcVirsh.UnimplementedSlaveVirshServiceServer
}

func (s *SlaveVirshService) GetCpuFeatures(ctx context.Context, e *grpcVirsh.Empty) (*grpcVirsh.GetCpuFeaturesResponse, error) {
	cpuFeatures, err := GetCpuFeatures()
	if err != nil {
		return nil, err
	}
	return &grpcVirsh.GetCpuFeaturesResponse{Features: cpuFeatures}, nil
}

func (s *SlaveVirshService) GetCPUXML(ctx context.Context, e *grpcVirsh.Empty) (*grpcVirsh.CPUXMLResponse, error) {
	cpuXML, err := GetHostCPUXML()
	if err != nil {
		return nil, err
	}
	return &grpcVirsh.CPUXMLResponse{CpuXML: cpuXML}, nil
}

func (s *SlaveVirshService) GetVMCPUXml(ctx context.Context, e *grpcVirsh.GetVmByNameRequest) (*grpcVirsh.CPUXMLResponse, error) {
	xml, err := GetVmCPUXML(e.Name)
	if err != nil {
		return nil, err
	}
	return &grpcVirsh.CPUXMLResponse{CpuXML: xml}, nil
}

func (s *SlaveVirshService) GetVMXml(ctx context.Context, e *grpcVirsh.GetVmByNameRequest) (*grpcVirsh.VMXMLResponse, error) {
	xml, err := GetVMXML(e.Name)
	if err != nil {
		return nil, err
	}
	return &grpcVirsh.VMXMLResponse{VmXML: xml}, nil
}

func (s *SlaveVirshService) CreateVm(ctx context.Context, req *grpcVirsh.CreateVmRequest) (*grpcVirsh.OkResponse, error) {
	params := CreateVMCustomCPUOptions{
		ConnURI:        "qemu:///system",
		Name:           req.Name,
		MemoryMB:       int(req.Memory),
		VCPUs:          int(req.Vcpu),
		DiskFolder:     req.DiskFolder,
		DiskPath:       req.DiskPath,
		DiskSizeGB:     int(req.DiskSizeGB),
		ISOPath:        req.IsoPath,
		Network:        req.Network,
		GraphicsListen: "0.0.0.0",
		VNCPassword:    req.VncPassword,
		CPUXml:         req.CpuXml,
		IsWindows:      req.IsWindows,
		VirtioISOPath:  env512.VirtioISOPath,
	}
	_, err := CreateVMCustomCPU(params)
	if err != nil {
		return nil, err
	}

	return &grpcVirsh.OkResponse{Ok: true}, nil
}

func (s *SlaveVirshService) MigrateVM(ctx context.Context, e *grpcVirsh.MigrateVmRequest) (*grpcVirsh.OkResponse, error) {
	opts := MigrateOptions{
		ConnURI: "qemu:///system",
		Name:    e.Name,
		DestURI: "qemu+ssh://root@" + e.SlaveIp + ":22/system",
		Live:    e.Live,
		SSH: SSHOptions{
			IdentityFile:       "/root/.ssh/id_rsa_512svman",
			SkipHostKeyCheck:   true,
			UserKnownHostsFile: "/dev/null",
		},
		Timeout: e.TimeoutSeconds,
	}
	err := MigrateVM(opts, ctx)
	if err != nil {
		return nil, err
	}
	return &grpcVirsh.OkResponse{}, nil
}

func (s *SlaveVirshService) ColdMigrateVm(ctx context.Context, e *grpcVirsh.ColdMigrationRequest) (*grpcVirsh.OkResponse, error) {
	opts := ColdMigrationInfo{
		VmName:      e.VmName,
		DiskPath:    e.DiskPath,
		Memory:      e.Memory,
		VCpus:       e.VCpus,
		Network:     e.Network,
		VNCPassword: e.VncPassword,
		CpuXML:      e.CpuXML,
		Live:        e.Live,
	}
	err := MigrateColdWin(opts)
	if err != nil {
		return nil, err
	}
	return &grpcVirsh.OkResponse{}, nil
}

func (s *SlaveVirshService) UpdateVMCPUXml(ctx context.Context, e *grpcVirsh.UpdateVMCPUXmlRequest) (*grpcVirsh.OkResponse, error) {
	err := UpdateVMCPUXml(e.Name, e.CpuXML)
	if err != nil {
		return nil, err
	}
	return &grpcVirsh.OkResponse{}, nil
}

func (s *SlaveVirshService) UpdateVMXml(ctx context.Context, e *grpcVirsh.UpdateVMXmlRequest) (*grpcVirsh.OkResponse, error) {
	err := UpdateVMXml(e.Name, e.VmXML)
	if err != nil {
		return nil, err
	}
	return &grpcVirsh.OkResponse{}, nil
}

func (s *SlaveVirshService) AttachExternalDisk(ctx context.Context, req *grpcVirsh.ExternalDiskRequest) (*grpcVirsh.ExternalDiskResponse, error) {
	targetDev, err := AttachExternalDisk(req.VmName, req.DiskPath, req.Format)
	if err != nil {
		return nil, err
	}
	return &grpcVirsh.ExternalDiskResponse{Ok: true, TargetDev: targetDev}, nil
}

func (s *SlaveVirshService) DetachExternalDisk(ctx context.Context, req *grpcVirsh.ExternalDiskRequest) (*grpcVirsh.ExternalDiskResponse, error) {
	targetDev, err := DetachExternalDisk(req.VmName, req.DiskPath)
	if err != nil {
		return nil, err
	}
	return &grpcVirsh.ExternalDiskResponse{Ok: true, TargetDev: targetDev}, nil
}

func (s *SlaveVirshService) GetAllVms(ctx context.Context, e *grpcVirsh.Empty) (*grpcVirsh.GetAllVmsResponse, error) {
	vms, warnings, err := GetAllVMs()
	if err != nil {
		return nil, err
	}
	return &grpcVirsh.GetAllVmsResponse{Vms: vms, Warnings: warnings}, nil
}

func (s *SlaveVirshService) GetVmByName(ctx context.Context, req *grpcVirsh.GetVmByNameRequest) (*grpcVirsh.Vm, error) {
	vm, err := GetVMByName(req.Name)
	if err != nil {
		return nil, err
	}
	return vm, nil
}

func (s *SlaveVirshService) ShutdownVM(ctx context.Context, req *grpcVirsh.Vm) (*grpcVirsh.OkResponse, error) {
	if err := ShutdownVM(req.Name); err != nil {
		return nil, err
	}
	return &grpcVirsh.OkResponse{Ok: true}, nil
}
func (s *SlaveVirshService) StartVM(ctx context.Context, req *grpcVirsh.Vm) (*grpcVirsh.OkResponse, error) {
	if err := StartVM(req.Name); err != nil {
		return nil, err
	}
	return &grpcVirsh.OkResponse{Ok: true}, nil
}

func (s *SlaveVirshService) RemoveVM(ctx context.Context, req *grpcVirsh.Vm) (*grpcVirsh.OkResponse, error) {
	if err := RemoveVM(req.Name); err != nil {
		return nil, err
	}
	return &grpcVirsh.OkResponse{Ok: true}, nil
}

func (s *SlaveVirshService) UndefineVM(ctx context.Context, req *grpcVirsh.Vm) (*grpcVirsh.OkResponse, error) {
	if err := UndefineVm(req.Name); err != nil {
		return nil, err
	}
	return &grpcVirsh.OkResponse{Ok: true}, nil
}

func (s *SlaveVirshService) ForceShutdownVM(ctx context.Context, req *grpcVirsh.Vm) (*grpcVirsh.OkResponse, error) {
	if err := ForceShutdownVM(req.Name); err != nil {
		return nil, err
	}
	return &grpcVirsh.OkResponse{Ok: true}, nil
}

func (s *SlaveVirshService) RestartVM(ctx context.Context, req *grpcVirsh.Vm) (*grpcVirsh.OkResponse, error) {
	if err := RestartVM(req.Name); err != nil {
		return nil, err
	}
	return &grpcVirsh.OkResponse{Ok: true}, nil
}

func (s *SlaveVirshService) EditVmResources(ctx context.Context, req *grpcVirsh.Vm) (*grpcVirsh.OkResponse, error) {
	if err := EditVm(req.Name, int(req.CpuCount), int(req.MemoryMB), int(req.DiskSizeGB)); err != nil {
		return nil, err
	}
	return &grpcVirsh.OkResponse{Ok: true}, nil
}

func (s *SlaveVirshService) ChangeNetwork(ctx context.Context, req *grpcVirsh.ChangeNetworkReq) (*grpcVirsh.Empty, error) {
	if err := ChangeNetwork(req.VmName, req.NewNetwork); err != nil {
		return nil, err
	}
	return &grpcVirsh.Empty{}, nil
}

func (s *SlaveVirshService) ChangeVmPassword(ctx context.Context, req *grpcVirsh.ChangeVncPassword) (*grpcVirsh.Empty, error) {
	if err := ChangeVNCPassword(req.VmName, req.NewPassword); err != nil {
		return nil, err
	}
	return &grpcVirsh.Empty{}, nil
}

func (s *SlaveVirshService) AddSSHKey(ctx context.Context, req *grpcVirsh.AddSSHKeyRequest) (*grpcVirsh.OkResponse, error) {
	if err := AddSSHKey(req.VmName, req.SshKey); err != nil {
		return nil, err
	}
	return &grpcVirsh.OkResponse{Ok: true}, nil
}

func (s *SlaveVirshService) RemoveIsoFromVm(ctx context.Context, req *grpcVirsh.Vm) (*grpcVirsh.OkResponse, error) {
	if err := RemoveIsoFromVM(req.Name); err != nil {
		return nil, err
	}
	return &grpcVirsh.OkResponse{Ok: true}, nil
}

func (s *SlaveVirshService) PauseVM(ctx context.Context, req *grpcVirsh.Vm) (*grpcVirsh.OkResponse, error) {
	if err := PauseVM(req.Name); err != nil {
		return nil, err
	}
	return &grpcVirsh.OkResponse{Ok: true}, nil
}

func (s *SlaveVirshService) ResumeVM(ctx context.Context, req *grpcVirsh.Vm) (*grpcVirsh.OkResponse, error) {
	if err := ResumeVM(req.Name); err != nil {
		return nil, err
	}
	return &grpcVirsh.OkResponse{Ok: true}, nil
}

func (s *SlaveVirshService) FreezeDisk(ctx context.Context, req *grpcVirsh.Vm) (*grpcVirsh.OkResponse, error) {
	if err := FreezeDisk(req.Name); err != nil {
		return nil, err
	}
	return &grpcVirsh.OkResponse{Ok: true}, nil
}

func (s *SlaveVirshService) UnFreezeDisk(ctx context.Context, req *grpcVirsh.Vm) (*grpcVirsh.OkResponse, error) {
	if err := UnFreezeDisk(req.Name); err != nil {
		return nil, err
	}
	return &grpcVirsh.OkResponse{Ok: true}, nil
}

func (s *SlaveVirshService) ApplyCPUPinning(ctx context.Context, req *grpcVirsh.CPUPinningRequest) (*grpcVirsh.OkResponse, error) {
	config := CPUPinningConfig{
		RangeStart:     int(req.RangeStart),
		RangeEnd:       int(req.RangeEnd),
		HyperThreading: req.HyperThreading,
		SocketID:       int(req.SocketId),
	}
	if err := ApplyCPUPinning(req.VmName, config); err != nil {
		return nil, err
	}
	return &grpcVirsh.OkResponse{Ok: true}, nil
}

func (s *SlaveVirshService) DedicateSocket(ctx context.Context, req *grpcVirsh.DedicateSocketRequest) (*grpcVirsh.OkResponse, error) {
	if err := DedicateSocket(req.VmName, int(req.SocketId)); err != nil {
		return nil, err
	}
	return &grpcVirsh.OkResponse{Ok: true}, nil
}

func (s *SlaveVirshService) RemoveCPUPinning(ctx context.Context, req *grpcVirsh.GetVmByNameRequest) (*grpcVirsh.OkResponse, error) {
	if err := RemoveCPUPinning(req.Name); err != nil {
		return nil, err
	}
	return &grpcVirsh.OkResponse{Ok: true}, nil
}

func (s *SlaveVirshService) GetCPUPinning(ctx context.Context, req *grpcVirsh.GetVmByNameRequest) (*grpcVirsh.CPUPinningResponse, error) {
	result, err := GetCPUPinning(req.Name)
	if err != nil {
		return nil, err
	}

	// Build set of primary (real) CPU IDs from host topology
	primaryCPUs := make(map[int]bool)
	sockets, sockErr := GetCPUSockets()
	if sockErr == nil {
		for _, sock := range sockets {
			physCores := GetPhysicalCores(sock)
			for _, pc := range physCores {
				if len(pc.Siblings) > 0 {
					primaryCPUs[pc.Siblings[0]] = true // lowest sibling = real core
				}
			}
		}
	}

	var pinInfos []*grpcVirsh.CPUPinningInfo
	for _, p := range result.Pins {
		cpuID, _ := strconv.Atoi(p.CPUSet)
		isHT := !primaryCPUs[cpuID]
		pinInfos = append(pinInfos, &grpcVirsh.CPUPinningInfo{
			Vcpu:   int32(p.VCPU),
			Cpuset: p.CPUSet,
			IsHt:   isHT,
		})
	}

	return &grpcVirsh.CPUPinningResponse{
		HasPinning:     result.HasPinning,
		Pins:           pinInfos,
		HyperThreading: result.HyperThreading,
		RangeStart:     int32(result.RangeStart),
		RangeEnd:       int32(result.RangeEnd),
		SocketId:       int32(result.SocketID),
		EmulatorCpuset: result.EmulatorCPUSet,

		SocketDedicated: result.SocketDedicated,
		MemoryNodeset:   result.MemoryNodeset,
	}, nil
}

func (s *SlaveVirshService) GetCPUTopology(ctx context.Context, req *grpcVirsh.Empty) (*grpcVirsh.CPUTopologyResponse, error) {
	sockets, err := GetCPUSockets()
	if err != nil {
		return nil, err
	}

	usage := readSocketUsage(sockets)

	var socketInfos []*grpcVirsh.CPUSocketInfo
	for _, sock := range sockets {
		var coreInfos []*grpcVirsh.CPUCoreInfo
		// Deduplicate to physical cores
		physCores := GetPhysicalCores(sock)
		for _, pc := range physCores {
			siblings := make([]int32, len(pc.Siblings))
			for i, s := range pc.Siblings {
				siblings[i] = int32(s)
			}
			coreInfos = append(coreInfos, &grpcVirsh.CPUCoreInfo{
				CoreIndex:  int32(pc.CoreIndex),
				PhysicalId: int32(pc.PhysicalID),
				Siblings:   siblings,
			})
		}
		info := &grpcVirsh.CPUSocketInfo{
			SocketId:              int32(sock.SocketID),
			Cores:                 coreInfos,
			PinnedVms:             usage.pinnedVMs(sockets, sock),
			DedicateBlockedReason: usage.blockedReason(sockets, sock),
		}
		for _, core := range isolatedCores(sock, usage.ActiveCPUs) {
			info.IsolatedCoreIndices = append(info.IsolatedCoreIndices, int32(core.CoreIndex))
		}
		for _, node := range usage.NodesBySocket[sock.SocketID] {
			info.NumaNodes = append(info.NumaNodes, &grpcVirsh.NUMANodeInfo{
				NodeId:            int32(node.ID),
				TotalMemoryMb:     clampToInt32(node.TotalKB / 1024),
				AvailableMemoryMb: clampToInt32(node.AvailableKB / 1024),
			})
		}
		socketInfos = append(socketInfos, info)
	}

	return &grpcVirsh.CPUTopologyResponse{
		Sockets:    socketInfos,
		NumaStatus: usage.NUMAStatus,
	}, nil
}

func (s *SlaveVirshService) GetTunedAdmProfiles(ctx context.Context, req *grpcVirsh.Empty) (*grpcVirsh.TunedAdmProfilesResponse, error) {
	profiles, err := GetTunedAdmProfiles()
	if err != nil {
		return nil, err
	}

	grpcProfiles := make([]*grpcVirsh.TunedAdmProfileInfo, 0, len(profiles.Profiles))
	for _, p := range profiles.Profiles {
		grpcProfiles = append(grpcProfiles, &grpcVirsh.TunedAdmProfileInfo{
			Name:        p.Name,
			Description: p.Description,
			Active:      p.Active,
		})
	}

	return &grpcVirsh.TunedAdmProfilesResponse{
		Profiles:             grpcProfiles,
		CurrentActiveProfile: profiles.CurrentActiveProfile,
	}, nil
}

func (s *SlaveVirshService) SetTunedAdmProfile(ctx context.Context, req *grpcVirsh.SetTunedAdmProfileRequest) (*grpcVirsh.SetTunedAdmProfileResponse, error) {
	profiles, err := SetTunedAdmProfile(req.Profile)
	if err != nil {
		return nil, err
	}

	return &grpcVirsh.SetTunedAdmProfileResponse{
		Ok:                   true,
		Message:              "tuned-adm profile applied successfully",
		CurrentActiveProfile: profiles.CurrentActiveProfile,
	}, nil
}

func (s *SlaveVirshService) GetIrqBalanceState(ctx context.Context, req *grpcVirsh.Empty) (*grpcVirsh.IrqBalanceStateResponse, error) {
	state, err := GetIrqBalanceState()
	if err != nil {
		return nil, err
	}

	return &grpcVirsh.IrqBalanceStateResponse{
		Enabled:  state.Enabled,
		Active:   state.Active,
		UnitName: state.UnitName,
	}, nil
}

func (s *SlaveVirshService) SetIrqBalanceState(ctx context.Context, req *grpcVirsh.SetIrqBalanceStateRequest) (*grpcVirsh.SetIrqBalanceStateResponse, error) {
	state, err := SetIrqBalanceState(req.Enabled)
	if err != nil {
		return nil, err
	}

	msg := "irqbalance disabled"
	if req.Enabled {
		msg = "irqbalance enabled"
	}

	return &grpcVirsh.SetIrqBalanceStateResponse{
		Ok:       true,
		Message:  msg,
		Enabled:  state.Enabled,
		Active:   state.Active,
		UnitName: state.UnitName,
	}, nil
}

func (s *SlaveVirshService) GetHostCoreIsolation(ctx context.Context, req *grpcVirsh.Empty) (*grpcVirsh.HostCoreIsolationStateResponse, error) {
	state, err := GetHostCoreIsolation()
	if err != nil {
		return nil, err
	}
	return grpcHostCoreIsolationState(state), nil
}

func (s *SlaveVirshService) SetHostCoreIsolation(ctx context.Context, req *grpcVirsh.SetHostCoreIsolationRequest) (*grpcVirsh.HostCoreIsolationStateResponse, error) {
	var selections []HostCoreIsolationSocketSelection
	for _, s := range req.Sockets {
		coreIndices := make([]int, 0, len(s.CoreIndices))
		for _, idx := range s.CoreIndices {
			coreIndices = append(coreIndices, int(idx))
		}
		selections = append(selections, HostCoreIsolationSocketSelection{
			SocketID:    int(s.SocketId),
			CoreIndices: coreIndices,
		})
	}

	state, err := SetHostCoreIsolation(HostCoreIsolationRequest{Sockets: selections})
	if err != nil {
		return nil, err
	}
	return grpcHostCoreIsolationState(state), nil
}

func (s *SlaveVirshService) RemoveHostCoreIsolation(ctx context.Context, req *grpcVirsh.Empty) (*grpcVirsh.HostCoreIsolationStateResponse, error) {
	state, err := RemoveHostCoreIsolation()
	if err != nil {
		return nil, err
	}
	return grpcHostCoreIsolationState(state), nil
}

func grpcHostCoreIsolationState(state *HostCoreIsolationState) *grpcVirsh.HostCoreIsolationStateResponse {
	resp := &grpcVirsh.HostCoreIsolationStateResponse{
		Enabled:        state.Enabled,
		RebootRequired: state.RebootRequired,
		Message:        state.Message,
		Isolcpus:       state.Isolcpus,
		NohzFull:       state.NohzFull,
		RcuNocbs:       state.RcuNocbs,
		ActiveIsolcpus: state.ActiveIsolcpus,

		MaxIsolatableCoresTotal: int32(state.MaxIsolatableCoresTotal),
	}

	for _, cpu := range state.ConfiguredCPUs {
		resp.ConfiguredCpus = append(resp.ConfiguredCpus, int32(cpu))
	}
	for _, cpu := range state.ActiveCPUs {
		resp.ActiveCpus = append(resp.ActiveCpus, int32(cpu))
	}
	for _, sock := range state.Sockets {
		socketState := &grpcVirsh.HostCoreIsolationSocketState{
			SocketId:           int32(sock.SocketID),
			TotalPhysicalCores: int32(sock.TotalPhysicalCores),
			MaxIsolatableCores: int32(sock.MaxIsolatableCores),
		}
		for _, idx := range sock.IsolatedCoreIndices {
			socketState.IsolatedCoreIndices = append(socketState.IsolatedCoreIndices, int32(idx))
		}
		for _, idx := range sock.ReservedCoreIndices {
			socketState.ReservedCoreIndices = append(socketState.ReservedCoreIndices, int32(idx))
		}
		resp.Sockets = append(resp.Sockets, socketState)
	}
	return resp
}
