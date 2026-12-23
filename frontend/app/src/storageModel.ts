// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
// SPDX-License-Identifier: GPL-3.0-or-later

export interface StorageEvidence {
  source: string;
  confidence: string;
}
export interface StorageIdentifier {
  kind: string;
  value: string;
  source: string;
  ambiguous: boolean;
  /** "controller" for an NVMe controller serial shared by its namespaces. */
  scope?: 'device' | 'controller';
}
/** Raw Linux md sysfs observations; never summarized as healthy. */
export interface MDState {
  level: string;
  array_state?: string;
  raid_disks?: number;
  degraded?: number;
  sync_action?: string;
  sync_completed?: string;
  mismatch_count?: number;
  members: { device_number?: string; slot?: string; state?: string }[];
  source: string;
}
export interface StorageNode {
  id: string;
  kind: string;
  name: string;
  persistent_id?: string;
  identifiers?: StorageIdentifier[];
  identity_status: 'observed' | 'ambiguous' | 'unavailable' | 'snapshot-local';
  device_number?: string;
  disk_seq?: string;
  size_bytes?: number;
  /** Partition start in bytes from sysfs. Absent when unreadable. Zero is a real offset. */
  start_bytes?: number;
  filesystem_type?: string;
  signature_uuid?: string;
  mountpoint?: string;
  mount_root?: string;
  mount_view?: 'service' | 'host';
  md?: MDState;
  /** smartctl reading of a whole disk (probe only). */
  smart?: StorageSMART;
  smart_health?: 'ok' | 'warning' | 'failing' | 'standby' | 'unavailable' | 'unknown';
  evidence: StorageEvidence[];
  notes?: string[];
}
/** Subset of `smartctl --json` (smartmontools), read with --nocheck=standby. */
export interface StorageSMART {
  protocol?: string;
  model?: string;
  serial?: string;
  firmware?: string;
  standby?: boolean;
  available?: boolean;
  enabled?: boolean;
  passed?: boolean;
  temperature_c?: number;
  power_on_hours?: number;
  reallocated_sectors?: number;
  pending_sectors?: number;
  offline_uncorrectable?: number;
  udma_crc_errors?: number;
  nvme_critical_warning?: number;
  nvme_percentage_used?: number;
  nvme_media_errors?: number;
  nvme_available_spare?: number;
  exit_status: number;
  /** Health not readable by design. */
  unavailable?: 'nvme-needs-cap-sys-admin';
  messages?: string[];
}
export interface StorageEdge {
  from: string;
  to: string;
  kind: string;
  evidence: StorageEvidence;
}
export interface LVMVolume {
  uuid: string;
  name: string;
  vg_uuid: string;
  vg_name: string;
  parent?: string;
  size_bytes?: number;
  attributes?: string;
  health: string;
  sync_action?: string;
  sync_percent?: number;
  cache_total_blocks?: number;
  cache_used_blocks?: number;
  cache_dirty_blocks?: number;
  origin_uuid?: string;
  pool_uuid?: string;
  data_uuid?: string;
  metadata_uuid?: string;
  kernel_join?: 'joined' | 'no-kernel-node' | 'ambiguous' | 'not-checked';
  segments: {
    type: string;
    start_bytes?: number;
    size_bytes?: number;
    cache_mode?: string;
    cache_policy?: string;
    devices?: string;
    metadata_devices?: string;
  }[];
}
export interface PhysicalVolume {
  uuid: string;
  name?: string;
  vg_uuid?: string;
  vg_name?: string;
  size_bytes?: number;
  device_size_bytes?: number;
  device_number?: string;
  attributes?: string;
  missing: boolean;
  missing_state: 'present' | 'missing' | 'missing-from-attr' | 'not-reported';
  ambiguous: boolean;
  device_link?: PVDeviceLink;
  device_link_reason?: string;
  segments: { start_extent?: number; size_extents?: number; lv_uuid?: string }[];
}
export type PVDeviceLink = 'verified' | 'provisional' | 'withheld' | 'no-device';

// How strongly a PV is tied to a disk. Only "verified" means corroborated by an
// on-disk signature and a later unchanged observation.
export function pvDeviceLinkText(pv: PhysicalVolume): string {
  const reason = pv.device_link_reason ? ` — ${pv.device_link_reason}` : '';
  switch (pv.device_link) {
    case 'verified':
      return 'Verified (signature and revalidation)';
    case 'provisional':
      return `Provisional, not verified${reason}`;
    case 'withheld':
      return `Not shown — observations disagree${reason}`;
    case 'no-device':
      return 'No device reported';
    default:
      return 'Not checked';
  }
}
export type LVMReportMode = 'metadata-only' | 'live';
/** M2-5 Stage B: read-only controller and SES enclosure evidence from sysfs.
 * An enclosure slot is numbered by enclosure firmware; it is never a verified
 * front-panel bay and never a bay assignment. */
export type SlotMatch =
  'matched' | 'empty' | 'not-a-disk' | 'changed' | 'unidentified' | 'ambiguous' | 'no-enclosure-id';
export interface StorageController {
  id: string;
  kind: 'sas' | 'sata' | 'usb' | 'virtio-scsi' | 'scsi' | 'nvme';
  driver?: string;
  pci_address?: string;
  sas_address?: string;
  model?: string;
  firmware?: string;
  /** Firmware name of the PCI slot holding an NVMe controller, when reported. */
  slot?: string;
  hosts?: string[];
}
export interface EnclosureSlot {
  element: string;
  slot?: number;
  type?: string;
  status?: string;
  occupied: boolean;
  match: SlotMatch;
  node_id?: string;
  persistent_id?: string;
}
export interface StorageEnclosure {
  id?: string;
  identity_status: 'observed' | 'ambiguous' | 'unavailable';
  name: string;
  vendor?: string;
  model?: string;
  controller_id?: string;
  components: number;
  slots: EnclosureSlot[];
}
export interface HardwareLink {
  node: string;
  controller_id?: string;
  port?: string;
  enclosure_id?: string;
  element?: string;
  slot?: number;
}
export interface StorageHardware {
  status: 'observed' | 'unavailable';
  source: string;
  controllers: StorageController[];
  enclosures: StorageEnclosure[];
  links: HardwareLink[];
  notes: string[];
}
export interface StorageInventory {
  collected_at: string;
  read_only: true;
  snapshot_persisted: boolean;
  snapshot_id?: string;
  graph: {
    boot_id?: string;
    lvm?: { mode: LVMReportMode; source: string; volumes: LVMVolume[]; physical_volumes: PhysicalVolume[] };
    hardware?: StorageHardware;
    nodes: StorageNode[];
    edges: StorageEdge[];
    claims: { node: string; technology: string; evidence: StorageEvidence }[];
    status: 'ok' | 'partial' | 'unavailable';
    notes: string[];
  };
}
// Identifier kinds in display order. A disk is named to a person by the serial
// printed on its label (owner decision 2026-12-21: "The Disk identity should
// always be shown as the Serial number to the user"): the device serial, the
// NVMe controller serial, then the by-id name (which carries the serial).
// World-wide names and vendor-derived wwid forms are shown only as fallbacks.
const LABEL_PRIMARY = ['serial', 'controller-serial', 'by-id'];
const LABEL_ORDER = [
  'serial',
  'controller-serial',
  'by-id',
  'wwn',
  'nvme-uuid',
  't10-vendor-id',
  'nvme-vendor-id',
  'wwid-unclassified',
  'partuuid',
  'dm-uuid',
  'md-uuid',
];

/**
 * The identifier a disk is named by, in LABEL_ORDER. A by-id name that
 * carries the serial (ata-, scsi-, nvme-<model>_<serial>, virtio-) is
 * preferred over the designator-only wwn-, nvme-eui. and nvme-uuid. names.
 */
function labelIdentifier(node: StorageNode): StorageIdentifier | undefined {
  const usable = (node.identifiers ?? []).filter((i) => !i.ambiguous && i.value);
  const designatorOnly = (v: string) => /^(wwn-|nvme-eui\.|nvme-uuid\.)/.test(v);
  for (const kind of LABEL_ORDER) {
    const matches = usable.filter((i) => i.kind === kind);
    const id = kind === 'by-id' ? (matches.find((i) => !designatorOnly(i.value)) ?? matches[0]) : matches[0];
    if (id) return id;
  }
  return undefined;
}

/**
 * The serial printed on the drive's label: how a disk is named to a person
 * (owner decision 2026-12-21). The same rule as driveLabel (device serial,
 * NVMe controller serial, a by-id name carrying the serial, ...), falling
 * back to the persistent identity, else the kernel name. Display only.
 */
export function labelSerial(node: StorageNode): string {
  return labelIdentifier(node)?.value ?? node.persistent_id ?? node.name;
}

/**
 * How an NVMe drive without a serial of its own is found (owner 2026-12-21:
 * "use whatever identifier works. Probably Make and Model and slot"): the
 * controller's model, the PCI slot (its firmware name, else the PCI
 * address) and the controller serial, which U.2/U.3 drives carry on their
 * label. Undefined when the disk has its own serial or no NVMe controller.
 */
export function nvmeName(node: StorageNode, hardware?: StorageHardware): string | undefined {
  if (labelIdentifier(node)?.kind === 'serial') return undefined;
  const controllerID = hardware?.links.find((l) => l.node === node.id)?.controller_id;
  const controller = hardware?.controllers.find((c) => c.id === controllerID && c.kind === 'nvme');
  if (!controller) return undefined;
  const serial = (node.identifiers ?? []).find(
    (i) => i.kind === 'controller-serial' && !i.ambiguous && i.value,
  )?.value;
  // Namespaces of one controller share model, slot and serial: name the
  // namespace too. The slot name is the firmware's, not a verified location.
  const shared = (hardware?.links ?? []).filter((l) => l.controller_id === controller.id).length > 1;
  const parts = [
    controller.model,
    controller.slot
      ? `firmware slot ${controller.slot}`
      : controller.pci_address
        ? `PCI ${controller.pci_address}`
        : undefined,
    serial ? `S/N ${serial}` : undefined,
    shared ? `namespace ${node.name}` : undefined,
  ].filter(Boolean);
  return parts.length ? parts.join(' · ') : undefined;
}

/** Whether node is an NVMe namespace: by its kernel name, a controller serial
 * (ambiguous or not) or a hardware link to an NVMe controller. */
export function isNVMeNamespace(node: StorageNode, hardware?: StorageHardware): boolean {
  if (/^nvme\d+n\d+$/.test(node.name)) return true;
  if ((node.identifiers ?? []).some((i) => i.kind === 'controller-serial')) return true;
  const link = hardware?.links.find((l) => l.node === node.id);
  return !!hardware?.controllers.some((c) => c.id === link?.controller_id && c.kind === 'nvme');
}

export type RemovalCheck =
  { state: 'clear' } | { state: 'incomplete' } | { state: 'siblings'; siblings: StorageNode[] };

/**
 * Whether pulling node's physical drive takes nothing else with it. Pulling an
 * NVMe drive disconnects every namespace of its controller, so for an NVMe
 * namespace the inventory must be complete and show no other namespace that
 * shares its controller: by kernel controller name, by any controller serial
 * (ambiguous included) or by hardware link. This does not depend on which
 * identifier is shown as the label.
 */
export function removalCheck(inv: StorageInventory, node: StorageNode): RemovalCheck {
  const hardware = inv.graph.hardware;
  if (!isNVMeNamespace(node, hardware)) return { state: 'clear' };
  if (inv.graph.status !== 'ok') return { state: 'incomplete' };
  const ctlName = /^(nvme\d+)n\d+$/.exec(node.name)?.[1];
  const serials = new Set(
    (node.identifiers ?? []).filter((i) => i.kind === 'controller-serial' && i.value).map((i) => i.value),
  );
  const ctlID = hardware?.links.find((l) => l.node === node.id)?.controller_id;
  const siblings = inv.graph.nodes.filter(
    (n) =>
      n.id !== node.id &&
      n.kind === node.kind &&
      ((ctlName !== undefined && new RegExp(`^${ctlName}n\\d+$`).test(n.name)) ||
        (n.identifiers ?? []).some((i) => i.kind === 'controller-serial' && serials.has(i.value)) ||
        (ctlID !== undefined && hardware?.links.some((l) => l.node === n.id && l.controller_id === ctlID))),
  );
  return siblings.length ? { state: 'siblings', siblings } : { state: 'clear' };
}

/** Display choice only: persistent associations never depend on this label. */
export function driveLabel(node: StorageNode, hardware?: StorageHardware) {
  if (!node.device_number) return { value: node.name, kind: node.kind, warning: '' };
  const primary = LABEL_PRIMARY;
  const identifiers = node.identifiers ?? [];
  const duplicate = identifiers.some((id) => primary.includes(id.kind) && id.ambiguous);
  const nvme = nvmeName(node, hardware);
  if (nvme) {
    return {
      value: nvme,
      kind: 'NVMe model and slot',
      warning: duplicate ? 'Preferred identifier is duplicated; verify the alternative identifiers.' : '',
    };
  }
  const id = labelIdentifier(node);
  if (id) {
    return {
      value: id.value,
      kind: id.kind,
      warning: duplicate
        ? 'Preferred identifier is duplicated; verify the alternative identifiers.'
        : !primary.includes(id.kind)
          ? 'Preferred identifier unavailable; showing an alternative.'
          : '',
    };
  }
  return {
    value: node.name,
    kind: 'volatile name',
    warning: 'No unique persistent identifier. Do not use this name for drive mapping.',
  };
}
