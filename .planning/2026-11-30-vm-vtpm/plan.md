# VM vTPM toggle — plan (2026-11-30)

Status: planned, not implemented.

## Goal
On/off switch on the VM details screen that adds or removes an emulated
TPM 2.0 (swtpm) on a VM, following the existing HyperV toggle path.

## Out of scope
- Host TPM passthrough (no hardware to test).
- EK / platform certificates (`swtpm-localca`, `--create-ek-cert`).
- Secure Boot / UEFI (separate feature).
- Carrying TPM state through migration, disk transfer, backup and restore.
  v1 blocks those operations instead.

## 1. Host prerequisite (slave)
- Install `swtpm` and `swtpm-tools` in the slave setup package list.
- `SetTPM(enable)` fails closed, without touching XML, when `swtpm` is not on
  PATH or domain capabilities do not list the `emulator` TPM backend.
- Fedora: check that the swtpm state dir (`/var/lib/libvirt/swtpm/<uuid>`) gets
  correct owner and SELinux label (smoke test in step 9).

## 2. Slave domain code — `slave/virsh/tpm.go`
- `GetTPM(vm) (enabled, model, err)`: parse `<devices><tpm>`.
- `SetTPM(vm, enabled)`: same flow as `SetHyperV` (GetVMXML → rewrite →
  `UpdateVMXml`). No-op if already in the requested state.
- Enable inserts:
  `<tpm model="tpm-crb"><backend type="emulator" version="2.0" persistent_state="yes"/></tpm>`
  - `tpm-crb` for q35/UEFI and modern guests; `tpm-tis` only for i440fx/legacy.
  - `persistent_state="yes"` keeps the state dir when the domain is redefined
    or undefined; gate it on libvirt >= 9.0.
- Disable removes `<tpm>` only; never deletes the state dir.
- Running VM: no hot-plug. Change goes to the persistent definition and
  applies on next cold boot; response sets `pending_restart`.

## 3. VM delete path — `slave/virsh/control.go:121`
- With `persistent_state="yes"`, undefine keeps TPM state. Add
  `DOMAIN_UNDEFINE_TPM` (check libvirt version/flag availability) so deleting a
  VM also removes its TPM state, and only there.

## 4. Block state-losing operations
- Refuse migration (`slave/virsh/migration.go`), disk transfer, backup/restore
  and clone for VMs with a vTPM, with a clear error ("disable vTPM or wait for
  TPM-state support"). Check where `master/services/virshBackups.go` and the
  transfer path enter.

## 5. Contract — `api/proto/virsh.proto`
- `SetTPMRequest{name, enabled}`, `TPMResponse{name, enabled, model, pending_restart}`.
- RPCs `GetTPM(GetVmByNameRequest)`, `SetTPM(SetTPMRequest)`.
- `TPMEnabled` on the VM info message (next free field number).
- Regenerate via root `make setup`; commit generated code. Handlers in
  `slave/virsh/tpm_grpc.go`.

## 6. Master
- Client funcs with timeout in `master/virsh/virsh.go`; `GetTPM`/`SetTPM` in
  `master/services/virsh.go`; routes next to hyperv in `master/api/virsh.go`,
  same auth group.

## 7. MCP
- `get_vm_tpm`, `set_vm_tpm` mirroring hyperv tools. Disabling removes a device
  but keeps state, so it is not a delete tool; confirm against `mcp/AGENTS.md`.

## 8. Frontend — `HyperHiveFront/app/vms.tsx`
- "vTPM 2.0" switch next to HyperV.
- Running VM: show "Applies on next boot".
- Disable confirmation: "Suspend BitLocker before disabling. Booting Windows
  without the TPM triggers BitLocker recovery."
- Note: vTPM alone does not make a VM Windows 11 compliant (needs UEFI +
  Secure Boot).

## 9. Tests
- Unit: XML add, remove, no-op, other devices preserved, CRB/TIS choice,
  `persistent_state` version gate, prerequisite check with fake PATH.
- Unit: migration/transfer/backup refuse vTPM VMs; delete passes UNDEFINE_TPM.
- MCP tool tests mirroring hyperv.
- Build/test touched modules with `-tags libvirt_dlopen`.
- Live (needs user OK, one test slave + test VM):
  1. Enable on stopped VM, boot; swtpm runs, no `avc: denied`, state dir owned
     by swtpm user.
  2. Windows: `tpm.msc` / `Get-Tpm` shows TPM 2.0 ready.
  3. BitLocker on → stop VM → disable → re-enable → boot: no recovery prompt.
  4. Delete the test VM: state dir removed.

## 10. Docs
- `docs/` VM features + SilverBullet VM feature page, HTTP/RPC inventory,
  source map.

## Open checks before coding
- libvirt version on slaves (`persistent_state`, `UNDEFINE_TPM` support).
- Whether `UpdateVMXml` redefine preserves swtpm state.
- Whether `win11` VM is legacy BIOS (live read).
