# Socket passthrough

Gives one VM every isolated core of one physical CPU socket, with all SMT threads. The VM's emulator and I/O threads run on the host's non-isolated CPUs. Where the hardware allows it, the VM's memory is bound to the same socket.

Only machines with 2 or more sockets can dedicate one.

## Steps

1. Isolate cores on the socket (`POST /virsh/coreisolation/{machine_name}`).
2. Reboot the machine.
3. Shut down the VM and call `POST /virsh/dedicatesocket/{vm_name}`.
4. Start the VM.

The VM's vCPU count becomes the number of isolated threads on the socket.

## Isolation limits

- At most 75% of the machine's physical cores, rounded down, can be isolated. At least one core always stays with the host.
- The core holding CPU 0 always stays with the host.
- Within those limits a whole socket can be isolated, except the CPU 0 core on the socket that has it.

## NUMA states

NUMA is read from the host on every call. `GET /virsh/cputopology/{machine_name}` returns it as `numaStatus`:

| `numaStatus` | Meaning | Memory of a dedicated VM |
| --- | --- | --- |
| `available` | 2+ sockets, each with its own memory | bound strictly to the socket's node or nodes |
| `off` | 2+ sockets, but memory is not split per socket (usually node interleaving in the BIOS) | not bound; dedicating still works |
| `not_needed` | 1 socket | dedicating is not offered |
| empty | the slave is too old to report it | dedicating is not offered |

## API

`POST /virsh/dedicatesocket/{vm_name}` with `{"socket_id": 1}`. `socket_id` is required because `0` is a valid socket.

- `200` the VM definition was changed.
- `400` `socket_id` is missing, negative or not a number.
- `500` anything else; the message gives the reason. An old slave gives "update the slave on ...".

State is read with:

- `GET /virsh/cpupinning/{vm_name}`: `socketDedicated`, `memoryNodeset`.
- `GET /virsh/cputopology/{machine_name}`: `numaStatus` and, per socket, `numaNodes`, `isolatedCoreIndices`, `pinnedVms`, `dedicateBlockedReason`.
- `GET /virsh/coreisolation/{machine_name}`: `maxIsolatableCoresTotal` and, per socket, `reservedCoreIndices`.

The MCP tool is `dedicate_vm_socket` (high risk, asks for approval).

## Refusals

Dedicating is refused when:

- the machine has one socket, or the socket does not exist;
- the socket has no active isolated cores, or an isolation change is waiting for a reboot;
- the VM is not shut off;
- another VM, running or off, is pinned to any of those cores;
- memory would be bound and the VM's RAM plus 2048 MB exceeds the total memory of the socket.

Other operations are also refused:

- **Range pinning** on cores that belong to another VM's dedicated socket.
- **Start and restart** of a memory-bound VM when its socket lacks available memory. Restart checks before stopping the running VM.
- **Live migration** of a VM with a dedicated socket or bound memory, because its CPU and node numbers mean something else on the other machine.

Cold migration, clone, moving the VM disk to another share and creating a VM from a backup all build a new definition, so the resulting VM has no pinning or memory binding. An XML template chosen for the operation is applied as written, including any pinning in it.

## Undo

Shut down the VM and call `DELETE /virsh/cpupinning/{vm_name}`, or apply a normal pinning range. Both remove the memory binding. The vCPU count does not go back to the earlier value.

## After changing isolation

A dedicated VM keeps the pins it was given. After isolating more or fewer cores and rebooting, dedicate the socket again with the VM shut off. Until then `socketDedicated` is false, and the VM's emulator threads may still be allowed on the newly isolated cores.

## What needs a reboot

Changing core isolation, and changing node interleaving in the BIOS. Dedicating or undoing does not; it only needs the VM shut down.
