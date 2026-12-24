// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useCallback, useEffect, useRef, useState } from 'react';
import {
  ApiError,
  getBtrfs,
  getMdadm,
  getStorage,
  getZFS,
  locateReplacement,
  planReplacement,
  type ReplaceMembership,
  type ReplacePlanReport,
} from '../api';
import {
  btrfsRebuild,
  diskIdentities,
  diskLabels,
  isPresent,
  labelSerial,
  mdRebuild,
  newDiskCandidates,
  zfsRebuild,
  type RebuildState,
} from '../driveSwap';
import { formatBytes } from '../format';
import { pollWhileVisible } from '../poll';
import { isNVMeNamespace, removalCheck } from '../storageModel';
import type { StorageInventory, StorageNode } from '../storageModel';
import { ReplaceReport, RunReplacement } from './ReplacePlan';

type Phase = 'install' | 'review' | 'rebuild' | 'remove' | 'done';

interface Saved {
  phase: Phase;
  membership: ReplaceMembership;
  /** Persistent identities present when the user was asked to insert the new drive. */
  baseline: string[];
  /** Label serial of each baseline drive, so a missing one is named by its label (absent in older saves). */
  labels?: Record<string, string>;
  /** The new drive's persistent identity once the user confirmed it. */
  newId?: string;
  newSerial?: string;
}

const storageKey = (old: StorageNode) => `hc.driveSwap.${old.persistent_id ?? old.name}`;

function load(old: StorageNode): Saved | null {
  try {
    const raw = localStorage.getItem(storageKey(old));
    return raw ? (JSON.parse(raw) as Saved) : null;
  } catch {
    return null;
  }
}

function save(old: StorageNode, s: Saved | null) {
  try {
    if (s) localStorage.setItem(storageKey(old), JSON.stringify(s));
    else localStorage.removeItem(storageKey(old));
  } catch {
    // Browser storage is a convenience only: every step re-checks the host.
  }
}

const TECH_NAME = { zfs: 'ZFS pool', md: 'RAID array', btrfs: 'Btrfs filesystem' } as const;

/**
 * Runs fn now, then every ms while active and the tab is visible; returns a
 * "check now" trigger. onHide runs when the tab is hidden, to withdraw what
 * must not be shown again unchecked; fresh() is false for a check that began
 * before that, whose answer must then be ignored.
 */
function usePoll(
  fn: (fresh: () => boolean) => Promise<void>,
  ms: number,
  active: boolean,
  onHide?: () => void,
) {
  const ref = useRef({ fn, onHide });
  const hides = useRef(0);
  useEffect(() => {
    ref.current = { fn, onHide };
  });
  const check = useCallback(() => {
    const at = hides.current;
    void ref.current.fn(() => at === hides.current);
  }, []);
  useEffect(() => {
    if (!active) return undefined;
    const hidden = () => {
      if (document.visibilityState !== 'hidden') return;
      hides.current += 1;
      ref.current.onHide?.();
    };
    document.addEventListener('visibilitychange', hidden);
    if (document.visibilityState !== 'hidden') check();
    const stop = pollWhileVisible(check, ms);
    return () => {
      stop();
      document.removeEventListener('visibilitychange', hidden);
    };
  }, [ms, active, check]);
  return check;
}

/**
 * M9 guided drive swap, started from the failing drive. Each prompt to insert
 * or remove a drive follows what the host reports, never a timer: the new
 * drive must appear in the inventory, the rebuild must finish in the tool's
 * own status, and the old drive must disappear by its persistent identity. A
 * drive that disappears when it should not is reported at once.
 */
export function DriveSwap({
  old,
  csrf,
  canRun,
  bay,
  onUnauthorized,
  pollMs = 5000,
  rebuildPollMs = 30000,
}: {
  old: StorageNode;
  csrf: string;
  canRun: boolean;
  /** Manual bay assignment of the old drive, if any (unverified). */
  bay?: string | undefined;
  onUnauthorized: () => void;
  pollMs?: number;
  rebuildPollMs?: number;
}) {
  const [state, setState] = useState<Saved | null>(() => load(old));
  const [memberships, setMemberships] = useState<ReplaceMembership[] | null>(null);
  const [notes, setNotes] = useState<string[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const oldSerial = labelSerial(old);

  const fail = useCallback(
    (e: unknown) => {
      if (e instanceof ApiError && e.status === 401) onUnauthorized();
      else setError(e instanceof Error ? e.message : String(e));
    },
    [onUnauthorized],
  );
  const update = (s: Saved | null) => {
    setState(s);
    save(old, s);
  };

  const start = async () => {
    setBusy(true);
    setError(null);
    try {
      const found = await locateReplacement(csrf, old.name);
      setMemberships(found.memberships);
      setNotes(found.notes);
      if (found.memberships.length === 1) {
        const inv = await getStorage(csrf);
        update({
          phase: 'install',
          membership: found.memberships[0] as ReplaceMembership,
          baseline: diskIdentities(inv),
          labels: diskLabels(inv),
        });
      }
    } catch (e) {
      fail(e);
    } finally {
      setBusy(false);
    }
  };

  if (!state) {
    return (
      <section className="drive-swap" aria-label="Guided drive swap">
        <h4>Replace this drive</h4>
        <p>
          A step-by-step guide: it tells you when to insert the new drive and when to remove this one, and
          waits for the system to confirm each step. Drive <code>{oldSerial}</code>
          {bay ? ` (bay ${bay}, manual assignment, unverified)` : ''}.
        </p>
        {!old.persistent_id && (
          <p className="banner" role="status">
            This drive has no persistent identity (serial or WWN), so the guide cannot tell it apart after a
            reboot. It cannot be swapped with the guide.
          </p>
        )}
        <button type="button" disabled={busy || !old.persistent_id} onClick={() => void start()}>
          Start the guided swap
        </button>
        {memberships && memberships.length === 0 && (
          <p className="banner" role="status">
            This drive is not a member of any ZFS pool, RAID array or Btrfs filesystem this account can read,
            so there is nothing to rebuild. {notes.join(' ')}
          </p>
        )}
        {memberships && memberships.length > 1 && (
          <div className="banner" role="status">
            <p>
              This drive serves more than one pool or array. The guide handles one at a time and is not used
              here:
            </p>
            <ul>
              {memberships.map((m) => (
                <li key={`${m.technology}:${m.target}:${m.member}`}>
                  {TECH_NAME[m.technology]} <code>{m.target}</code> as <code>{m.member}</code>
                </li>
              ))}
            </ul>
          </div>
        )}
        {error && (
          <p className="banner" role="alert">
            {error}
          </p>
        )}
      </section>
    );
  }

  return (
    <section className="drive-swap" aria-label="Guided drive swap">
      <h4>
        Replacing <code>{oldSerial}</code> in {TECH_NAME[state.membership.technology]}{' '}
        <code>{state.membership.target}</code>
      </h4>
      <ol className="drive-swap-steps" aria-label="Steps">
        {(['install', 'review', 'rebuild', 'remove', 'done'] as const).map((p) => (
          <li key={p} aria-current={state.phase === p ? 'step' : undefined}>
            {STEP_TITLE[p]}
          </li>
        ))}
      </ol>
      {state.phase === 'install' && (
        <InstallStep
          old={old}
          state={state}
          csrf={csrf}
          pollMs={pollMs}
          onFail={fail}
          onChosen={(n) =>
            update({ ...state, phase: 'review', newId: n.persistent_id as string, newSerial: labelSerial(n) })
          }
        />
      )}
      {state.phase === 'review' && state.newId && (
        <ReviewStep
          state={state}
          csrf={csrf}
          canRun={canRun}
          onUnauthorized={onUnauthorized}
          onFail={fail}
          onStarted={() => update({ ...state, phase: 'rebuild' })}
          onBack={() => update({ ...state, phase: 'install' })}
        />
      )}
      {state.phase === 'rebuild' && (
        <RebuildStep
          old={old}
          state={state}
          csrf={csrf}
          pollMs={rebuildPollMs}
          onFail={fail}
          onDone={() => update({ ...state, phase: 'remove' })}
        />
      )}
      {state.phase === 'remove' && (
        <RemoveStep
          old={old}
          bay={bay}
          state={state}
          csrf={csrf}
          pollMs={pollMs}
          onFail={fail}
          onGone={() => update({ ...state, phase: 'done' })}
        />
      )}
      {state.phase === 'done' && (
        <div role="status">
          <p>
            Done. The old drive <code>{oldSerial}</code> is out and <code>{state.newSerial}</code> has taken
            its place in {TECH_NAME[state.membership.technology]} <code>{state.membership.target}</code>.
          </p>
          <p className="muted">
            If you keep a bay map, assign the new drive to the bay on the Storage page. Keep the old drive
            until a scrub or check has passed.
          </p>
          <button type="button" onClick={() => update(null)}>
            Close the guide
          </button>
        </div>
      )}
      {error && (
        <p className="banner" role="alert">
          {error}
        </p>
      )}
      {state.phase !== 'done' && state.phase !== 'rebuild' && (
        <p className="muted">
          <button type="button" className="link" onClick={() => update(null)}>
            Cancel the guide
          </button>{' '}
          (nothing on the host is undone; a replacement that already started keeps running).
        </p>
      )}
    </section>
  );
}

const STEP_TITLE: Record<Phase, string> = {
  install: 'Insert the new drive',
  review: 'Check and start the rebuild',
  rebuild: 'Wait for the rebuild',
  remove: 'Remove the old drive',
  done: 'Done',
};

/** Drives in the baseline that are missing now, other than the expected one. */
function missingDrives(inv: StorageInventory, baseline: string[], except?: string) {
  const now = diskIdentities(inv);
  return baseline.filter((id) => id !== except && !now.includes(id));
}

function WrongDrive({ ids, labels }: { ids: string[]; labels: Record<string, string> | undefined }) {
  if (ids.length === 0) return null;
  return (
    <p className="banner" role="alert">
      Stop: a drive that must stay in disappeared (
      {ids.map((id) => labels?.[id] ?? id.replace(/^serial:/, '')).join(', ')}). Put it back in the same place
      now. Do not remove anything else.
    </p>
  );
}

function InstallStep({
  old,
  state,
  csrf,
  pollMs,
  onFail,
  onChosen,
}: {
  old: StorageNode;
  state: Saved;
  csrf: string;
  pollMs: number;
  onFail: (e: unknown) => void;
  onChosen: (n: StorageNode) => void;
}) {
  const [inv, setInv] = useState<StorageInventory | null>(null);
  const [picked, setPicked] = useState<StorageNode | null>(null);
  const [confirmed, setConfirmed] = useState(false);
  const check = usePoll(
    async () => {
      try {
        setInv(await getStorage(csrf));
      } catch (e) {
        onFail(e);
      }
    },
    pollMs,
    true,
  );
  const candidates = inv ? newDiskCandidates(inv, old, state.baseline) : [];
  const appeared = candidates.filter((c) => c.appeared);
  const oldGone = inv !== null && old.persistent_id !== undefined && !isPresent(inv, old.persistent_id);
  return (
    <div>
      <p>
        <strong>Insert the new drive now, into a free bay or port. Do not remove any drive.</strong> The old
        drive stays in until the rebuild has finished. If this machine cannot add a drive while running, shut
        it down, install the drive, start it, and open this page again.
      </p>
      {oldGone && (
        <p className="banner" role="alert">
          Stop: the old drive <code>{labelSerial(old)}</code> is no longer present. Put it back now; it is
          still needed for the rebuild.
        </p>
      )}
      {inv && (
        <WrongDrive ids={missingDrives(inv, state.baseline, old.persistent_id)} labels={state.labels} />
      )}
      {inv && appeared.length === 0 && (
        <p role="status">
          Waiting for a new drive to appear…{' '}
          <button type="button" onClick={check}>
            Check now
          </button>
        </p>
      )}
      {candidates.length > 0 && (
        <fieldset>
          <legend>{appeared.length > 0 ? 'New drive detected' : 'Unused drives already present'}</legend>
          {candidates.map(({ node, appeared: isNew }) => (
            <label key={node.id} className="block">
              <input
                type="radio"
                name="new-drive"
                checked={picked?.id === node.id}
                onChange={() => {
                  setPicked(node);
                  setConfirmed(false);
                }}
              />{' '}
              <code>{labelSerial(node)}</code> {node.size_bytes ? formatBytes(node.size_bytes) : ''}{' '}
              {isNew ? '(just appeared)' : ''}
            </label>
          ))}
        </fieldset>
      )}
      {picked && (
        <div>
          <label>
            <input type="checkbox" checked={confirmed} onChange={(e) => setConfirmed(e.target.checked)} /> The
            serial printed on the label of the drive I inserted is <code>{labelSerial(picked)}</code>
          </label>{' '}
          <button type="button" disabled={!confirmed} onClick={() => onChosen(picked)}>
            Use this drive
          </button>
        </div>
      )}
    </div>
  );
}

function ReviewStep({
  state,
  csrf,
  canRun,
  onUnauthorized,
  onFail,
  onStarted,
  onBack,
}: {
  state: Saved;
  csrf: string;
  canRun: boolean;
  onUnauthorized: () => void;
  onFail: (e: unknown) => void;
  onStarted: () => void;
  onBack: () => void;
}) {
  const request = {
    technology: state.membership.technology,
    target: state.membership.target,
    member: state.membership.member,
    new: state.newId as string,
  };
  const [report, setReport] = useState<ReplacePlanReport | null>(null);
  useEffect(() => {
    let live = true;
    planReplacement(csrf, request)
      .then((r) => live && setReport(r))
      .catch((e: unknown) => live && onFail(e));
    return () => {
      live = false;
    };
    // The request is fixed for this step.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);
  return (
    <div>
      <p>
        <strong>Do not remove any drive.</strong> The plan below is checked against the host. Starting it
        copies the data onto <code>{state.newSerial}</code>.
      </p>
      {!report && <p role="status">Checking the plan…</p>}
      {report && <ReplaceReport report={report} />}
      {report && !report.ok && (
        <button type="button" onClick={onBack}>
          Choose another new drive
        </button>
      )}
      {report?.ok && !canRun && (
        <p className="banner" role="status">
          Your account cannot start a replacement (it needs storage.replace). Ask an administrator.
        </p>
      )}
      {report?.ok && canRun && (
        <RunReplacement
          request={request}
          csrf={csrf}
          onUnauthorized={onUnauthorized}
          onOutcome={(o) => {
            if (o.outcome === 'succeeded') onStarted();
          }}
        />
      )}
    </div>
  );
}

function RebuildStep({
  old,
  state,
  csrf,
  pollMs,
  onFail,
  onDone,
}: {
  old: StorageNode;
  state: Saved;
  csrf: string;
  pollMs: number;
  onFail: (e: unknown) => void;
  onDone: () => void;
}) {
  const [rebuild, setRebuild] = useState<RebuildState | null>(null);
  const [checked, setChecked] = useState<Date | null>(null);
  const { technology, target } = state.membership;
  const check = usePoll(
    async (fresh) => {
      try {
        let r: RebuildState;
        if (technology === 'zfs') {
          const inv = await getZFS(csrf);
          r = zfsRebuild(inv.status.report?.pools.find((p) => p.name === target));
        } else if (technology === 'md') {
          const inv = await getMdadm(csrf);
          r = mdRebuild(inv.status?.report?.arrays.find((a) => a.device === target));
        } else {
          const inv = await getBtrfs(csrf);
          r = btrfsRebuild(inv.status?.report?.filesystems.find((f) => f.uuid === target));
        }
        if (!fresh()) return;
        setRebuild(r);
        setChecked(new Date());
      } catch (e) {
        if (!fresh()) return;
        onFail(e);
      }
    },
    pollMs,
    true,
    () => setRebuild(null), // "finished" must be checked again on return
  );
  return (
    <div>
      <p>
        <strong>Do not remove any drive yet.</strong> The data is being copied onto{' '}
        <code>{state.newSerial}</code>. The old drive <code>{labelSerial(old)}</code> stays in until this
        finishes. You can close this page; the rebuild continues, and the guide resumes here.
      </p>
      {rebuild && (
        <div role="status">
          {rebuild.percent !== undefined && (
            <progress max={100} value={rebuild.percent} aria-label="Rebuild progress">
              {rebuild.percent}%
            </progress>
          )}
          <p>{rebuild.text}</p>
        </div>
      )}
      {rebuild?.phase === 'problem' && (
        <p className="banner" role="alert">
          The rebuild is not running and has not finished. Do not remove any drive. Check the{' '}
          {TECH_NAME[technology]} page.
        </p>
      )}
      <p className="muted">
        {checked ? `Last checked ${checked.toLocaleTimeString()}.` : 'Checking…'}{' '}
        <button type="button" onClick={check}>
          Check now
        </button>
      </p>
      {rebuild?.phase === 'done' && (
        <button type="button" onClick={onDone}>
          The rebuild has finished: continue
        </button>
      )}
    </div>
  );
}

function RemoveStep({
  old,
  bay,
  state,
  csrf,
  pollMs,
  onFail,
  onGone,
}: {
  old: StorageNode;
  bay?: string | undefined;
  state: Saved;
  csrf: string;
  pollMs: number;
  onFail: (e: unknown) => void;
  onGone: () => void;
}) {
  const [inv, setInv] = useState<StorageInventory | null>(null);
  const check = usePoll(
    async (fresh) => {
      try {
        const now = await getStorage(csrf);
        if (!fresh()) return;
        setInv(now);
        // An incomplete inventory may just have missed the drive.
        if (now.graph.status === 'ok' && old.persistent_id && !isPresent(now, old.persistent_id)) onGone();
      } catch (e) {
        if (!fresh()) return;
        setInv(null); // a failed refresh withdraws the removal instruction
        onFail(e);
      }
    },
    pollMs,
    true,
    () => setInv(null), // so does leaving the tab: it is checked again on return
  );
  const unlisted = inv !== null && old.persistent_id !== undefined && !isPresent(inv, old.persistent_id);
  if (unlisted) {
    return (
      <div>
        <p role="status">
          The old drive <code>{labelSerial(old)}</code> is not listed any more, but the storage inventory is
          incomplete, so this page cannot confirm that it was removed.
        </p>
        <button type="button" onClick={check}>
          Check now
        </button>{' '}
        <button type="button" onClick={onGone}>
          I have removed it: finish
        </button>
      </div>
    );
  }
  const baseline = [...state.baseline, ...(state.newId ? [state.newId] : [])];
  // No removal instruction without a current inventory. Pulling an NVMe drive
  // disconnects every namespace of its controller, so that one must also be
  // complete and show it holds none.
  const removal = inv ? removalCheck(inv, old) : null;
  if (removal === null || removal.state !== 'clear') {
    return (
      <div>
        {removal === null ? (
          <p role="status">
            {isNVMeNamespace(old)
              ? 'Checking whether the drive holds other namespaces before you remove it…'
              : 'Checking the storage inventory before you remove the drive…'}
          </p>
        ) : removal.state === 'incomplete' ? (
          <p role="alert">
            <strong>Do not remove the drive yet.</strong> The storage inventory is incomplete, so it cannot
            show whether this NVMe drive holds other namespaces. Check again when it is complete.
          </p>
        ) : (
          <p role="alert">
            <strong>Do not remove the drive yet.</strong> It also holds{' '}
            {removal.siblings.map((n) => n.name).join(', ')}, other namespaces on the same physical drive.
            Removing it disconnects them too. Move their data off and stop using them first, then check again.
          </p>
        )}
        <button type="button" onClick={check}>
          Check now
        </button>
      </div>
    );
  }
  return (
    <div>
      <p>
        <strong>
          Remove the old drive now: serial <code>{labelSerial(old)}</code>
        </strong>
        {old.size_bytes ? `, ${formatBytes(old.size_bytes)}` : ''}
        {bay ? `, bay ${bay} (manual assignment, unverified)` : ''}. Check the serial on its label before you
        pull it. Leave <code>{state.newSerial}</code> in place.
      </p>
      {inv && (
        <WrongDrive
          ids={missingDrives(inv, baseline, old.persistent_id)}
          labels={{
            ...state.labels,
            ...(state.newId && state.newSerial ? { [state.newId]: state.newSerial } : {}),
          }}
        />
      )}
      <p role="status">
        Waiting for the old drive to disappear…{' '}
        <button type="button" onClick={check}>
          Check now
        </button>
      </p>
    </div>
  );
}
