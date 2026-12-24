// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

import { useCallback, useEffect, useState } from 'react';
import {
  getMergerFS,
  getSnapraidStatus,
  type MergerFSInventory,
  type MergerFSToolItem,
  type SnapraidRun,
  type SnapraidStatus,
} from '../api';
import { formatBytes } from '../format';
import { pollWhileVisible } from '../poll';
import { InstallPlanDialog } from '../InstallPlanDialog';
import { MergerFSActions } from './MergerFSActions';
import { Meter } from '../Meter';
import { explain, useData } from '../useData';

/**
 * MergerFS + optional SnapRAID (M8 first checkpoint, read-only). One page:
 * probe required/optional tooling first, show an install offer (a Software
 * Center search link, never a package transaction) when a required package is
 * missing, hide pools/policy until mergerfs is present, and show a SnapRAID
 * config block only when a config is present. "Read SnapRAID status" only runs
 * `snapraid status` after a click. Mount, definition, sync, scrub, and recovery
 * are separate review buttons, shown only for mergerfs.configure or
 * mergerfs.maintain. They plan first and do not apply until confirm.
 */
export function MergerFS({
  csrf,
  scopes = [],
  packagesEnabled,
  onUnauthorized,
}: {
  csrf: string;
  scopes?: string[];
  packagesEnabled: boolean;
  onUnauthorized: () => void;
}) {
  const fetchInventory = useCallback(() => getMergerFS(csrf), [csrf]);
  const { data, error } = useData(fetchInventory, { onUnauthorized });

  if (!data) {
    return (
      <div className="page">
        <h1 className="page-title">MergerFS</h1>
        <p role={error ? 'alert' : 'status'}>{error ? explain(error) : 'Reading MergerFS inventory…'}</p>
      </div>
    );
  }
  return (
    <MergerFSView data={data} error={error} csrf={csrf} scopes={scopes} packagesEnabled={packagesEnabled} />
  );
}

export function MergerFSView({
  data,
  error,
  csrf,
  scopes = [],
  packagesEnabled,
}: {
  data: MergerFSInventory;
  error: Error | null;
  csrf: string;
  scopes?: string[];
  packagesEnabled: boolean;
}) {
  const { tooling, mergerfs, snapraid } = data;
  // Bumped when a sync, scrub or fix is confirmed, so SnapRAID status is read.
  const [runStarted, setRunStarted] = useState(0);
  const kernelFuse = data.kernelFuse;
  const kernelRelease = data.kernelRelease;
  const fuseAccess = data.fuseAccess;
  const missingRequired = tooling.required.filter((t) => !t.installed);
  const mergerfsTool = tooling.required.find((t) => t.id === 'mergerfs');
  const mergerfsMissing = mergerfsTool ? !mergerfsTool.installed : false;
  const optional = tooling.optional.find((t) => t.id === 'snapraid');
  const optionalMissing = optional ? !optional.installed : false;
  const smartctl = tooling.optional.find((t) => t.id === 'smartctl');
  const smartctlMissing = smartctl ? !smartctl.installed : false;
  const fsToolsMissing = tooling.optional.filter(
    (t) => (t.id === 'dumpe2fs' || t.id === 'xfs_info' || t.id === 'btrfs') && !t.installed,
  );
  const canInstall = packagesEnabled && (scopes ?? []).includes('packages.read');

  return (
    <div className="page">
      <header className="page-head">
        <h1 className="page-title">MergerFS</h1>
        <p className="page-sub">
          Read-only observations. Pooling is not redundancy or RAID. SnapRAID parity must not be a pool
          branch. Matching is path-based; a missing warning is not proof. FUSE3 fusermount3 and kernel FUSE
          are probed here; this page does not load modules. Kernel release is read from
          /proc/sys/kernel/osrelease; mergerfs --version is not run. fstab and systemd mount units are listed,
          not written. Capacity is measured per live branch of a root-owned mount, not the fused mount.
          smartctl is probed, not run; disks are not opened. Underlying filesystem tools are probed, not run;
          disks are not formatted. No pool, mount or SnapRAID configuration is changed here.
        </p>
      </header>
      {error && (
        <p className="banner" role="alert">
          {explain(error)} Previously collected data may be stale.
        </p>
      )}

      <section className="panel" aria-labelledby="mergerfs-fuse-heading">
        <header className="panel-head">
          <h2 id="mergerfs-fuse-heading">Kernel FUSE</h2>
        </header>
        {kernelFuse?.present ? (
          <p>
            Kernel FUSE is listed in <code>/proc/filesystems</code>.
          </p>
        ) : (
          <p className="banner" role="status">
            {kernelFuse?.reason ||
              'The kernel FUSE filesystem is not currently listed in /proc/filesystems (the module may load on first mount).'}{' '}
            This page does not load kernel modules.
          </p>
        )}
        {kernelRelease?.present ? (
          <p>
            Kernel release <code>{kernelRelease.release}</code> from <code>/proc/sys/kernel/osrelease</code>.
          </p>
        ) : kernelRelease ? (
          <p className="banner" role="status">
            {kernelRelease.reason || 'Could not read /proc/sys/kernel/osrelease.'} mergerfs --version is not
            run.
          </p>
        ) : null}
        {fuseAccess ? (
          <p>
            {fuseAccess.present
              ? fuseAccess.userAllowOther
                ? 'user_allow_other is set in /etc/fuse.conf.'
                : 'user_allow_other is not set in /etc/fuse.conf. That line only matters when a non-root user mounts with allow_other.'
              : fuseAccess.reason || 'Could not read /etc/fuse.conf.'}{' '}
            This page does not edit fuse.conf or remount.
          </p>
        ) : null}
      </section>

      <section className="panel" aria-labelledby="mergerfs-pools-heading">
        <header className="panel-head">
          <h2 id="mergerfs-pools-heading">Pools</h2>
          {mergerfs.pools.length > 0 && <span className="tag">observed</span>}
        </header>
        {mergerfs.pools.length > 0 ? (
          <>
            {missingRequired.length > 0 && (
              <div className="banner" role="status">
                {mergerfsMissing ? (
                  <>
                    The mergerfs binary was not found in <code>/usr/bin</code> or <code>/usr/sbin</code>;
                    observed pools are listed below.
                  </>
                ) : (
                  <>Required FUSE tooling is missing; observed pools are listed below.</>
                )}
                <RequiredOffers items={missingRequired} canInstall={canInstall} />
              </div>
            )}
            <Pools pools={mergerfs.pools} />
          </>
        ) : mergerfsMissing ? (
          <div className="empty" role="status">
            <p>MergerFS is not available — {mergerfs.reason || 'the mergerfs binary is missing'}.</p>
            <RequiredOffers items={missingRequired} canInstall={canInstall} />
          </div>
        ) : mergerfs.present ? (
          <>
            <p className="empty">No mergerfs pools found.</p>
            <RequiredOffers items={missingRequired} canInstall={canInstall} />
          </>
        ) : (
          <p className="banner" role="alert">
            Mount inventory could not be read; observed pools cannot be listed.
          </p>
        )}
      </section>

      <section className="panel" aria-labelledby="mergerfs-configured-heading">
        <header className="panel-head">
          <h2 id="mergerfs-configured-heading">Configured mounts</h2>
        </header>
        <p>
          Read-only import of regular files at <code>/etc/fstab</code> and{' '}
          <code>/etc/systemd/system/*.mount</code>. File contents only: drop-ins,{' '}
          <code>/run/systemd/generator</code>, and symlinked or masked units are not read. This page does not
          mount, unmount, or write units.
        </p>
        {mergerfs.configuredTruncated && (
          <p className="banner" role="status">
            Some configured entries were omitted because the import limit was reached.
          </p>
        )}
        {(mergerfs.configured ?? []).length > 0 ? (
          <ConfiguredMounts items={mergerfs.configured} />
        ) : (
          <p className="empty">
            No regular mergerfs fstab lines or systemd mount units were imported. Symlinked, masked, or
            generated units are not read.
          </p>
        )}
      </section>

      {((data.warnings ?? []).length > 0 || data.warningsTruncated) && (
        <section className="panel" aria-labelledby="mergerfs-warnings-heading">
          <header className="panel-head">
            <h2 id="mergerfs-warnings-heading">Honesty warnings</h2>
          </header>
          <ul>
            {(data.warnings ?? []).map((w, i) => (
              <li key={`${w.code}:${w.pool}:${w.branch}:${w.other}:${i}`} className="banner" role="status">
                {w.detail} <code>{w.branch}</code>
                {w.other && w.other !== w.branch ? (
                  <>
                    {' '}
                    / <code>{w.other}</code>
                  </>
                ) : null}
              </li>
            ))}
          </ul>
          {data.warningsTruncated ? <p role="status">Further warnings omitted.</p> : null}
        </section>
      )}

      {optionalMissing && (
        <section className="panel" aria-labelledby="snapraid-offer-heading">
          <header className="panel-head">
            <h2 id="snapraid-offer-heading">SnapRAID</h2>
          </header>
          <p>SnapRAID is optional.</p>
          <InstallOffer
            label={`Add ${optional?.package || 'snapraid'}`}
            item={optional}
            canInstall={canInstall}
          />
        </section>
      )}

      {smartctlMissing && (
        <section className="panel" aria-labelledby="smartctl-offer-heading">
          <header className="panel-head">
            <h2 id="smartctl-offer-heading">smartmontools</h2>
          </header>
          <p>smartctl is optional. This page does not run it or open disks.</p>
          <InstallOffer
            label={`Add ${smartctl?.package || 'smartmontools'}`}
            item={smartctl}
            canInstall={canInstall}
          />
        </section>
      )}

      {fsToolsMissing.length > 0 && (
        <section className="panel" aria-labelledby="fstools-offer-heading">
          <header className="panel-head">
            <h2 id="fstools-offer-heading">Underlying filesystems</h2>
          </header>
          <p>
            dumpe2fs, xfs_info, and btrfs inspect branch filesystems. This page does not run them or format
            disks.
          </p>
          {fsToolsMissing.map((item) => (
            <InstallOffer
              key={item.id}
              label={`Add ${item.package || item.id}`}
              item={item}
              canInstall={canInstall}
            />
          ))}
        </section>
      )}

      {snapraid.present && (
        <section className="panel" aria-labelledby="snapraid-heading">
          <header className="panel-head">
            <h2 id="snapraid-heading">SnapRAID configuration</h2>
          </header>
          <p>
            SnapRAID is optional. Read-only view of <code>{snapraid.configPath}</code>. Writes between syncs
            are not protected. This view does not read content files. Sync, scrub, and recovery are separate
            reviews and stay hidden without mergerfs.maintain.
          </p>
          <SnapraidStatusPanel csrf={csrf} refreshKey={runStarted} />
          <PathList title="Data" paths={snapraid.data} />
          <PathList title="Parity" paths={snapraid.parity} />
          <PathList title="Content" paths={snapraid.content} />
        </section>
      )}

      <MergerFSActions csrf={csrf} scopes={scopes} onRunStarted={() => setRunStarted((n) => n + 1)} />
    </div>
  );
}

/** How often SnapRAID status is read again while a run is checking or running. */
export const runPollMs = 10_000;

function runActive(run?: SnapraidRun): boolean {
  return run?.state === 'checking' || run?.state === 'running';
}

function SnapraidStatusPanel({ csrf, refreshKey = 0 }: { csrf: string; refreshKey?: number }) {
  const [status, setStatus] = useState<SnapraidStatus | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const load = useCallback(async () => {
    setBusy(true);
    setError(null);
    try {
      setStatus(await getSnapraidStatus(csrf));
    } catch (e) {
      setStatus(null);
      setError(explain(e instanceof Error ? e : new Error(String(e))));
    } finally {
      setBusy(false);
    }
  }, [csrf]);

  useEffect(() => {
    if (refreshKey === 0) return;
    const id = window.setTimeout(() => void load(), 0);
    return () => window.clearTimeout(id);
  }, [refreshKey, load]);

  const active = runActive(status?.lastRun);
  useEffect(() => {
    if (!active || busy) return;
    return pollWhileVisible(() => void load(), runPollMs);
  }, [active, busy, load]);

  return (
    <>
      <p>
        <button type="button" onClick={() => void load()} disabled={busy}>
          {busy ? 'Reading SnapRAID status…' : 'Read SnapRAID status'}
        </button>
      </p>
      <p>
        This runs <code>snapraid status</code> only, after you press the button or confirm a sync, scrub or
        fix, and every {runPollMs / 1000} seconds while one is running. SnapRAID reads its content file, so
        the report describes the latest sync; later writes are not counted. The scrub graph is not shown.
      </p>
      {error && (
        <p className="banner" role="alert">
          {error}
        </p>
      )}
      {status && (
        <div>
          {status.lastRun && <LastRun run={status.lastRun} />}
          <p>{status.note}</p>
          {status.locked && (
            <p className="banner" role="status">
              {active
                ? 'SnapRAID holds the array lock during this run, so the disk table is read again after it ends.'
                : 'Another SnapRAID command (sync, scrub or fix) is running, so status could not be read now.'}
            </p>
          )}
          {status.syncInProgress && <p role="status">A sync is in progress.</p>}
          {status.disks.length > 0 && (
            <table>
              <caption>Data disks, as printed by snapraid status</caption>
              <thead>
                <tr>
                  <th scope="col">Disk</th>
                  <th scope="col">Files</th>
                  <th scope="col">Fragmented files</th>
                  <th scope="col">Excess fragments</th>
                  <th scope="col">Used (GB)</th>
                  <th scope="col">Free (GB)</th>
                  <th scope="col">Use</th>
                </tr>
              </thead>
              <tbody>
                {status.disks.map((d) => (
                  <tr key={d.name}>
                    <th scope="row">
                      <code>{d.name}</code>
                    </th>
                    <td>{d.files}</td>
                    <td>{d.fragmentedFiles}</td>
                    <td>{d.excessFragments}</td>
                    <td>{d.usedGB}</td>
                    <td>{d.freeGB ?? 'After the first sync'}</td>
                    <td>{d.usePercent === undefined ? '–' : `${d.usePercent}%`}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
          {status.summary.length > 0 && (
            <ul>
              {status.summary.map((line, i) => (
                <li key={`${i}:${line}`}>{line}</li>
              ))}
            </ul>
          )}
          {status.truncated && (
            <p className="banner" role="status">
              The status report is incomplete: it was cut off or had more lines or disks than are shown.
            </p>
          )}
          {status.exitCode !== 0 && <p>snapraid status exited {status.exitCode}.</p>}
        </div>
      )}
    </>
  );
}

const runName = { sync: 'Sync', scrub: 'Scrub', fix: 'Recovery (fix)' } as const;

const blockedText: Record<string, string> = {
  'missing-disk': 'a disk is missing',
  'removed-files': 'files were removed since the last sync',
  'diff-unreadable': 'snapraid diff could not be read',
  locked: 'another SnapRAID command held the array lock',
};

function when(iso?: string): string {
  if (!iso) return '';
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? iso : d.toLocaleString();
}

function took(from?: string, to?: string): string {
  if (!from || !to) return '';
  const s = Math.max(0, Math.round((Date.parse(to) - Date.parse(from)) / 1000));
  if (Number.isNaN(s)) return '';
  const h = Math.floor(s / 3600);
  const m = Math.floor((s % 3600) / 60);
  if (h > 0) return `${h} h ${m} min`;
  return m > 0 ? `${m} min ${s % 60} s` : `${s} s`;
}

/** The latest sync, scrub or fix, as the MergerFS helper recorded it. */
export function LastRun({ run }: { run: SnapraidRun }) {
  const name = runName[run.action];
  let text: string;
  switch (run.state) {
    case 'checking':
      text = `Checking the array (snapraid diff) since ${when(run.startedAt)}. ${name} starts only if no disk is missing and no file was removed.`;
      break;
    case 'running':
      text = `Running since ${when(run.runningAt || run.startedAt)}. SnapRAID holds the array lock until it ends.`;
      break;
    case 'finished':
      text = `Finished at ${when(run.endedAt)}, after ${took(run.runningAt || run.startedAt, run.endedAt)}. SnapRAID exit status 0.`;
      break;
    case 'failed':
      text =
        run.exitCode === -1
          ? `Did not start (${when(run.endedAt)}).`
          : `Failed at ${when(run.endedAt)}: SnapRAID exited with status ${run.exitCode}.`;
      break;
    case 'refused':
      text = `Not started (${when(run.endedAt)}): ${blockedText[run.blocked ?? ''] ?? 'the check before it refused it'}.`;
      break;
    default:
      text = `Stopped before it ended, for example at a restart. It began ${when(run.startedAt)}.`;
  }
  const problem = run.state === 'failed' || run.state === 'refused' || run.state === 'interrupted';
  return (
    <div id="snapraid-run" role="status" className={problem ? 'banner' : undefined}>
      <h3>
        Latest {name.toLowerCase()}: {run.state}
      </h3>
      <p>{text}</p>
      {(run.state === 'failed' || run.state === 'interrupted') && (
        <p>
          SnapRAID&apos;s own output is in the system journal:{' '}
          <code>journalctl -u &apos;homelab-control-mergerfs-apply@*&apos;</code>
        </p>
      )}
    </div>
  );
}

function RequiredOffers({ items, canInstall }: { items: MergerFSToolItem[]; canInstall: boolean }) {
  if (items.length === 0) return null;
  return (
    <>
      {items.map((item) => (
        <InstallOffer
          key={item.id}
          label={`Install ${item.package || item.id}`}
          item={item}
          canInstall={canInstall}
        />
      ))}
    </>
  );
}

function InstallOffer({
  label,
  item,
  canInstall,
}: {
  label: string;
  item: MergerFSToolItem | undefined;
  canInstall: boolean;
}) {
  const [open, setOpen] = useState(false);
  const pkg = item?.package ?? '';
  if (!pkg) {
    return <p>Software Center cannot determine the package name for this distribution (verify).</p>;
  }
  if (!canInstall) {
    return (
      <p>
        To install <code>{pkg}</code>, the Software Center module must be enabled and your account needs the{' '}
        <code>packages.read</code> permission.
      </p>
    );
  }
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        {label}
      </button>
      {open && <InstallPlanDialog title={label} pkg={pkg} onClose={() => setOpen(false)} />}
    </>
  );
}

function ConfiguredMounts({ items }: { items: NonNullable<MergerFSInventory['mergerfs']['configured']> }) {
  return (
    <ul className="pool-list">
      {items.map((item, i) => (
        <li key={`${i}:${item.origin}:${item.path}:${item.mountpoint}`}>
          <code>{item.mountpoint}</code>
          <dl>
            <dt>Source</dt>
            <dd>
              {item.origin === 'systemd' ? (
                <>
                  systemd <code>{item.unit || item.path}</code>
                </>
              ) : (
                <>
                  fstab <code>{item.path}</code>
                </>
              )}
            </dd>
            <dt>Branches</dt>
            <dd>
              {item.branches.length > 0 ? item.branches.join(', ') : '—'}
              {item.branchesTruncated ? ' (truncated)' : ''}
            </dd>
            <dt>Mounted</dt>
            <dd>
              {item.mounted ? 'a mergerfs mount is present at this mountpoint' : 'not currently mounted'}
            </dd>
          </dl>
        </li>
      ))}
    </ul>
  );
}

function Pools({ pools }: { pools: MergerFSInventory['mergerfs']['pools'] }) {
  return (
    <ul className="pool-list">
      {pools.map((pool) => (
        <li key={pool.mountpoint}>
          <code>{pool.mountpoint}</code>
          <dl>
            <dt>Branches</dt>
            <dd>
              <BranchCapacity pool={pool} />
              {pool.branchesFrom === 'runtime' ? (
                <p className="muted">As mergerfs reports them now (its control file).</p>
              ) : pool.branchesFrom === 'fstab' || pool.branchesFrom === 'systemd' ? (
                <p className="muted">
                  From the configured{' '}
                  {pool.branchesFrom === 'fstab' ? '/etc/fstab line' : 'systemd mount unit'}: mergerfs did not
                  report them and this mount's fsname= hides them from the kernel mount table. A change made
                  while mounted is not shown.
                </p>
              ) : (
                !pool.branchesFrom && (
                  <p className="muted">
                    Not known: this mount's fsname= hides its branches and no configured mount names them.
                  </p>
                )
              )}
            </dd>
            {pool.runtime ? (
              <>
                <dt>Branch modes</dt>
                <dd>
                  {pool.runtime.branches
                    .map((b) => `${b.path} ${b.mode ?? 'RW'}${b.minFree ? `, keeps ${b.minFree} free` : ''}`)
                    .join('; ')}
                </dd>
                <dt>Policies</dt>
                <dd>
                  create {pool.runtime.createPolicy ?? '—'}, action {pool.runtime.actionPolicy ?? '—'}, search{' '}
                  {pool.runtime.searchPolicy ?? '—'}
                </dd>
                {pool.runtime.minFreeSpace && (
                  <>
                    <dt>Minimum free space</dt>
                    <dd>{formatBytes(Number(pool.runtime.minFreeSpace))}</dd>
                  </>
                )}
                {pool.runtime.version && (
                  <>
                    <dt>mergerfs</dt>
                    <dd>{pool.runtime.version}</dd>
                  </>
                )}
              </>
            ) : (
              pool.runtimeReason && (
                <>
                  <dt>Live configuration</dt>
                  <dd className="muted">Not read: {pool.runtimeReason}.</dd>
                </>
              )
            )}
            <dt>Mount options</dt>
            <dd>{pool.options.length > 0 ? pool.options.join(', ') : '—'}</dd>
          </dl>
        </li>
      ))}
    </ul>
  );
}

function BranchCapacity({ pool }: { pool: MergerFSInventory['mergerfs']['pools'][number] }) {
  const usage = pool.usage ?? [];
  if (usage.length === 0) {
    return (
      <>
        {pool.branches.length > 0 ? pool.branches.join(', ') : '—'}
        {pool.usageTruncated ? ' (truncated)' : ''}
      </>
    );
  }
  return (
    <>
      <ul>
        {usage.map((u) => (
          <li key={u.path}>
            {u.measured ? (
              <Meter
                label={u.path}
                used={u.usedBytes}
                total={u.totalBytes}
                detail={`${formatBytes(u.availBytes)} free of ${formatBytes(u.totalBytes)}`}
              />
            ) : (
              <>
                <code>{u.path}</code> {u.reason || 'path could not be measured'}
              </>
            )}
          </li>
        ))}
      </ul>
      {pool.usageTruncated ? ' (truncated)' : ''}
    </>
  );
}

function PathList({ title, paths }: { title: string; paths: string[] }) {
  if (paths.length === 0) return null;
  return (
    <div>
      <h3>{title}</h3>
      <ul>
        {paths.map((p) => (
          <li key={p}>
            <code>{p}</code>
          </li>
        ))}
      </ul>
    </div>
  );
}
