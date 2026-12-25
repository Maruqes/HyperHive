package services

import (
	"512SvMan/db"
	"512SvMan/dnsmasq"
	"512SvMan/env512"
	"512SvMan/extra"
	"512SvMan/nfs"
	"512SvMan/nots"
	"512SvMan/protocol"
	"512SvMan/virsh"
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	protoExtra "github.com/Maruqes/512SvMan/api/proto/extra"
	grpcVirsh "github.com/Maruqes/512SvMan/api/proto/virsh"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/Maruqes/512SvMan/logger"
	"libvirt.org/go/libvirt"
)

type VirshService struct {
	backupLoopRunning atomic.Bool
}

const longTaskTimeout = 7 * 24 * time.Hour
const coldMigrateSyncTimeout = 6 * time.Hour

var removeDNSAliasesForVM = dnsmasq.RemoveAliasesForVM

func ClusterSafeFeatures(all [][]string) []string {
	if len(all) == 0 {
		return nil
	}
	base := uniqueSorted(all[0])

	for i := 1; i < len(all); i++ {
		cur := uniqueSorted(all[i])
		_, _, common := commLike(base, cur) // keep the intersection
		base = common
		if len(base) == 0 {
			break // early exit if nothing is common anymore
		}
	}
	return base
}

func uniqueSorted(in []string) []string {
	set := make(map[string]struct{}, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		set[s] = struct{}{}
	}
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// commLike emulates the core of `comm` for two sorted, deduped slices.
// It returns (onlyA, onlyB, common).
func commLike(a, b []string) ([]string, []string, []string) {
	i, j := 0, 0
	var onlyA, onlyB, common []string
	for i < len(a) && j < len(b) {
		if a[i] == b[j] {
			common = append(common, a[i])
			i++
			j++
			continue
		}
		if a[i] < b[j] {
			onlyA = append(onlyA, a[i])
			i++
		} else {
			onlyB = append(onlyB, b[j])
			j++
		}
	}
	for ; i < len(a); i++ {
		onlyA = append(onlyA, a[i])
	}
	for ; j < len(b); j++ {
		onlyB = append(onlyB, b[j])
	}
	return onlyA, onlyB, common
}

// ClusterDisableList returns all features that are NOT common to every host.
// Disabling these on the VM makes it migratable across the whole cluster.
func ClusterDisableList(all [][]string) []string {
	base := ClusterSafeFeatures(all)
	baseSet := make(map[string]struct{}, len(base))
	for _, f := range base {
		baseSet[f] = struct{}{}
	}
	union := make(map[string]struct{})
	for _, feats := range all {
		for _, f := range feats {
			f = strings.TrimSpace(f)
			if f != "" {
				union[f] = struct{}{}
			}
		}
	}
	var disable []string
	for f := range union {
		if _, ok := baseSet[f]; !ok {
			disable = append(disable, f)
		}
	}
	sort.Strings(disable)
	return disable
}

func ComputeBaseline(xmls []string) (string, error) {
	conn, err := libvirt.NewConnect("qemu:///system")
	if err != nil {
		return "", err
	}
	defer conn.Close()

	flags := libvirt.CONNECT_BASELINE_CPU_MIGRATABLE
	baselineXML, err := conn.BaselineCPU(xmls, flags)
	if err != nil {
		return "", err
	}
	return baselineXML, nil
}

func (v *VirshService) GetCpuDisableFeatures(conns []string) (string, error) {
	// var features [][]string
	// for _, conn := range protocol.GetAllGRPCConnections() {
	// 	features_conn := virsh.GetCpuFeatures(conn)
	// 	features = append(features, features_conn)
	// 	fmt.Println(features)
	// }
	// return ClusterDisableList(features), nil

	var xmls []string
	for _, machineName := range conns {
		conn := protocol.GetConnectionByMachineName(machineName)
		if conn == nil {
			return "", fmt.Errorf("machine %s not found", machineName)
		}
		cpuXML, err := virsh.GetCPUXML(conn.Connection)
		if err != nil {
			return "", err
		}
		xmls = append(xmls, cpuXML)
	}
	baselineXML, err := ComputeBaseline(xmls)
	if err != nil {
		return "", err
	}

	return baselineXML, nil
}

// validateVMName rejects names that would escape the per-VM folder on a share.
func validateVMName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return fmt.Errorf("invalid VM name %q", name)
	}
	return nil
}

// vmReq.MachineName, vmReq.Name, vmReq.Memory, vmReq.Vcpu, vmReq.NfsShareId, vmReq.DiskSizeGB, vmReq.IsoID, vmReq.Network, vmReq.VNCPassword
func (v *VirshService) CreateVM(ctx context.Context, machine_name string, name string, memory int32, vcpu int32, nfsShareId int, diskSizeGB int32, isoID int, network string, VNCPassword string, cpuXML string, autoStart bool, isWindows bool, templateID int) error {
	if err := validateVMName(name); err != nil {
		return err
	}

	exists, err := virsh.DoesVMExist(name)
	if err != nil {
		return fmt.Errorf("error checking if VM exists: %v", err)
	}
	if exists {
		return fmt.Errorf("a VM with the name %s already exists", name)
	}

	slaveMachine := protocol.GetConnectionByMachineName(machine_name)
	if slaveMachine == nil {
		return fmt.Errorf("machine %s not found", machine_name)
	}

	//get disk path from nfsShareId
	nfsShare, err := db.GetNFSShareByID(ctx, nfsShareId)
	if err != nil {
		return fmt.Errorf("failed to get NFS share by ID: %v", err)
	}
	if nfsShare == nil {
		return fmt.Errorf("NFS share with ID %d not found", nfsShareId)
	}

	bootstrapMemory := memory
	bootstrapVCPU := vcpu
	bootstrapNetwork := strings.TrimSpace(network)
	if templateID > 0 {
		if bootstrapMemory <= 0 {
			bootstrapMemory = 1024
		}
		if bootstrapVCPU <= 0 {
			bootstrapVCPU = 1
		}
		if bootstrapNetwork == "" {
			bootstrapNetwork = "default"
		}
	}

	isoPath := ""
	if isoID > 0 {
		//get iso path from isoID
		iso, err := db.GetIsoByID(ctx, isoID)
		if err != nil {
			return fmt.Errorf("failed to get ISO by ID: %v", err)
		}
		if iso == nil {
			return fmt.Errorf("ISO with ID %d not found", isoID)
		}
		isoPath = iso.FilePath
	} else if templateID <= 0 {
		return fmt.Errorf("ISO with ID %d not found", isoID)
	}

	var qcowFile string
	fileExtension := ".qcow2"

	if nfsShare.Target[len(nfsShare.Target)-1] != '/' {
		// mnt/ nfs / vmname / vmname.extension
		qcowFile = nfsShare.Target + "/" + name + "/" + name + fileExtension
	} else {
		qcowFile = nfsShare.Target + name + "/" + name + fileExtension
	}

	var diskFolder string
	if nfsShare.Target[len(nfsShare.Target)-1] != '/' {
		// mnt/ nfs / vmname
		diskFolder = nfsShare.Target + "/" + name
	} else {
		diskFolder = nfsShare.Target + name
	}

	renderedTemplateXML, err := v.prepareVMXMLTemplateForCreate(ctx, templateID, name, qcowFile)
	if err != nil {
		return err
	}

	if err := virsh.CreateVM(slaveMachine.Connection, name, bootstrapMemory, bootstrapVCPU, diskFolder, qcowFile, diskSizeGB, isoPath, bootstrapNetwork, VNCPassword, cpuXML, autoStart, isWindows); err != nil {
		return err
	}

	if err := v.applyRenderedVMXMLTemplateAfterCreate(ctx, slaveMachine.Connection, name, renderedTemplateXML); err != nil {
		return err
	}

	if err := v.AutoStart(ctx, name, autoStart); err != nil {
		return err
	}
	return nil
}

func (v *VirshService) CreateLiveVM(ctx context.Context, machine_name string, name string, memory int32, vcpu int32, nfsShareId int, diskSizeGB int32, isoID int, network string, VNCPassword string, cpuXml string, autoStart bool, isWindows bool, templateID int) error {
	exists, err := db.DoesVmLiveExist(ctx, name)
	if err != nil {
		return fmt.Errorf("failed to check if live VM exists in database: %v", err)
	}
	if exists {
		return fmt.Errorf("a live VM with the name %s already exists in the database", name)
	}

	//get disk path from nfsShareId
	nfsShare, err := db.GetNFSShareByID(ctx, nfsShareId)
	if err != nil {
		return fmt.Errorf("failed to get NFS share by ID: %v", err)
	}
	if nfsShare == nil {
		return fmt.Errorf("NFS share with ID %d not found", nfsShareId)
	}

	if nfsShare.HostNormalMount {
		return fmt.Errorf("cant have live VM on a HostNormalMount NFS true, use a nfs where HostNormalMount is false")
	}

	err = v.CreateVM(ctx, machine_name, name, memory, vcpu, nfsShareId, diskSizeGB, isoID, network, VNCPassword, cpuXml, autoStart, isWindows, templateID)
	if err != nil {
		return err
	}

	//add to db
	err = db.AddVmLive(ctx, name)
	if err != nil {
		return fmt.Errorf("failed to add live VM to database: %v", err)
	}
	return nil
}

func (v *VirshService) ColdMigrateVm(ctx context.Context, slaveName string, machine *grpcVirsh.ColdMigrationRequest, templateID int) error {
	originConn := protocol.GetConnectionByMachineName(slaveName)
	if originConn == nil || originConn.Connection == nil {
		return fmt.Errorf("machine %s not found or not connected", slaveName)
	}

	renderedTemplateXML, err := v.prepareVMXMLTemplateForCreate(ctx, templateID, machine.VmName, machine.DiskPath)
	if err != nil {
		return err
	}

	// chmod 777 and give qemu ownership with machine.DiskPath
	qemuUID, err := strconv.Atoi(env512.Qemu_UID)
	if err != nil {
		return fmt.Errorf("invalid qemu uid %s: %v", env512.Qemu_UID, err)
	}

	qemuGID, err := strconv.Atoi(env512.Qemu_GID)
	if err != nil {
		return fmt.Errorf("invalid qemu gid %s: %v", env512.Qemu_GID, err)
	}

	if err := os.Chown(machine.DiskPath, qemuUID, qemuGID); err != nil {
		return fmt.Errorf("failed to set qemu ownership on %s: %v", machine.DiskPath, err)
	}

	if err := os.Chmod(machine.DiskPath, 0o777); err != nil {
		return fmt.Errorf("failed to chmod %s: %v", machine.DiskPath, err)
	}

	// Flush before defining the VM so large copied disks are visible and durable on NFS.
	if err := nfs.SyncWithTimeout(ctx, originConn.Connection, coldMigrateSyncTimeout); err != nil {
		return fmt.Errorf("pre-create sync filesystem on %s: %w", slaveName, err)
	}

	if err := virsh.ColdMigrateVm(ctx, originConn.Connection, machine); err != nil {
		return fmt.Errorf("create migrated VM on %s: %w", slaveName, err)
	}

	if err := v.applyRenderedVMXMLTemplateAfterCreate(ctx, originConn.Connection, machine.VmName, renderedTemplateXML); err != nil {
		return err
	}

	if machine.Live {
		if err := db.AddVmLive(ctx, machine.VmName); err != nil {
			return fmt.Errorf("mark VM %s as live-migratable: %w", machine.VmName, err)
		}
	}

	//flush after also for redundancy
	if err := nfs.SyncWithTimeout(ctx, originConn.Connection, coldMigrateSyncTimeout); err != nil {
		return fmt.Errorf("post-create sync filesystem on %s: %w", slaveName, err)
	}

	return nil
}

func (v *VirshService) MigrateVm(ctx context.Context, originMachine string, destMachine string, vmName string, live bool, timeoutSeconds int) error {
	logErr := func(e error) error {
		logger.Error(e.Error())
		return e
	}

	exists, err := db.DoesVmLiveExist(ctx, vmName)
	if err != nil {
		return logErr(fmt.Errorf("failed to check if live VM exists in database: %v", err))
	}
	if !exists {
		return logErr(fmt.Errorf("a live VM with the name %s does not exist in the database", vmName))
	}

	if originMachine == destMachine {
		return logErr(fmt.Errorf("origin and destination machines cannot be the same"))
	}

	//Get Connections
	originConn := protocol.GetConnectionByMachineName(originMachine)
	if originConn == nil {
		return logErr(fmt.Errorf("origin machine %s not found", originMachine))
	}

	destConn := protocol.GetConnectionByMachineName(destMachine)
	if destConn == nil {
		return logErr(fmt.Errorf("destination machine %s not found", destMachine))
	}

	//Check Vms existance and Get vm
	exists, err = virsh.DoesVMExist(vmName)
	if err != nil {
		return logErr(fmt.Errorf("error checking if VM exists: %v", err))
	}
	if !exists {
		return logErr(fmt.Errorf("a VM with the name %s does not exist", vmName))
	}

	//check if vm is running on origin machine
	vm, err := virsh.GetVmByName(originConn.Connection, &grpcVirsh.GetVmByNameRequest{Name: vmName})
	if err != nil || vm == nil {
		return logErr(fmt.Errorf("VM %s not found on origin machine %s", vmName, originMachine))
	}

	//check if vm is running on origin machine
	if vm.MachineName != originMachine {
		return logErr(fmt.Errorf("VM %s is not running on origin machine %s", vmName, originMachine))
	}
	if err := refuseVTPM(vm); err != nil {
		return logErr(err)
	}

	// Live migration carries the domain XML as is, so these CPU and NUMA node numbers would hit the wrong hardware.
	pinning, err := virsh.GetCPUPinningGRPC(originConn.Connection, vmName)
	if err != nil {
		return logErr(fmt.Errorf("failed to check CPU pinning of VM %s before migration: %w", vmName, err))
	}
	if pinning.SocketDedicated || pinning.MemoryNodeset != "" {
		return logErr(fmt.Errorf("VM %s has a dedicated socket or memory bound to a NUMA node of %s; shut it down and remove its CPU pinning before live migration", vmName, originMachine))
	}

	go func() {
		ctxTimeout, cancel := context.WithTimeout(context.Background(), longTaskTimeout)
		defer cancel()
		err := virsh.MigrateVm(ctxTimeout, originConn.Connection, vmName, destConn.Addr, live, timeoutSeconds)
		if err != nil {
			logger.Errorf("%v", err)
			logger.Error(err.Error())
			extra.SendWebsocketMessage(protoExtra.WebSocketsMessageType_Error, fmt.Sprintf("MigrateVm failed for %s: %v", vmName, err), vmName)
			sendImportantNotification("MigrateVm failed", err)
		}
	}()

	return nil
}

func (v *VirshService) UpdateCpuXml(_ context.Context, machine_name string, vmName string, cpuXml string) error {
	slaveMachine := protocol.GetConnectionByMachineName(machine_name)
	if slaveMachine == nil {
		return fmt.Errorf("machine %s not found", machine_name)
	}

	//get vm by name
	vm, err := virsh.GetVmByName(slaveMachine.Connection, &grpcVirsh.GetVmByNameRequest{Name: vmName})
	if err != nil {
		return fmt.Errorf("failed to get VM by name: %v", err)
	}
	if vm == nil {
		return fmt.Errorf("VM %s not found on machine %s", vmName, machine_name)
	}

	err = virsh.UpdateVMCPUXml(slaveMachine.Connection, vmName, cpuXml)
	if err != nil {
		return fmt.Errorf("failed to update VM CPU XML: %v", err)
	}

	return nil
}

func (v *VirshService) UpdateVmXML(_ context.Context, machine_name string, vmName string, vmXml string) error {
	slaveMachine := protocol.GetConnectionByMachineName(machine_name)
	if slaveMachine == nil {
		return fmt.Errorf("machine %s not found", machine_name)
	}

	vm, err := virsh.GetVmByName(slaveMachine.Connection, &grpcVirsh.GetVmByNameRequest{Name: vmName})
	if err != nil {
		return fmt.Errorf("failed to get VM by name: %v", err)
	}
	if vm == nil {
		return fmt.Errorf("VM %s not found on machine %s", vmName, machine_name)
	}

	err = virsh.UpdateVMXml(slaveMachine.Connection, vmName, vmXml)
	if err != nil {
		return fmt.Errorf("failed to update VM XML: %v", err)
	}

	return nil
}

func (v *VirshService) GetCpuXML(machine_name string, vmName string) (string, error) {
	slaveMachine := protocol.GetConnectionByMachineName(machine_name)
	if slaveMachine == nil {
		return "", fmt.Errorf("machine %s not found", machine_name)
	}

	//get vm by name
	vm, err := virsh.GetVmByName(slaveMachine.Connection, &grpcVirsh.GetVmByNameRequest{Name: vmName})
	if err != nil {
		return "", fmt.Errorf("failed to get VM by name: %v", err)
	}
	if vm == nil {
		return "", fmt.Errorf("VM %s not found on machine %s", vmName, machine_name)
	}

	cpuXml, err := virsh.GetVMCPUXml(slaveMachine.Connection, vmName)
	if err != nil {
		return "", fmt.Errorf("failed to get VM CPU XML: %v", err)
	}

	return cpuXml, nil
}

func (v *VirshService) GetVmXML(machine_name string, vmName string) (string, error) {
	slaveMachine := protocol.GetConnectionByMachineName(machine_name)
	if slaveMachine == nil {
		return "", fmt.Errorf("machine %s not found", machine_name)
	}

	vm, err := virsh.GetVmByName(slaveMachine.Connection, &grpcVirsh.GetVmByNameRequest{Name: vmName})
	if err != nil {
		return "", fmt.Errorf("failed to get VM by name: %v", err)
	}
	if vm == nil {
		return "", fmt.Errorf("VM %s not found on machine %s", vmName, machine_name)
	}

	vmXml, err := virsh.GetVMXml(slaveMachine.Connection, vmName)
	if err != nil {
		return "", fmt.Errorf("failed to get VM XML: %v", err)
	}

	return vmXml, nil
}

func (v *VirshService) DeleteVM(ctx context.Context, name string) (deleteErr error) {
	operation := &db.DiskOperation{Kind: "delete-vm", Name: "vm:" + name, VMName: name}
	if err := db.BeginDiskOperation(ctx, operation); err != nil {
		return err
	}
	rpcStarted := false
	defer func() {
		if deleteErr != nil && !rpcStarted {
			if finishErr := finishDiskMutation(operation, nil); finishErr != nil {
				deleteErr = fmt.Errorf("%v; %w", deleteErr, finishErr)
			}
		} else {
			deleteErr = finishDiskMutation(operation, deleteErr)
		}
	}()

	//find vm by name
	exists, err := virsh.DoesVMExist(name)
	if err != nil {
		return fmt.Errorf("error checking if VM exists: %v", err)
	}
	if !exists {
		return fmt.Errorf("a VM with the name %s does not exist", name)
	}

	con := protocol.GetAllGRPCConnections()
	for _, conn := range con {
		vm, err := virsh.GetVmByName(conn, &grpcVirsh.GetVmByNameRequest{Name: name})
		if err == nil && vm != nil {
			//found the vm
			rpcStarted = true
			err = virsh.RemoveVM(conn, vm)
			if err != nil {
				return fmt.Errorf("failed to delete VM %s: %v", name, err)
			}

			if err := removeDNSAliasesForVM(name); err != nil {
				return fmt.Errorf("VM %s was deleted but related DNS cleanup failed: %w", name, err)
			}

			//remove from db if live vm
			exists, err := db.DoesVmLiveExist(ctx, name)
			if err != nil {
				return fmt.Errorf("failed to check if live VM exists in database: %v", err)
			}
			if exists {
				err = db.RemoveVmLive(ctx, name)
				if err != nil {
					return fmt.Errorf("failed to remove live VM from database: %v", err)
				}
			}

			// remove automatic backup schedule for this VM, if present
			if err := db.RemoveAutomaticBackup(ctx, name); err != nil {
				return fmt.Errorf("failed to remove automatic backup for VM %s: %v", name, err)
			}

			// remove autostart entry for this VM, if present
			if err := db.RemoveAutoStart(ctx, name); err != nil {
				return fmt.Errorf("failed to remove autostart for VM %s: %v", name, err)
			}

			if err := db.ClearVMDiskAttachmentsByVM(ctx, name); err != nil {
				return fmt.Errorf("failed to clear VM disk attachments for VM %s: %v", name, err)
			}

			return nil
		}
	}
	return fmt.Errorf("failed to find VM %s on any machine", name)
}

func (v *VirshService) StartVM(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := refuseDuringRevert(ctx, name); err != nil {
		return err
	}
	//find vm by name
	exists, err := virsh.DoesVMExist(name)
	if err != nil {
		return fmt.Errorf("error checking if VM exists: %v", err)
	}
	if !exists {
		return fmt.Errorf("a VM with the name %s does not exist", name)
	}

	con := protocol.GetAllGRPCConnections()
	for _, conn := range con {
		if err := ctx.Err(); err != nil {
			return err
		}
		vm, err := virsh.GetVmByName(conn, &grpcVirsh.GetVmByNameRequest{Name: name})
		if err == nil && vm != nil {
			//found the vm
			if err := virsh.StartVm(ctx, conn, vm); err != nil {
				return fmt.Errorf("failed to start VM %s: %w", name, err)
			}
			return nil
		}
	}
	return fmt.Errorf("failed to find VM %s on any machine", name)
}

func (v *VirshService) ShutdownVM(name string) error {
	//find vm by name
	exists, err := virsh.DoesVMExist(name)
	if err != nil {
		return fmt.Errorf("error checking if VM exists: %v", err)
	}
	if !exists {
		return fmt.Errorf("a VM with the name %s does not exist", name)
	}

	con := protocol.GetAllGRPCConnections()
	for _, conn := range con {
		vm, err := virsh.GetVmByName(conn, &grpcVirsh.GetVmByNameRequest{Name: name})
		if err == nil && vm != nil {
			//found the vm
			err = virsh.ShutdownVM(conn, vm)
			if err != nil {
				return fmt.Errorf("failed to stop VM %s: %v", name, err)
			}
			return nil
		}
	}
	return fmt.Errorf("failed to find VM %s on any machine", name)
}

func (v *VirshService) ForceShutdownVM(name string) error {
	//find vm by name
	exists, err := virsh.DoesVMExist(name)
	if err != nil {
		return fmt.Errorf("error checking if VM exists: %v", err)
	}
	if !exists {
		return fmt.Errorf("a VM with the name %s does not exist", name)
	}

	con := protocol.GetAllGRPCConnections()
	for _, conn := range con {
		vm, err := virsh.GetVmByName(conn, &grpcVirsh.GetVmByNameRequest{Name: name})
		if err == nil && vm != nil {
			//found the vm
			err = virsh.ForceShutdownVM(conn, vm)
			if err != nil {
				return fmt.Errorf("failed to force stop VM %s: %v", name, err)
			}
			return nil
		}
	}
	return fmt.Errorf("failed to find VM %s on any machine", name)
}

func (v *VirshService) RestartVM(name string) error {
	//find vm by name
	exists, err := virsh.DoesVMExist(name)
	if err != nil {
		return fmt.Errorf("error checking if VM exists: %v", err)
	}
	if !exists {
		return fmt.Errorf("a VM with the name %s does not exist", name)
	}

	con := protocol.GetAllGRPCConnections()
	for _, conn := range con {
		vm, err := virsh.GetVmByName(conn, &grpcVirsh.GetVmByNameRequest{Name: name})
		if err == nil && vm != nil {
			//found the vm
			err = virsh.RestartVM(conn, vm)
			if err != nil {
				return fmt.Errorf("failed to restart VM %s: %v", name, err)
			}
			return nil
		}
	}
	return fmt.Errorf("failed to find VM %s on any machine", name)
}

func (v *VirshService) GetVmByName(name string) (*grpcVirsh.Vm, error) {
	//find vm by name
	exists, err := virsh.DoesVMExist(name)
	if err != nil {
		return nil, fmt.Errorf("error checking if VM exists: %v", err)
	}
	if !exists {
		return nil, nil
	}

	con := protocol.GetAllGRPCConnections()
	for _, conn := range con {
		vm, err := virsh.GetVmByName(conn, &grpcVirsh.GetVmByNameRequest{Name: name})
		if err == nil && vm != nil {
			//found the vm
			return vm, nil
		}
	}
	return nil, fmt.Errorf("failed to find VM %s on any machine", name)
}

type VmType struct {
	*grpcVirsh.Vm
	IsLive bool
}

func (v *VirshService) GetAllVms(ctx context.Context) ([]VmType, []string, error) {
	var allVms []VmType
	var warningErrors []string

	var erros []error

	var wg sync.WaitGroup
	var mu sync.Mutex

	// Fetch all live VM names upfront in a single query
	liveVmNames, err := db.GetAllVmLiveNames(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get live VM names: %v", err)
	}

	addToAllVms := func(conn *grpc.ClientConn) {
		defer wg.Done() //settar finishado no waitgroup meus caros

		vms, err := virsh.GetAllVms(ctx, conn, &grpcVirsh.Empty{})
		if err != nil {
			mu.Lock()
			erros = append(erros, fmt.Errorf("failed to get VMs from a machine: %v", err))
			mu.Unlock()
			return
		}

		if len(vms.Warnings) > 0 {
			mu.Lock()
			for _, warning := range vms.Warnings {
				logger.Warn(warning)
				warningErrors = append(warningErrors, warning)
			}
			mu.Unlock()
		}

		for _, vm := range vms.Vms {
			// Use the pre-fetched map instead of per-VM DB query
			isLive := liveVmNames[vm.Name]

			//if name already in allVms skip (check under mutex)
			mu.Lock()
			found := false
			for _, v := range allVms {
				if v.Name == vm.Name {
					found = true
					break
				}
			}
			if found {
				logger.Error("DOUBLE VM IN GetALLVMS")
				if err := nots.Notify(context.Background(), nots.Notification{
					Event:    "vm.duplicate",
					Severity: nots.SeverityError,
					Title:    "Duplicate VM " + vm.Name,
					Body:     "VM " + vm.Name + " exists on more than one host. Delete one copy manually with virsh.",
					DedupKey: "vm.duplicate:" + vm.Name,
				}); err != nil {
					logger.Errorf("duplicate VM notification: %v", err)
				}
			}
			allVms = append(allVms, VmType{Vm: vm, IsLive: isLive})
			mu.Unlock()
		}
	}

	con := protocol.GetAllGRPCConnections()
	for _, conn := range con {
		wg.Add(1)
		go addToAllVms(conn)
	}
	wg.Wait()

	if len(erros) > 0 {
		return allVms, warningErrors, fmt.Errorf("encountered %d errors; first: %v", len(erros), erros[0])
	}
	return allVms, warningErrors, nil
}

// nfsSharePathTarget -> /mnt/...
func (v *VirshService) GetAllVmsByOnNfsShare(ctx context.Context, nfsSharePathTarget string) ([]VmType, error) {
	allVms, _, err := v.GetAllVms(ctx)
	if err != nil {
		return nil, err
	}
	var vmsOnShare []VmType
	//if vm include in nfsShareId
	for _, vm := range allVms {
		if onShare(vm.DiskPath, nfsSharePathTarget) {
			vmsOnShare = append(vmsOnShare, vm)
		}
	}
	return vmsOnShare, nil
}

func (v *VirshService) GetNfsByVM(ctx context.Context, vm *grpcVirsh.Vm) (int, error) {
	if vm == nil {
		return 0, fmt.Errorf("vm not found problem in GetNfsByVM")
	}

	diskPath := strings.TrimSpace(vm.DiskPath)
	if diskPath == "" {
		return 0, fmt.Errorf("vm %s has no disk path", vm.Name)
	}
	diskPath = filepath.Clean(diskPath)

	shares, err := db.GetAllNFShares(ctx)
	if err != nil {
		return 0, fmt.Errorf("failed to get NFS shares: %v", err)
	}

	cleanPath := func(p string) string {
		p = strings.TrimSpace(p)
		if p == "" {
			return ""
		}
		return filepath.Clean(p)
	}

	isPathWithin := func(path, base string) bool {
		if base == "" {
			return false
		}
		if base == "/" {
			return strings.HasPrefix(path, "/")
		}
		if !strings.HasPrefix(path, base) {
			return false
		}
		if len(path) == len(base) {
			return true
		}
		return path[len(base)] == '/'
	}

	var (
		matchedID  int
		longestLen int
		found      bool
	)

	for _, share := range shares {
		target := cleanPath(share.Target)
		folderPath := cleanPath(share.FolderPath)

		bestLen := 0
		matched := false

		if isPathWithin(diskPath, target) {
			bestLen = len(target)
			matched = true
		}
		if isPathWithin(diskPath, folderPath) && len(folderPath) > bestLen {
			bestLen = len(folderPath)
			matched = true
		}

		if !matched {
			continue
		}

		if !found || bestLen > longestLen {
			matchedID = share.Id
			longestLen = bestLen
			found = true
		}
	}

	if !found {
		return 0, fmt.Errorf("failed to resolve NFS share for VM %s", vm.Name)
	}

	return matchedID, nil
}

func (v *VirshService) EditVM(name string, cpuCount, memory int, diskSizeGB int) error {
	//find vm by name
	exists, err := virsh.DoesVMExist(name)
	if err != nil {
		return fmt.Errorf("error checking if VM exists: %v", err)
	}
	if !exists {
		return fmt.Errorf("a VM with the name %s does not exist", name)
	}

	con := protocol.GetAllGRPCConnections()
	for _, conn := range con {
		vm, err := virsh.GetVmByName(conn, &grpcVirsh.GetVmByNameRequest{Name: name})
		if err != nil || vm == nil {
			continue
		}
		if cpuCount > 0 {
			vm.CpuCount = int32(cpuCount)
		}
		if memory > 0 {
			vm.MemoryMB = int32(memory)
		}
		if diskSizeGB > 0 {
			vm.DiskSizeGB = int32(diskSizeGB)
		}
		// found the vm
		err = virsh.EditVm(conn, vm)
		if err != nil {
			return fmt.Errorf("failed to edit VM %s: %v", name, err)
		}
		return nil
	}
	return fmt.Errorf("failed to find VM %s on any machine", name)
}

func (v *VirshService) RemoveIso(vmName string) error {
	//find vm by name
	exists, err := virsh.DoesVMExist(vmName)
	if err != nil {
		return fmt.Errorf("error checking if VM exists: %v", err)
	}
	if !exists {
		return fmt.Errorf("a VM with the name %s does not exist", vmName)
	}

	con := protocol.GetAllGRPCConnections()
	for _, conn := range con {
		vm, err := virsh.GetVmByName(conn, &grpcVirsh.GetVmByNameRequest{Name: vmName})
		if err == nil && vm != nil {
			//found the vm
			err = virsh.RemoveIso(conn, vm)
			if err != nil {
				return fmt.Errorf("failed to remove ISO from VM %s: %v", vmName, err)
			}
			return nil
		}
	}
	return fmt.Errorf("failed to find VM %s on any machine", vmName)
}

func (v *VirshService) AddVMDisk(ctx context.Context, vmName string, vmDiskID int) (result *db.VMDisk, err error) {
	operation, err := db.BeginDiskMutation(ctx, vmDiskID, "attach", vmName)
	if err != nil {
		return nil, err
	}
	rpcStarted := false
	defer func() {
		if err != nil && !rpcStarted {
			if finishErr := finishDiskMutation(operation, nil); finishErr != nil {
				err = fmt.Errorf("%v; %w", err, finishErr)
			}
		} else {
			err = finishDiskMutation(operation, err)
		}
	}()

	vmName = strings.TrimSpace(vmName)
	if vmName == "" {
		return nil, fmt.Errorf("vm name is required")
	}

	disk, err := db.GetVMDiskByID(ctx, vmDiskID)
	if err != nil {
		return nil, fmt.Errorf("failed to get VM disk: %w", err)
	}
	if disk == nil {
		return nil, fmt.Errorf("VM disk with ID %d not found", vmDiskID)
	}
	if strings.TrimSpace(disk.AttachedVMName) != "" {
		return nil, fmt.Errorf("VM disk %d is already attached to VM %s", vmDiskID, disk.AttachedVMName)
	}

	vm, err := v.GetVmByName(vmName)
	if err != nil {
		return nil, err
	}
	if vm == nil {
		return nil, fmt.Errorf("VM %s not found", vmName)
	}
	conn := protocol.GetConnectionByMachineName(vm.MachineName)
	if conn == nil || conn.Connection == nil {
		return nil, fmt.Errorf("machine %s not connected", vm.MachineName)
	}
	if err := nfs.CheckFileReadable(conn.Connection, disk.DiskPath); err != nil {
		return nil, fmt.Errorf("VM disk file is not readable on %s: %w", vm.MachineName, err)
	}

	reserved, err := db.ReserveVMDiskAttachment(ctx, disk.Id, vmName, vm.MachineName)
	if err != nil {
		return nil, fmt.Errorf("failed to reserve VM disk attachment: %w", err)
	}
	if !reserved {
		return nil, fmt.Errorf("VM disk %d is already attached", disk.Id)
	}

	if _, err := virsh.AttachExternalDisk(conn.Connection, vmName, disk.DiskPath, disk.Format); err != nil {
		// libvirt rejected the attach, so release the reservation instead of locking the disk.
		if clearErr := db.ClearVMDiskAttachment(context.Background(), disk.Id); clearErr != nil {
			rpcStarted = true
			return nil, fmt.Errorf("failed to attach VM disk %d to VM %s: %w; reservation release failed: %v", disk.Id, vmName, err, clearErr)
		}
		return nil, fmt.Errorf("failed to attach VM disk %d to VM %s: %w", disk.Id, vmName, err)
	}
	rpcStarted = true

	updated, err := db.GetVMDiskByID(ctx, disk.Id)
	if err != nil {
		return nil, fmt.Errorf("failed to reload VM disk: %w", err)
	}
	return updated, nil
}

func (v *VirshService) ListVMDisk(ctx context.Context, vmName string) ([]db.VMDisk, error) {
	vmName = strings.TrimSpace(vmName)
	if vmName == "" {
		return nil, fmt.Errorf("vm name is required")
	}
	return db.GetVMDiskByAttachedVM(ctx, vmName)
}

func (v *VirshService) RemoveVMDisk(ctx context.Context, vmName string, vmDiskID int) (result *db.VMDisk, err error) {
	operation, err := db.BeginDiskMutation(ctx, vmDiskID, "detach", vmName)
	if err != nil {
		return nil, err
	}
	rpcStarted := false
	defer func() {
		if err != nil && !rpcStarted {
			if finishErr := finishDiskMutation(operation, nil); finishErr != nil {
				err = fmt.Errorf("%v; %w", err, finishErr)
			}
		} else {
			err = finishDiskMutation(operation, err)
		}
	}()

	vmName = strings.TrimSpace(vmName)
	if vmName == "" {
		return nil, fmt.Errorf("vm name is required")
	}

	disk, err := db.GetVMDiskByID(ctx, vmDiskID)
	if err != nil {
		return nil, fmt.Errorf("failed to get VM disk: %w", err)
	}
	if disk == nil {
		return nil, fmt.Errorf("VM disk with ID %d not found", vmDiskID)
	}
	if strings.TrimSpace(disk.AttachedVMName) == "" {
		return nil, fmt.Errorf("VM disk %d is not attached", vmDiskID)
	}
	if disk.AttachedVMName != vmName {
		return nil, fmt.Errorf("VM disk %d is attached to VM %s, not %s", vmDiskID, disk.AttachedVMName, vmName)
	}

	vm, err := v.GetVmByName(vmName)
	if err != nil {
		return nil, err
	}
	if vm == nil {
		return nil, fmt.Errorf("VM %s not found", vmName)
	}
	conn := protocol.GetConnectionByMachineName(vm.MachineName)
	if conn == nil || conn.Connection == nil {
		return nil, fmt.Errorf("machine %s not connected", vm.MachineName)
	}

	rpcStarted = true
	if _, err := virsh.DetachExternalDisk(conn.Connection, vmName, disk.DiskPath, disk.Format); err != nil {
		return nil, fmt.Errorf("failed to detach VM disk %d from VM %s: %w", disk.Id, vmName, err)
	}
	if err := db.ClearVMDiskAttachment(ctx, disk.Id); err != nil {
		return nil, fmt.Errorf("failed to clear VM disk attachment: %w", err)
	}

	disk.AttachedVMName = ""
	disk.AttachedMachineName = ""
	return disk, nil
}

func (v *VirshService) ChangeNetwork(vmName string, newNetwork string) error {
	if newNetwork != "default" && newNetwork != "512rede" {
		return fmt.Errorf("network must be either 'default' or '512rede', got '%s'", newNetwork)
	}

	vm, err := v.GetVmByName(vmName)
	if err != nil {
		return err
	}
	if vm == nil {
		return fmt.Errorf("vm %s does not exist", vmName)
	}

	slave := protocol.GetConnectionByMachineName(vm.MachineName)
	if slave == nil || slave.Connection == nil {
		return fmt.Errorf("slave %s no connected", vm.MachineName)
	}

	err = virsh.ChangeNetwork(slave.Connection, &grpcVirsh.ChangeNetworkReq{VmName: vmName, NewNetwork: newNetwork})
	return err
}

func (v *VirshService) ChangeVncPassword(vmName string, newPassword string) error {
	if strings.TrimSpace(newPassword) == "" {
		return fmt.Errorf("new password cannot be empty")
	}

	vm, err := v.GetVmByName(vmName)
	if err != nil {
		return err
	}
	if vm == nil {
		return fmt.Errorf("vm %s does not exist", vmName)
	}

	slave := protocol.GetConnectionByMachineName(vm.MachineName)
	if slave == nil || slave.Connection == nil {
		return fmt.Errorf("slave %s no connected", vm.MachineName)
	}

	req := &grpcVirsh.ChangeVncPassword{
		VmName:      vmName,
		NewPassword: newPassword,
	}
	return virsh.ChangeVncPassword(slave.Connection, req)
}

func (v *VirshService) AddSSHKey(vmName, sshKey string) error {
	if _, err := normalizeSSHPublicKey(sshKey); err != nil {
		return fmt.Errorf("invalid ssh key: %w", err)
	}

	vm, err := v.GetVmByName(vmName)
	if err != nil {
		return err
	}
	if vm == nil {
		return fmt.Errorf("%w: %s", ErrVMNotFound, vmName)
	}

	slave := protocol.GetConnectionByMachineName(vm.MachineName)
	if slave == nil || slave.Connection == nil {
		return fmt.Errorf("slave %s not connected", vm.MachineName)
	}

	return virsh.AddSSHKey(slave.Connection, vmName, sshKey)
}

type AddSSHKeyResult struct {
	VMName string `json:"vm_name"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

type AddSSHKeyBatchResult struct {
	Total     int               `json:"total"`
	Succeeded int               `json:"succeeded"`
	Skipped   int               `json:"skipped"`
	Failed    int               `json:"failed"`
	Results   []AddSSHKeyResult `json:"results"`
}

func (v *VirshService) AddNoVNCVideo(vmName string) error {
	vm, err := v.GetVmByName(vmName)
	if err != nil {
		return err
	}
	if vm == nil {
		return fmt.Errorf("vm %s does not exist", vmName)
	}

	if vm.State != grpcVirsh.VmState_SHUTOFF {
		return fmt.Errorf("vm %s needs to be shutdown", vmName)
	}

	slave := protocol.GetConnectionByMachineName(vm.MachineName)
	if slave == nil || slave.Connection == nil {
		return fmt.Errorf("slave %s no connected", vm.MachineName)
	}

	return virsh.AddNoVNCVideo(slave.Connection, vmName)
}

func (v *VirshService) RemoveNoVNCVideo(vmName string) error {
	vm, err := v.GetVmByName(vmName)
	if err != nil {
		return err
	}
	if vm == nil {
		return fmt.Errorf("vm %s does not exist", vmName)
	}

	if vm.State != grpcVirsh.VmState_SHUTOFF {
		return fmt.Errorf("vm %s needs to be shutdown", vmName)
	}

	slave := protocol.GetConnectionByMachineName(vm.MachineName)
	if slave == nil || slave.Connection == nil {
		return fmt.Errorf("slave %s no connected", vm.MachineName)
	}

	return virsh.RemoveNoVNCVideo(slave.Connection, vmName)
}

func (v *VirshService) GetNoVNCVideo(vmName string) (*grpcVirsh.GetNoVNCVideoResponse, error) {
	vm, err := v.GetVmByName(vmName)
	if err != nil {
		return nil, err
	}
	if vm == nil {
		return nil, fmt.Errorf("vm %s does not exist", vmName)
	}

	slave := protocol.GetConnectionByMachineName(vm.MachineName)
	if slave == nil || slave.Connection == nil {
		return nil, fmt.Errorf("slave %s no connected", vm.MachineName)
	}

	return virsh.GetNoVNCVideo(slave.Connection, vmName)
}

func (v *VirshService) GetMemoryBallooning(vmName string) (*grpcVirsh.GetMemoryBallooningResponse, error) {
	vm, err := v.GetVmByName(vmName)
	if err != nil {
		return nil, err
	}
	if vm == nil {
		return nil, fmt.Errorf("vm %s does not exist", vmName)
	}

	slave := protocol.GetConnectionByMachineName(vm.MachineName)
	if slave == nil || slave.Connection == nil {
		return nil, fmt.Errorf("slave %s no connected", vm.MachineName)
	}

	return virsh.GetMemoryBallooning(slave.Connection, vmName)
}

func (v *VirshService) SetMemoryBallooning(vmName string, enable bool) error {
	vm, err := v.GetVmByName(vmName)
	if err != nil {
		return err
	}
	if vm == nil {
		return fmt.Errorf("vm %s does not exist", vmName)
	}

	if vm.State != grpcVirsh.VmState_SHUTOFF {
		return fmt.Errorf("vm %s needs to be shutdown", vmName)
	}

	slave := protocol.GetConnectionByMachineName(vm.MachineName)
	if slave == nil || slave.Connection == nil {
		return fmt.Errorf("slave %s no connected", vm.MachineName)
	}

	return virsh.SetMemoryBallooning(slave.Connection, vmName, enable)
}

func (v *VirshService) GetHugePages(vmName string) (*grpcVirsh.GetHugePagesResponse, error) {
	vm, err := v.GetVmByName(vmName)
	if err != nil {
		return nil, err
	}
	if vm == nil {
		return nil, fmt.Errorf("vm %s does not exist", vmName)
	}

	slave := protocol.GetConnectionByMachineName(vm.MachineName)
	if slave == nil || slave.Connection == nil {
		return nil, fmt.Errorf("slave %s no connected", vm.MachineName)
	}

	return virsh.GetHugePages(slave.Connection, vmName)
}

func (v *VirshService) SetHugePages(vmName string, enable bool) error {
	vm, err := v.GetVmByName(vmName)
	if err != nil {
		return err
	}
	if vm == nil {
		return fmt.Errorf("vm %s does not exist", vmName)
	}

	if vm.State != grpcVirsh.VmState_SHUTOFF {
		return fmt.Errorf("vm %s needs to be shutdown", vmName)
	}

	slave := protocol.GetConnectionByMachineName(vm.MachineName)
	if slave == nil || slave.Connection == nil {
		return fmt.Errorf("slave %s no connected", vm.MachineName)
	}

	return virsh.SetHugePages(slave.Connection, vmName, enable)
}

func normalizeSupportedMachineType(machineType string, supported []string) (string, bool) {
	machineType = strings.TrimSpace(machineType)
	for _, supportedType := range supported {
		if strings.TrimSpace(supportedType) == machineType {
			return strings.TrimSpace(supportedType), true
		}
	}
	for _, supportedType := range supported {
		supportedType = strings.TrimSpace(supportedType)
		if strings.EqualFold(supportedType, machineType) {
			return supportedType, true
		}
	}
	return "", false
}

func (v *VirshService) ListMachineTypes(machineName string) ([]string, error) {
	machineName = strings.TrimSpace(machineName)
	if machineName == "" {
		return nil, fmt.Errorf("machine name is required")
	}

	slave := protocol.GetConnectionByMachineName(machineName)
	if slave == nil || slave.Connection == nil {
		return nil, fmt.Errorf("slave %s no connected", machineName)
	}

	return virsh.ListMachineTypes(slave.Connection)
}

func (v *VirshService) SetMachineType(vmName, machineType string) (*grpcVirsh.MachineTypeResponse, error) {
	vmName = strings.TrimSpace(vmName)
	if vmName == "" {
		return nil, fmt.Errorf("vm name is required")
	}
	machineType = strings.TrimSpace(machineType)
	if machineType == "" {
		return nil, fmt.Errorf("machine_type is required")
	}

	vm, err := v.GetVmByName(vmName)
	if err != nil {
		return nil, err
	}
	if vm == nil {
		return nil, fmt.Errorf("vm %s does not exist", vmName)
	}
	if vm.State != grpcVirsh.VmState_SHUTOFF {
		return nil, fmt.Errorf("vm %s needs to be shutdown", vmName)
	}

	slave := protocol.GetConnectionByMachineName(vm.MachineName)
	if slave == nil || slave.Connection == nil {
		return nil, fmt.Errorf("slave %s no connected", vm.MachineName)
	}

	supportedTypes, err := virsh.ListMachineTypes(slave.Connection)
	if err != nil {
		return nil, fmt.Errorf("failed to list machine types for %s: %v", vm.MachineName, err)
	}
	normalizedMachineType, ok := normalizeSupportedMachineType(machineType, supportedTypes)
	if !ok {
		return nil, fmt.Errorf("machine type %q is not supported by %s", machineType, vm.MachineName)
	}

	resp, err := virsh.SetMachineType(slave.Connection, vmName, normalizedMachineType)
	if err != nil {
		return nil, fmt.Errorf("failed to set machine type for VM %s: %v", vmName, err)
	}
	return resp, nil
}

func (v *VirshService) GetKVMHidden(vmName string) (*grpcVirsh.KVMHiddenResponse, error) {
	vmName = strings.TrimSpace(vmName)
	if vmName == "" {
		return nil, fmt.Errorf("vm name is required")
	}

	vm, err := v.GetVmByName(vmName)
	if err != nil {
		return nil, err
	}
	if vm == nil {
		return nil, fmt.Errorf("vm %s does not exist", vmName)
	}

	slave := protocol.GetConnectionByMachineName(vm.MachineName)
	if slave == nil || slave.Connection == nil {
		return nil, fmt.Errorf("slave %s no connected", vm.MachineName)
	}

	return virsh.GetKVMHidden(slave.Connection, vmName)
}

func (v *VirshService) SetKVMHidden(vmName string, hidden bool) (*grpcVirsh.KVMHiddenResponse, error) {
	vmName = strings.TrimSpace(vmName)
	if vmName == "" {
		return nil, fmt.Errorf("vm name is required")
	}

	vm, err := v.GetVmByName(vmName)
	if err != nil {
		return nil, err
	}
	if vm == nil {
		return nil, fmt.Errorf("vm %s does not exist", vmName)
	}
	if vm.State != grpcVirsh.VmState_SHUTOFF {
		return nil, fmt.Errorf("vm %s needs to be shutdown", vmName)
	}

	slave := protocol.GetConnectionByMachineName(vm.MachineName)
	if slave == nil || slave.Connection == nil {
		return nil, fmt.Errorf("slave %s no connected", vm.MachineName)
	}

	resp, err := virsh.SetKVMHidden(slave.Connection, vmName, hidden)
	if err != nil {
		return nil, fmt.Errorf("failed to set KVM hidden for VM %s: %v", vmName, err)
	}
	return resp, nil
}

func (v *VirshService) GetHyperV(vmName string) (*grpcVirsh.HyperVResponse, error) {
	vmName = strings.TrimSpace(vmName)
	if vmName == "" {
		return nil, fmt.Errorf("vm name is required")
	}

	vm, err := v.GetVmByName(vmName)
	if err != nil {
		return nil, err
	}
	if vm == nil {
		return nil, fmt.Errorf("vm %s does not exist", vmName)
	}

	slave := protocol.GetConnectionByMachineName(vm.MachineName)
	if slave == nil || slave.Connection == nil {
		return nil, fmt.Errorf("slave %s no connected", vm.MachineName)
	}

	return virsh.GetHyperV(slave.Connection, vmName)
}

func (v *VirshService) SetHyperV(vmName string, hyperV bool) (*grpcVirsh.HyperVResponse, error) {
	vmName = strings.TrimSpace(vmName)
	if vmName == "" {
		return nil, fmt.Errorf("vm name is required")
	}

	vm, err := v.GetVmByName(vmName)
	if err != nil {
		return nil, err
	}
	if vm == nil {
		return nil, fmt.Errorf("vm %s does not exist", vmName)
	}
	if vm.State != grpcVirsh.VmState_SHUTOFF {
		return nil, fmt.Errorf("vm %s needs to be shutdown", vmName)
	}

	slave := protocol.GetConnectionByMachineName(vm.MachineName)
	if slave == nil || slave.Connection == nil {
		return nil, fmt.Errorf("slave %s no connected", vm.MachineName)
	}

	resp, err := virsh.SetHyperV(slave.Connection, vmName, hyperV)
	if err != nil {
		return nil, fmt.Errorf("failed to set Hyper-V for VM %s: %v", vmName, err)
	}
	return resp, nil
}

func (v *VirshService) GetTPM(vmName string) (*grpcVirsh.TPMResponse, error) {
	vmName = strings.TrimSpace(vmName)
	if vmName == "" {
		return nil, fmt.Errorf("vm name is required")
	}
	vm, err := v.GetVmByName(vmName)
	if err != nil {
		return nil, err
	}
	if vm == nil {
		return nil, fmt.Errorf("vm %s does not exist", vmName)
	}
	slave := protocol.GetConnectionByMachineName(vm.MachineName)
	if slave == nil || slave.Connection == nil {
		return nil, fmt.Errorf("slave %s no connected", vm.MachineName)
	}
	return virsh.GetTPM(slave.Connection, vmName)
}

// SetTPM adds or removes an emulated TPM 2.0; the VM must be shut off.
func (v *VirshService) SetTPM(vmName string, enabled bool) (*grpcVirsh.TPMResponse, error) {
	vmName = strings.TrimSpace(vmName)
	if vmName == "" {
		return nil, fmt.Errorf("vm name is required")
	}
	vm, err := v.GetVmByName(vmName)
	if err != nil {
		return nil, err
	}
	if vm == nil {
		return nil, fmt.Errorf("vm %s does not exist", vmName)
	}
	if vm.State != grpcVirsh.VmState_SHUTOFF {
		return nil, fmt.Errorf("vm %s needs to be shutdown", vmName)
	}
	slave := protocol.GetConnectionByMachineName(vm.MachineName)
	if slave == nil || slave.Connection == nil {
		return nil, fmt.Errorf("slave %s no connected", vm.MachineName)
	}
	resp, err := virsh.SetTPM(slave.Connection, vmName, enabled)
	if err != nil {
		return nil, fmt.Errorf("failed to set vTPM for VM %s: %w", vmName, err)
	}
	return resp, nil
}

// refuseVTPM blocks operations that would silently drop the host-side swtpm state.
func refuseVTPM(vm *grpcVirsh.Vm) error {
	if vm != nil && vm.TPMEnabled {
		return fmt.Errorf("vm %s has a vTPM; disable vTPM first (TPM state is not carried by this operation)", vm.Name)
	}
	return nil
}

func (v *VirshService) PauseVM(name string) error {
	//find vm by name
	exists, err := virsh.DoesVMExist(name)
	if err != nil {
		return fmt.Errorf("error checking if VM exists: %v", err)
	}
	if !exists {
		return fmt.Errorf("a VM with the name %s does not exist", name)
	}

	con := protocol.GetAllGRPCConnections()
	for _, conn := range con {
		vm, err := virsh.GetVmByName(conn, &grpcVirsh.GetVmByNameRequest{Name: name})
		if err == nil && vm != nil {
			//found the vm
			err = virsh.PauseVM(conn, vm)
			if err != nil {
				return fmt.Errorf("failed to pause VM %s: %v", name, err)
			}
			return nil
		}
	}
	return fmt.Errorf("failed to find VM %s on any machine", name)
}

func (v *VirshService) ResumeVM(name string) error {
	//find vm by name
	exists, err := virsh.DoesVMExist(name)
	if err != nil {
		return fmt.Errorf("error checking if VM exists: %v", err)
	}
	if !exists {
		return fmt.Errorf("a VM with the name %s does not exist", name)
	}

	con := protocol.GetAllGRPCConnections()
	for _, conn := range con {
		vm, err := virsh.GetVmByName(conn, &grpcVirsh.GetVmByNameRequest{Name: name})
		if err == nil && vm != nil {
			//found the vm
			err = virsh.ResumeVM(conn, vm)
			if err != nil {
				return fmt.Errorf("failed to resume VM %s: %v", name, err)
			}
			return nil
		}
	}
	return fmt.Errorf("failed to find VM %s on any machine", name)
}

func (v *VirshService) AutoStart(ctx context.Context, vmName string, autoStart bool) error {
	vm, err := v.GetVmByName(vmName)
	if err != nil {
		return err
	}

	if vm == nil {
		return fmt.Errorf("failed to get vm %s", vmName)
	}

	if autoStart {
		// Check if VM already exists in auto_start table
		exists, err := db.DoesAutoStartExist(ctx, vmName)
		if err != nil {
			return fmt.Errorf("failed to check if VM exists in auto_start: %v", err)
		}

		// Only add if it doesn't exist
		if !exists {
			err = db.AddAutoStart(ctx, vmName)
			if err != nil {
				return fmt.Errorf("failed to add VM to auto_start: %v", err)
			}
		}
	} else {
		// Check if VM exists in auto_start table before removing
		exists, err := db.DoesAutoStartExist(ctx, vmName)
		if err != nil {
			return fmt.Errorf("failed to check if VM exists in auto_start: %v", err)
		}

		// Only remove if it exists
		if exists {
			err = db.RemoveAutoStart(ctx, vmName)
			if err != nil {
				return fmt.Errorf("failed to remove VM from auto_start: %v", err)
			}
		}
	}

	return nil
}

func (v *VirshService) SetVmLive(ctx context.Context, vmName string, enable bool) error {
	vm, err := v.GetVmByName(vmName)
	if err != nil {
		return err
	}

	if vm == nil {
		return fmt.Errorf("failed to get vm %s", vmName)
	}

	exists, err := db.DoesVmLiveExist(ctx, vmName)
	if err != nil {
		return fmt.Errorf("failed to check if VM exists in vm_live: %v", err)
	}

	if enable {
		if !exists {
			if err := db.AddVmLive(ctx, vmName); err != nil {
				return fmt.Errorf("failed to add VM to vm_live: %v", err)
			}
		}
		return nil
	}

	if exists {
		if err := db.RemoveVmLive(ctx, vmName); err != nil {
			return fmt.Errorf("failed to remove VM from vm_live: %v", err)
		}
	}

	return nil
}

func checkNFSReadWrite(conn *grpc.ClientConn, path string, maxTries int, delay time.Duration) error {
	if maxTries <= 0 {
		maxTries = 1
	}
	if delay < 0 {
		delay = 0
	}

	var lastErr error
	for i := 0; i < maxTries; i++ {
		if err := nfs.CheckReadWrite(conn, path); err == nil {
			return nil
		} else {
			lastErr = err
		}
		if i < maxTries-1 && delay > 0 {
			time.Sleep(delay)
		}
	}
	if lastErr != nil {
		return lastErr
	}
	return fmt.Errorf("read/write check failed")
}

func (v *VirshService) StartAutoStartVms(ctx context.Context) error {
	return v.startAutoStartVms(ctx, "")
}

func (v *VirshService) StartAutoStartVmsForMachine(ctx context.Context, machineName string) error {
	machineName = strings.TrimSpace(machineName)
	if machineName == "" {
		return fmt.Errorf("machine name is required")
	}
	return v.startAutoStartVms(ctx, machineName)
}

var runVmMutex sync.Mutex

func (v *VirshService) startAutoStartVms(ctx context.Context, machineFilter string) error {
	const nfsMountPrefix = "/mnt/512SvMan/shared/"
	const nfsReadWriteTries = 10
	const nfsReadWriteDelay = 2 * time.Second
	const maxTries = 180 // 30 minutes at 10 second intervals
	const baseWaitTime = 60 * time.Second
	startupTimeOverLoad := env512.StartupTimeOverLoad // spacing between VM starts to avoid host overload

	if ctx == nil {
		ctx = context.Background()
	}

	autoStart, err := db.GetAllAutoStart(ctx)
	if err != nil {
		return err
	}

	runVm := func(vm *grpcVirsh.Vm, conn *protocol.ConnectionsStruct, auto db.AutoStart, tries int) bool {
		runVmMutex.Lock()
		defer runVmMutex.Unlock()

		// A revert owns the disk; it starts the VM itself when asked to.
		if err := refuseDuringRevert(context.Background(), vm.Name); err != nil {
			logger.Warnf("autostart skipped %s: %v", vm.Name, err)
			return true
		}

		// All NFS checks passed (or disk is not on NFS), try to start the VM
		startTime := time.Now()
		logger.Infof("start vm: %s at %s", vm.Name, startTime.Format("15:04:05"))
		if err := virsh.StartVm(context.Background(), conn.Connection, vm); err != nil {
			if strings.Contains(err.Error(), "domain is already running") {
				logger.Infof("started %s vm at %s (already running)", vm.Name, startTime.Format("15:04:05"))
				// Sleep 5 minutes before unlocking to ensure spacing between VM starts
				time.Sleep(startupTimeOverLoad)
				return true // success, VM already running
			}
			// Check if error is related to storage/NFS issues
			errLower := strings.ToLower(err.Error())
			if strings.Contains(errLower, "storage") || strings.Contains(errLower, "volume") ||
				strings.Contains(errLower, "cannot access") || strings.Contains(errLower, "no such file") ||
				strings.Contains(errLower, "stale") || strings.Contains(errLower, "nfs") {
				logger.Warnf("cannot start vm %s due to storage issue (NFS may not be ready): %v", vm.Name, err)
			} else {
				logger.Error("cannot start vm auto start: " + vm.Name + " err: " + err.Error())
			}
			return false // retry
		}

		// Wait for VM to start and verify it's running
		time.Sleep(baseWaitTime)

		vm, err = v.GetVmByName(auto.VmName)
		if err != nil {
			logger.Error("auto start vm does not exist: " + auto.VmName + " err: " + err.Error())
			return false // retry
		}
		if vm == nil {
			logger.Error("auto start vm does not exist: " + auto.VmName)
			return false // retry
		}
		if vm.State == grpcVirsh.VmState_RUNNING {
			logger.Infof("started %s vm at %s (successfully started after %d attempts)", vm.Name, startTime.Format("15:04:05"), tries)
			// Sleep 5 minutes before unlocking to ensure spacing between VM starts
			time.Sleep(startupTimeOverLoad)
			return true // success
		}
		return false // retry
	}

	for _, auto := range autoStart {
		if err := ctx.Err(); err != nil {
			return err
		}

		vm, err := v.GetVmByName(auto.VmName)
		if err != nil {
			logger.Error("auto start vm does not exist: " + auto.VmName + " err: " + err.Error())
			continue
		}
		if vm == nil {
			logger.Error("auto start vm does not exist: " + auto.VmName)
			continue
		}

		if vm.State == grpcVirsh.VmState_RUNNING {
			continue
		}
		if machineFilter != "" && vm.MachineName != machineFilter {
			continue
		}

		tries := 0
		for {
			if err := ctx.Err(); err != nil {
				return err
			}

			// Counted before the connection check, or a host that stays down blocks every later VM.
			tries++
			if tries == maxTries {
				logger.Error("Tried to start vm " + vm.Name + " " + fmt.Sprintf("%d", maxTries) + " times without success")
				break
			}

			//getting conn
			conn := protocol.GetConnectionByMachineName(vm.MachineName)
			if conn == nil || conn.Connection == nil {
				logger.Error("wtf how is not conn and found vm autostart bug wtfwtf")
				time.Sleep(baseWaitTime)
				continue
			}

			diskPath := strings.TrimSpace(vm.DiskPath)
			if diskPath != "" && strings.HasPrefix(diskPath, nfsMountPrefix) {
				// Step 1: Check if disk path/file exists
				logger.Infof("autostart vm %s: checking NFS disk path on %s (%s) [attempt %d/%d]", vm.Name, vm.MachineName, diskPath, tries, maxTries)
				found, err := nfs.CanFindFileOrDir(conn.Connection, diskPath)
				if err != nil {
					logger.Errorf("disk path check failed for vm %s on %s (%s): %v", vm.Name, vm.MachineName, diskPath, err)
					time.Sleep(baseWaitTime)
					continue
				}
				if !found {
					logger.Warnf("disk path not ready for vm %s on %s (%s) - waiting for NFS mount", vm.Name, vm.MachineName, diskPath)
					time.Sleep(baseWaitTime)
					continue
				}
				logger.Infof("autostart vm %s: disk path found on %s (%s)", vm.Name, vm.MachineName, diskPath)

				// Step 2: Check if the qcow2 file can actually be read (not stale NFS handle)
				// This catches the race condition where NFS appears mounted but files aren't accessible yet
				if strings.HasSuffix(strings.ToLower(diskPath), ".qcow2") || strings.HasSuffix(strings.ToLower(diskPath), ".raw") {
					logger.Infof("autostart vm %s: verifying disk file is readable on %s (%s)", vm.Name, vm.MachineName, diskPath)
					if err := nfs.CheckFileReadable(conn.Connection, diskPath); err != nil {
						logger.Warnf("qcow2 file not readable for vm %s on %s (%s): %v - NFS may still be initializing", vm.Name, vm.MachineName, diskPath, err)
						time.Sleep(baseWaitTime)
						continue
					}
					logger.Infof("autostart vm %s: disk file is readable on %s (%s)", vm.Name, vm.MachineName, diskPath)
				}

				// Step 3: Check NFS read/write capability on the parent directory
				// This ensures we can actually use the storage
				parentDir := filepath.Dir(diskPath)
				if err := checkNFSReadWrite(conn.Connection, parentDir, nfsReadWriteTries, nfsReadWriteDelay); err != nil {
					logger.Warnf("nfs read/write not ready for vm %s on %s (%s): %v", vm.Name, vm.MachineName, parentDir, err)
					time.Sleep(baseWaitTime)
					continue
				}
				logger.Infof("autostart vm %s: NFS read/write ok on %s (%s)", vm.Name, vm.MachineName, parentDir)
			}

			worked := runVm(vm, conn, auto, tries)
			if worked {
				break
			}
		}
	}
	return nil
}

func (v *VirshService) isVmLive(ctx context.Context, vmName string) (bool, error) {
	// Check if it's a live VM before deleting
	liveQuestion := false
	_, err := db.GetVmLiveByName(ctx, vmName)
	if err != nil {
		if err != sql.ErrNoRows {
			return false, err
		}
	} else {
		liveQuestion = true
	}
	return liveQuestion, nil
}

func requireUnchangedFile(path string, before os.FileInfo) error {
	after, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat %s: %w", path, err)
	}
	if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return fmt.Errorf("%s changed during the copy", path)
	}
	return nil
}

func (v *VirshService) MoveDisk(ctx context.Context, vmName string, nfsId int, newName string, templateID int) error {
	logErr := func(e error) error {
		logger.Error(e.Error())
		return e
	}

	//copy disk, undefine vm, define again with migrateColdVm
	vm, err := v.GetVmByName(vmName)
	if err != nil {
		return logErr(err)
	}
	if vm == nil {
		return logErr(fmt.Errorf("vm %s does not exist", vmName))
	}

	newName = strings.TrimSpace(newName)
	if newName == "" {
		return logErr(fmt.Errorf("new VM name is required"))
	}
	if newName == vmName {
		return logErr(fmt.Errorf("new VM name must differ from the source VM name"))
	}

	exists, err := virsh.DoesVMExist(newName)
	if err != nil {
		return logErr(fmt.Errorf("error checking if VM exists: %v", err))
	}
	if exists {
		return logErr(fmt.Errorf("a VM with the name %s already exists", newName))
	}

	if vm.State != grpcVirsh.VmState_SHUTOFF {
		return logErr(fmt.Errorf("vm %s needs to be shutdown", vmName))
	}
	// The source VM is deleted at the end, together with its TPM state.
	if err := refuseVTPM(vm); err != nil {
		return logErr(err)
	}
	vmNfs, err := v.GetNfsByVM(ctx, vm)
	if err != nil {
		return logErr(err)
	}
	if vmNfs == nfsId {
		return logErr(fmt.Errorf("cannot move disk to same nfs"))
	}

	// Check if it's a live VM before deleting
	liveQuestion, err := v.isVmLive(ctx, vmName)
	if err != nil {
		return logErr(err)
	}

	autoStartQuestion, err := db.GetAutoStartByName(ctx, vmName)
	if err != nil {
		return logErr(err)
	}

	//create folder for new vm
	//checks if nfsShareId exists also and creates finalFile path
	finalFile, err := v.ImportVmHelper(ctx, nfsId, newName)
	if err != nil {
		return logErr(err)
	}

	coldMigr := grpcVirsh.ColdMigrationRequest{
		VmName:      newName,
		DiskPath:    finalFile,
		Memory:      vm.DefinedRam,
		VCpus:       vm.DefinedCPUS,
		Network:     vm.Network,
		VncPassword: vm.VNCPassword,
		CpuXML:      vm.CPUXML,
		Live:        liveQuestion,
	}

	if _, err := v.prepareVMXMLTemplateForCreate(ctx, templateID, coldMigr.VmName, coldMigr.DiskPath); err != nil {
		return logErr(err)
	}

	marshaler := protojson.MarshalOptions{EmitUnpopulated: true, Indent: "  "}
	data, err := marshaler.Marshal(&coldMigr)
	if err != nil {
		logger.Debug("failed to marshal coldMigr: " + err.Error())
	} else {
		logger.Debug(string(data))
	}

	go func() {
		taskCtx, cancel := context.WithTimeout(context.Background(), longTaskTimeout)
		defer cancel()

		err := func() error {
			before, err := os.Stat(vm.DiskPath)
			if err != nil {
				_ = os.RemoveAll(filepath.Dir(finalFile))
				return fmt.Errorf("stat source disk: %w", err)
			}
			if err := copyFile(taskCtx, vm.DiskPath, finalFile, newName); err != nil {
				_ = os.RemoveAll(filepath.Dir(finalFile))
				return fmt.Errorf("copy disk: %w", err)
			}

			if err := v.ColdMigrateVm(taskCtx, vm.MachineName, &coldMigr, templateID); err != nil {
				return fmt.Errorf("ColdMigrateVm: %w", err)
			}

			// Never delete a source that ran after (or during) the copy.
			source, err := v.GetVmByName(vmName)
			if err != nil || source == nil || source.State != grpcVirsh.VmState_SHUTOFF {
				return fmt.Errorf("source VM %s is not confirmed shut off; kept it next to %s", vmName, newName)
			}
			if err := requireUnchangedFile(vm.DiskPath, before); err != nil {
				return fmt.Errorf("kept source VM %s next to %s: %w", vmName, newName, err)
			}

			if err := v.DeleteVM(taskCtx, vmName); err != nil {
				return fmt.Errorf("DeleteVM: %w", err)
			}

			if autoStartQuestion != nil {
				if err := db.AddAutoStart(taskCtx, newName); err != nil {
					return fmt.Errorf("AddAutoStart: %w", err)
				}
			}

			return nil
		}()

		if err != nil {
			logger.Error(err.Error())
			extra.SendWebsocketMessage(protoExtra.WebSocketsMessageType_Error, fmt.Sprintf("MoveDisk failed for %s: %v", vmName, err), vmName)
			sendImportantNotification("MoveDisk failed", err)
		}
	}()

	return nil
}

func (v *VirshService) ColdMigrate(ctx context.Context, vmName string, destinationMachine string, templateID int) error {
	logErr := func(e error) error {
		logger.Error(e.Error())
		return e
	}

	//undefine vm, define again with migrateCOldVM
	vm, err := v.GetVmByName(vmName)
	if err != nil {
		return logErr(err)
	}

	if vm == nil {
		return logErr(fmt.Errorf("vm %s does not exist", vmName))
	}
	if err := refuseVTPM(vm); err != nil {
		return logErr(err)
	}

	if vm.State != grpcVirsh.VmState_SHUTOFF {
		return logErr(fmt.Errorf("vm %s needs to be shutdown", vmName))
	}

	liveQuestion, err := v.isVmLive(ctx, vmName)
	if err != nil {
		return logErr(err)
	}

	conn := protocol.GetConnectionByMachineName(vm.MachineName)
	if conn == nil || conn.Connection == nil {
		return logErr(fmt.Errorf("machine %s is not connected", vm.MachineName))
	}

	if vm.MachineName == destinationMachine {
		return logErr(fmt.Errorf("destinationMachine can not be the same as origin machine"))
	}

	//check if it exists

	coldMigr := grpcVirsh.ColdMigrationRequest{
		VmName:      vmName,
		DiskPath:    vm.DiskPath,
		Memory:      vm.DefinedRam,
		VCpus:       vm.DefinedCPUS,
		Network:     vm.Network,
		VncPassword: vm.VNCPassword,
		CpuXML:      vm.CPUXML,
		Live:        liveQuestion,
	}

	if _, err := v.prepareVMXMLTemplateForCreate(ctx, templateID, coldMigr.VmName, coldMigr.DiskPath); err != nil {
		return logErr(err)
	}

	marshaler := protojson.MarshalOptions{EmitUnpopulated: true, Indent: "  "}
	data, err := marshaler.Marshal(&coldMigr)
	if err != nil {
		logger.Debug("failed to marshal coldMigr: " + err.Error())
	} else {
		logger.Debug(string(data))
	}

	go func() {
		taskCtx, cancel := context.WithTimeout(context.Background(), longTaskTimeout)
		defer cancel()

		err := func() error {
			if err := v.ColdMigrateVm(taskCtx, destinationMachine, &coldMigr, templateID); err != nil {
				return err
			}

			if err := virsh.UndefineVM(conn.Connection, vm); err != nil {
				return err
			}
			return nil
		}()

		if err != nil {
			logger.Error(err.Error())
			extra.SendWebsocketMessage(protoExtra.WebSocketsMessageType_Error, fmt.Sprintf("ColdMigrate failed for %s: %v", vmName, err), vmName)
			sendImportantNotification("ColdMigrate failed", err)
		}
	}()

	return nil
}
func (v *VirshService) CloneVM(ctx context.Context, vmName string, newName string, destinationMachine string, nfsId int, templateID int) error {
	logErr := func(e error) error {
		logger.Error(e.Error())
		return e
	}

	//copy disk, define

	vm, err := v.GetVmByName(vmName)
	if err != nil {
		return logErr(err)
	}

	if vm == nil {
		return logErr(fmt.Errorf("vm %s does not exist", vmName))
	}
	if err := refuseVTPM(vm); err != nil {
		return logErr(err)
	}

	newName = strings.TrimSpace(newName)
	if newName == "" {
		return logErr(fmt.Errorf("new VM name is required"))
	}
	if newName == vmName {
		return logErr(fmt.Errorf("new VM name must differ from the source VM name"))
	}

	exists, err := virsh.DoesVMExist(newName)
	if err != nil {
		return logErr(fmt.Errorf("error checking if VM exists: %v", err))
	}
	if exists {
		return logErr(fmt.Errorf("a VM with the name %s already exists", newName))
	}

	liveQuestion, err := v.isVmLive(ctx, vmName)
	if err != nil {
		return logErr(err)
	}

	//create folder for new vm
	//checks if nfsShareId exists also and creates finalFile path
	finalFile, err := v.ImportVmHelper(ctx, nfsId, newName)
	if err != nil {
		return logErr(err)
	}

	coldMigr := grpcVirsh.ColdMigrationRequest{
		VmName:      newName,
		DiskPath:    finalFile,
		Memory:      vm.DefinedRam,
		VCpus:       vm.DefinedCPUS,
		Network:     vm.Network,
		VncPassword: vm.VNCPassword,
		CpuXML:      vm.CPUXML,
		Live:        liveQuestion,
	}

	if _, err := v.prepareVMXMLTemplateForCreate(ctx, templateID, coldMigr.VmName, coldMigr.DiskPath); err != nil {
		return logErr(err)
	}

	logger.Debug("Clone request prepared for source VM " + vmName + " and destination VM " + newName)

	go func() {
		taskCtx, cancel := context.WithTimeout(context.Background(), longTaskTimeout)
		defer cancel()

		err := func() error {
			if err := copyVMDisk(taskCtx, vm, finalFile, vmName); err != nil {
				_ = os.RemoveAll(filepath.Dir(finalFile))
				return err
			}

			if err := v.ColdMigrateVm(taskCtx, destinationMachine, &coldMigr, templateID); err != nil {
				return err
			}
			return nil
		}()

		if err != nil {
			logger.Error(err.Error())
			extra.SendWebsocketMessage(protoExtra.WebSocketsMessageType_Error, fmt.Sprintf("CloneVM failed for %s: %v", newName, err), newName)
			sendImportantNotification("CloneVM failed", err)
		}
	}()

	return nil
}

// ─── CPU Pinning ─────────────────────────────────────────────────────────────

func (v *VirshService) SetCPUPinning(vmName string, rangeStart, rangeEnd int32, hyperThreading bool, socketID int32) error {
	exists, err := virsh.DoesVMExist(vmName)
	if err != nil {
		return fmt.Errorf("error checking if VM exists: %v", err)
	}
	if !exists {
		return fmt.Errorf("a VM with the name %s does not exist", vmName)
	}

	con := protocol.GetAllGRPCConnections()
	for _, conn := range con {
		vm, err := virsh.GetVmByName(conn, &grpcVirsh.GetVmByNameRequest{Name: vmName})
		if err != nil || vm == nil {
			continue
		}

		err = virsh.ApplyCPUPinningGRPC(conn, &grpcVirsh.CPUPinningRequest{
			VmName:         vmName,
			RangeStart:     rangeStart,
			RangeEnd:       rangeEnd,
			HyperThreading: hyperThreading,
			SocketId:       socketID,
		})
		if err != nil {
			return fmt.Errorf("failed to apply CPU pinning to VM %s: %v", vmName, err)
		}
		return nil
	}
	return fmt.Errorf("failed to find VM %s on any machine", vmName)
}

// DedicateSocket gives the VM every isolated core of one host socket. The slave checks all preconditions.
func (v *VirshService) DedicateSocket(vmName string, socketID int32) error {
	exists, err := virsh.DoesVMExist(vmName)
	if err != nil {
		return fmt.Errorf("error checking if VM exists: %v", err)
	}
	if !exists {
		return fmt.Errorf("a VM with the name %s does not exist", vmName)
	}

	con := protocol.GetAllGRPCConnections()
	for _, conn := range con {
		vm, err := virsh.GetVmByName(conn, &grpcVirsh.GetVmByNameRequest{Name: vmName})
		if err != nil || vm == nil {
			continue
		}

		err = virsh.DedicateSocketGRPC(conn, vmName, socketID)
		if status.Code(err) == codes.Unimplemented {
			return fmt.Errorf("machine %s does not support dedicating a socket; update the slave on %s", vm.MachineName, vm.MachineName)
		}
		if err != nil {
			return fmt.Errorf("failed to dedicate socket %d to VM %s: %s", socketID, vmName, status.Convert(err).Message())
		}
		return nil
	}
	return fmt.Errorf("failed to find VM %s on any machine", vmName)
}

func (v *VirshService) RemoveCPUPinning(vmName string) error {
	exists, err := virsh.DoesVMExist(vmName)
	if err != nil {
		return fmt.Errorf("error checking if VM exists: %v", err)
	}
	if !exists {
		return fmt.Errorf("a VM with the name %s does not exist", vmName)
	}

	con := protocol.GetAllGRPCConnections()
	for _, conn := range con {
		vm, err := virsh.GetVmByName(conn, &grpcVirsh.GetVmByNameRequest{Name: vmName})
		if err != nil || vm == nil {
			continue
		}

		err = virsh.RemoveCPUPinningGRPC(conn, vmName)
		if err != nil {
			return fmt.Errorf("failed to remove CPU pinning from VM %s: %v", vmName, err)
		}
		return nil
	}
	return fmt.Errorf("failed to find VM %s on any machine", vmName)
}

func (v *VirshService) GetCPUPinning(vmName string) (*grpcVirsh.CPUPinningResponse, error) {
	exists, err := virsh.DoesVMExist(vmName)
	if err != nil {
		return nil, fmt.Errorf("error checking if VM exists: %v", err)
	}
	if !exists {
		return nil, fmt.Errorf("a VM with the name %s does not exist", vmName)
	}

	con := protocol.GetAllGRPCConnections()
	for _, conn := range con {
		vm, err := virsh.GetVmByName(conn, &grpcVirsh.GetVmByNameRequest{Name: vmName})
		if err != nil || vm == nil {
			continue
		}

		resp, err := virsh.GetCPUPinningGRPC(conn, vmName)
		if err != nil {
			return nil, fmt.Errorf("failed to get CPU pinning for VM %s: %v", vmName, err)
		}
		return resp, nil
	}
	return nil, fmt.Errorf("failed to find VM %s on any machine", vmName)
}

func (v *VirshService) GetCPUTopology(machineName string) (*grpcVirsh.CPUTopologyResponse, error) {
	slave := protocol.GetConnectionByMachineName(machineName)
	if slave == nil || slave.Connection == nil {
		return nil, fmt.Errorf("slave %s not connected", machineName)
	}

	resp, err := virsh.GetCPUTopologyGRPC(slave.Connection)
	if err != nil {
		return nil, fmt.Errorf("failed to get CPU topology from %s: %v", machineName, err)
	}
	return resp, nil
}

func (v *VirshService) GetTunedAdmProfiles(machineName string) (*grpcVirsh.TunedAdmProfilesResponse, error) {
	slave := protocol.GetConnectionByMachineName(machineName)
	if slave == nil || slave.Connection == nil {
		return nil, fmt.Errorf("slave %s not connected", machineName)
	}

	resp, err := virsh.GetTunedAdmProfilesGRPC(slave.Connection)
	if err != nil {
		return nil, fmt.Errorf("failed to get tuned-adm profiles from %s: %v", machineName, err)
	}
	return resp, nil
}

func (v *VirshService) SetTunedAdmProfile(machineName, profile string) (*grpcVirsh.SetTunedAdmProfileResponse, error) {
	slave := protocol.GetConnectionByMachineName(machineName)
	if slave == nil || slave.Connection == nil {
		return nil, fmt.Errorf("slave %s not connected", machineName)
	}

	resp, err := virsh.SetTunedAdmProfileGRPC(slave.Connection, profile)
	if err != nil {
		return nil, fmt.Errorf("failed to set tuned-adm profile on %s: %v", machineName, err)
	}
	return resp, nil
}

func (v *VirshService) GetIrqBalanceState(machineName string) (*grpcVirsh.IrqBalanceStateResponse, error) {
	slave := protocol.GetConnectionByMachineName(machineName)
	if slave == nil || slave.Connection == nil {
		return nil, fmt.Errorf("slave %s not connected", machineName)
	}

	resp, err := virsh.GetIrqBalanceStateGRPC(slave.Connection)
	if err != nil {
		return nil, fmt.Errorf("failed to get irqbalance state from %s: %v", machineName, err)
	}
	return resp, nil
}

func (v *VirshService) SetIrqBalanceState(machineName string, enabled bool) (*grpcVirsh.SetIrqBalanceStateResponse, error) {
	slave := protocol.GetConnectionByMachineName(machineName)
	if slave == nil || slave.Connection == nil {
		return nil, fmt.Errorf("slave %s not connected", machineName)
	}

	resp, err := virsh.SetIrqBalanceStateGRPC(slave.Connection, enabled)
	if err != nil {
		return nil, fmt.Errorf("failed to set irqbalance state on %s: %v", machineName, err)
	}
	return resp, nil
}

func (v *VirshService) GetHostCoreIsolation(machineName string) (*grpcVirsh.HostCoreIsolationStateResponse, error) {
	slave := protocol.GetConnectionByMachineName(machineName)
	if slave == nil || slave.Connection == nil {
		return nil, fmt.Errorf("slave %s not connected", machineName)
	}

	resp, err := virsh.GetHostCoreIsolationGRPC(slave.Connection)
	if err != nil {
		return nil, fmt.Errorf("failed to get host core isolation from %s: %v", machineName, err)
	}
	return resp, nil
}

func (v *VirshService) SetHostCoreIsolation(machineName string, req *grpcVirsh.SetHostCoreIsolationRequest) (*grpcVirsh.HostCoreIsolationStateResponse, error) {
	slave := protocol.GetConnectionByMachineName(machineName)
	if slave == nil || slave.Connection == nil {
		return nil, fmt.Errorf("slave %s not connected", machineName)
	}

	resp, err := virsh.SetHostCoreIsolationGRPC(slave.Connection, req)
	if err != nil {
		return nil, fmt.Errorf("failed to set host core isolation on %s: %v", machineName, err)
	}
	return resp, nil
}

func (v *VirshService) RemoveHostCoreIsolation(machineName string) (*grpcVirsh.HostCoreIsolationStateResponse, error) {
	slave := protocol.GetConnectionByMachineName(machineName)
	if slave == nil || slave.Connection == nil {
		return nil, fmt.Errorf("slave %s not connected", machineName)
	}

	resp, err := virsh.RemoveHostCoreIsolationGRPC(slave.Connection)
	if err != nil {
		return nil, fmt.Errorf("failed to remove host core isolation on %s: %v", machineName, err)
	}
	return resp, nil
}

func (v *VirshService) GetHostHugePages(machineName string) (*grpcVirsh.HostHugePagesStateResponse, error) {
	slave := protocol.GetConnectionByMachineName(machineName)
	if slave == nil || slave.Connection == nil {
		return nil, fmt.Errorf("slave %s not connected", machineName)
	}

	resp, err := virsh.GetHostHugePagesGRPC(slave.Connection)
	if err != nil {
		return nil, fmt.Errorf("failed to get host hugepages from %s: %v", machineName, err)
	}
	return resp, nil
}

func (v *VirshService) SetHostHugePages(machineName string, req *grpcVirsh.SetHostHugePagesRequest) (*grpcVirsh.HostHugePagesStateResponse, error) {
	slave := protocol.GetConnectionByMachineName(machineName)
	if slave == nil || slave.Connection == nil {
		return nil, fmt.Errorf("slave %s not connected", machineName)
	}

	resp, err := virsh.SetHostHugePagesGRPC(slave.Connection, req)
	if err != nil {
		return nil, fmt.Errorf("failed to set host hugepages on %s: %v", machineName, err)
	}
	return resp, nil
}

func (v *VirshService) RemoveHostHugePages(machineName string) (*grpcVirsh.HostHugePagesStateResponse, error) {
	slave := protocol.GetConnectionByMachineName(machineName)
	if slave == nil || slave.Connection == nil {
		return nil, fmt.Errorf("slave %s not connected", machineName)
	}

	resp, err := virsh.RemoveHostHugePagesGRPC(slave.Connection)
	if err != nil {
		return nil, fmt.Errorf("failed to remove host hugepages on %s: %v", machineName, err)
	}
	return resp, nil
}
