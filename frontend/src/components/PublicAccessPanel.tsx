import React, { useEffect, useState } from 'react';
import {
  Globe,
  Router,
  Play,
  Square,
  Copy,
  Check,
  CheckCircle2,
  ExternalLink,
  RotateCw,
  ShieldCheck,
  Unlink,
  Info,
  AlertTriangle,
  Wifi,
  ArrowDownUp,
  ChevronDown,
  ChevronUp,
  Share2,
} from 'lucide-react';
import { Api } from '../services/api';
import { PlayitStatus, Server } from '../types';
import { BrowserOpenURL } from '../../wailsjs/runtime/runtime';
import { showDialog, confirmAction } from './ModalAlert';

interface PublicAccessPanelProps {
  server: Server;
  lanIP: string;
  onFixNetwork: () => void;
  fixingNetwork: boolean;
}

type AccessMode = 'playit' | 'portforward';

const formatBytes = (bytes: number) => {
  if (!bytes || bytes < 1024) return `${bytes || 0} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  if (bytes < 1024 * 1024 * 1024) return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
  return `${(bytes / (1024 * 1024 * 1024)).toFixed(2)} GB`;
};

const openExternal = (url: string) => {
  try {
    if (typeof BrowserOpenURL === 'function') {
      BrowserOpenURL(url);
      return;
    }
  } catch {
    // fallback
  }
  window.open(url, '_blank');
};

export const PublicAccessPanel: React.FC<PublicAccessPanelProps> = ({
  server,
  lanIP,
  onFixNetwork,
  fixingNetwork,
}) => {
  const [mode, setMode] = useState<AccessMode>(() => {
    const saved = localStorage.getItem(`llsm_access_mode_${server.id}`);
    return saved === 'portforward' ? 'portforward' : 'playit';
  });
  const isLinux = typeof navigator !== 'undefined' && /linux/i.test(navigator.userAgent);
  const [expanded, setExpanded] = useState(true);
  const [status, setStatus] = useState<PlayitStatus>({
    state: 'stopped',
    installed: false,
    hasSecret: false,
    tunnels: [],
    bytesIn: 0,
    bytesOut: 0,
    activeUdp: 0,
    activeTcp: 0,
  });
  const [busy, setBusy] = useState(false);
  const [retryingAutoSetup, setRetryingAutoSetup] = useState(false);
  const [runningCheck, setRunningCheck] = useState(false);
  const [autoStart, setAutoStart] = useState(false);
  const [copiedKey, setCopiedKey] = useState<string | null>(null);
  const [publicIP, setPublicIP] = useState<string>('');
  const [loadingIP, setLoadingIP] = useState(false);

  useEffect(() => {
    Api.setPlayitTargetPort(server.id).then(setStatus).catch(() => {
      Api.getPlayitStatus().then(setStatus).catch(() => {});
    });
    Api.getPreference(`tunnel_autostart_${server.id}`, 'false')
      .then((v) => setAutoStart(v === 'true'))
      .catch(() => {});

    const saved = localStorage.getItem(`llsm_access_mode_${server.id}`);
    setMode(saved === 'portforward' ? 'portforward' : 'playit');

    if (window.runtime?.EventsOn) {
      const off = window.runtime.EventsOn('tunnel:status', (st: PlayitStatus) => {
        if (st && typeof st === 'object') {
          setStatus(st);
        }
      });
      return () => {
        if (typeof off === 'function') off();
      };
    }
  }, [server.id, server.port]);

  const switchMode = (next: AccessMode) => {
    setMode(next);
    localStorage.setItem(`llsm_access_mode_${server.id}`, next);
  };

  const copyText = (text: string, key: string) => {
    navigator.clipboard.writeText(text);
    setCopiedKey(key);
    setTimeout(() => setCopiedKey(null), 2000);
  };

  const handleToggleAutoStart = async (checked: boolean) => {
    setAutoStart(checked);
    try {
      await Api.setPreference(`tunnel_autostart_${server.id}`, checked ? 'true' : 'false');
      if (checked && server.status === 'ONLINE' && status.state === 'stopped') {
        void handleStartTunnel();
      }
    } catch (err: any) {
      setAutoStart(!checked);
      showDialog({ title: 'Preference Error', message: err?.message || String(err), type: 'error' });
    }
  };

  const handleStartTunnel = async () => {
    setBusy(true);
    try {
      const st = await Api.startPlayitTunnel(server.id);
      setStatus(st);
    } catch (err: any) {
      showDialog({
        title: 'Tunnel Start Failed',
        message: err?.message || String(err),
        type: 'error',
      });
    } finally {
      setBusy(false);
    }
  };

  const handleRetryAutoSetup = async () => {
    setRetryingAutoSetup(true);
    try {
      const st = await Api.ensurePlayitTunnel(server.id);
      setStatus(st);
    } catch (err: any) {
      showDialog({
        title: 'Auto-Setup Failed',
        message: err?.message || String(err),
        type: 'error',
      });
    } finally {
      setRetryingAutoSetup(false);
    }
  };

  const handleReconnectTunnel = async () => {
    setBusy(true);
    try {
      const st = await Api.reconnectPlayitTunnel(server.id);
      setStatus(st);
    } catch (err: any) {
      showDialog({
        title: 'Reconnect Failed',
        message: err?.message || String(err),
        type: 'error',
      });
    } finally {
      setBusy(false);
    }
  };

  const handleSmartCheck = async () => {
    setRunningCheck(true);
    try {
      const st = await Api.refreshPlayitTunnel(server.id);
      setStatus(st);
    } catch (err: any) {
      showDialog({
        title: 'Smart Check Failed',
        message: err?.message || String(err),
        type: 'error',
      });
    } finally {
      setRunningCheck(false);
    }
  };

  const handleStopTunnel = async () => {
    setBusy(true);
    try {
      await Api.stopPlayitTunnel();
    } catch (err: any) {
      showDialog({ title: 'Tunnel Stop Failed', message: err?.message || String(err), type: 'error' });
    } finally {
      setBusy(false);
    }
  };

  const handleResetAccount = async () => {
    const ok = await confirmAction({
      title: 'Unlink Playit.gg Account?',
      message: 'This clears the saved Playit.gg agent secret on this PC so you can link a different account. Your Minecraft server and worlds are unaffected.',
      confirmText: 'Unlink Account',
      cancelText: 'Cancel',
      isDestructive: true,
    });
    if (!ok) return;
    setBusy(true);
    try {
      await Api.resetPlayitAccount();
    } catch (err: any) {
      showDialog({ title: 'Reset Failed', message: err?.message || String(err), type: 'error' });
    } finally {
      setBusy(false);
    }
  };

  const handleFetchPublicIP = async () => {
    setLoadingIP(true);
    try {
      const ip = await Api.getPublicIP();
      setPublicIP(ip);
    } catch (err: any) {
      showDialog({ title: 'Lookup Failed', message: err?.message || 'Could not determine public IP.', type: 'warning' });
    } finally {
      setLoadingIP(false);
    }
  };

  const isActive = status.state === 'online' || status.state === 'connecting' || status.state === 'needs_claim' || status.state === 'downloading' || status.state === 'starting';
  const localDest = `127.0.0.1:${server.port}`;
  const isUnverified = Boolean(status.accountStatus && /guest|not.?verified|unverified/i.test(status.accountStatus));
  const localReady = Boolean(status.localServerReady);
  const tunnelReady = status.state === 'online' && status.tunnels.length > 0;
  const tunnelPending = status.autoSetupState === 'working' || status.autoSetupState === 'created' || Boolean(status.pendingTunnels && status.pendingTunnels > 0);
  const tunnelWarn = status.autoSetupState === 'needs_verification' || status.autoSetupState === 'manual_required' || status.autoSetupState === 'failed';

  const renderStatePill = () => {
    if (status.reconnecting) {
      return (
        <span className="inline-flex items-center gap-1.5 px-2.5 py-0.5 rounded-full text-[10px] font-bold bg-amber-500/15 text-amber-300 border border-amber-500/30">
          <RotateCw size={10} className="animate-spin" />
          RECONNECTING {status.reconnectAttempt || 1}/{status.maxReconnects || 5}
        </span>
      );
    }
    switch (status.state) {
      case 'online':
        return (
          <span className="inline-flex items-center gap-1.5 px-2.5 py-0.5 rounded-full text-[10px] font-bold bg-emerald-500/15 text-emerald-400 border border-emerald-500/30">
            <span className="w-1.5 h-1.5 rounded-full bg-emerald-400 animate-pulse" />
            ONLINE
          </span>
        );
      case 'needs_claim':
        return (
          <span className="inline-flex items-center gap-1.5 px-2.5 py-0.5 rounded-full text-[10px] font-bold bg-amber-500/15 text-amber-400 border border-amber-500/30">
            <span className="w-1.5 h-1.5 rounded-full bg-amber-400 animate-ping" />
            LINK ACCOUNT
          </span>
        );
      case 'downloading':
      case 'starting':
      case 'connecting':
        return (
          <span className="inline-flex items-center gap-1.5 px-2.5 py-0.5 rounded-full text-[10px] font-bold bg-cyan-500/15 text-cyan-400 border border-cyan-500/30">
            <RotateCw size={10} className="animate-spin" />
            {status.state.toUpperCase()}
          </span>
        );
      case 'error':
        return (
          <span className="inline-flex items-center gap-1.5 px-2.5 py-0.5 rounded-full text-[10px] font-bold bg-rose-500/15 text-rose-400 border border-rose-500/30">
            ERROR
          </span>
        );
      default:
        return (
          <span className="inline-flex items-center gap-1.5 px-2.5 py-0.5 rounded-full text-[10px] font-bold bg-slate-800 text-slate-400 border border-slate-700">
            OPTIONAL / OFF
          </span>
        );
    }
  };

  return (
    <section
      id="public-access-panel"
      className="launcher-card rounded-2xl border border-white/[0.08] overflow-hidden animate-settle"
    >
      {/* Header Row */}
      <div className="p-4 sm:p-5 flex flex-wrap items-center justify-between gap-3 border-b border-white/[0.06]">
        <div className="flex items-center gap-3 min-w-0">
          <div className="w-9 h-9 rounded-xl bg-brand-500/15 border border-brand-500/30 flex items-center justify-center text-brand-400 shrink-0">
            {mode === 'playit' ? <Globe size={18} /> : <Router size={18} />}
          </div>
          <div className="min-w-0">
            <div className="flex flex-wrap items-center gap-2">
              <h3 className="text-sm font-black uppercase tracking-wider text-slate-100">
                Public Access & Remote Play
              </h3>
              {mode === 'playit' && renderStatePill()}
              {mode === 'portforward' && (
                <span className="px-2 py-0.5 rounded-full text-[10px] font-bold bg-emerald-500/10 text-emerald-400 border border-emerald-500/25">
                  LOWEST PING
                </span>
              )}
            </div>
            <p className="text-[11px] text-slate-400 mt-0.5">
              Optional: let friends outside your Wi-Fi join via Playit.gg tunnel or direct router port forwarding.
            </p>
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          {/* Mode Switcher */}
          <div className="flex items-center p-1 rounded-xl bg-dark-900 border border-dark-750 gap-1">
            <button
              type="button"
              onClick={() => switchMode('playit')}
              className={`px-3 py-1.5 rounded-lg text-[11px] font-bold flex items-center gap-1.5 transition-all cursor-pointer ${
                mode === 'playit'
                  ? 'bg-brand-500 text-slate-950 shadow-sm'
                  : 'text-slate-400 hover:text-slate-200'
              }`}
            >
              <Globe size={12} />
              <span>Playit.gg Tunnel</span>
            </button>
            <button
              type="button"
              onClick={() => switchMode('portforward')}
              className={`px-3 py-1.5 rounded-lg text-[11px] font-bold flex items-center gap-1.5 transition-all cursor-pointer ${
                mode === 'portforward'
                  ? 'bg-cyan-500 text-slate-950 shadow-sm'
                  : 'text-slate-400 hover:text-slate-200'
              }`}
            >
              <Router size={12} />
              <span>Port Forwarding</span>
            </button>
          </div>

          <button
            type="button"
            onClick={() => setExpanded(!expanded)}
            className="p-1.5 rounded-lg bg-dark-800 hover:bg-dark-750 text-slate-400 hover:text-slate-200 border border-dark-700 cursor-pointer"
            title={expanded ? 'Collapse panel' : 'Expand panel'}
          >
            {expanded ? <ChevronUp size={15} /> : <ChevronDown size={15} />}
          </button>
        </div>
      </div>

      {expanded && (
        <div className="p-4 sm:p-5 space-y-4">
          {mode === 'playit' ? (
            <>
              {/* Location-based Ping Explanation Note */}
              <div className="p-3 rounded-xl bg-sky-500/10 border border-sky-500/25 flex flex-wrap items-center justify-between gap-2 text-[11px] text-sky-200">
                <div className="flex items-start gap-2 min-w-0">
                  <Info size={14} className="text-sky-400 shrink-0 mt-0.5" />
                  <span>
                    <strong>Note:</strong> The ping is based on your location and distance to the nearest Playit.gg relay datacenter. For the lowest possible ping, switch to the <strong>Port Forwarding</strong> tab.
                  </span>
                </div>
                <button
                  type="button"
                  onClick={() => openExternal('https://ping.gl.ply.gg')}
                  className="px-2.5 py-1 rounded-lg bg-sky-500/20 hover:bg-sky-500/30 border border-sky-500/35 text-sky-200 font-bold text-[10px] flex items-center gap-1 shrink-0 cursor-pointer"
                >
                  <span>Test Ping</span>
                  <ExternalLink size={10} />
                </button>
              </div>

              {/* 4-Step Live Setup Checklist */}
              <div className="grid grid-cols-2 lg:grid-cols-4 gap-2">
                {[
                  {
                    label: '1. Agent Ready',
                    detail: status.installed ? (status.agentVersion ? `v${status.agentVersion}` : 'Installed') : status.state === 'downloading' ? 'Downloading...' : 'Auto-installs',
                    ok: status.installed,
                    busy: status.state === 'downloading',
                    warn: false,
                  },
                  {
                    label: '2. Account Linked',
                    detail: isUnverified ? 'Verify email' : status.hasSecret ? 'Linked' : status.state === 'needs_claim' ? 'Waiting browser...' : 'One-time link',
                    ok: status.hasSecret && !isUnverified,
                    busy: status.state === 'needs_claim',
                    warn: isUnverified,
                  },
                  {
                    label: '3. Bedrock UDP Tunnel',
                    detail: tunnelReady ? `${status.tunnels.length} active` : tunnelPending ? 'Provisioning...' : tunnelWarn ? 'Action needed' : status.state === 'online' ? 'Auto-creating...' : 'Auto on start',
                    ok: tunnelReady,
                    busy: tunnelPending && !tunnelReady,
                    warn: tunnelWarn && !tunnelReady,
                  },
                  {
                    label: `4. Server Port ${server.port}`,
                    detail: localReady ? 'Listening (UDP)' : 'Start server',
                    ok: localReady,
                    busy: false,
                    warn: status.state === 'online' && !localReady,
                  },
                ].map((step) => (
                  <div
                    key={step.label}
                    className={`px-3 py-2 rounded-xl border text-[11px] flex items-center gap-2 min-w-0 ${
                      step.ok
                        ? 'bg-emerald-500/10 border-emerald-500/30 text-emerald-200'
                        : step.warn
                        ? 'bg-amber-500/10 border-amber-500/30 text-amber-200'
                        : step.busy
                        ? 'bg-cyan-500/10 border-cyan-500/30 text-cyan-200'
                        : 'bg-dark-900/70 border-dark-750 text-slate-400'
                    }`}
                  >
                    {step.ok ? (
                      <CheckCircle2 size={14} className="text-emerald-400 shrink-0" />
                    ) : step.busy ? (
                      <RotateCw size={13} className="text-cyan-400 animate-spin shrink-0" />
                    ) : step.warn ? (
                      <AlertTriangle size={13} className="text-amber-400 shrink-0" />
                    ) : (
                      <span className="w-3 h-3 rounded-full border border-slate-600 shrink-0" />
                    )}
                    <div className="min-w-0">
                      <div className="font-bold truncate">{step.label}</div>
                      <div className="text-[10px] opacity-80 truncate">{step.detail}</div>
                    </div>
                  </div>
                ))}
              </div>

              {/* Error Banner */}
              {status.state === 'error' && status.error && (
                <div className="p-3.5 rounded-xl bg-rose-500/10 border border-rose-500/35 flex items-start gap-2.5 text-xs text-rose-200">
                  <AlertTriangle size={15} className="text-rose-400 shrink-0 mt-0.5" />
                  <div className="min-w-0 flex-1 space-y-1">
                    <div className="font-bold text-rose-300">{status.message || 'Playit.gg error'}</div>
                    <div className="text-[11px] font-mono text-rose-200/80 break-all">{status.error}</div>
                  </div>
                </div>
              )}

              {/* One-Time Claim Banner */}
              {status.state === 'needs_claim' && (
                <div className="p-4 rounded-xl bg-amber-500/10 border border-amber-500/35 space-y-3">
                  <div className="flex flex-wrap items-center justify-between gap-3">
                    <div>
                      <div className="text-xs font-bold text-amber-300">
                        One-Time Setup: Link Your Free Playit.gg Account
                      </div>
                      <p className="text-[11px] text-amber-100/80 mt-0.5">
                        We opened your browser automatically — approve this server once and we&apos;ll connect and set up the tunnel right after.
                      </p>
                    </div>
                    {status.claimUrl && (
                      <button
                        type="button"
                        onClick={() => openExternal(status.claimUrl!)}
                        className="px-4 py-2 rounded-xl bg-amber-500 hover:bg-amber-400 text-slate-950 font-bold text-xs flex items-center gap-1.5 cursor-pointer active:scale-95"
                      >
                        <ExternalLink size={13} />
                        <span>Open Claim Link</span>
                      </button>
                    )}
                  </div>
                  {status.claimCode && (
                    <div className="flex flex-wrap items-center gap-2 text-xs">
                      <span className="text-slate-400">Claim code:</span>
                      <code className="px-2.5 py-1 rounded-lg bg-dark-950 border border-amber-500/30 font-mono font-bold text-amber-300">
                        {status.claimCode}
                      </code>
                      <button
                        type="button"
                        onClick={() => copyText(status.claimUrl || status.claimCode!, 'claim')}
                        className="px-2.5 py-1 rounded-lg bg-dark-800 hover:bg-dark-750 text-slate-200 text-[11px] font-semibold border border-dark-700 flex items-center gap-1 cursor-pointer"
                      >
                        {copiedKey === 'claim' ? <Check size={12} className="text-emerald-400" /> : <Copy size={12} />}
                        <span>{copiedKey === 'claim' ? 'Copied' : 'Copy Link'}</span>
                      </button>
                    </div>
                  )}
                </div>
              )}

              {/* Smart Network & Compatibility Diagnostics Bar */}
              {(status.networkProfile || status.diagSummary || status.relayReachable !== undefined) && (
                <div className="p-3 rounded-xl bg-dark-900/80 border border-dark-750 space-y-2 text-[11px]">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex flex-wrap items-center gap-2">
                      {status.networkProfile && (
                        <span
                          className={`px-2 py-0.5 rounded-full font-bold text-[10px] border ${
                            /^public$/i.test(status.networkProfile)
                              ? 'bg-amber-500/15 text-amber-300 border-amber-500/35'
                              : 'bg-emerald-500/15 text-emerald-300 border-emerald-500/30'
                          }`}
                        >
                          Network: {status.networkProfile}
                          {status.networkInterface ? ` (${status.networkInterface})` : ''}
                        </span>
                      )}
                      {status.serverTransport && (
                        <span className="px-2 py-0.5 rounded-full font-mono text-[10px] bg-slate-800 text-slate-300 border border-slate-700">
                          Transport: {status.serverTransport}
                        </span>
                      )}
                      {status.relayReachable === true && (
                        <span className="px-2 py-0.5 rounded-full font-bold text-[10px] bg-emerald-500/15 text-emerald-300 border border-emerald-500/30">
                          Verified Live · {status.relayPingMs || 0} ms
                          {status.relayVersion ? ` · BDS ${status.relayVersion}` : ''}
                        </span>
                      )}
                      {status.relayReachable === false && localReady && (
                        <span className="px-2 py-0.5 rounded-full font-bold text-[10px] bg-rose-500/15 text-rose-300 border border-rose-500/30">
                          Relay Not Replying
                        </span>
                      )}
                    </div>
                    <div className="flex items-center gap-1.5">
                      {status.networkProfile && /^public$/i.test(status.networkProfile) && (
                        <button
                          type="button"
                          onClick={onFixNetwork}
                          disabled={fixingNetwork}
                          className="px-2.5 py-1 rounded-lg bg-indigo-500/20 hover:bg-indigo-500/30 text-indigo-300 border border-indigo-500/35 text-[10px] font-bold flex items-center gap-1 cursor-pointer disabled:opacity-50"
                        >
                          <ShieldCheck size={11} />
                          <span>{fixingNetwork ? 'Fixing...' : 'Fix Firewall'}</span>
                        </button>
                      )}
                      <button
                        type="button"
                        onClick={handleSmartCheck}
                        disabled={runningCheck}
                        className="px-2.5 py-1 rounded-lg bg-cyan-500/15 hover:bg-cyan-500/25 text-cyan-300 border border-cyan-500/30 text-[10px] font-bold flex items-center gap-1 cursor-pointer disabled:opacity-50"
                      >
                        <RotateCw size={11} className={runningCheck ? 'animate-spin' : ''} />
                        <span>{runningCheck ? 'Checking...' : 'Run Smart Check'}</span>
                      </button>
                    </div>
                  </div>
                  {status.diagSummary && (
                    <div className="text-slate-300 leading-relaxed">{status.diagSummary}</div>
                  )}
                </div>
              )}

              {/* Account Verification Warning */}
              {status.state === 'online' && status.accountStatus && /guest|not.?verified|unverified/i.test(status.accountStatus) && (
                <div className="p-3 rounded-xl bg-amber-500/10 border border-amber-500/35 flex flex-wrap items-center justify-between gap-2 text-[11px] text-amber-200">
                  <div className="flex items-start gap-2 min-w-0">
                    <AlertTriangle size={14} className="text-amber-400 shrink-0 mt-0.5" />
                    <span>
                      Your Playit.gg account status is <strong>{status.accountStatus}</strong>. Verify your email in the Playit.gg dashboard so your tunnel stays active and auto-setup works.
                    </span>
                  </div>
                  <div className="flex items-center gap-1.5 shrink-0">
                    <button
                      type="button"
                      onClick={handleSmartCheck}
                      disabled={runningCheck}
                      className="px-2.5 py-1 rounded-lg bg-dark-800 hover:bg-dark-750 border border-dark-700 text-slate-200 font-bold text-[10px] cursor-pointer"
                    >
                      {runningCheck ? 'Checking...' : 'Re-check'}
                    </button>
                    <button
                      type="button"
                      onClick={() => openExternal(status.loginLink || 'https://playit.gg/account')}
                      className="px-2.5 py-1 rounded-lg bg-amber-500/20 hover:bg-amber-500/30 border border-amber-500/35 text-amber-200 font-bold text-[10px] flex items-center gap-1 cursor-pointer"
                    >
                      <span>Verify Account</span>
                      <ExternalLink size={10} />
                    </button>
                  </div>
                </div>
              )}

              {/* Active Tunnels List */}
              {status.state === 'online' && status.tunnels.length > 0 && (
                <div className="space-y-2.5">
                  {status.tunnels.map((tun) => {
                    const rawAddr = (tun.displayAddress || '').trim();
                    const lastColon = rawAddr.lastIndexOf(':');
                    const hostPart = (tun.externalHost || (lastColon > 0 ? rawAddr.slice(0, lastColon) : rawAddr)).trim();
                    const portPart = tun.externalPort && tun.externalPort > 0
                      ? String(tun.externalPort)
                      : (lastColon > 0 ? rawAddr.slice(lastColon + 1) : '');
                    const fullAddr = portPart ? `${hostPart}:${portPart}` : hostPart;
                    const destPortMatch = (tun.destination || '').match(/:(\d+)$/);
                    const destPort = tun.localPort && tun.localPort > 0 ? tun.localPort : (destPortMatch ? Number(destPortMatch[1]) : null);
                    const portMismatch = destPort !== null && destPort !== server.port;

                    return (
                      <div
                        key={tun.id}
                        className={`p-3.5 rounded-xl bg-dark-900 border ${portMismatch ? 'border-amber-500/45' : 'border-emerald-500/30'} space-y-2.5`}
                      >
                        <div className="flex flex-wrap items-center justify-between gap-2">
                          <div className="flex items-center gap-2 min-w-0">
                            <span className="px-1.5 py-0.5 rounded bg-emerald-500/15 text-emerald-400 border border-emerald-500/30 font-mono text-[9px] font-bold">
                              {tun.tunnelType ? tun.tunnelType.toUpperCase() : 'BEDROCK UDP'}
                            </span>
                            <span className="text-[11px] text-slate-400 font-mono truncate">
                              → {tun.destination || localDest}
                            </span>
                            {tun.isDisabled && (
                              <span className="px-1.5 py-0.5 rounded bg-rose-500/15 text-rose-400 text-[9px] font-bold">
                                DISABLED
                              </span>
                            )}
                          </div>
                          {portPart && (
                            <div className="flex items-center gap-1.5">
                              <button
                                type="button"
                                onClick={() =>
                                  copyText(
                                    `Join my Minecraft Bedrock server!\nServer Address: ${hostPart}\nPort: ${portPart}\n(Enter Address and Port separately — do NOT use 19132)`,
                                    `${tun.id}-invite`,
                                  )
                                }
                                className="px-2.5 py-1 rounded-lg bg-emerald-500/20 hover:bg-emerald-500/30 text-emerald-300 text-[10px] font-bold border border-emerald-500/35 flex items-center gap-1 cursor-pointer"
                              >
                                {copiedKey === `${tun.id}-invite` ? <Check size={11} /> : <Share2 size={11} />}
                                <span>{copiedKey === `${tun.id}-invite` ? 'Invite Copied!' : 'Copy Invite for Friends'}</span>
                              </button>
                              <button
                                type="button"
                                onClick={() => copyText(fullAddr, `${tun.id}-full`)}
                                className="px-2 py-1 rounded-lg bg-dark-800 hover:bg-dark-750 text-slate-300 text-[10px] font-semibold border border-dark-700 flex items-center gap-1 cursor-pointer"
                              >
                                {copiedKey === `${tun.id}-full` ? <Check size={11} className="text-emerald-400" /> : <Copy size={11} />}
                                <span>{copiedKey === `${tun.id}-full` ? 'Copied' : 'Copy host:port'}</span>
                              </button>
                            </div>
                          )}
                        </div>

                        <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
                          <div className="sm:col-span-2 p-2.5 rounded-lg bg-dark-950 border border-dark-750 flex items-center justify-between gap-2">
                            <div className="min-w-0">
                              <div className="text-[9px] font-bold uppercase text-slate-500">Bedrock Server Address</div>
                              <div className="font-mono font-bold text-xs text-white truncate">{hostPart}</div>
                            </div>
                            <button
                              type="button"
                              onClick={() => copyText(hostPart, `${tun.id}-host`)}
                              className="px-2.5 py-1.5 rounded-lg bg-brand-500 hover:bg-brand-400 text-slate-950 font-bold text-[11px] flex items-center gap-1 shrink-0 cursor-pointer active:scale-95"
                            >
                              {copiedKey === `${tun.id}-host` ? <Check size={12} /> : <Copy size={12} />}
                              <span>{copiedKey === `${tun.id}-host` ? 'Copied' : 'Copy'}</span>
                            </button>
                          </div>

                          <div className="p-2.5 rounded-lg bg-dark-950 border border-dark-750 flex items-center justify-between gap-2">
                            <div className="min-w-0">
                              <div className="text-[9px] font-bold uppercase text-slate-500">
                                {portPart && portPart !== '19132' ? 'Allocated Port (NOT 19132!)' : 'Port'}
                              </div>
                              <div className="font-mono font-bold text-xs text-cyan-400">{portPart || 'Run Smart Check'}</div>
                            </div>
                            {portPart && (
                              <button
                                type="button"
                                onClick={() => copyText(portPart, `${tun.id}-port`)}
                                className="px-2.5 py-1.5 rounded-lg bg-cyan-500/20 hover:bg-cyan-500/30 border border-cyan-500/35 text-cyan-300 font-bold text-[11px] flex items-center gap-1 shrink-0 cursor-pointer active:scale-95"
                              >
                                {copiedKey === `${tun.id}-port` ? <Check size={12} /> : <Copy size={12} />}
                                <span>{copiedKey === `${tun.id}-port` ? 'Copied' : 'Copy'}</span>
                              </button>
                            )}
                          </div>
                        </div>

                        {portMismatch && (
                          <div className="p-2 rounded-lg bg-amber-500/10 border border-amber-500/30 text-[11px] text-amber-200 flex items-start gap-1.5">
                            <AlertTriangle size={13} className="text-amber-400 shrink-0 mt-0.5" />
                            <span>
                              This tunnel forwards to local port <strong>{destPort}</strong>, but your server uses port <strong>{server.port}</strong>. Update the tunnel&apos;s local port in Playit.gg to <code className="font-mono">{server.port}</code> so friends can connect.
                            </span>
                          </div>
                        )}
                      </div>
                    );
                  })}
                  <div className="flex flex-wrap items-center gap-4 text-[11px] text-slate-400 font-mono px-1">
                    <span className="flex items-center gap-1">
                      <ArrowDownUp size={12} className="text-emerald-400" />
                      In: {formatBytes(status.bytesIn)} / Out: {formatBytes(status.bytesOut)}
                    </span>
                    <span className="flex items-center gap-1">
                      <Wifi size={12} className="text-cyan-400" />
                      Active UDP: {status.activeUdp}
                    </span>
                    {status.agentVersion && <span>Agent v{status.agentVersion}</span>}
                  </div>
                </div>
              )}

              {/* Error banner even while online (surfaces daemon log errors) */}
              {status.state !== 'error' && status.error && (
                <div className="p-2.5 rounded-xl bg-amber-500/10 border border-amber-500/30 flex items-start gap-2 text-[11px] text-amber-200">
                  <AlertTriangle size={13} className="text-amber-400 shrink-0 mt-0.5" />
                  <span className="font-mono break-all">{status.error}</span>
                </div>
              )}

              {/* Connected but no Bedrock tunnel created yet */}
              {status.state === 'online' && status.tunnels.length === 0 && (
                <div className="p-4 rounded-xl bg-dark-900 border border-brand-500/30 flex flex-wrap items-center justify-between gap-3">
                  <div className="space-y-1 text-xs min-w-0 flex-1">
                    <div className="font-bold text-slate-100 flex items-center gap-2">
                      {tunnelPending && <RotateCw size={13} className="text-cyan-400 animate-spin shrink-0" />}
                      <span>
                        {status.autoSetupState === 'working'
                          ? 'Setting Up Your Bedrock UDP Tunnel Automatically...'
                          : status.autoSetupState === 'created' || (status.pendingTunnels && status.pendingTunnels > 0)
                          ? 'Tunnel Provisioned — Waiting for Public Address...'
                          : status.autoSetupState === 'needs_verification'
                          ? 'Verify Your Playit.gg Email to Finish Auto-Setup'
                          : 'Agent Connected — Finish Bedrock UDP Tunnel Setup'}
                      </span>
                    </div>
                    <p className="text-[11px] text-slate-400">
                      {status.autoSetupMessage || (
                        <>
                          We tried to create your <strong>Minecraft Bedrock (UDP)</strong> tunnel automatically for{' '}
                          <code className="text-brand-400 font-mono">{localDest}</code>. If Playit requires manual confirmation, click{' '}
                          <strong>Add Tunnel</strong> → <strong>Minecraft Bedrock</strong> (UDP, not Java!) → Local Port{' '}
                          <code className="text-brand-400 font-mono">{server.port}</code>.
                        </>
                      )}
                    </p>
                  </div>
                  <div className="flex flex-wrap items-center gap-2">
                    <button
                      type="button"
                      onClick={handleRetryAutoSetup}
                      disabled={retryingAutoSetup || status.autoSetupState === 'working'}
                      className="px-3 py-1.5 rounded-xl bg-cyan-500/20 hover:bg-cyan-500/30 disabled:opacity-50 text-cyan-300 border border-cyan-500/35 text-xs font-bold flex items-center gap-1.5 cursor-pointer"
                    >
                      <RotateCw size={12} className={retryingAutoSetup || status.autoSetupState === 'working' ? 'animate-spin' : ''} />
                      <span>{retryingAutoSetup ? 'Checking...' : 'Retry Auto-Setup'}</span>
                    </button>
                    <button
                      type="button"
                      onClick={() => copyText(localDest, 'localdest')}
                      className="px-3 py-1.5 rounded-xl bg-dark-800 hover:bg-dark-750 text-slate-200 border border-dark-700 text-xs font-semibold flex items-center gap-1.5 cursor-pointer"
                    >
                      {copiedKey === 'localdest' ? <Check size={12} className="text-emerald-400" /> : <Copy size={12} />}
                      <span>{copiedKey === 'localdest' ? 'Copied' : `Copy ${localDest}`}</span>
                    </button>
                    <button
                      type="button"
                      onClick={() => openExternal(status.loginLink || 'https://playit.gg/account/tunnels')}
                      className="px-3.5 py-1.5 rounded-xl bg-brand-500 hover:bg-brand-400 text-slate-950 font-bold text-xs flex items-center gap-1.5 cursor-pointer"
                    >
                      <ExternalLink size={12} />
                      <span>Open Playit Dashboard</span>
                    </button>
                  </div>
                </div>
              )}

              {/* Server-not-started reminder while tunnel is online */}
              {status.state === 'online' && status.tunnels.length > 0 && !localReady && (
                <div className="p-2.5 rounded-xl bg-sky-500/10 border border-sky-500/25 flex items-center gap-2 text-[11px] text-sky-200">
                  <Info size={13} className="text-sky-400 shrink-0" />
                  <span>
                    Tunnel is online, but nothing is listening on UDP port <code className="font-mono">{server.port}</code> yet. Start your Bedrock server so friends can join.
                  </span>
                </div>
              )}

              {/* Controls Footer */}
              <div className="flex flex-wrap items-center justify-between gap-3 pt-1">
                <div className="flex flex-wrap items-center gap-3">
                  {!isActive ? (
                    <button
                      type="button"
                      onClick={handleStartTunnel}
                      disabled={busy}
                      className="px-4 py-2 rounded-xl bg-brand-500 hover:bg-brand-400 disabled:opacity-50 text-slate-950 font-bold text-xs flex items-center gap-2 cursor-pointer active:scale-95"
                    >
                      <Play size={13} className="fill-current" />
                      <span>{busy ? 'Starting...' : status.installed ? 'Start Playit Tunnel' : 'Install & Start Tunnel'}</span>
                    </button>
                  ) : (
                    <button
                      type="button"
                      onClick={handleStopTunnel}
                      disabled={busy}
                      className="px-4 py-2 rounded-xl bg-rose-500/20 hover:bg-rose-500/30 text-rose-300 border border-rose-500/35 font-bold text-xs flex items-center gap-2 cursor-pointer active:scale-95"
                    >
                      <Square size={12} className="fill-current" />
                      <span>Stop Tunnel</span>
                    </button>
                  )}

                  <label className="flex items-center gap-2 text-xs text-slate-300 cursor-pointer select-none">
                    <input
                      type="checkbox"
                      checked={autoStart}
                      onChange={(e) => handleToggleAutoStart(e.target.checked)}
                      className="w-4 h-4 rounded accent-brand-500 cursor-pointer"
                    />
                    <span>Auto-start tunnel with server</span>
                  </label>
                </div>

                <div className="flex items-center gap-2 text-[11px] text-slate-500">
                  {status.message && status.state !== 'error' && (
                    <span className="truncate max-w-[260px]">{status.message}</span>
                  )}
                  {status.hasSecret && (
                    <button
                      type="button"
                      onClick={handleReconnectTunnel}
                      disabled={busy}
                      className="px-2.5 py-1 rounded-lg bg-dark-800 hover:bg-cyan-500/15 text-slate-300 hover:text-cyan-300 border border-dark-700 flex items-center gap-1 cursor-pointer"
                      title="Restart and reconnect Playit.gg tunnel"
                    >
                      <RotateCw size={11} className={status.reconnecting ? 'animate-spin' : ''} />
                      <span>Reconnect</span>
                    </button>
                  )}
                  {status.hasSecret && (
                    <button
                      type="button"
                      onClick={handleResetAccount}
                      disabled={busy}
                      className="px-2.5 py-1 rounded-lg bg-dark-800 hover:bg-rose-500/15 text-slate-400 hover:text-rose-300 border border-dark-700 flex items-center gap-1 cursor-pointer"
                      title="Unlink Playit.gg account"
                    >
                      <Unlink size={11} />
                      <span>Unlink</span>
                    </button>
                  )}
                </div>
              </div>
            </>
          ) : (
            /* MANUAL PORT FORWARDING TAB */
            <div className="space-y-4">
              <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
                <div className="p-3.5 rounded-xl bg-dark-900 border border-dark-750 space-y-1">
                  <div className="text-[10px] font-bold uppercase text-slate-400">UDP Port to Forward</div>
                  <div className="flex items-center justify-between gap-2">
                    <span className="font-mono text-base font-black text-cyan-400">{server.port}</span>
                    <button
                      type="button"
                      onClick={() => copyText(String(server.port), 'pf-port')}
                      className="p-1.5 rounded-lg bg-dark-800 hover:bg-dark-750 text-slate-300 cursor-pointer"
                      title="Copy port"
                    >
                      {copiedKey === 'pf-port' ? <Check size={12} className="text-emerald-400" /> : <Copy size={12} />}
                    </button>
                  </div>
                </div>

                <div className="p-3.5 rounded-xl bg-dark-900 border border-dark-750 space-y-1">
                  <div className="text-[10px] font-bold uppercase text-slate-400">Your PC LAN IP (Internal)</div>
                  <div className="flex items-center justify-between gap-2">
                    <span className="font-mono text-base font-black text-slate-100 truncate">{lanIP || '127.0.0.1'}</span>
                    <button
                      type="button"
                      onClick={() => copyText(lanIP || '127.0.0.1', 'pf-lan')}
                      className="p-1.5 rounded-lg bg-dark-800 hover:bg-dark-750 text-slate-300 cursor-pointer"
                      title="Copy LAN IP"
                    >
                      {copiedKey === 'pf-lan' ? <Check size={12} className="text-emerald-400" /> : <Copy size={12} />}
                    </button>
                  </div>
                </div>

                <div className="p-3.5 rounded-xl bg-dark-900 border border-dark-750 space-y-1">
                  <div className="text-[10px] font-bold uppercase text-slate-400">Public Address (Share)</div>
                  <div className="flex items-center justify-between gap-2">
                    {publicIP ? (
                      <>
                        <span className="font-mono text-xs font-bold text-brand-400 truncate">
                          {publicIP}:{server.port}
                        </span>
                        <button
                          type="button"
                          onClick={() => copyText(`${publicIP}:${server.port}`, 'pf-pub')}
                          className="p-1.5 rounded-lg bg-dark-800 hover:bg-dark-750 text-slate-300 cursor-pointer"
                          title="Copy public address"
                        >
                          {copiedKey === 'pf-pub' ? <Check size={12} className="text-emerald-400" /> : <Copy size={12} />}
                        </button>
                      </>
                    ) : (
                      <button
                        type="button"
                        onClick={handleFetchPublicIP}
                        disabled={loadingIP}
                        className="px-2.5 py-1 rounded-lg bg-brand-500/15 hover:bg-brand-500/25 border border-brand-500/30 text-brand-300 text-[11px] font-bold cursor-pointer"
                      >
                        {loadingIP ? 'Checking...' : 'Reveal Public IP'}
                      </button>
                    )}
                  </div>
                </div>
              </div>

              <div className="p-4 rounded-xl bg-dark-900/70 border border-dark-750 space-y-2 text-xs text-slate-300">
                <div className="font-bold text-slate-100">Router Port Forwarding Steps (Direct / Lowest Ping)</div>
                <ol className="list-decimal list-inside space-y-1 text-[11px] text-slate-400">
                  <li>Open your router admin page (commonly <code className="text-slate-200 font-mono">192.168.1.1</code> or <code className="text-slate-200 font-mono">192.168.0.1</code>) → <strong>Port Forwarding / NAT</strong>.</li>
                  <li>Create a rule with <strong>Protocol:</strong> <code className="text-cyan-400 font-mono">UDP</code>, <strong>External/Internal Port:</strong> <code className="text-cyan-400 font-mono">{server.port}</code>, <strong>Device IP:</strong> <code className="text-slate-100 font-mono">{lanIP || '127.0.0.1'}</code>.</li>
                  <li>Click the firewall repair button below so {isLinux ? 'your firewall (ufw/firewalld)' : 'Windows Firewall'} allows UDP port <code className="font-mono text-slate-200">{server.port}</code>.</li>
                  <li>Share your <strong>Public IP:{server.port}</strong> with friends (if your ISP uses CGNAT, use the <strong>Playit.gg Tunnel</strong> tab instead).</li>
                </ol>
              </div>

              <div className="flex flex-wrap items-center justify-between gap-2">
                <button
                  type="button"
                  onClick={onFixNetwork}
                  disabled={fixingNetwork}
                  className="px-4 py-2 rounded-xl bg-indigo-500/20 hover:bg-indigo-500/30 text-indigo-300 border border-indigo-500/35 font-bold text-xs flex items-center gap-2 cursor-pointer active:scale-95 disabled:opacity-50"
                >
                  {fixingNetwork ? <RotateCw size={13} className="animate-spin" /> : <ShieldCheck size={14} />}
                  <span>{fixingNetwork ? 'Repairing Firewall...' : isLinux ? 'Check Firewall & Network' : 'Fix Windows Firewall & Loopback'}</span>
                </button>
                <span className="text-[11px] text-slate-500">
                  Note: Direct connections skip relay servers for the lowest possible ping.
                </span>
              </div>
            </div>
          )}
        </div>
      )}
    </section>
  );
};
