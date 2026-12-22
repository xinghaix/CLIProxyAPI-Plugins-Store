import { describe, expect, it } from 'vitest';
import {
  buildConfigProviderIndex,
  eventApiKeyDisplay,
  formatCompactEndpoint,
  isSensitiveSource,
  lookupConfigProviderMeta,
  looksLikeApiKey,
  maskApiKey,
  maskSecretSummary,
  resolveApiKeySourceDisplay,
  shortHash,
} from './apiKeyDisplay.js';

describe('API Key display helpers', () => {
  it('retains prefix recognition as a compatibility helper', () => {
    expect(looksLikeApiKey('sk-example-secret-value')).toBe(true);
    expect(looksLikeApiKey('xai-example-secret-value')).toBe(true);
    expect(looksLikeApiKey('account@example.com')).toBe(false);
  });

  it('treats email sources as collapsible even for OAuth while leaving non-email OAuth and unknown sources unmasked', () => {
    expect(isSensitiveSource('oauth@example.com', 'oauth')).toBe(true);
    expect(isSensitiveSource('oauth@example.com', 'oauth2')).toBe(true);
    expect(isSensitiveSource('oauth-profile-name', 'oauth')).toBe(false);
    expect(isSensitiveSource('oauth-profile-name', 'oauth2')).toBe(false);
    expect(isSensitiveSource('unknown', 'apikey')).toBe(false);
    expect(isSensitiveSource('', 'apikey')).toBe(false);
    expect(isSensitiveSource('oauth@example.com', '')).toBe(true);
    expect(isSensitiveSource('vertex-project', 'vertex')).toBe(true);
    expect(isSensitiveSource('sk-example-secret-value', 'apikey')).toBe(true);
  });

  it('masks email addresses in collapsed state and reveals full email when expanded', () => {
    expect(maskSecretSummary('a@example.com')).toBe('a••••@example.com');
    expect(maskSecretSummary('gem@example.com')).toBe('g••••m@example.com');
    expect(maskSecretSummary('zhangsan@gmail.com')).toBe('zh••••an@gmail.com');
    expect(eventApiKeyDisplay('zhangsan@gmail.com', false)).toBe('zh••••an@gmail.com');
    expect(eventApiKeyDisplay('zhangsan@gmail.com', true)).toBe('zhangsan@gmail.com');
  });

  it('masks every length range without depending on a key prefix', () => {
    expect(maskSecretSummary('')).toBe('—');
    expect(maskSecretSummary('sk-12')).toBe('••••');
    expect(maskSecretSummary('abcdefghij')).toBe('ab••••ij');
    expect(maskSecretSummary('abcdefghijklmnop')).toBe('abc••••mnop');
    expect(maskSecretSummary('abcdefghijklmnopqrstuvwxyz')).toBe('abcdef…wxyz');
    expect(maskApiKey('sk-example-secret-value')).toBe('sk-••••alue');
  });

  it('never exposes the complete value in collapsed summaries', () => {
    for (const value of ['a', 'sk-12', 'abcdefghij', 'abcdefghijklmnop', 'abcdefghijklmnopqrstuvwxyz']) {
      expect(maskSecretSummary(value)).not.toBe(value);
    }
  });

  it('only reveals the full value after explicit expansion', () => {
    expect(eventApiKeyDisplay('sk-example-secret-value', false)).toBe('sk-••••alue');
    expect(eventApiKeyDisplay('sk-example-secret-value', true)).toBe('sk-example-secret-value');
    expect(eventApiKeyDisplay('abcd', false)).toBe('••••');
    expect(eventApiKeyDisplay('', false)).toBe('—');
  });

  it('continues shortening API key hashes', () => {
    expect(shortHash('0123456789abcdef')).toBe('0123456…bcdef');
  });

  it('formats compact endpoints without scheme, path, query, or default ports', () => {
    expect(formatCompactEndpoint('https://api.deepseek.com/v1/chat')).toBe('api.deepseek.com');
    expect(formatCompactEndpoint('https://api.deepseek.com:443/v1')).toBe('api.deepseek.com');
    expect(formatCompactEndpoint('http://10.18.4.22:8080/v1?foo=bar')).toBe('10.18.4.22:8080');
    expect(formatCompactEndpoint('http://10.18.4.22:80/v1')).toBe('10.18.4.22');
    expect(formatCompactEndpoint('http://user:pass@192.168.1.5:11434/v1')).toBe('192.168.1.5:11434');
    expect(formatCompactEndpoint('javascript:alert(1)')).toBe('');
    expect(formatCompactEndpoint('')).toBe('');
  });

  it('resolves API key source display in 4-tier priority order', () => {
    const tier1 = resolveApiKeySourceDisplay({
      providerName: 'DeepSeek Official',
      baseUrl: 'https://api.deepseek.com/v1',
      source: 'sk-deepseek-prod-992841b9',
      authType: 'apikey',
    });
    expect(tier1).toEqual({
      primary: 'DeepSeek Official',
      secondary: 'api.deepseek.com',
      fullTitle: 'DeepSeek Official · https://api.deepseek.com/v1',
      isKeyFallback: false,
      showExpand: false,
    });

    const tier2 = resolveApiKeySourceDisplay({
      providerName: 'MyRelay',
      baseUrl: '',
      source: 'sk-secret-key-12345678',
      authType: 'apikey',
    });
    expect(tier2).toMatchObject({ primary: 'MyRelay', secondary: '', isKeyFallback: false, showExpand: false });

    const tier3 = resolveApiKeySourceDisplay({
      providerName: '',
      baseUrl: 'http://192.168.31.100:11434/v1',
      source: 'sk-ollama-token-002a',
      authType: 'apikey',
    });
    expect(tier3).toMatchObject({ primary: '192.168.31.100:11434', secondary: '', isKeyFallback: false, showExpand: false });

    const tier4Collapsed = resolveApiKeySourceDisplay({
      providerName: '',
      baseUrl: '',
      source: 'sk-example-secret-value',
      authType: 'apikey',
      expanded: false,
    });
    expect(tier4Collapsed).toMatchObject({ primary: 'sk-••••alue', secondary: '', isKeyFallback: true, showExpand: true });

    const tier4Expanded = resolveApiKeySourceDisplay({
      providerName: '',
      baseUrl: '',
      source: 'sk-example-secret-value',
      authType: 'apikey',
      expanded: true,
    });
    expect(tier4Expanded).toMatchObject({ primary: 'sk-example-secret-value', isKeyFallback: true, showExpand: true });
  });

  it('indexes CPA /v0/management/config API key providers and resolves name/prefix/account-id and base-url', () => {
    const idx = buildConfigProviderIndex({
      'claude-api-key': [
        {
          'api-key': 'sk-BdP000000000000000000uAB1',
          'base-url': 'https://anyrouter.top',
          prefix: 'anyrouter',
          'auth-index': 'idx-any-1',
        },
        {
          'api-key': 'sk-plain-baseurl-only-1234',
          'base-url': 'http://10.0.0.8:8080/v1',
        },
      ],
      'openai-compatibility': [
        {
          name: 'DeepSeek Official',
          'base-url': 'https://api.deepseek.com/v1',
          'api-key-entries': [{ 'api-key': 'sk-ds-key-9999' }],
        },
      ],
    });

    expect(lookupConfigProviderMeta(idx, {
      provider: 'claude',
      source: 'sk-BdP000000000000000000uAB1',
    })).toEqual({ providerName: 'anyrouter', baseUrl: 'https://anyrouter.top' });

    expect(lookupConfigProviderMeta(idx, {
      auth_index: 'idx-any-1',
      provider: 'claude',
      source: 'unknown',
    })).toEqual({ providerName: 'anyrouter', baseUrl: 'https://anyrouter.top' });

    expect(lookupConfigProviderMeta(idx, {
      provider: 'claude',
      source: 'sk-plain-baseurl-only-1234',
    })).toEqual({ providerName: '', baseUrl: 'http://10.0.0.8:8080/v1' });

    expect(lookupConfigProviderMeta(idx, {
      provider: 'openai-compatible-deepseek official',
      source: 'sk-ds-key-9999',
    })).toEqual({ providerName: 'DeepSeek Official', baseUrl: 'https://api.deepseek.com/v1' });
  });

  it('indexes CPA v8 /v8/management/config/api-keys connection groups with name, base-url, and auth_index', () => {
    const idx = buildConfigProviderIndex({
      'api-keys': {
        claude: [
          {
            name: 'anyrouter-gemini',
            'base-url': 'https://anyrouter.top',
            keys: [
              { 'api-key': 'sk-BdP000000000000000000uAB1', auth_index: 'idx-claude-anyrouter' },
            ],
          },
        ],
        gemini: [
          {
            name: 'anyrouter-gemini',
            'base-url': 'https://anyrouter.top',
            keys: [
              { 'api-key': 'sk******B1', auth_index: 'idx-gemini-anyrouter' },
            ],
          },
        ],
        'openai-compatibility': [
          {
            name: 'vLLM-Cluster',
            'base-url': 'http://10.18.4.22:8080/v1',
            auth_index: 'idx-vllm-keyless',
            keys: [],
          },
        ],
      },
    });

    // Matches by auth_index even when key is masked or source is unknown
    expect(lookupConfigProviderMeta(idx, {
      auth_index: 'idx-gemini-anyrouter',
      provider: 'gemini',
      source: 'unknown',
    })).toEqual({ providerName: 'anyrouter-gemini', baseUrl: 'https://anyrouter.top' });

    // Matches by raw api-key on historical rows missing auth_index
    expect(lookupConfigProviderMeta(idx, {
      provider: 'claude',
      source: 'sk-BdP000000000000000000uAB1',
    })).toEqual({ providerName: 'anyrouter-gemini', baseUrl: 'https://anyrouter.top' });

    // Matches keyless openai-compatibility group by group-level auth_index
    expect(lookupConfigProviderMeta(idx, {
      auth_index: 'idx-vllm-keyless',
      provider: 'openai-compatible-vllm-cluster',
    })).toEqual({ providerName: 'vLLM-Cluster', baseUrl: 'http://10.18.4.22:8080/v1' });
  });
});
