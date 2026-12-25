package api

import (
	"512SvMan/db"
	"512SvMan/env512"
	"512SvMan/extra"
	"512SvMan/protocol"
	"512SvMan/services"
	"512SvMan/virsh"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	proto "github.com/Maruqes/512SvMan/api/proto/extra"
	grpcVirsh "github.com/Maruqes/512SvMan/api/proto/virsh"
	"github.com/Maruqes/512SvMan/logger"
	"github.com/go-chi/chi/v5"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
)

func getCpuFeatures(w http.ResponseWriter, r *http.Request) {
	virshServices := services.VirshService{}
	w.Header().Set("Content-Type", "application/json")

	var slaveNames []string
	for _, raw := range r.URL.Query()["slavesnames"] {
		for _, name := range strings.Split(raw, ",") {
			if trimmed := strings.TrimSpace(name); trimmed != "" {
				slaveNames = append(slaveNames, trimmed)
			}
		}
	}

	features, err := virshServices.GetCpuDisableFeatures(slaveNames)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	data, err := json.Marshal(features)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Write(data)
}

func createVM(w http.ResponseWriter, r *http.Request) {
	type VMRequest struct {
		MachineName string `json:"machine_name"`
		Name        string `json:"name"`
		Memory      int32  `json:"memory"`
		Vcpu        int32  `json:"vcpu"`
		DiskSizeGB  int32  `json:"disk_sizeGB"`
		TemplateID  int    `json:"template_id"`
		IsoID       int    `json:"iso_id"`
		NfsShareId  int    `json:"nfs_share_id"`
		Network     string `json:"network"`
		VNCPassword string `json:"VNC_password"`
		CpuXml      string `json:"cpu_xml"`
		Live        bool   `json:"live"`
		AutoStart   bool   `json:"auto_start"`
		IsWindows   bool   `json:"is_windows"`
	}

	var vmReq VMRequest
	err := json.NewDecoder(r.Body).Decode(&vmReq)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	if vmReq.Live {
		err = virshServices.CreateLiveVM(r.Context(), vmReq.MachineName, vmReq.Name, vmReq.Memory, vmReq.Vcpu, vmReq.NfsShareId, vmReq.DiskSizeGB, vmReq.IsoID, vmReq.Network, vmReq.VNCPassword, vmReq.CpuXml, vmReq.AutoStart, vmReq.IsWindows, vmReq.TemplateID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

	} else {
		err = virshServices.CreateVM(r.Context(), vmReq.MachineName, vmReq.Name, vmReq.Memory, vmReq.Vcpu, vmReq.NfsShareId, vmReq.DiskSizeGB, vmReq.IsoID, vmReq.Network, vmReq.VNCPassword, vmReq.CpuXml, vmReq.AutoStart, vmReq.IsWindows, vmReq.TemplateID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

	}

	w.WriteHeader(http.StatusCreated)
	w.Write([]byte("VM created successfully"))
}

func migrateLiveVM(w http.ResponseWriter, r *http.Request) {
	//get origin machine name
	//get destination machine name
	//get vm name
	//get live bool
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	type MigrateRequest struct {
		OriginMachine      string `json:"origin_machine"`
		DestinationMachine string `json:"destination_machine"`
		Live               bool   `json:"live"`
		TimeoutSeconds     int    `json:"timeout"`
	}

	var migReq MigrateRequest
	err := json.NewDecoder(r.Body).Decode(&migReq)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}

	err = virshServices.MigrateVm(r.Context(), migReq.OriginMachine, migReq.DestinationMachine, vmName, migReq.Live, migReq.TimeoutSeconds)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
	w.Write([]byte("VM migrated successfully"))
}

func getAllVms(w http.ResponseWriter, r *http.Request) {

	virshServices := services.VirshService{}
	start := time.Now()
	logger.Infof("getAllVms: start")

	res, _, err := virshServices.GetAllVms(r.Context())
	if err != nil {
		logger.Infof("getAllVms: GetAllVms error after %s: %v", time.Since(start).Round(time.Millisecond), err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	logger.Infof("getAllVms: got %d VMs in %s", len(res), time.Since(start).Round(time.Millisecond))

	// Batch fetch all auto-start and NFS data upfront to avoid per-VM DB calls
	autoStartMap, err := db.GetAllAutoStartVmNames(r.Context())
	if err != nil {
		logger.Warnf("getAllVms: failed to get auto-start map: %v", err)
		autoStartMap = make(map[string]bool)
	}

	nfsShares, err := db.GetAllNFShares(r.Context())
	if err != nil {
		logger.Warnf("getAllVms: failed to get NFS shares: %v", err)
		nfsShares = nil
	}

	opts := protojson.MarshalOptions{
		EmitUnpopulated: true,
		UseEnumNumbers:  true,
	}

	var wg sync.WaitGroup
	var firstErr error
	var firstErrMu sync.Mutex
	payload := make([]map[string]interface{}, len(res))

	setFirstErr := func(err error) {
		if err == nil {
			return
		}
		firstErrMu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		firstErrMu.Unlock()
	}

	resolveHasVNC := func(vm services.VmType) bool {
		if vm.Vm == nil {
			return false
		}
		// Use VideoModelType from the VM data (already fetched from slave)
		// This avoids extra gRPC calls per VM
		modelType := strings.ToLower(strings.TrimSpace(vm.Vm.VideoModelType))
		if modelType != "" {
			return modelType != "none"
		}
		// Fallback: check if VNC port is set and valid
		return strings.TrimSpace(vm.Vm.NovncPort) != "" && vm.Vm.NovncPort != "0"
	}

	// Helper to find NFS ID from pre-fetched shares using disk path matching
	findNfsIdByDiskPath := func(diskPath string) int {
		if diskPath == "" || nfsShares == nil {
			return 0
		}
		diskPath = filepath.Clean(diskPath)
		var matchedID int
		var longestLen int
		for _, share := range nfsShares {
			base := filepath.Clean(share.Target)
			if base == "" {
				continue
			}
			// Check if diskPath is within or under the share path
			if base == "/" {
				if strings.HasPrefix(diskPath, "/") && len(base) > longestLen {
					matchedID = share.Id
					longestLen = len(base)
				}
			} else if strings.HasPrefix(diskPath, base) {
				if len(diskPath) == len(base) || diskPath[len(base)] == '/' {
					if len(base) > longestLen {
						matchedID = share.Id
						longestLen = len(base)
					}
				}
			}
		}
		return matchedID
	}

	processVM := func(idx int, vm services.VmType) {

		// Use pre-fetched autoStart map instead of per-VM DB query
		autoStart := autoStartMap[vm.Name]
		hasVNC := resolveHasVNC(vm)

		vmMap := map[string]interface{}{
			"isLive":    vm.IsLive,
			"autoStart": autoStart,
			"hasvnc":    hasVNC,
		}

		if vm.Vm != nil {
			raw, err := opts.Marshal(vm.Vm)
			if err != nil {
				setFirstErr(err)
				return
			}

			if err := json.Unmarshal(raw, &vmMap); err != nil {
				setFirstErr(err)
				return
			}
		}
		vmMap["isLive"] = vm.IsLive
		vmMap["autoStart"] = autoStart
		vmMap["hasvnc"] = hasVNC
		vmMap["novnclink"] = env512.MAIN_LINK + fmt.Sprintf("/novnc/vnc.html?path=/novnc/ws%%3Fvm%%3D%v", vmMap["name"])
		if vm.Vm != nil {
			// Use pre-fetched NFS shares instead of per-VM query
			if nfsID := findNfsIdByDiskPath(vm.Vm.DiskPath); nfsID > 0 {
				vmMap["nfs_id"] = nfsID
			}
		}

		payload[idx] = vmMap
	}

	for i, vm := range res {
		wg.Add(1)
		go func(idx int, vm services.VmType) {
			defer wg.Done()
			processVM(idx, vm)
		}(i, vm)
	}

	wg.Wait()

	if firstErr != nil {
		http.Error(w, firstErr.Error(), http.StatusInternalServerError)
		return
	}

	data, err := json.Marshal(payload)
	if err != nil {
		logger.Infof("getAllVms: marshal payload fail after %s: %v", time.Since(start).Round(time.Millisecond), err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Write(data)
}

func deleteVM(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	err := virshServices.DeleteVM(r.Context(), vmName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
	w.Write([]byte("VM deleted successfully"))
}

func startVM(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	err := virshServices.StartVM(r.Context(), vmName)
	if errors.Is(err, services.ErrRevertConflict) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
	w.Write([]byte("VM started successfully"))
}

func shutdownVM(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	err := virshServices.ShutdownVM(vmName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
	w.Write([]byte("VM shutdown successfully"))
}

func forceShutdownVM(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	err := virshServices.ForceShutdownVM(vmName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
	w.Write([]byte("VM force shutdown successfully"))
}

func restartVM(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	err := virshServices.RestartVM(vmName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
	w.Write([]byte("VM rebooted successfully"))
}

func getVmByName(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	vm, err := virshServices.GetVmByName(vmName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if vm == nil {
		http.Error(w, "VM not found", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	data, err := json.Marshal(vm)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Write(data)
}

func editVM(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	type EditVMRequest struct {
		Memory     int32 `json:"memory,omitempty"`
		Vcpu       int32 `json:"vcpu,omitempty"`
		DiskSizeGB int32 `json:"disk_sizeGB,omitempty"`
	}

	var editReq EditVMRequest
	err := json.NewDecoder(r.Body).Decode(&editReq)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	err = virshServices.EditVM(vmName, int(editReq.Vcpu), int(editReq.Memory), int(editReq.DiskSizeGB))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
	w.Write([]byte("VM edited successfully"))
}

func updateCpuXml(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	type UpdateCpuRequest struct {
		MachineName string `json:"machine_name"`
		CpuXml      string `json:"cpu_xml"`
	}

	var cpuReq UpdateCpuRequest
	err := json.NewDecoder(r.Body).Decode(&cpuReq)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	err = virshServices.UpdateCpuXml(r.Context(), cpuReq.MachineName, vmName, cpuReq.CpuXml)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
	w.Write([]byte("CPU XML updated successfully"))
}

func getCpuXML(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	type GetCpuXMLRequest struct {
		MachineName string `json:"machine_name"`
	}

	var cpuReq GetCpuXMLRequest
	err := json.NewDecoder(r.Body).Decode(&cpuReq)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	cpuXml, err := virshServices.GetCpuXML(cpuReq.MachineName, vmName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	data, err := json.Marshal(struct {
		CpuXML string `json:"cpu_xml"`
	}{
		CpuXML: cpuXml,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Write(data)
}

func getVmXML(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	machineName := strings.TrimSpace(r.URL.Query().Get("machine_name"))
	if machineName == "" {
		vm, err := virshServices.GetVmByName(vmName)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if vm == nil {
			http.Error(w, "VM not found", http.StatusNotFound)
			return
		}
		machineName = vm.MachineName
	}

	vmXml, err := virshServices.GetVmXML(machineName, vmName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	data, err := json.Marshal(struct {
		VmXML       string `json:"vm_xml"`
		MachineName string `json:"machine_name"`
	}{
		VmXML:       vmXml,
		MachineName: machineName,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Write(data)
}

func updateVmXML(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	type UpdateVmXMLRequest struct {
		MachineName string `json:"machine_name"`
		VmXML       string `json:"vm_xml"`
	}

	var req UpdateVmXMLRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	req.VmXML = strings.TrimSpace(req.VmXML)
	if req.VmXML == "" {
		http.Error(w, "vm_xml is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	req.MachineName = strings.TrimSpace(req.MachineName)
	if req.MachineName == "" {
		vm, err := virshServices.GetVmByName(vmName)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if vm == nil {
			http.Error(w, "VM not found", http.StatusNotFound)
			return
		}
		req.MachineName = vm.MachineName
	}

	if err := virshServices.UpdateVmXML(r.Context(), req.MachineName, vmName, req.VmXML); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
	w.Write([]byte("VM XML updated successfully"))
}

func removeIso(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	err := virshServices.RemoveIso(vmName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
	w.Write([]byte("ISO removed from VM successfully"))
}

func addVmDiskToVM(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	var req struct {
		VMDiskID int `json:"vm_disk_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	defer r.Body.Close()
	if req.VMDiskID <= 0 {
		http.Error(w, "vm_disk_id is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	res, err := virshServices.AddVMDisk(r.Context(), vmName, req.VMDiskID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(res); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func listVmDisksForVM(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	virshServices := services.VirshService{}
	res, err := virshServices.ListVMDisk(r.Context(), vmName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(res); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func removeVmDiskFromVM(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	id, err := strconv.Atoi(chi.URLParam(r, "vm_disk_id"))
	if err != nil || id <= 0 {
		http.Error(w, "invalid vm_disk_id", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	res, err := virshServices.RemoveVMDisk(r.Context(), vmName, id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(res); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func changeVmNetwork(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}
	type Req struct {
		NewNetwork string `json:"new_network"`
	}

	var req Req
	err := json.NewDecoder(r.Body).Decode(&req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}

	err = virshServices.ChangeNetwork(vmName, req.NewNetwork)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}

func changeVmVncPassword(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	type Req struct {
		NewPassword string `json:"new_password"`
	}

	var req Req
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.NewPassword) == "" {
		http.Error(w, "new_password is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	if err := virshServices.ChangeVncPassword(vmName, req.NewPassword); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}

func addSSHKey(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	type Req struct {
		SshKey string `json:"ssh_key"`
	}

	var req Req
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	if strings.TrimSpace(req.SshKey) == "" {
		http.Error(w, "ssh_key is required", http.StatusBadRequest)
		return
	}

	caller := GetTokenFromContext(r)
	svc := services.VirshService{}

	err := svc.AddSSHKey(vmName, req.SshKey)
	if err != nil {
		logger.Errorf("add_ssh_key %s failed: %v", vmName, err)
		switch {
		case errors.Is(err, services.ErrVMNotFound):
			http.Error(w, "vm not found", http.StatusNotFound)
		case strings.HasPrefix(err.Error(), "invalid ssh key"):
			http.Error(w, err.Error(), http.StatusBadRequest)
		default:
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
		return
	}

	logger.Infof("ssh key added to vm %s by %s", vmName, caller)
	w.WriteHeader(http.StatusOK)
}

func addNoVNCVideo(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	if err := virshServices.AddNoVNCVideo(vmName); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}

func removeNoVNCVideo(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	if err := virshServices.RemoveNoVNCVideo(vmName); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}

func getNoVNCVideo(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	resp, err := virshServices.GetNoVNCVideo(vmName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	data, err := json.Marshal(resp)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Write(data)
}

func getMemoryBallooning(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	resp, err := virshServices.GetMemoryBallooning(vmName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	data, err := json.Marshal(resp)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Write(data)
}

func setMemoryBallooning(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	type reqBody struct {
		Enable *bool `json:"enable"`
	}

	var req reqBody
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}
	if req.Enable == nil {
		http.Error(w, "enable is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	if err := virshServices.SetMemoryBallooning(vmName, *req.Enable); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}

func getHugePages(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	resp, err := virshServices.GetHugePages(vmName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	data, err := json.Marshal(resp)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Write(data)
}

func setHugePages(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	type reqBody struct {
		Enable *bool `json:"enable"`
	}

	var req reqBody
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}
	if req.Enable == nil {
		http.Error(w, "enable is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	if err := virshServices.SetHugePages(vmName, *req.Enable); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}

func listMachineTypes(w http.ResponseWriter, r *http.Request) {
	machineName := chi.URLParam(r, "machine_name")
	if machineName == "" {
		http.Error(w, "machine_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	machineTypes, err := virshServices.ListMachineTypes(machineName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	data, err := json.Marshal(struct {
		MachineTypes []string `json:"machine_types"`
	}{
		MachineTypes: machineTypes,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Write(data)
}

func setMachineType(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	type reqBody struct {
		MachineType string `json:"machine_type"`
	}

	var req reqBody
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}
	req.MachineType = strings.TrimSpace(req.MachineType)
	if req.MachineType == "" {
		http.Error(w, "machine_type is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	resp, err := virshServices.SetMachineType(vmName, req.MachineType)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	data, err := json.Marshal(struct {
		VMName      string `json:"vm_name"`
		MachineType string `json:"machine_type"`
	}{
		VMName:      resp.VmName,
		MachineType: resp.MachineType,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
	w.Write(data)
}

func getKVMHidden(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	resp, err := virshServices.GetKVMHidden(vmName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	data, err := json.Marshal(struct {
		VMName string `json:"vm_name"`
		Hidden bool   `json:"hidden"`
	}{
		VMName: resp.VmName,
		Hidden: resp.Hidden,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Write(data)
}

func setKVMHidden(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	type reqBody struct {
		Hidden *bool `json:"hidden"`
	}

	var req reqBody
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}
	if req.Hidden == nil {
		http.Error(w, "hidden is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	resp, err := virshServices.SetKVMHidden(vmName, *req.Hidden)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	data, err := json.Marshal(struct {
		VMName string `json:"vm_name"`
		Hidden bool   `json:"hidden"`
	}{
		VMName: resp.VmName,
		Hidden: resp.Hidden,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
	w.Write(data)
}

func getHyperV(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	resp, err := virshServices.GetHyperV(vmName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	data, err := json.Marshal(struct {
		VMName string `json:"vm_name"`
		HyperV bool   `json:"hyperv"`
	}{
		VMName: resp.VmName,
		HyperV: resp.Hyperv,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Write(data)
}

type tpmJSON struct {
	VMName  string `json:"vm_name"`
	Enabled bool   `json:"enabled"`
	Model   string `json:"model"`
}

func getTPM(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}
	resp, err := (&services.VirshService{}).GetTPM(vmName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(tpmJSON{VMName: resp.VmName, Enabled: resp.Enabled, Model: resp.Model})
}

func setTPM(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}
	if req.Enabled == nil {
		http.Error(w, "enabled is required", http.StatusBadRequest)
		return
	}
	resp, err := (&services.VirshService{}).SetTPM(vmName, *req.Enabled)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(tpmJSON{VMName: resp.VmName, Enabled: resp.Enabled, Model: resp.Model})
}

func setHyperV(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	type reqBody struct {
		HyperV *bool `json:"hyperv"`
	}

	var req reqBody
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}
	if req.HyperV == nil {
		http.Error(w, "hyperv is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	resp, err := virshServices.SetHyperV(vmName, *req.HyperV)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	data, err := json.Marshal(struct {
		VMName string `json:"vm_name"`
		HyperV bool   `json:"hyperv"`
	}{
		VMName: resp.VmName,
		HyperV: resp.Hyperv,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
	w.Write(data)
}

func resumeVm(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	err := virshServices.ResumeVM(vmName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
	w.Write([]byte("VM resumed successfully"))
}

func pauseVm(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	err := virshServices.PauseVM(vmName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
	w.Write([]byte("VM paused successfully"))
}
func exportVM(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	nfsServices := services.NFSService{}
	vm, err := virshServices.GetVmByName(vmName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if vm == nil {
		http.Error(w, "VM not found", http.StatusNotFound)
		return
	}

	err = nfsServices.SyncNFSSlavesByMachineName(vm.MachineName)
	if err != nil {
		http.Error(w, "cant sync nfs across all slaves", http.StatusInternalServerError)
		return
	}

	if vm.State != grpcVirsh.VmState_SHUTOFF {
		http.Error(w, "VM must be shut off to export", http.StatusBadRequest)
		return
	}

	extension := ".qcow2"

	w.Header().Set("Content-Disposition", "attachment; filename=\""+vmName+extension+"\"")
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, vm.DiskPath)
}

const bufSize = 8 << 20 // 8 MiB
func q(r *http.Request, key string) string {
	return strings.TrimSpace(r.URL.Query().Get(key))
}

type VMRequestImport struct {
	Slave_name  string `json:"slave_name"`
	NfsShareId  int    `json:"nfs_share_id"`
	VmName      string `json:"vm_name"`
	Memory      int32  `json:"memory"`
	Vcpu        int32  `json:"vcpu"`
	Network     string `json:"network"`
	VNCPassword string `json:"VNC_password"`
	CpuXML      string `json:"cpu_xml"`
	TemplateID  int    `json:"template_id"`
	Live        bool   `json:"live"`
}

func readVMRequest(r *http.Request) (*VMRequestImport, error) {
	var vmReq VMRequestImport
	var err error

	vmReq.Slave_name = q(r, "slave_name")
	vmReq.VmName = q(r, "vm_name")
	if vmReq.Slave_name == "" || vmReq.VmName == "" {
		return nil, fmt.Errorf("slave_name and vm_name are required")
	}

	nfsShareIDStr := q(r, "nfs_share_id")
	if nfsShareIDStr == "" {
		return nil, fmt.Errorf("nfs_share_id is required")
	}
	nfsID, err := strconv.Atoi(nfsShareIDStr)
	if err != nil {
		return nil, fmt.Errorf("invalid nfs_share_id: %v", err)
	}
	vmReq.NfsShareId = nfsID

	if s := q(r, "memory"); s != "" {
		v, err := strconv.ParseInt(s, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("invalid memory: %v", err)
		}
		vmReq.Memory = int32(v)
	}
	if s := q(r, "vcpu"); s != "" {
		v, err := strconv.ParseInt(s, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("invalid vcpu: %v", err)
		}
		vmReq.Vcpu = int32(v)
	}
	vmReq.Network = q(r, "network")
	vmReq.VNCPassword = q(r, "VNC_password")
	vmReq.CpuXML = q(r, "cpu_xml") // URL-encode on client if it includes <, >, " …
	if s := q(r, "template_id"); s != "" {
		v, err := strconv.Atoi(s)
		if err != nil {
			return nil, fmt.Errorf("invalid template_id: %v", err)
		}
		vmReq.TemplateID = v
	}
	if s := q(r, "live"); s != "" {
		vmReq.Live = s == "true"
	}

	return &vmReq, nil
}

func copyBodyToFile(ctx context.Context, dst io.Writer, src io.Reader, buf []byte, expectedBytes int64) error {
	var written int64

	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		nr, er := src.Read(buf)
		if nr > 0 {
			nw, ew := dst.Write(buf[:nr])
			if nw != nr {
				return io.ErrShortWrite
			}
			if ew != nil {
				return ew
			}
			written += int64(nw)
		}

		if er != nil {
			if er == io.EOF {
				break
			}
			return er
		}
	}

	if expectedBytes > 0 && written != expectedBytes {
		return fmt.Errorf("incomplete upload: wrote %d of %d bytes", written, expectedBytes)
	}

	return nil
}

func importVM(w http.ResponseWriter, r *http.Request) {

	if r.Method != http.MethodPut {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	ctx := r.Context()

	vmReq, err := readVMRequest(r)
	if err != nil {
		http.Error(w, "invalid request: "+err.Error(), http.StatusBadRequest)
		return
	}

	if r.ContentLength <= 0 {
		http.Error(w, "Content-Length required", http.StatusLengthRequired)
		return
	}

	virshService := services.VirshService{}

	vm, err := virshService.GetVmByName(vmReq.VmName)
	if err != nil {
		http.Error(w, "error checking existing VMs: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if vm != nil {
		http.Error(w, "a VM with this name already exists", http.StatusConflict)
		return
	}

	slaveMachine := protocol.GetConnectionByMachineName(vmReq.Slave_name)
	if slaveMachine == nil {
		http.Error(w, "slave machine not found", http.StatusNotFound)
		return
	}

	//checks if nfsShareId exists also and creates finalFile path
	finalFile, err := virshService.ImportVmHelper(ctx, vmReq.NfsShareId, vmReq.VmName)
	if err != nil {
		http.Error(w, "error preparing import: "+err.Error(), http.StatusInternalServerError)
		return
	}

	tmpDir := filepath.Dir(finalFile)
	tmp := finalFile + ".part"

	cleanup := true
	defer func() {
		if !cleanup {
			return
		}
		_ = os.Remove(tmp)
		_ = os.Remove(finalFile)
		_ = os.RemoveAll(tmpDir)
	}()

	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		http.Error(w, "open error", http.StatusInternalServerError)
		return
	}
	defer func() {
		if f != nil {
			_ = f.Close()
		}
	}()

	body := http.MaxBytesReader(w, r.Body, r.ContentLength)
	defer body.Close()

	readDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			body.Close()
		case <-readDone:
		}
	}()
	defer close(readDone)

	buf := make([]byte, bufSize)
	if err := copyBodyToFile(ctx, f, body, buf, r.ContentLength); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			status = http.StatusRequestTimeout
		}
		http.Error(w, "write error: "+err.Error(), status)
		return
	}
	if err := f.Sync(); err != nil {
		http.Error(w, "sync error: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if err := f.Close(); err != nil {
		http.Error(w, "close error: "+err.Error(), http.StatusInternalServerError)
		return
	}
	f = nil

	if err := os.Rename(tmp, finalFile); err != nil {
		http.Error(w, "finalize error: "+err.Error(), http.StatusInternalServerError)
		return
	}

	if err := ctx.Err(); err != nil {
		http.Error(w, "request canceled: "+err.Error(), http.StatusRequestTimeout)
		return
	}

	// A client that disconnects after the upload must not interrupt VM creation.
	err = virshService.ColdMigrateVm(
		context.WithoutCancel(ctx),
		vmReq.Slave_name,
		&grpcVirsh.ColdMigrationRequest{
			VmName:      vmReq.VmName,
			DiskPath:    finalFile,
			Memory:      vmReq.Memory,
			VCpus:       vmReq.Vcpu,
			Network:     vmReq.Network,
			VncPassword: vmReq.VNCPassword,
			CpuXML:      vmReq.CpuXML,
			Live:        vmReq.Live,
		},
		vmReq.TemplateID,
	)
	if err != nil {
		// A later step can fail after the VM is defined: never delete the disk of an existing VM.
		cleanup = vmConfirmedAbsent(slaveMachine.Connection, vmReq.VmName)
		http.Error(w, "error creating VM after import: "+err.Error(), http.StatusInternalServerError)
		return
	}

	cleanup = false
	w.WriteHeader(http.StatusCreated)
}

// vmConfirmedAbsent is true only when the host answered and has no VM called name.
func vmConfirmedAbsent(conn *grpc.ClientConn, name string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := virsh.GetAllVms(ctx, conn, &grpcVirsh.Empty{})
	if err != nil || len(res.Warnings) > 0 {
		return false
	}
	for _, vm := range res.Vms {
		if vm.Name == name {
			return false
		}
	}
	return true
}

func backupVM(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	nfsID := chi.URLParam(r, "nfs_id")
	if nfsID == "" {
		http.Error(w, "nfs_id is required", http.StatusBadRequest)
		return
	}

	nfsIdInt, err := strconv.Atoi(nfsID)
	if err != nil {
		http.Error(w, "nfs id is not a number, problem atoi", http.StatusBadRequest)
		return
	}

	nfsServices := services.NFSService{}
	virshServices := services.VirshService{}

	vm, err := virshServices.GetVmByName(vmName)
	if err != nil {
		http.Error(w, "cant get vm by name", http.StatusInternalServerError)
		return
	}
	if vm == nil {
		http.Error(w, "vm not found", http.StatusNotFound)
		return
	}

	err = nfsServices.SyncNFSSlavesByMachineName(vm.MachineName)
	if err != nil {
		http.Error(w, "cant sync nfs across all slaves", http.StatusInternalServerError)
		return
	}

	err = virshServices.BackupVM(r.Context(), vmName, nfsIdInt, false)
	if errors.Is(err, services.ErrRevertConflict) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "was not possible to backup your vm err: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}

func caniseefileorfolder(path string) (bool, float64) {
	info, err := os.Stat(path)
	if err != nil {
		return false, 0
	}
	sizeGB := float64(info.Size()) / (1024 * 1024 * 1024)
	return true, sizeGB
}

func getAllBackups(w http.ResponseWriter, r *http.Request) {
	var virshBackups []db.VirshBackup
	var err error
	// Optional vm_name narrows the list to one VM's timeline; the shape is unchanged.
	if vmName := strings.TrimSpace(r.URL.Query().Get("vm_name")); vmName != "" {
		virshBackups, err = db.GetVirshBackupsByName(r.Context(), vmName)
	} else {
		virshBackups, err = db.GetAllVirshBackups(r.Context())
	}
	if err != nil {
		http.Error(w, "error getting all backups "+err.Error(), http.StatusInternalServerError)
		return
	}
	type Res struct {
		DbRes db.VirshBackup `json:"db_res"`
		Live  bool           `json:"live"`
		Size  float64        `json:"size"`
	}

	var res []Res

	for i := 0; i < len(virshBackups); i++ {
		bak := virshBackups[i]
		exists, sizeGB := caniseefileorfolder(bak.Path)
		nres := Res{
			DbRes: bak,
			Live:  exists,
			Size:  sizeGB,
		}
		res = append(res, nres)
	}

	w.Header().Set("Content-Type", "application/json")
	data, err := json.Marshal(res)
	if err != nil {
		http.Error(w, "error getting all backups "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
	w.Write(data)
}

func downloadBackup(w http.ResponseWriter, r *http.Request) {
	backupId := chi.URLParam(r, "backup_id")
	if backupId == "" {
		http.Error(w, "backup_id is required", http.StatusBadRequest)
		return
	}

	backupIdInt, err := strconv.Atoi(backupId)
	if err != nil {
		http.Error(w, "error with backup_id "+err.Error(), http.StatusBadRequest)
		return
	}

	bak, err := db.GetVirshBackupById(r.Context(), backupIdInt)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if bak == nil {
		http.Error(w, "bak not found", http.StatusNotFound)
		return
	}

	filename := filepath.Base(bak.Path)
	w.Header().Set("Content-Disposition", "attachment; filename=\""+filename+"\"")
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, bak.Path)
}

// ask for new vmname ans use import code
func useBackup(w http.ResponseWriter, r *http.Request) {
	//backup_id
	//new_vm_name
	backupId := chi.URLParam(r, "backup_id")
	if backupId == "" {
		http.Error(w, "backup_id is required", http.StatusBadRequest)
		return
	}

	backupIdInt, err := strconv.Atoi(backupId)
	if err != nil {
		http.Error(w, "error on backupId", http.StatusBadRequest)
		return
	}

	var vmReq VMRequestImport
	err = json.NewDecoder(r.Body).Decode(&vmReq)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	err = virshServices.UseBackup(r.Context(), backupIdInt,
		vmReq.Slave_name, vmReq.NfsShareId,
		&grpcVirsh.ColdMigrationRequest{
			VmName:      vmReq.VmName,
			Memory:      vmReq.Memory,
			VCpus:       vmReq.Vcpu,
			Network:     vmReq.Network,
			VncPassword: vmReq.VNCPassword,
			CpuXML:      vmReq.CpuXML,
			DiskPath:    "", //UseBackup FUNCTION WILL SET THIS
			Live:        vmReq.Live,
		},
		vmReq.TemplateID)
	if err != nil {
		http.Error(w, "was not possible to backup your vm err: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}

// revertBackup starts an in-place revert of the backup's VM; the outcome is
// reported by notification and RevertVM websocket messages.
func revertBackup(w http.ResponseWriter, r *http.Request) {
	backupID, err := strconv.Atoi(chi.URLParam(r, "backup_id"))
	if err != nil || backupID <= 0 {
		http.Error(w, "valid backup_id is required", http.StatusBadRequest)
		return
	}
	var req struct {
		StartAfter bool `json:"start_after"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid body: "+err.Error(), http.StatusBadRequest)
			return
		}
	}
	virshServices := services.VirshService{}
	err = virshServices.RevertBackup(r.Context(), backupID, req.StartAfter)
	switch {
	case err == nil:
	case errors.Is(err, services.ErrRevertInvalid):
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	case errors.Is(err, services.ErrRevertNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	case errors.Is(err, services.ErrRevertConflict):
		http.Error(w, err.Error(), http.StatusConflict)
		return
	default:
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	backup, _ := db.GetVirshBackupById(r.Context(), backupID)
	vmName := ""
	if backup != nil {
		vmName = backup.Name
	}
	writeJSONWithStatus(w, http.StatusAccepted, map[string]any{"status": "started", "vm_name": vmName, "backup_id": backupID})
}

func deleteBackup(w http.ResponseWriter, r *http.Request) {
	backupId := chi.URLParam(r, "backup_id")
	if backupId == "" {
		http.Error(w, "backup_id is required", http.StatusBadRequest)
		return
	}

	backupIdInt, err := strconv.Atoi(backupId)
	if err != nil {
		http.Error(w, "error with backup_id "+err.Error(), http.StatusBadRequest)
		return
	}
	virshServices := services.VirshService{}
	err = virshServices.DeleteBackup(r.Context(), backupIdInt)
	if errors.Is(err, services.ErrRevertConflict) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func autoStart(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	type msg struct {
		AutoStart bool `json:"auto_start"`
	}

	var m msg
	if err := json.NewDecoder(r.Body).Decode(&m); err != nil && err != io.EOF {
		http.Error(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	err := virshServices.AutoStart(r.Context(), vmName, m.AutoStart)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}

func setVmLive(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	type msg struct {
		Enable *bool `json:"enable"`
	}

	var m msg
	if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
		http.Error(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}
	if m.Enable == nil {
		http.Error(w, "enable is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	if err := virshServices.SetVmLive(r.Context(), vmName, *m.Enable); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}

func createAutoBak(w http.ResponseWriter, r *http.Request) {
	type Req struct {
		VmName           string   `json:"vm_name"`
		FrequencyDays    int      `json:"frequency_days"`
		MinTime          db.Clock `json:"min_time"`
		MaxTime          db.Clock `json:"max_time"`
		NfsMountId       int      `json:"nfs_mount_id"`
		MaxBackupsRetain int      `json:"max_backups_retain"`
	}

	var req Req
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
		http.Error(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	err := virshServices.CreateAutoBak(r.Context(), db.AutomaticBackup{
		VmName:           req.VmName,
		FrequencyDays:    req.FrequencyDays,
		MaxTime:          req.MaxTime,
		MinTime:          req.MinTime,
		NfsMountId:       req.NfsMountId,
		MaxBackupsRetain: req.MaxBackupsRetain,
		Enabled:          true,
	})

	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}
func getAutoBak(w http.ResponseWriter, r *http.Request) {
	baks, err := db.GetAllAutomaticBackups(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	data, err := json.Marshal(baks)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Write(data)
}
func updateAutoBak(w http.ResponseWriter, r *http.Request) {
	autoBakId := chi.URLParam(r, "id")
	if autoBakId == "" {
		http.Error(w, "autoBakId is required", http.StatusBadRequest)
		return
	}

	type Req struct {
		VmName           string   `json:"vm_name"`
		FrequencyDays    int      `json:"frequency_days"`
		MinTime          db.Clock `json:"min_time"`
		MaxTime          db.Clock `json:"max_time"`
		NfsMountId       int      `json:"nfs_mount_id"`
		MaxBackupsRetain int      `json:"max_backups_retain"`
	}

	var req Req
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
		http.Error(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}

	autoBakIdInt, err := strconv.Atoi(autoBakId)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	virshServices := services.VirshService{}
	err = virshServices.UpdateAutoBak(r.Context(), autoBakIdInt, db.AutomaticBackup{
		VmName:           req.VmName,
		FrequencyDays:    req.FrequencyDays,
		MaxTime:          req.MaxTime,
		MinTime:          req.MinTime,
		NfsMountId:       req.NfsMountId,
		MaxBackupsRetain: req.MaxBackupsRetain,
		Enabled:          true,
	})

	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}
func deleteAutoBak(w http.ResponseWriter, r *http.Request) {
	autoBakId := chi.URLParam(r, "id")
	if autoBakId == "" {
		http.Error(w, "autoBakId is required", http.StatusBadRequest)
		return
	}

	autoBakIdInt, err := strconv.Atoi(autoBakId)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	virshServices := services.VirshService{}
	err = virshServices.DeleteAutoBak(r.Context(), autoBakIdInt)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}
func enableAutoBak(w http.ResponseWriter, r *http.Request) {
	autoBakId := chi.URLParam(r, "id")
	if autoBakId == "" {
		http.Error(w, "autoBakId is required", http.StatusBadRequest)
		return
	}

	autoBakIdInt, err := strconv.Atoi(autoBakId)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	virshServices := services.VirshService{}
	err = virshServices.EnableAutoBak(r.Context(), autoBakIdInt)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}
func disableAutoBak(w http.ResponseWriter, r *http.Request) {
	autoBakId := chi.URLParam(r, "id")
	if autoBakId == "" {
		http.Error(w, "autoBakId is required", http.StatusBadRequest)
		return
	}

	autoBakIdInt, err := strconv.Atoi(autoBakId)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	virshServices := services.VirshService{}
	err = virshServices.DisableAutoBak(r.Context(), autoBakIdInt)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}

func moveDisk(w http.ResponseWriter, r *http.Request) {
	vm_name := chi.URLParam(r, "vm_name")
	if vm_name == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	dest_nfs := chi.URLParam(r, "dest_nfs")
	if dest_nfs == "" {
		http.Error(w, "dest_nfs is required", http.StatusBadRequest)
		return
	}

	// parse optional new_name from JSON body
	type MoveReq struct {
		NewName    string `json:"new_name"`
		TemplateID int    `json:"template_id"`
	}
	var mr MoveReq
	if err := json.NewDecoder(r.Body).Decode(&mr); err != nil && err != io.EOF {
		http.Error(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}
	newName := strings.TrimSpace(mr.NewName)

	// convert dest_nfs to int
	destNfs, err := strconv.Atoi(dest_nfs)
	if err != nil {
		http.Error(w, "invalid dest_nfs: "+err.Error(), http.StatusBadRequest)
		return
	}

	virshService := services.VirshService{}
	err = virshService.MoveDisk(r.Context(), vm_name, destNfs, newName, mr.TemplateID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}

func coldMigrate(w http.ResponseWriter, r *http.Request) {
	vm_name := chi.URLParam(r, "vm_name")
	if vm_name == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	dest_machine_name := chi.URLParam(r, "dest_machine_name")
	if dest_machine_name == "" {
		http.Error(w, "dest_machine_name is required", http.StatusBadRequest)
		return
	}

	type ColdMigrateRequest struct {
		TemplateID int `json:"template_id"`
	}
	var creq ColdMigrateRequest
	if err := json.NewDecoder(r.Body).Decode(&creq); err != nil && err != io.EOF {
		http.Error(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}

	virshService := services.VirshService{}
	err := virshService.ColdMigrate(r.Context(), vm_name, dest_machine_name, creq.TemplateID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}

func cloneVM(w http.ResponseWriter, r *http.Request) {
	vm_name := chi.URLParam(r, "vm_name")
	if vm_name == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	dest_machine_name := chi.URLParam(r, "dest_machine_name")
	if dest_machine_name == "" {
		http.Error(w, "dest_machine_name is required", http.StatusBadRequest)
		return
	}

	dest_nfs := chi.URLParam(r, "dest_nfs")
	if dest_nfs == "" {
		http.Error(w, "dest_nfs is required", http.StatusBadRequest)
		return
	}

	// parse new name from JSON body
	type CloneRequest struct {
		NewName    string `json:"new_name"`
		TemplateID int    `json:"template_id"`
	}
	var creq CloneRequest
	if err := json.NewDecoder(r.Body).Decode(&creq); err != nil && err != io.EOF {
		http.Error(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}
	newName := strings.TrimSpace(creq.NewName)

	// convert dest_nfs to int
	destNfs, err := strconv.Atoi(dest_nfs)
	if err != nil {
		http.Error(w, "invalid dest_nfs: "+err.Error(), http.StatusBadRequest)
		return
	}

	virshService := services.VirshService{}
	err = virshService.CloneVM(r.Context(), vm_name, newName, dest_machine_name, destNfs, creq.TemplateID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}

func websocketusInfoVms() {
	virshService := services.VirshService{}
	vm, warn, err := virshService.GetAllVms(context.Background())
	if err != nil {
		logger.Error(err.Error())
		return
	}

	if len(warn) > 0 {
		for _, w := range warn {
			logger.Warn(w)
		}
	}
	data, err := json.Marshal(vm)
	if err != nil {
		return
	}
	extra.SendWebsocketMessage(proto.WebSocketsMessageType_VMInfo, string(data), "")
}

// ─── CPU Pinning API ─────────────────────────────────────────────────────────

type cpuPinningAPIRequest struct {
	RangeStart     int32
	RangeEnd       int32
	HyperThreading bool
	SocketID       int32
}

func decodeCPUPinningAPIRequest(r io.Reader) (cpuPinningAPIRequest, error) {
	type rawCPUPinningRequest struct {
		RangeStart          *int32 `json:"range_start"`
		RangeStartCamel     *int32 `json:"rangeStart"`
		RangeEnd            *int32 `json:"range_end"`
		RangeEndCamel       *int32 `json:"rangeEnd"`
		HyperThreading      *bool  `json:"hyper_threading"`
		HyperThreadingCamel *bool  `json:"hyperThreading"`
		SocketID            *int32 `json:"socket_id"`
		SocketIDCamel       *int32 `json:"socketId"`
	}

	var raw rawCPUPinningRequest
	if err := json.NewDecoder(r).Decode(&raw); err != nil {
		return cpuPinningAPIRequest{}, err
	}

	req := cpuPinningAPIRequest{
		RangeStart:     firstInt32(raw.RangeStart, raw.RangeStartCamel),
		RangeEnd:       firstInt32(raw.RangeEnd, raw.RangeEndCamel),
		HyperThreading: firstBool(raw.HyperThreading, raw.HyperThreadingCamel),
		SocketID:       firstInt32(raw.SocketID, raw.SocketIDCamel),
	}
	return req, nil
}

func firstInt32(values ...*int32) int32 {
	for _, value := range values {
		if value != nil {
			return *value
		}
	}
	return 0
}

func firstBool(values ...*bool) bool {
	for _, value := range values {
		if value != nil {
			return *value
		}
	}
	return false
}

func setCPUPinning(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	req, err := decodeCPUPinningAPIRequest(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	err = virshServices.SetCPUPinning(vmName, req.RangeStart, req.RangeEnd, req.HyperThreading, req.SocketID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
	w.Write([]byte("CPU pinning applied successfully"))
}

func dedicateSocket(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	// Pointer: 0 is a valid socket, so a missing socket_id must be told apart.
	var req struct {
		SocketID *int32 `json:"socket_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if req.SocketID == nil || *req.SocketID < 0 {
		http.Error(w, "socket_id is required and must be >= 0", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	if err := virshServices.DedicateSocket(vmName, *req.SocketID); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
	w.Write([]byte("Socket dedicated successfully"))
}

func removeCPUPinning(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	err := virshServices.RemoveCPUPinning(vmName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
	w.Write([]byte("CPU pinning removed successfully"))
}

func getCPUPinning(w http.ResponseWriter, r *http.Request) {
	vmName := chi.URLParam(r, "vm_name")
	if vmName == "" {
		http.Error(w, "vm_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	resp, err := virshServices.GetCPUPinning(vmName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	opts := protojson.MarshalOptions{EmitUnpopulated: true}
	data, err := opts.Marshal(resp)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

func getCPUTopology(w http.ResponseWriter, r *http.Request) {
	machineName := chi.URLParam(r, "machine_name")
	if machineName == "" {
		http.Error(w, "machine_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	resp, err := virshServices.GetCPUTopology(machineName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	opts := protojson.MarshalOptions{EmitUnpopulated: true}
	data, err := opts.Marshal(resp)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

func getTunedAdmProfiles(w http.ResponseWriter, r *http.Request) {
	machineName := chi.URLParam(r, "machine_name")
	if machineName == "" {
		http.Error(w, "machine_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	resp, err := virshServices.GetTunedAdmProfiles(machineName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	opts := protojson.MarshalOptions{EmitUnpopulated: true}
	data, err := opts.Marshal(resp)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

func setTunedAdmProfile(w http.ResponseWriter, r *http.Request) {
	machineName := chi.URLParam(r, "machine_name")
	if machineName == "" {
		http.Error(w, "machine_name is required", http.StatusBadRequest)
		return
	}

	type tunedAdmProfileRequest struct {
		Profile string `json:"profile"`
	}

	var req tunedAdmProfileRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	req.Profile = strings.TrimSpace(req.Profile)
	if req.Profile == "" {
		http.Error(w, "profile is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	resp, err := virshServices.SetTunedAdmProfile(machineName, req.Profile)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	opts := protojson.MarshalOptions{EmitUnpopulated: true}
	data, err := opts.Marshal(resp)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

func getIrqBalanceState(w http.ResponseWriter, r *http.Request) {
	machineName := chi.URLParam(r, "machine_name")
	if machineName == "" {
		http.Error(w, "machine_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	resp, err := virshServices.GetIrqBalanceState(machineName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	opts := protojson.MarshalOptions{EmitUnpopulated: true}
	data, err := opts.Marshal(resp)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

func setIrqBalanceState(w http.ResponseWriter, r *http.Request) {
	machineName := chi.URLParam(r, "machine_name")
	if machineName == "" {
		http.Error(w, "machine_name is required", http.StatusBadRequest)
		return
	}

	type irqBalanceStateRequest struct {
		Enabled *bool `json:"enabled"`
	}

	var req irqBalanceStateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if req.Enabled == nil {
		http.Error(w, "enabled is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	resp, err := virshServices.SetIrqBalanceState(machineName, *req.Enabled)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	opts := protojson.MarshalOptions{EmitUnpopulated: true}
	data, err := opts.Marshal(resp)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

func getHostCoreIsolation(w http.ResponseWriter, r *http.Request) {
	machineName := chi.URLParam(r, "machine_name")
	if machineName == "" {
		http.Error(w, "machine_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	resp, err := virshServices.GetHostCoreIsolation(machineName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	opts := protojson.MarshalOptions{EmitUnpopulated: true}
	data, err := opts.Marshal(resp)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

func setHostCoreIsolation(w http.ResponseWriter, r *http.Request) {
	machineName := chi.URLParam(r, "machine_name")
	if machineName == "" {
		http.Error(w, "machine_name is required", http.StatusBadRequest)
		return
	}

	type coreIsolationSocketReq struct {
		SocketID    *int32  `json:"socket_id"`
		CoreIndices []int32 `json:"core_indices"`
	}
	type coreIsolationReq struct {
		Sockets []coreIsolationSocketReq `json:"sockets"`
	}

	var req coreIsolationReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if len(req.Sockets) == 0 {
		http.Error(w, "sockets is required and cannot be empty", http.StatusBadRequest)
		return
	}

	grpcReq := &grpcVirsh.SetHostCoreIsolationRequest{}
	for i, s := range req.Sockets {
		if s.SocketID == nil {
			http.Error(w, fmt.Sprintf("sockets[%d].socket_id is required", i), http.StatusBadRequest)
			return
		}
		if len(s.CoreIndices) == 0 {
			http.Error(w, fmt.Sprintf("sockets[%d].core_indices is required and cannot be empty", i), http.StatusBadRequest)
			return
		}
		for _, idx := range s.CoreIndices {
			if idx < 0 {
				http.Error(w, fmt.Sprintf("sockets[%d].core_indices must be >= 0", i), http.StatusBadRequest)
				return
			}
		}

		grpcReq.Sockets = append(grpcReq.Sockets, &grpcVirsh.HostCoreIsolationSocketSelection{
			SocketId:    *s.SocketID,
			CoreIndices: append([]int32(nil), s.CoreIndices...),
		})
	}

	virshServices := services.VirshService{}
	resp, err := virshServices.SetHostCoreIsolation(machineName, grpcReq)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	opts := protojson.MarshalOptions{EmitUnpopulated: true}
	data, err := opts.Marshal(resp)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

func removeHostCoreIsolation(w http.ResponseWriter, r *http.Request) {
	machineName := chi.URLParam(r, "machine_name")
	if machineName == "" {
		http.Error(w, "machine_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	resp, err := virshServices.RemoveHostCoreIsolation(machineName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	opts := protojson.MarshalOptions{EmitUnpopulated: true}
	data, err := opts.Marshal(resp)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

func getHostHugePages(w http.ResponseWriter, r *http.Request) {
	machineName := chi.URLParam(r, "machine_name")
	if machineName == "" {
		http.Error(w, "machine_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	resp, err := virshServices.GetHostHugePages(machineName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	opts := protojson.MarshalOptions{EmitUnpopulated: true}
	data, err := opts.Marshal(resp)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

func setHostHugePages(w http.ResponseWriter, r *http.Request) {
	machineName := chi.URLParam(r, "machine_name")
	if machineName == "" {
		http.Error(w, "machine_name is required", http.StatusBadRequest)
		return
	}

	type reqBody struct {
		PageSize  string `json:"page_size"`
		PageCount *int32 `json:"page_count"`
	}

	var req reqBody
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.PageSize) == "" {
		http.Error(w, "page_size is required", http.StatusBadRequest)
		return
	}
	if req.PageCount == nil {
		http.Error(w, "page_count is required", http.StatusBadRequest)
		return
	}
	if *req.PageCount <= 0 {
		http.Error(w, "page_count must be > 0", http.StatusBadRequest)
		return
	}

	grpcReq := &grpcVirsh.SetHostHugePagesRequest{
		PageSize:  strings.TrimSpace(req.PageSize),
		PageCount: *req.PageCount,
	}

	virshServices := services.VirshService{}
	resp, err := virshServices.SetHostHugePages(machineName, grpcReq)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	opts := protojson.MarshalOptions{EmitUnpopulated: true}
	data, err := opts.Marshal(resp)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

func removeHostHugePages(w http.ResponseWriter, r *http.Request) {
	machineName := chi.URLParam(r, "machine_name")
	if machineName == "" {
		http.Error(w, "machine_name is required", http.StatusBadRequest)
		return
	}

	virshServices := services.VirshService{}
	resp, err := virshServices.RemoveHostHugePages(machineName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	opts := protojson.MarshalOptions{EmitUnpopulated: true}
	data, err := opts.Marshal(resp)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

func setupVirshAPI(r chi.Router) chi.Router {
	extra.RegisterCallFunction(websocketusInfoVms)
	return r.Route("/virsh", func(r chi.Router) {
		setupVirshXMLTemplatesAPI(r)

		r.Get("/getcpudisablefeatures", getCpuFeatures)
		r.Get("/getallvms", getAllVms)
		r.Post("/createvm", createVM)

		r.Post("/migratevm/{vm_name}", migrateLiveVM)
		r.Post("/updatecpuxml/{vm_name}", updateCpuXml)
		r.Get("/cpuxml/{vm_name}", getCpuXML)
		r.Post("/updatevmxml/{vm_name}", updateVmXML)
		r.Get("/vmxml/{vm_name}", getVmXML)
		r.Get("/snapshot/{vm_name}", getVMSnapshot)

		//controll
		r.Delete("/deletevm/{vm_name}", deleteVM)
		r.Post("/startvm/{vm_name}", startVM)
		r.Post("/shutdownvm/{vm_name}", shutdownVM)
		r.Post("/forceshutdownvm/{vm_name}", forceShutdownVM)
		r.Post("/restartvm/{vm_name}", restartVM)
		r.Post("/editvm/{vm_name}", editVM)
		r.Post("/pausevm/{vm_name}", pauseVm)
		r.Post("/resumevm/{vm_name}", resumeVm)
		r.Get("/getvmbyname/{vm_name}", getVmByName)
		r.Post("/removeiso/{vm_name}", removeIso)
		r.Post("/vm_disk/{vm_name}", addVmDiskToVM)
		r.Get("/vm_disk/{vm_name}", listVmDisksForVM)
		r.Delete("/vm_disk/{vm_name}/{vm_disk_id}", removeVmDiskFromVM)

		r.Post("/change_vm_network/{vm_name}", changeVmNetwork)
		r.Post("/change_vnc_password/{vm_name}", changeVmVncPassword)
		r.Post("/add_ssh_key/{vm_name}", addSSHKey)
		r.Post("/novncvideo/add/{vm_name}", addNoVNCVideo)
		r.Post("/novncvideo/remove/{vm_name}", removeNoVNCVideo)
		r.Get("/novncvideo/{vm_name}", getNoVNCVideo)
		r.Get("/ballooning/{vm_name}", getMemoryBallooning)
		r.Post("/ballooning/{vm_name}", setMemoryBallooning)
		r.Get("/hugepages/{vm_name}", getHugePages)
		r.Post("/hugepages/{vm_name}", setHugePages)
		r.Get("/machine_types/{machine_name}", listMachineTypes)
		r.Post("/machine_type/{vm_name}", setMachineType)
		r.Get("/kvm/{vm_name}", getKVMHidden)
		r.Post("/kvm/{vm_name}", setKVMHidden)
		r.Get("/hyperv/{vm_name}", getHyperV)
		r.Post("/hyperv/{vm_name}", setHyperV)
		r.Get("/tpm/{vm_name}", getTPM)
		r.Post("/tpm/{vm_name}", setTPM)

		//cpu pinning
		r.Post("/cpupinning/{vm_name}", setCPUPinning)
		r.Delete("/cpupinning/{vm_name}", removeCPUPinning)
		r.Get("/cpupinning/{vm_name}", getCPUPinning)
		r.Post("/dedicatesocket/{vm_name}", dedicateSocket)
		r.Get("/cputopology/{machine_name}", getCPUTopology)
		r.Get("/tunedadm/{machine_name}", getTunedAdmProfiles)
		r.Post("/tunedadm/{machine_name}", setTunedAdmProfile)
		r.Get("/irqbalance/{machine_name}", getIrqBalanceState)
		r.Post("/irqbalance/{machine_name}", setIrqBalanceState)
		r.Get("/coreisolation/{machine_name}", getHostCoreIsolation)
		r.Post("/coreisolation/{machine_name}", setHostCoreIsolation)
		r.Put("/coreisolation/{machine_name}", setHostCoreIsolation)
		r.Delete("/coreisolation/{machine_name}", removeHostCoreIsolation)
		r.Get("/hosthugepages/{machine_name}", getHostHugePages)
		r.Get("/hostsnapshot/{machine_name}", getHostBootSnapshot)
		r.Post("/hosthugepages/{machine_name}", setHostHugePages)
		r.Put("/hosthugepages/{machine_name}", setHostHugePages)
		r.Delete("/hosthugepages/{machine_name}", removeHostHugePages)

		//move
		r.Post("/moveDisk/{vm_name}/{dest_nfs}", moveDisk)
		r.Post("/coldMigrate/{vm_name}/{dest_machine_name}", coldMigrate)
		r.Post("/cloneVM/{vm_name}/{dest_nfs}/{dest_machine_name}", cloneVM)

		//export/import
		r.Get("/export/{vm_name}", exportVM)
		r.Put("/import", importVM)

		//backups
		r.Post("/backup/{vm_name}/{nfs_id}", backupVM)
		r.Get("/backups", getAllBackups)
		r.Get("/downloadbackup/{backup_id}", downloadBackup)
		r.Post("/useBackup/{backup_id}", useBackup)
		r.Delete("/deleteBackup/{backup_id}", deleteBackup)
		r.Post("/revertBackup/{backup_id}", revertBackup)

		r.Post("/autostart/{vm_name}", autoStart)
		r.Post("/vmlive/{vm_name}", setVmLive)

		//automatic backups
		r.Post("/autobak", createAutoBak)
		r.Get("/autobak", getAutoBak)
		r.Put("/autobak/{id}", updateAutoBak)
		r.Delete("/autobak/{id}", deleteAutoBak)
		r.Patch("/autopak/enable/{id}", enableAutoBak)
		r.Patch("/autopak/disable/{id}", disableAutoBak)
	})
}

/*
VM STATE REFERENCE (libvirt / gRPC mapping)
-------------------------------------------

VmState_NOSTATE
    → VM has no defined state (initial, unknown, or transitional).
    → Usually seen after libvirt reconnects or before VM is defined.

VmState_RUNNING
    → VM is currently running and executing normally.
    → Guest OS is active and CPUs are working.

VmState_BLOCKED
    → VM is running but blocked on I/O.
    → Common during heavy disk or network operations.
    → Not an error; usually temporary.

VmState_PAUSED
    → VM execution is paused (manually or by the hypervisor).
    → CPU stopped, RAM kept in memory.
    → Can be resumed instantly.

VmState_SHUTDOWN
    → VM is in the process of shutting down.
    → Guest OS is still running, completing its power-off sequence.
    → Temporary transition before SHUTOFF.

VmState_SHUTOFF
    → VM is completely powered off.
    → No CPU, no memory, process fully stopped.
    → Safe for migration, cloning, or deletion.

VmState_CRASHED
    → VM crashed unexpectedly (e.g., kernel panic or QEMU failure).
    → Process exited abnormally, requires manual restart.

VmState_PMSUSPENDED
    → VM is suspended/hibernated via power management.
    → CPU paused, memory contents saved (to disk or RAM snapshot).
    → Can be resumed later to same state.

VmState_UNKNOWN (if defined in your enum)
    → State could not be determined (e.g., communication failure).
    → Should be treated carefully — recheck or skip operations.

-------------------------------------------
Typical usage examples:

// 1. Check if VM is safe for cold migration
if vm.State != VmState_SHUTOFF {
    return fmt.Errorf("VM must be powered off before migration")
}

// 2. Allow off or suspended as safe states
if vm.State != VmState_SHUTOFF && vm.State != VmState_PMSUSPENDED {
    return fmt.Errorf("VM must be off or suspended")
}

// 3. Detect if VM crashed
if vm.State == VmState_CRASHED {
    log.Warnf("VM %s crashed unexpectedly", vm.Name)
}

-------------------------------------------
Notes:
    • NOSTATE      → undefined / unknown
    • RUNNING      → active, executing
    • BLOCKED      → waiting on I/O
    • PAUSED       → stopped temporarily
    • SHUTDOWN     → shutting down (transitional)
    • SHUTOFF      → fully off
    • CRASHED      → aborted unexpectedly
    • PMSUSPENDED  → hibernated (can resume)
*/
