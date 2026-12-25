import { getStoredTranslation } from '../i18n';

/**
 * Structured Error Parser & Formatter modeled after LiteLDev/LeviLauncher's
 * errorDetail.ts (ERR_* code extraction + rule groups + auto-fix hooks).
 */

export interface ParsedErrorInfo {
  code?: string;
  title: string;
  message: string;
  suggestion?: string;
  type: 'error' | 'warning' | 'info' | 'success';
  rawDetails?: string;
  autoFixCode?: string;
  autoFixLabel?: string;
}

interface ErrorRule {
  code: string;
  match: (lower: string, raw: string) => boolean;
  titleKey: string;
  defaultTitle: string;
  message: (ctx?: { packageName?: string; serverName?: string }, raw?: string) => string;
  suggestionKey: string;
  defaultSuggestion: string;
  type: 'error' | 'warning' | 'info' | 'success';
  autoFixCode?: string;
  autoFixLabel?: string;
}

/** Extracts an explicit `ERR_FOO_BAR` prefix emitted by the Go backend. */
export function splitErrorResult(raw: string): { code: string; detail: string } {
  const trimmed = (raw || '').trim();
  const match = trimmed.match(/^(ERR_[A-Z0-9_]+)\s*:\s*([\s\S]*)$/);
  if (match) {
    return { code: match[1], detail: match[2].trim() };
  }
  const embedded = trimmed.match(/\b(ERR_[A-Z0-9_]+)\b/);
  if (embedded) {
    return { code: embedded[1], detail: trimmed };
  }
  return { code: '', detail: trimmed };
}

const RULE_GROUPS: ErrorRule[] = [
  {
    code: 'ERR_LIP_MISSING',
    match: (l, r) =>
      r.includes('ERR_LIP_MISSING') ||
      l.includes('lip is not installed') ||
      l.includes('cannot find lip') ||
      l.includes('lip.exe: not found'),
    titleKey: 'friendlyError.lipRequiredTitle',
    defaultTitle: 'LIP Package Manager Missing',
    message: () => getStoredTranslation('friendlyError.lipRequiredMsg', 'LIP is required for managing mods and packages.'),
    suggestionKey: 'friendlyError.lipRequiredSuggestion',
    defaultSuggestion: 'Run Auto-Fix to download, verify (SHA-256), and install the latest LIP CLI automatically.',
    type: 'warning',
    autoFixCode: 'ERR_LIP_MISSING',
    autoFixLabel: 'Install Latest LIP',
  },
  {
    code: 'ERR_LIP_OUTDATED',
    match: (_, r) => r.includes('ERR_LIP_OUTDATED'),
    titleKey: 'friendlyError.lipOutdatedTitle',
    defaultTitle: 'LIP Package Manager Outdated',
    message: () => 'A newer release of the LIP CLI is required for compatibility with current Bedrinth packages.',
    suggestionKey: 'friendlyError.lipOutdatedSuggestion',
    defaultSuggestion: 'Click Auto-Fix to update LIP automatically.',
    type: 'warning',
    autoFixCode: 'ERR_LIP_OUTDATED',
    autoFixLabel: 'Update LIP Now',
  },
  {
    code: 'ERR_VCREDIST_MISSING',
    match: (l, r) =>
      r.includes('ERR_VCREDIST_MISSING') ||
      l.includes('vcruntime140') ||
      l.includes('msvcp140') ||
      l.includes('0xc0000135'),
    titleKey: 'friendlyError.vcRedistTitle',
    defaultTitle: 'VC++ Runtime Missing',
    message: () => 'Microsoft Visual C++ Redistributable (x64) is missing, which prevents BDS and LeviLamina mods from launching.',
    suggestionKey: 'friendlyError.vcRedistSuggestion',
    defaultSuggestion: 'Click Auto-Fix to download and install the verified Microsoft VC++ x64 runtime.',
    type: 'error',
    autoFixCode: 'ERR_VCREDIST_MISSING',
    autoFixLabel: 'Install VC++ Runtime',
  },
  {
    code: 'ERR_LOOPBACK_MISSING',
    match: (l, r) => r.includes('ERR_LOOPBACK_MISSING') || l.includes('loopback exemption'),
    titleKey: 'friendlyError.loopbackTitle',
    defaultTitle: 'Loopback Exemption Needed',
    message: () => 'Windows blocks Minecraft Bedrock client from joining a local server on 127.0.0.1 without a loopback exemption.',
    suggestionKey: 'friendlyError.loopbackSuggestion',
    defaultSuggestion: 'Click Auto-Fix to enable the Windows UWP loopback exemption.',
    type: 'warning',
    autoFixCode: 'ERR_LOOPBACK_MISSING',
    autoFixLabel: 'Enable Loopback',
  },
  {
    code: 'ERR_FIREWALL_BLOCKED',
    match: (l, r) => r.includes('ERR_FIREWALL_BLOCKED') || l.includes('firewall'),
    titleKey: 'friendlyError.firewallTitle',
    defaultTitle: 'Firewall Rule Missing or Blocked',
    message: () => 'Windows Firewall may block incoming Bedrock UDP connections on your server port.',
    suggestionKey: 'friendlyError.firewallSuggestion',
    defaultSuggestion: 'Click Auto-Fix to add scoped Private/Domain UDP firewall rules.',
    type: 'warning',
    autoFixCode: 'ERR_FIREWALL_BLOCKED',
    autoFixLabel: 'Fix Firewall Rules',
  },
  {
    code: 'ERR_PORT_IN_USE',
    match: (l, r) =>
      r.includes('ERR_PORT_IN_USE') ||
      l.includes('only one usage of each socket address') ||
      l.includes('address already in use') ||
      l.includes('port is already in use'),
    titleKey: 'friendlyError.portInUseTitle',
    defaultTitle: 'Server Port Already In Use',
    message: () => 'Another process is already bound to the configured UDP server port.',
    suggestionKey: 'friendlyError.portInUseSuggestion',
    defaultSuggestion: 'Click Auto-Fix to reassign this server to the next free UDP port, or stop the conflicting process.',
    type: 'error',
    autoFixCode: 'ERR_PORT_IN_USE',
    autoFixLabel: 'Switch Free Port',
  },
  {
    code: 'ERR_PKG_INDEX_UNAVAILABLE',
    match: (l, r) => r.includes('ERR_PKG_INDEX_UNAVAILABLE') || r.includes('ERR_PKG_INDEX_INVALID') || l.includes('lipr.levimc.org'),
    titleKey: 'friendlyError.pkgIndexTitle',
    defaultTitle: 'Mod Catalog Unavailable',
    message: () => 'Could not reach the Bedrinth mod index at levimc.org.',
    suggestionKey: 'friendlyError.pkgIndexSuggestion',
    defaultSuggestion: 'Check your internet connection or VPN/proxy settings, then click Retry.',
    type: 'error',
  },
  {
    code: 'ERR_BACKUP_CORRUPT',
    match: (l, r) =>
      r.includes('ERR_BACKUP_CORRUPT') ||
      r.includes('ERR_BACKUP_MISSING_OBJECT') ||
      l.includes('sha-256 mismatch') ||
      l.includes('invalid backup zip'),
    titleKey: 'friendlyError.backupCorruptTitle',
    defaultTitle: 'Backup Verification Failed',
    message: () => 'One or more backup chunks or archive bytes failed SHA-256 integrity verification.',
    suggestionKey: 'friendlyError.backupCorruptSuggestion',
    defaultSuggestion: 'Do not restore this snapshot. Restore an earlier verified backup instead.',
    type: 'error',
  },
  {
    code: 'ERR_ARCHIVE_UNSAFE',
    match: (l, r) => r.includes('ERR_ARCHIVE_UNSAFE') || l.includes('zip slip') || l.includes('path traversal') || l.includes('symlink'),
    titleKey: 'friendlyError.archiveUnsafeTitle',
    defaultTitle: 'Unsafe Archive Blocked',
    message: () => 'Extraction was blocked because the archive contains unsafe paths (traversal, absolute paths, or symlinks).',
    suggestionKey: 'friendlyError.archiveUnsafeSuggestion',
    defaultSuggestion: 'Only install mods, worlds, and add-ons from trusted sources.',
    type: 'error',
  },
  {
    code: 'ERR_LIP_INCOMPAT',
    match: (l) =>
      l.includes('incompat') ||
      l.includes('could not find compatible') ||
      l.includes('no matching version') ||
      l.includes('unsatisfied') ||
      l.includes('candidate with 0') ||
      l.includes('no solution') ||
      (l.includes('resolving dependencies for') && (l.includes('candidate') || l.includes('exit status'))) ||
      l.includes('conflict'),
    titleKey: 'friendlyError.incompatibleModTitle',
    defaultTitle: 'Incompatible Mod Version',
    message: (ctx, raw) => {
      const llMatch = (raw || '').match(/LeviLamina@\[([^\]]+)\]/i);
      const extraHint = llMatch?.[1]
        ? ` (${getStoredTranslation('friendlyError.serverOnLlVersion', 'Your server is currently on LeviLamina')} v${llMatch[1]})`
        : '';
      return ctx?.packageName
        ? `${getStoredTranslation('friendlyError.versionOf', 'This version of')} "${ctx.packageName}" ${getStoredTranslation('friendlyError.isIncompatible', 'is incompatible with your current server setup')}${extraHint}.`
        : `${getStoredTranslation('friendlyError.modIncompatible', 'This mod version is incompatible with your current server or LeviLamina setup')}${extraHint}.`;
    },
    suggestionKey: 'friendlyError.trySelectDifferentVersion',
    defaultSuggestion: 'Select a different version from the dropdown matching your LeviLamina version, or update LeviLamina.',
    type: 'warning',
  },
  {
    code: 'ERR_FILE_LOCKED',
    match: (l) =>
      l.includes('sharing violation') ||
      l.includes('used by another process') ||
      l.includes('file is locked') ||
      l.includes('process cannot access the file') ||
      l.includes('busy'),
    titleKey: 'friendlyError.filesLockedTitle',
    defaultTitle: 'Server Files Locked',
    message: (ctx) =>
      ctx?.packageName
        ? `${getStoredTranslation('friendlyError.cannotModifyPkg', 'Cannot install or modify')} "${ctx.packageName}" ${getStoredTranslation('friendlyError.filesInUse', 'because server files are currently in use.')}`
        : getStoredTranslation('friendlyError.cannotModifyRunning', 'Cannot modify files because the server is currently running.'),
    suggestionKey: 'friendlyError.stopServerRetry',
    defaultSuggestion: 'Stop your server first, then retry the operation.',
    type: 'warning',
  },
  {
    code: 'ERR_DOWNLOAD_NETWORK',
    match: (l) =>
      l.includes('proxy.golang.org') ||
      l.includes('connectex') ||
      l.includes('dial tcp') ||
      l.includes('connection refused') ||
      l.includes('i/o timeout') ||
      l.includes('tls handshake') ||
      l.includes('failed to fetch') ||
      l.includes('network error') ||
      l.includes('no such host') ||
      l.includes('404 not found'),
    titleKey: 'friendlyError.networkErrorTitle',
    defaultTitle: 'Network / Download Error',
    message: (ctx) =>
      ctx?.packageName
        ? `${getStoredTranslation('friendlyError.unableToDownloadPkg', 'Unable to download')} "${ctx.packageName}" ${getStoredTranslation('friendlyError.fromRepo', 'from the mod repository.')}`
        : getStoredTranslation('friendlyError.failedToDownloadFromRepo', 'Failed to download files from the upstream server.'),
    suggestionKey: 'friendlyError.checkInternetProxy',
    defaultSuggestion: 'Check your internet connection, firewall, or proxy settings and verify github.com and levimc.org are reachable.',
    type: 'error',
  },
  {
    code: 'ERR_FS_ACCESS_DENIED',
    match: (l) => l.includes('access is denied') || l.includes('permission denied'),
    titleKey: 'friendlyError.permissionDeniedTitle',
    defaultTitle: 'Permission Denied',
    message: () => getStoredTranslation('friendlyError.permissionDeniedMsg', 'Windows denied access to modify the server files or directories.'),
    suggestionKey: 'friendlyError.permissionDeniedSuggestion',
    defaultSuggestion: 'Ensure the folder is not read-only or inside Program Files/OneDrive, and check write permissions.',
    type: 'error',
  },
  {
    code: 'ERR_UPDATE_HASH_MISMATCH',
    match: (_, r) => r.includes('ERR_UPDATE_HASH_MISMATCH') || r.includes('ERR_LIP_HASH_MISMATCH'),
    titleKey: 'friendlyError.hashMismatchTitle',
    defaultTitle: 'Download Integrity Check Failed',
    message: () => 'The downloaded update did not match its published SHA-256 digest and was safely discarded.',
    suggestionKey: 'friendlyError.hashMismatchSuggestion',
    defaultSuggestion: 'Retry the download in a moment. If it persists, check for a proxy/antivirus modifying downloads.',
    type: 'error',
  },
  {
    code: 'ERR_UPDATE_FAILED',
    match: (_, r) => r.includes('ERR_UPDATE_'),
    titleKey: 'friendlyError.updateFailedTitle',
    defaultTitle: 'Self-Update Failed',
    message: () => 'The automatic in-app update could not be completed.',
    suggestionKey: 'friendlyError.updateFailedSuggestion',
    defaultSuggestion: 'Check internet access or write permissions and try updating again.',
    type: 'error',
  },
  {
    code: 'ERR_SERVER_START_FAILED',
    match: (_, r) => r.includes('ERR_SERVER_START_FAILED'),
    titleKey: 'friendlyError.serverStartTitle',
    defaultTitle: 'Server Failed to Start',
    message: () => 'Bedrock Dedicated Server failed to start cleanly.',
    suggestionKey: 'friendlyError.serverStartSuggestion',
    defaultSuggestion: 'Run System Diagnostics in Settings to inspect VC++ runtime, binaries, and port status.',
    type: 'error',
  },
];

export function parseFriendlyError(
  rawInput: string | any,
  context?: {
    packageName?: string;
    serverName?: string;
    action?: string;
  }
): ParsedErrorInfo {
  const raw = typeof rawInput === 'string' ? rawInput : String(rawInput?.message || rawInput || '');
  const { code: explicitCode, detail } = splitErrorResult(raw);
  const lower = raw.toLowerCase();
  const pkgName = context?.packageName;

  // 1. Success messages containing logs
  if (
    !explicitCode &&
    (lower.includes('successfully') ||
      lower.includes('is installed and active') ||
      (lower.includes('installed') && !lower.includes('failed') && !lower.includes('error') && !lower.includes('incompat')))
  ) {
    return {
      title: getStoredTranslation('friendlyError.installSuccessTitle', 'Installation Successful'),
      message: pkgName
        ? `"${pkgName}" ${getStoredTranslation('friendlyError.pkgInstalledSuccess', 'was installed successfully and is ready to use.')}`
        : getStoredTranslation('friendlyError.packageInstalledSuccess', 'The package was installed successfully.'),
      type: 'success',
      rawDetails: raw.length > 80 ? raw : undefined,
    };
  }

  // 2. Already installed
  if (!explicitCode && (lower.includes('already explicitly installed') || lower.includes('already installed'))) {
    return {
      code: 'INFO_ALREADY_INSTALLED',
      title: getStoredTranslation('friendlyError.alreadyInstalledTitle', 'Already Installed'),
      message: pkgName
        ? `"${pkgName}" ${getStoredTranslation('friendlyError.pkgAlreadyInstalled', 'is already installed on your server.')}`
        : getStoredTranslation('friendlyError.packageAlreadyInstalled', 'This package is already installed on your server.'),
      suggestion: getStoredTranslation('friendlyError.alreadyInstalledSuggestion', 'You can use it right away, or uninstall it first for a clean reinstall.'),
      type: 'info',
      rawDetails: raw.length > 80 ? raw : undefined,
    };
  }

  // 3. Server selection required
  if (lower.includes('please select a server first') || lower.includes('no server selected')) {
    return {
      code: 'ERR_NO_SERVER',
      title: getStoredTranslation('friendlyError.serverRequiredTitle', 'Server Selection Required'),
      message: getStoredTranslation('friendlyError.serverRequiredMsg', 'Please select a server first to perform this action.'),
      suggestion: getStoredTranslation('friendlyError.serverRequiredSuggestion', 'Choose an active server from the top bar or create a new one.'),
      type: 'info',
    };
  }

  // 4. Structured RULE_GROUPS match (exact ERR_* code first, then text patterns)
  for (const rule of RULE_GROUPS) {
    if ((explicitCode && explicitCode === rule.code) || rule.match(lower, raw)) {
      return {
        code: explicitCode || rule.code,
        title: getStoredTranslation(rule.titleKey, rule.defaultTitle),
        message: rule.message(context, raw),
        suggestion: getStoredTranslation(rule.suggestionKey, rule.defaultSuggestion),
        type: rule.type,
        rawDetails: raw,
        autoFixCode: rule.autoFixCode,
        autoFixLabel: rule.autoFixLabel,
      };
    }
  }

  // 5. Fallback preserving explicit ERR_* code if present
  const lines = (detail || raw).split('\n').map(l => l.trim()).filter(Boolean);
  let mainMessage = lines[0] || getStoredTranslation('errorOccurred', 'An unexpected error occurred.');

  if (mainMessage.toLowerCase().startsWith('installation result for')) {
    mainMessage = pkgName
      ? `${getStoredTranslation('friendlyError.installFailedFor', 'Installation failed for')} "${pkgName}".`
      : getStoredTranslation('friendlyError.installNotCompleted', 'Installation could not be completed.');
  } else if (mainMessage.toLowerCase().startsWith('lip error:')) {
    mainMessage = getStoredTranslation('friendlyError.lipEncounteredError', 'The LIP package manager encountered an error.');
  } else if (mainMessage.toLowerCase().startsWith('failed to install package:')) {
    mainMessage = mainMessage.replace(/failed to install package:\s*/i, '');
  }

  return {
    code: explicitCode || undefined,
    title: getStoredTranslation('friendlyError.actionNoticeTitle', 'Action Notice'),
    message: mainMessage,
    suggestion: lines.length > 1 ? getStoredTranslation('friendlyError.seeLogBelow', 'See the technical log below for details.') : undefined,
    type: explicitCode || lower.includes('error') || lower.includes('fail') ? 'error' : 'warning',
    rawDetails: raw.includes('\n') || raw.length > 100 || !!explicitCode ? raw : undefined,
  };
}
