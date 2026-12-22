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

function cleanDisplayCandidate(value) {
  const text = String(value || '').trim();
  if (!text || text.toLowerCase() === 'unknown') return '';
  if (looksLikeApiKey(text)) return '';
  if (text.includes('****') || text.includes('••••')) return '';
  const lower = text.toLowerCase();
  if (lower.endsWith('-apikey') || lower.endsWith('-api-key') || lower.endsWith('_apikey') || lower.endsWith('_api_key')) {
    return '';
  }
  return text;
}

const CONFIG_KEY_SECTIONS = [
  { provider: 'claude', keys: ['claude-api-key', 'claudeApiKey'] },
  { provider: 'codex', keys: ['codex-api-key', 'codexApiKey'] },
  { provider: 'gemini', keys: ['gemini-api-key', 'geminiApiKey'] },
  { provider: 'gemini-interactions', keys: ['interactions-api-key', 'interactionsApiKey'] },
  { provider: 'vertex', keys: ['vertex-api-key', 'vertexApiKey'] },
  { provider: 'xai', keys: ['xai-api-key', 'xaiApiKey'] },
  { provider: 'meta', keys: ['meta-api-key', 'metaApiKey'] },
];

const V8_PROVIDER_ALIAS = {
  interactions: 'gemini-interactions',
  'gemini-interactions': 'gemini-interactions',
  claude: 'claude',
  codex: 'codex',
  gemini: 'gemini',
  vertex: 'vertex',
  xai: 'xai',
  meta: 'meta',
  'openai-compatibility': 'openai-compatibility',
};

function readAuthIndex(obj) {
  if (!obj || typeof obj !== 'object') return '';
  return String(obj.auth_index ?? obj['auth-index'] ?? obj.authIndex ?? '').trim();
}

/**
 * Builds an in-memory lookup index from CPA's `/v8/management/config/api-keys`
 * (or `/v8/management/config` / legacy `/v0/management/config`) response so
 * API Key rows (new and historical) resolve their configured connection/provider
 * name (`name` / `account-id` / `prefix`) and upstream `base-url` via
 * `auth_index`, `api-key`, or `openai-compatible-<name>`.
 */
export function buildConfigProviderIndex(config) {
  const byAuthIndex = new Map();
  const byProviderKey = new Map();
  const byKey = new Map();
  const byCompatProvider = new Map();

  if (!config || typeof config !== 'object') {
    return { byAuthIndex, byProviderKey, byKey, byCompatProvider };
  }

  const register = (provider, { authIndex, apiKey, providerName, baseUrl, compatKey }) => {
    const cleanName = cleanDisplayCandidate(providerName);
    const cleanUrl = String(baseUrl || '').trim();
    if (!cleanName && !cleanUrl) return;
    const entry = { providerName: cleanName, baseUrl: cleanUrl };
    const idx = String(authIndex || '').trim();
    if (idx && !byAuthIndex.has(idx)) byAuthIndex.set(idx, entry);
    const key = String(apiKey || '').trim();
    if (key && !key.includes('****') && !key.includes('••••')) {
      const prov = String(provider || '').trim().toLowerCase();
      if (prov) {
        const pk = `${prov}\0${key}`;
        if (!byProviderKey.has(pk)) byProviderKey.set(pk, entry);
      }
      if (!byKey.has(key)) byKey.set(key, entry);
    }
    if (compatKey && !byCompatProvider.has(compatKey)) {
      byCompatProvider.set(compatKey, entry);
    }
  };

  // 1. CPA v8 grouped `api-keys` layout:
  //    { "api-keys": { claude: [{ name, "base-url", keys: [{ "api-key", auth_index }] }], ... } }
  const v8ApiKeys = (config['api-keys'] && typeof config['api-keys'] === 'object' && !Array.isArray(config['api-keys']))
    ? config['api-keys']
    : (config.apiKeys && typeof config.apiKeys === 'object' && !Array.isArray(config.apiKeys) ? config.apiKeys : null);
  if (v8ApiKeys) {
    for (const [rawFamily, groups] of Object.entries(v8ApiKeys)) {
      if (!Array.isArray(groups)) continue;
      const family = V8_PROVIDER_ALIAS[String(rawFamily || '').trim().toLowerCase()] || String(rawFamily || '').trim().toLowerCase();
      const isCompat = family === 'openai-compatibility';
      for (const group of groups) {
        if (!group || typeof group !== 'object') continue;
        const rawGroupName = String(group.name || '').trim();
        const groupBaseUrl = group['base-url'] ?? group.baseUrl ?? '';
        const groupAccountId = group['account-id'] ?? group.accountId ?? '';
        const groupPrefix = group.prefix ?? '';
        const groupProviderName = cleanDisplayCandidate(rawGroupName)
          || cleanDisplayCandidate(groupAccountId)
          || cleanDisplayCandidate(groupPrefix);
        const groupAuthIndex = readAuthIndex(group);
        const compatKey = isCompat && rawGroupName ? `openai-compatible-${rawGroupName.toLowerCase()}` : '';
        const targetProvider = compatKey || family;

        if (groupAuthIndex || compatKey) {
          register(targetProvider, {
            authIndex: groupAuthIndex,
            providerName: groupProviderName,
            baseUrl: groupBaseUrl,
            compatKey,
          });
          if (isCompat && rawGroupName) {
            register(rawGroupName.toLowerCase(), {
              providerName: groupProviderName,
              baseUrl: groupBaseUrl,
              compatKey: rawGroupName.toLowerCase(),
            });
          }
        }

        const keyItems = Array.isArray(group.keys)
          ? group.keys
          : (Array.isArray(group['api-key-entries'])
            ? group['api-key-entries']
            : (Array.isArray(group.apiKeyEntries) ? group.apiKeyEntries : []));
        for (const item of keyItems) {
          if (!item || typeof item !== 'object') continue;
          const apiKey = item['api-key'] ?? item.apiKey ?? '';
          const itemAuthIndex = readAuthIndex(item) || groupAuthIndex;
          const itemBaseUrl = item['base-url'] ?? item.baseUrl ?? groupBaseUrl;
          const itemAccountId = item['account-id'] ?? item.accountId ?? '';
          const itemProviderName = cleanDisplayCandidate(rawGroupName)
            || cleanDisplayCandidate(item.name)
            || cleanDisplayCandidate(itemAccountId)
            || cleanDisplayCandidate(groupAccountId)
            || cleanDisplayCandidate(groupPrefix);
          register(targetProvider, {
            authIndex: itemAuthIndex,
            apiKey,
            providerName: itemProviderName,
            baseUrl: itemBaseUrl,
            compatKey,
          });
        }
      }
    }
  }

  // 2. Legacy v0 flat layout (`claude-api-key`, `gemini-api-key`, `openai-compatibility`, ...)
  for (const section of CONFIG_KEY_SECTIONS) {
    let list = null;
    for (const k of section.keys) {
      if (Array.isArray(config[k])) {
        list = config[k];
        break;
      }
    }
    if (!list) continue;
    for (const item of list) {
      if (!item || typeof item !== 'object') continue;
      const apiKey = item['api-key'] ?? item.apiKey ?? '';
      const baseUrl = item['base-url'] ?? item.baseUrl ?? '';
      const accountId = item['account-id'] ?? item.accountId ?? '';
      const prefix = item.prefix ?? '';
      const authIndex = readAuthIndex(item);
      const providerName = cleanDisplayCandidate(item.name)
        || cleanDisplayCandidate(accountId)
        || cleanDisplayCandidate(prefix);
      register(section.provider, { authIndex, apiKey, providerName, baseUrl });
    }
  }

  const compatList = Array.isArray(config['openai-compatibility'])
    ? config['openai-compatibility']
    : (Array.isArray(config.openaiCompatibility) ? config.openaiCompatibility : []);
  for (const compat of compatList) {
    if (!compat || typeof compat !== 'object') continue;
    const rawName = String(compat.name || '').trim();
    const baseUrl = compat['base-url'] ?? compat.baseUrl ?? '';
    const groupAccountId = compat['account-id'] ?? compat.accountId ?? '';
    const prefix = compat.prefix ?? '';
    const compatName = cleanDisplayCandidate(rawName)
      || cleanDisplayCandidate(groupAccountId)
      || cleanDisplayCandidate(prefix);
    const compatKey = rawName ? `openai-compatible-${rawName.toLowerCase()}` : '';
    if (compatKey) {
      register(compatKey, {
        authIndex: readAuthIndex(compat),
        providerName: compatName,
        baseUrl,
        compatKey,
      });
      register(rawName.toLowerCase(), {
        providerName: compatName,
        baseUrl,
        compatKey: rawName.toLowerCase(),
      });
    }
    const entries = Array.isArray(compat['api-key-entries'])
      ? compat['api-key-entries']
      : (Array.isArray(compat.apiKeyEntries) ? compat.apiKeyEntries : []);
    for (const entry of entries) {
      if (!entry || typeof entry !== 'object') continue;
      const apiKey = entry['api-key'] ?? entry.apiKey ?? '';
      const entryAccountId = entry['account-id'] ?? entry.accountId ?? '';
      const authIndex = readAuthIndex(entry);
      const providerName = cleanDisplayCandidate(rawName)
        || cleanDisplayCandidate(entryAccountId)
        || cleanDisplayCandidate(groupAccountId)
        || cleanDisplayCandidate(prefix);
      register(compatKey || 'openai-compatibility', {
        authIndex,
        apiKey,
        providerName,
        baseUrl,
        compatKey,
      });
    }
  }

  return { byAuthIndex, byProviderKey, byKey, byCompatProvider };
}

export function lookupConfigProviderMeta(index, row) {
  if (!index || !row) return null;
  const authIndex = String(row.auth_index || row.authIndex || '').trim();
  if (authIndex && index.byAuthIndex?.has(authIndex)) {
    return index.byAuthIndex.get(authIndex);
  }
  const source = String(row.source || '').trim();
  const provider = String(row.auth_provider_snapshot || row.provider || '').trim().toLowerCase();
  if (source && source.toLowerCase() !== 'unknown') {
    if (provider && index.byProviderKey?.has(`${provider}\0${source}`)) {
      return index.byProviderKey.get(`${provider}\0${source}`);
    }
    if (index.byKey?.has(source)) {
      return index.byKey.get(source);
    }
  }
  if (provider && index.byCompatProvider?.has(provider)) {
    return index.byCompatProvider.get(provider);
  }
  return null;
}
