// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

import { useCallback, useEffect, useLayoutEffect, useState } from 'react';
import {
  getCapabilities,
  getSession,
  logout,
  type Capabilities,
  type Capability,
  type SessionInfo,
} from './api';
import { ThemeStudio } from './pages/ThemeStudio';
import { Login } from './Login';
import { Audit } from './pages/Audit';
import { Hardware } from './pages/Hardware';
import { Storage } from './pages/Storage';
import { FilesPage } from './pages/Files';
import { Traefik } from './pages/Traefik';
import { Software } from './pages/Software';
import { MergerFS } from './pages/MergerFS';
import { ZFS } from './pages/ZFS';
import { LVM } from './pages/LVM';
import { Btrfs } from './pages/Btrfs';
import { Ext4 } from './pages/Ext4';
import { Mdadm } from './pages/Mdadm';
import { F2fs } from './pages/F2fs';
import { Ports } from './pages/Ports';
import { Bonds } from './pages/Bonds';
import { Firewall } from './pages/Firewall';
import { XFS } from './pages/XFS';
import { HostSettingsPage } from './pages/HostSettings';
import { OverviewPage } from './pages/OverviewPage';
import { Services } from './pages/Services';
import { Sessions } from './pages/Sessions';
import { pollWhileVisible } from './poll';
import { navigate, usePath } from './router';
import { Shell, statusNote } from './Shell';

type Phase = 'checking' | 'anonymous' | 'ready';

// The signed-in user's own account pages (always available with a session).
const ACCOUNT_PATH = '/account/sessions';

function Unavailable({ cap }: { cap: Capability }) {
  return (
    <div className="page">
      <h1 className="page-title">{cap.label}</h1>
      <p className="banner" role="status">
        {statusNote[cap.status]}: {cap.reason}
      </p>
    </div>
  );
}

export function App() {
  const [phase, setPhase] = useState<Phase>('checking');
  const [session, setSession] = useState<SessionInfo | null>(null);
  const [caps, setCaps] = useState<Capabilities | null>(null);
  const [capabilityError, setCapabilityError] = useState(false);
  const [capabilityRetry, setCapabilityRetry] = useState(0);
  const path = usePath();

  useEffect(() => {
    getSession()
      .then((s) => {
        setSession(s);
        setPhase('ready');
      })
      .catch(() => setPhase('anonymous'));
  }, []);

  useLayoutEffect(() => {
    if (phase === 'anonymous') document.title = 'Sign in · Homelab Control';
  }, [phase]);

  const signedOut = useCallback(() => {
    setSession(null);
    setCaps(null);
    setCapabilityError(false);
    setPhase('anonymous');
    document.title = 'Sign in · Homelab Control';
  }, []);

  useEffect(() => {
    if (phase !== 'ready') return;
    const load = () =>
      void getCapabilities()
        .then((next) => {
          setCaps(next);
          setCapabilityError(false);
        })
        .catch(() => setCapabilityError(true));
    const first = window.setTimeout(load, 0);
    const stop = pollWhileVisible(load, 30_000);
    return () => {
      window.clearTimeout(first);
      stop();
    };
  }, [phase, capabilityRetry]);

  if (phase === 'checking') return <div className="boot" aria-busy="true" />;
  if (phase === 'anonymous' || !session) {
    return (
      <Login
        onLogin={(s) => {
          setSession(s);
          setPhase('ready');
        }}
      />
    );
  }

  async function signOut() {
    if (session) await logout(session.csrf_token).catch(() => undefined);
    signedOut();
    navigate('/');
  }

  const capList = caps?.capabilities ?? [];
  // Several capabilities can share a page (service logs live on /services);
  // the navigation shows one entry per page.
  const visible = capList.filter((c) => c.status !== 'forbidden');
  const pages = visible.filter((c, i) => visible.findIndex((x) => x.path === c.path) === i);
  const logsCap = capList.find((c) => c.id === 'service_logs');
  const filesCap = capList.find((c) => c.id === 'unit_files');
  const auditCap = capList.find((c) => c.id === 'audit');
  // Accounts that can change a unit or the host are not a read-only session.
  const canOperate = (session.scopes ?? []).some(
    (sc) => sc === 'services.operate' || sc === 'services.configure' || sc === 'services.systemctl',
  );
  // M2-3 module registry: a module the host administrator disabled has no
  // navigation; its page says so instead of falling back to another page.
  const disabledModule = (caps?.modules ?? []).find((m) => !m.enabled && m.path === path);
  // M8: the MergerFS offer is a Software Center search link, so it needs the
  // packages module to be enabled (the packages.read scope is checked per
  // session on the page).
  const packagesEnabled = (caps?.modules ?? []).find((m) => m.id === 'packages')?.enabled ?? false;
  const route =
    path === ACCOUNT_PATH || path === '/appearance/themes'
      ? undefined
      : (capList.find((c) => c.path === path) ?? capList.find((c) => c.path === '/'));
  const routeUsable = route && (route.status === 'available' || route.status === 'degraded');

  let page = <p className="muted">Loading…</p>;
  const onAccount = path === ACCOUNT_PATH;
  const onThemes = path === '/appearance/themes';
  if (onThemes) page = <ThemeStudio />;
  else if (onAccount) page = <Sessions csrf={session.csrf_token} onUnauthorized={signedOut} />;
  else if (disabledModule)
    page = (
      <div className="page">
        <h1 className="page-title">{disabledModule.title}</h1>
        <p className="banner" role="status">
          This module is disabled on this host. {disabledModule.reason}
        </p>
      </div>
    );
  else if (route && !routeUsable) page = <Unavailable cap={route} />;
  else if (route?.id === 'services')
    page = (
      <Services
        onUnauthorized={signedOut}
        logs={logsCap}
        files={filesCap}
        csrf={session.csrf_token}
        stepUpUntil={session.step_up_until ?? null}
        auditAvailable={auditCap?.status === 'available'}
      />
    );
  else if (route?.id === 'audit') page = <Audit onUnauthorized={signedOut} />;
  else if (route?.id === 'storage')
    page = <Storage csrf={session.csrf_token} scopes={session.scopes ?? []} onUnauthorized={signedOut} />;
  else if (route?.id === 'host_settings')
    page = (
      <HostSettingsPage
        csrf={session.csrf_token}
        canPreview={(session.scopes ?? []).includes('host.settings.preview')}
        canApply={(session.scopes ?? []).includes('host.settings.apply')}
        auditAvailable={auditCap?.status === 'available'}
        onUnauthorized={signedOut}
      />
    );
  else if (route?.id === 'files')
    page = (
      <FilesPage
        csrf={session.csrf_token}
        canRead={(session.scopes ?? []).includes('files.read')}
        canWrite={(session.scopes ?? []).includes('files.write')}
        canDestroy={(session.scopes ?? []).includes('files.destroy')}
        onUnauthorized={signedOut}
      />
    );
  else if (route?.id === 'hardware') page = <Hardware onUnauthorized={signedOut} />;
  else if (route?.id === 'overview') page = <OverviewPage onUnauthorized={signedOut} pages={pages} />;
  else if (route?.id === 'traefik') page = <Traefik csrf={session.csrf_token} onUnauthorized={signedOut} />;
  else if (route?.id === 'packages') page = <Software csrf={session.csrf_token} onUnauthorized={signedOut} />;
  else if (route?.id === 'mergerfs')
    page = (
      <MergerFS
        csrf={session.csrf_token}
        scopes={session.scopes ?? []}
        packagesEnabled={packagesEnabled}
        onUnauthorized={signedOut}
      />
    );
  else if (route?.id === 'zfs')
    page = (
      <ZFS
        csrf={session.csrf_token}
        scopes={session.scopes ?? []}
        packagesEnabled={packagesEnabled}
        onUnauthorized={signedOut}
      />
    );
  else if (route?.id === 'lvm')
    page = (
      <LVM
        csrf={session.csrf_token}
        scopes={session.scopes ?? []}
        packagesEnabled={packagesEnabled}
        onUnauthorized={signedOut}
      />
    );
  else if (route?.id === 'btrfs')
    page = (
      <Btrfs
        csrf={session.csrf_token}
        scopes={session.scopes ?? []}
        packagesEnabled={packagesEnabled}
        onUnauthorized={signedOut}
      />
    );
  else if (route?.id === 'ext4')
    page = (
      <Ext4
        csrf={session.csrf_token}
        scopes={session.scopes ?? []}
        packagesEnabled={packagesEnabled}
        onUnauthorized={signedOut}
      />
    );
  else if (route?.id === 'mdadm')
    page = (
      <Mdadm
        csrf={session.csrf_token}
        scopes={session.scopes ?? []}
        packagesEnabled={packagesEnabled}
        onUnauthorized={signedOut}
      />
    );
  else if (route?.id === 'f2fs')
    page = (
      <F2fs
        csrf={session.csrf_token}
        scopes={session.scopes ?? []}
        packagesEnabled={packagesEnabled}
        onUnauthorized={signedOut}
      />
    );
  else if (route?.id === 'ports') page = <Ports csrf={session.csrf_token} onUnauthorized={signedOut} />;
  else if (route?.id === 'bonds') page = <Bonds csrf={session.csrf_token} onUnauthorized={signedOut} />;
  else if (route?.id === 'firewall') page = <Firewall csrf={session.csrf_token} onUnauthorized={signedOut} />;
  else if (route?.id === 'xfs')
    page = (
      <XFS
        csrf={session.csrf_token}
        scopes={session.scopes ?? []}
        packagesEnabled={packagesEnabled}
        onUnauthorized={signedOut}
      />
    );

  return (
    <Shell
      pages={pages}
      currentId={disabledModule ? undefined : route?.id}
      title={
        onThemes
          ? 'Themes & Theme Studio'
          : onAccount
            ? 'Sessions'
            : (disabledModule?.title ?? route?.label ?? '')
      }
      username={session.username}
      accountPath={ACCOUNT_PATH}
      onAccount={onAccount}
      helperReason={
        route?.id !== 'traefik' && caps?.broker.status === 'unavailable' ? caps.broker.reason : undefined
      }
      onSignOut={() => void signOut()}
      canOperate={canOperate}
      version={session.version}
    >
      {session.root_account && (
        <p className="banner" role="alert">
          You are signed in as root. This is not recommended: sign in with your own account in the sudo group
          instead, so changes are recorded under your name.
        </p>
      )}
      {caps?.broker.status === 'unavailable' && route?.id !== 'traefik' && path !== '/' && routeUsable && (
        <p className="banner" role="status">
          {caps.broker.reason}
        </p>
      )}
      {capabilityError && (
        <div className="banner" role="alert">
          Could not load module availability. Navigation may be incomplete.{' '}
          <button type="button" onClick={() => setCapabilityRetry((n) => n + 1)}>
            Retry loading modules
          </button>
        </div>
      )}
      {page}
    </Shell>
  );
}
