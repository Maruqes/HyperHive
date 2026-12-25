# Virtual machines

Local implementation updated 2026-10-20. The registry has **65 VM tools**. This batch used disposable API fixtures; no production mutation, real hypervisor/disk operation or deployment was performed. New secure snapshot prerequisites must be deployed together with the matching API/RPC implementations before VM writes work; older backends fail closed.

## Coverage and disposition

The original selected area contained 80 HTTP method/path pairs across `master/api/virsh.go`, `virsh_xml_templates.go`, and `vm_disk.go`. Two additive read-only snapshot helper endpoints, the excluded backup revert and socket dedication bring the current raw inventory to 84. Helpers do not earn coverage without a registered public tool.

| Measure | Supported / denominator | Coverage |
| --- | --- | --- |
| Original selected raw routes | 64 / 80 | 80.00% |
| Current raw routes, including snapshot helpers | 65 / 84 | 77.38% |
| Current policy-permitted original routes, excluding 16 remaining exclusions | 64 / 64 | 100.00% |
| Current non-excluded routes, including internal-only helpers | 65 / 67 | 97.01% |

The user explicitly authorized VM creation, autostart/live flag changes, automatic schedule creation/update/enable and SSH key injection on 2026-10-20. Six prior exclusions are now implemented; SSH injection uses a retained primary-disk artifact for guest recovery. Both snapshot helpers remain internal-only, so raw coverage is below 100%.

## Registered endpoint mapping

Every tool has explicit `hyperhive/risk` metadata and a matching risk description. Medium operations require a recorded preflight without a prompt. High and very high operations require a supported human option picker for each invocation; no argument can self-approve a call.

| Tool | Method | Path | Risk |
| --- | --- | --- | --- |
| `remove_vm_isos` | POST | `/virsh/removeiso/{vm_name}` | high |
| `create_vm` | POST | `/virsh/createvm` | high |
| `set_vm_autostart` | POST | `/virsh/autostart/{vm_name}` | medium |
| `set_vm_live` | POST | `/virsh/vmlive/{vm_name}` | high |
| `create_vm_automatic_backup` | POST | `/virsh/autobak` | very high |
| `update_vm_automatic_backup` | PUT | `/virsh/autobak/{id}` | very high |
| `enable_vm_automatic_backup` | PATCH | `/virsh/autopak/enable/{id}` | very high |
| `add_vm_ssh_key` | POST | `/virsh/add_ssh_key/{vm_name}` | very high |
| `add_vm_video` | POST | `/virsh/novncvideo/add/{vm_name}` | high |
| `attach_vm_disk` | POST | `/virsh/vm_disk/{vm_name}` | high |
| `backup_vm` | POST | `/virsh/backup/{vm_name}/{nfs_id}` | high |
| `clone_vm` | POST | `/virsh/cloneVM/{vm_name}/{dest_nfs}/{dest_machine_name}` | high |
| `create_vm_xml_template` | POST | `/virsh/xmltemplates/` | medium |
| `disable_vm_automatic_backup` | PATCH | `/virsh/autopak/disable/{id}` | medium |
| `download_vm_backup` | GET | `/virsh/downloadbackup/{backup_id}` | low |
| `edit_vm` | POST | `/virsh/editvm/{vm_name}` | high |
| `export_vm` | GET | `/virsh/export/{vm_name}` | medium |
| `force_shutdown_vm` | POST | `/virsh/forceshutdownvm/{vm_name}` | very high |
| `get_vm` | GET | `/virsh/getvmbyname/{vm_name}` | low |
| `get_vm_ballooning` | GET | `/virsh/ballooning/{vm_name}` | low |
| `get_vm_core_isolation` | GET | `/virsh/coreisolation/{machine_name}` | low |
| `get_vm_cpu_disable_features` | GET | `/virsh/getcpudisablefeatures` | low |
| `get_vm_cpu_pinning` | GET | `/virsh/cpupinning/{vm_name}` | low |
| `get_vm_cpu_topology` | GET | `/virsh/cputopology/{machine_name}` | low |
| `get_vm_cpu_xml` | GET | `/virsh/cpuxml/{vm_name}` | low |
| `get_vm_host_hugepages` | GET | `/virsh/hosthugepages/{machine_name}` | low |
| `get_vm_hugepages` | GET | `/virsh/hugepages/{vm_name}` | low |
| `get_vm_hyperv` | GET | `/virsh/hyperv/{vm_name}` | low |
| `get_vm_irqbalance` | GET | `/virsh/irqbalance/{machine_name}` | low |
| `get_vm_kvm` | GET | `/virsh/kvm/{vm_name}` | low |
| `get_vm_tuned_profiles` | GET | `/virsh/tunedadm/{machine_name}` | low |
| `get_vm_video` | GET | `/virsh/novncvideo/{vm_name}` | low |
| `get_vm_xml` | GET | `/virsh/vmxml/{vm_name}` | low |
| `get_vm_xml_template` | GET | `/virsh/xmltemplates/{id}` | low |
| `grow_vm_disk` | POST | `/vm-disk/{id}/grow` | high |
| `list_vm_attached_disks` | GET | `/virsh/vm_disk/{vm_name}` | low |
| `list_vm_automatic_backups` | GET | `/virsh/autobak` | low |
| `list_vm_backups` | GET | `/virsh/backups` | low |
| `list_vm_disks` | GET | `/vm-disk/list` | low |
| `list_vm_machine_types` | GET | `/virsh/machine_types/{machine_name}` | low |
| `list_vm_xml_templates` | GET | `/virsh/xmltemplates/` | low |
| `list_vms` | GET | `/virsh/getallvms` | low |
| `pause_vm` | POST | `/virsh/pausevm/{vm_name}` | high |
| `replace_vm_host_core_isolation` | PUT | `/virsh/coreisolation/{machine_name}` | very high |
| `replace_vm_host_hugepages` | PUT | `/virsh/hosthugepages/{machine_name}` | very high |
| `restart_vm` | POST | `/virsh/restartvm/{vm_name}` | very high |
| `resume_vm` | POST | `/virsh/resumevm/{vm_name}` | medium |
| `set_vm_ballooning` | POST | `/virsh/ballooning/{vm_name}` | high |
| `dedicate_vm_socket` | POST | `/virsh/dedicatesocket/{vm_name}` | high |
| `set_vm_cpu_pinning` | POST | `/virsh/cpupinning/{vm_name}` | high |
| `set_vm_host_core_isolation` | POST | `/virsh/coreisolation/{machine_name}` | very high |
| `set_vm_host_hugepages` | POST | `/virsh/hosthugepages/{machine_name}` | very high |
| `set_vm_hugepages` | POST | `/virsh/hugepages/{vm_name}` | high |
| `set_vm_hyperv` | POST | `/virsh/hyperv/{vm_name}` | high |
| `set_vm_irqbalance` | POST | `/virsh/irqbalance/{machine_name}` | high |
| `set_vm_kvm` | POST | `/virsh/kvm/{vm_name}` | high |
| `set_vm_machine_type` | POST | `/virsh/machine_type/{vm_name}` | high |
| `set_vm_network` | POST | `/virsh/change_vm_network/{vm_name}` | high |
| `set_vm_tuned_profile` | POST | `/virsh/tunedadm/{machine_name}` | high |
| `set_vm_vnc_password` | POST | `/virsh/change_vnc_password/{vm_name}` | high |
| `shutdown_vm` | POST | `/virsh/shutdownvm/{vm_name}` | high |
| `start_vm` | POST | `/virsh/startvm/{vm_name}` | medium |
| `update_vm_cpu_xml` | POST | `/virsh/updatecpuxml/{vm_name}` | high |
| `update_vm_xml` | POST | `/virsh/updatevmxml/{vm_name}` | very high |
| `update_vm_xml_template` | PUT | `/virsh/xmltemplates/{id}` | high |

## Policy exclusions

These 16 routes remain excluded from eligible coverage and have no registered tool. The no-deletion rule also applies to indirect deletion and rollback of business resources. Entire endpoint contracts are excluded when only a subset of argument values would avoid deletion.

| Method/path | Reviewed reason |
| --- | --- |
| DELETE `/virsh/deletevm/{vm_name}` | Deletes VM definition, storage and related database records. |
| DELETE `/virsh/vm_disk/{vm_name}/{vm_disk_id}` | Explicit removal endpoint. |
| DELETE `/virsh/cpupinning/{vm_name}` | Explicit removal endpoint. |
| DELETE `/virsh/coreisolation/{machine_name}` | Explicit removal endpoint. |
| DELETE `/virsh/hosthugepages/{machine_name}` | Explicit removal endpoint. |
| DELETE `/virsh/deleteBackup/{backup_id}` | Deletes backup records/files. |
| DELETE `/virsh/autobak/{id}` | Deletes schedule record. |
| DELETE `/virsh/xmltemplates/{id}` | Deletes XML template record. |
| DELETE `/vm-disk/{id}` | Detaches and deletes disk data/record. |
| POST `/virsh/novncvideo/remove/{vm_name}` | Explicit graphics/video/audio device removal capability. |
| POST `/virsh/migratevm/{vm_name}` | Slave migration uses `MIGRATE_UNDEFINE_SOURCE`, removing source definition. |
| POST `/virsh/moveDisk/{vm_name}/{dest_nfs}` | Calls `DeleteVM` after copying. |
| POST `/virsh/coldMigrate/{vm_name}/{dest_machine_name}` | Undefines source VM. |
| PUT `/virsh/import` | Failure cleanup removes final destination disk/folder, including after a late domain-create failure. |
| POST `/virsh/useBackup/{backup_id}` | Copy-failure rollback removes destination business disk/folder. |
| POST `/vm-disk/create` | Database-registration failure calls `DeleteVMDisk` rollback. |

Normal replacement of settings is permitted with an actual prior-state record. Forced VM power-off and restart call libvirt Destroy to stop execution; they preserve definition/storage but can lose unsaved guest data, so both are very high risk.

## Internal-only routes

| Method/path | Status and concrete reason |
| --- | --- |
| GET `/virsh/snapshot/{vm_name}` | Internal prerequisite only; no standalone MCP tool or coverage credit. Returns secure inactive XML and, for an active domain, secure current XML with name/UUID/host/active identity. |
| GET `/virsh/hostsnapshot/{machine_name}` | Internal prerequisite only; no standalone MCP tool or coverage credit. Returns exact all-kernel grubby output, parsed entries, current cmdline and default kernel identity. |

## Creation, flags, schedules and SSH injection

`create_vm` requires every writable API field: machine_name, name, memory (MiB),
vcpu, disk_sizeGB, template_id, iso_id, nfs_share_id, network, VNC_password,
cpu_xml, live, auto_start and is_windows. Names use backend-supported letters,
numbers and hyphens. Without a template, positive memory/vcpu/ISO and a network
are required; templates permit zero/default bootstrap values. Disk size and NFS
ID are positive. Zero template/ISO selectors, empty CPU XML/password and false
flags are preserved. Selected template/ISO and destination NFS plus the VM
inventory are retained; duplicate VM names fail before creation. Live creation
requires a confirmed shared NFS mount. HTTP 201 text is acknowledged as
accepted:true, with no invented ID. Errors may leave partially created resources.

`set_vm_autostart` accepts vm_name and required auto_start; `set_vm_live` accepts
vm_name and required enable. Actual previous autoStart/isLive must be available
as booleans. These update master-managed flags; the live flag does not start or
migrate a guest. False removes the corresponding flag record only.

Schedule create/update take vm_name, frequency_days, min_time, max_time,
nfs_mount_id and max_backups_retain; update additionally takes id. Counts/IDs are
positive; clocks are HH:MM in the backend server timezone, crossing midnight is
supported, equal clocks mean 24 hours, and windows must be at least 45 minutes.
**Create and update always enable the schedule.** Enable takes only id and
rejects an already-enabled schedule. All three are very high risk because future
retention can permanently delete old backups. Approval states that effect.
Recovery retains actual schedule inventory, the old selected schedule for
update/enable, and target VM/NFS state. Returns accepted:true and enabled:true;
there is no created ID, immediate backup job or fabricated completion.

`add_vm_ssh_key` accepts vm_name and one supported OpenSSH public key. A parser
rejects malformed keys, private keys and authorized_keys options. Comments are
accepted; backend customization drops them. The picker redacts public-key content and binds approval to the exact argument digest.
The guest must already be shut off; separately use shutdown_vm if needed. The
export path must match the primary file-backed disk in secure inactive XML.
Before injection, the tool persists before.json, streams the complete primary
disk to a private server artifact, and fsyncs ssh-disk.json with path/size/SHA-256.
It rechecks identity, XML and shut-off state before its single injection request.
Failed export/persistence/recheck blocks injection. The result includes the disk
manifest; subsequent failures retain the record, manifest and completed disk.
Backing files remain external dependencies; this is not a flattened multi-disk
snapshot. Concurrent external starts/writes can still race. The copy needs the
full disk-file size and can take time. Guest customization affects eligible
users and /etc/skel, including recursive .ssh ownership. No automatic rollback.

Creation and injection JSON requests have a 15-minute timeout; export retains
its six-hour bound and earlier caller deadlines. The legacy backend SSH worker
may continue after client cancellation; a timeout does not establish failure or
rollback. Never retry automatically.

## Approval and retained prior state

High/VeryHigh require a real per-invocation human picker in both chat approval modes. Medium uses a privately recorded preflight without prompting; Low uses ordinary validation. See the [shared safety policy](../tool-safety.md). Modern clients use argument-bound input requests; older supported HTTP and stdio clients use retained-session form elicitation. Missing, declined, canceled, forged, reused or changed-argument approval cannot mutate. Pending approval returns no structured success or backend calls. Operation, target, risk and meaningful requested values appear in the picker; XML is represented by size and passwords are hidden; the complete argument digest binds the request. Configuration and credentials are never tool arguments.

After the required approval or Medium review, one per-registry lock serializes the fresh snapshot, durable save and single backend request. Any read/shape/save failure blocks that request. VM setting records include actual identity, legacy domain response and complete secure inactive/current XML, plus exact setting getters where available, including the CPU pinning getter (for both pinning tools; the memory binding is in the saved XML). XML replacement must preserve target name and actual UUID; an explicit machine override must match the current VM host. For positive `edit_vm` disk growth, the prior inventory must also contain a positive integral disk size and a path matching the primary file-backed disk in secure inactive XML; disk inspection failures block growth. CPU-only edits do not require a disk. Host boot mutations retain every kernel's exact previous arguments and current/default identities plus the relevant old setting response. Template, disk and schedule changes retain the actual corresponding records; disk attachment/grow also retain affected VM state when applicable.

`MCP_VM_BACKUP_DIR` configures the operator-owned absolute private directory. The default is the OS user cache under `hyperhive/mcp/vm-backups`. Directories are private (0700), records/artifacts 0600, recovery files and directory entries are synced before the backend request, transfer artifacts are synced before success, existing public/symlink backup directories fail closed, and records are retained without automatic cleanup. Records may contain passwords and secure XML; they are never logged. Successful mutations and post-save backend failures expose the retained `before.json` path. No automatic rollback is attempted. These records capture configuration/metadata; they are not whole guest-disk backups and cannot reverse disk growth or recover lost guest RAM. External non-MCP changes are not serialized by this lock.

Host setters keep existing backend behavior: they update boot arguments for ALL kernels and may require a reboot; MCP does not reboot. Existing guest inactive/live/off-state restrictions remain enforced by the backend. The new VM snapshot fails if secure inactive XML is unavailable, even if an older getter could fall back to current XML.

## Transfers and asynchronous work

`export_vm` and `download_vm_backup` genuinely stream the full binary response to a new private file on the **MCP server filesystem**. Returned paths are server-side artifacts; clients do not automatically receive or download their bytes. Results include the exact byte count, SHA-256 and prior-state-record path. The stream has a six-hour maximum preserving any earlier caller deadline/cancellation, verifies the content type and declared length when present, and publishes success only after file persistence. It does not buffer/base64 a disk or silently impose the 16 MiB JSON response cap. Failed/canceled partial local transport artifacts are removed; the prior-state record remains. No backend resource is deleted for transfer cleanup.

`backup_vm` and `clone_vm` accurately return `accepted:true`, `background:true`, `completion_confirmed:false`. The backend starts detached work and supplies no job ID; later failure is possible. A running source may require guest-agent filesystem freeze/thaw. MCP does not claim completion from the initial HTTP response. Source/target names replace the existing clone debug dump that previously included the VNC password.

## Local verification

- SDK discovery/request/response contracts over authenticated HTTP and the actual stdio executable for all registered tools; ordinary write contracts additionally exercise both modern and legacy protocol generations.
- Negative shapes/unknown/null/type inputs, explicit false/zero semantics, safe API failures, no retries, precise large JSON integers, exact decoded prior XML/settings before mutation, retained records after backend failure, missing/declined/canceled/forged/reused/changed approvals and backup failures.
- Real binary artifacts larger than 16 MiB, exact digest/length/privacy checks, transfer failure/partial cleanup and cancellation.
- Injected slave readers verify exact secure XML flags and fail-closed identity/state/cancellation paths. Fixed-command host tests validate every boot entry and assert no writes or real host commands.
- Isolated subprocess master fixture exercises real API authentication, both snapshot HTTP/service/gRPC bridges, no-store behavior, and an actual MCP XML-write chain with secure prior XML persisted before the disposable RPC mutation. The registry dies with the child; loopback bind failure is an explicit test failure.

No real libvirt guest, host boot configuration, production NFS or deployment was tested. Coordinator full module/race/vet and affected backend acceptance passed on 2026-10-19; see the run checkpoint for final command evidence.

Additional review regressions verify exact full-int64 target IDs through both
transports (including approval and retained schedule identity), rejection of raw
fractional/overflow IDs, and fail-closed incomplete primary-disk recovery. Shared
registration decodes original JSON after SDK schema validation so SDK float
normalization cannot select another target.

The 2026-10-20 increment adds both-transport/protocol fixtures for the seven new
tools, flags with explicit false, schedule windows, malformed keys, duplicate
names, missing metadata, retained prior state, and fail-closed SSH export and
manifest handling. Full checks and limits are recorded in
[runs/2026-10-20-vm-increment-01.md](../../runs/2026-10-20-vm-increment-01.md).

## Remove all VM ISOs

`remove_vm_isos` accepts only required `vm_name`, for example
`{"vm_name":"guest"}`. It calls `POST /virsh/removeiso/{vm_name}` without a
request body. This explicitly requested exception removes every CD-ROM device
and CD-ROM boot entry while retaining ISO files. It requires high-risk per-call
approval and saves VM settings plus secure inactive/current domain XML privately
before dispatch. Snapshot or persistence failure blocks the write.

The backend attempts live detach for running, blocked or paused guests, then
redefines persistent XML. Unsupported live detach or a later failure can leave a
partial change. No matching CD-ROM devices is successful. HTTP 200 plain text is
mapped to `result: {"accepted":true}`, alongside `backup_path` and
`automatic_rollback:false`. Backend failures retain and report the backup;
there is no automatic retry or rollback. This is source implementation and local
HTTP/stdio fixture validation, not hypervisor qualification or deployment.

Sources: `master/api/virsh.go:removeIso`, `master/services/virsh.go:RemoveIso`,
`slave/virsh/common.go:RemoveIsoFromVM`, `mcp/vms_isos_test.go` and
`mcp/vms_increment_test.go`.
