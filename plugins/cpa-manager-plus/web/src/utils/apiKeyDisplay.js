export function shortHash(value) {
  const text = String(value || '').trim();
  return text.length > 14 ? `${text.slice(0, 7)}…${text.slice(-5)}` : (text || '—');
}

export function looksLikeApiKey(value) {
  const text = String(value || '').trim();
  return text.length > 8 && /^(?:sk[-_]|rk[-_]|pk[-_]|xai-|AIza|key[-_])/i.test(text);
}

export function looksLikeEmail(value) {
  const text = String(value || '').trim();
  return /^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(text);
}

function headTailMask(text, head, tail, separator = '••••') {
  if (text.length <= head + tail) return '••••';
  return `${text.slice(0, head)}${separator}${text.slice(-tail)}`;
}

function maskEmailSummary(text) {
  const atIndex = text.indexOf('@');
  const local = text.slice(0, atIndex);
  const domain = text.slice(atIndex + 1);
  if (local.length <= 2) {
    return `${local.slice(0, 1)}••••@${domain}`;
  }
  if (local.length <= 5) {
    return `${local.slice(0, 1)}••••${local.slice(-1)}@${domain}`;
  }
  return `${local.slice(0, 2)}••••${local.slice(-2)}@${domain}`;
}

export function maskSecretSummary(value) {
  const text = String(value || '').trim();
  if (!text) return '—';
  if (looksLikeEmail(text)) return maskEmailSummary(text);
  if (text.length <= 8) return '••••';
  if (text.length <= 14) return headTailMask(text, 2, 2);
  if (text.length <= 24) return headTailMask(text, 3, 4);
  return headTailMask(text, 6, 4, '…');
}

export function isSensitiveSource(value, authType) {
  const text = String(value || '').trim().toLowerCase();
  const type = String(authType || '').trim().toLowerCase();
  if (!text || text === '—' || text === 'unknown') return false;
  if (looksLikeEmail(text)) return true;
  return type !== 'oauth' && type !== 'oauth2';
}

export function maskApiKey(value) {
  return maskSecretSummary(value);
}

export function eventApiKeyDisplay(value, expanded) {
  const text = String(value || '').trim();
  if (!text) return '—';
  return expanded ? text : maskSecretSummary(text);
}

/**
 * Formats an upstream base URL into a compact host/domain or ip:port label
 * (omitting scheme, path, query, fragment, userinfo, and default 80/443 ports).
 */
export function formatCompactEndpoint(rawUrl) {
  const text = String(rawUrl || '').trim();
  if (!text) return '';
  if (/^[a-z][a-z0-9+.-]*:/i.test(text) && !/^https?:\/\//i.test(text)) {
    // Allow bare host:port (e.g. localhost:8080 or 127.0.0.1:11434), reject other schemes like javascript:.
    if (!/^[a-z0-9.-]+:\d+(?:[/?#]|$)/i.test(text)) return '';
  }
  try {
    const withScheme = /^https?:\/\//i.test(text) ? text : `https://${text}`;
    const parsed = new URL(withScheme);
    if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') return '';
    const hostname = String(parsed.hostname || '').trim();
    if (!hostname) return '';
    const port = String(parsed.port || '').trim();
    const isDefaultPort = (parsed.protocol === 'http:' && port === '80')
      || (parsed.protocol === 'https:' && port === '443');
    return port && !isDefaultPort ? `${hostname}:${port}` : hostname;
  } catch {
    return '';
  }
}

/**
 * Resolves the display priority for API Key source rows:
 * 1. Provider name + compact endpoint (domain or ip:port)
 * 2. Provider name only
 * 3. Compact endpoint only
 * 4. Masked/expanded API key fallback
 */
export function resolveApiKeySourceDisplay({
  providerName = '',
  baseUrl = '',
  source = '',
  authType = '',
  expanded = false,
} = {}) {
  const cleanName = String(providerName || '').trim();
  const cleanUrl = String(baseUrl || '').trim();
  const compactHost = formatCompactEndpoint(cleanUrl);
  const rawSource = String(source || '').trim();

  if (cleanName && compactHost) {
    return {
      primary: cleanName,
      secondary: compactHost,
      fullTitle: `${cleanName} · ${cleanUrl}`,
      isKeyFallback: false,
      showExpand: false,
    };
  }
  if (cleanName) {
    return {
      primary: cleanName,
      secondary: '',
      fullTitle: cleanName,
      isKeyFallback: false,
      showExpand: false,
    };
  }
  if (compactHost) {
    return {
      primary: compactHost,
      secondary: '',
      fullTitle: cleanUrl || compactHost,
      isKeyFallback: false,
      showExpand: false,
    };
  }
  const sensitive = isSensitiveSource(rawSource, authType);
  const primary = sensitive ? eventApiKeyDisplay(rawSource, expanded) : (rawSource || '—');
  return {
    primary,
    secondary: '',
    fullTitle: expanded ? (rawSource || '—') : primary,
    isKeyFallback: true,
    showExpand: sensitive,
  };
}
