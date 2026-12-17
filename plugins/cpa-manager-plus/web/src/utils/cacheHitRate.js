function isIndependentCacheProvider(row) {
  const provider = String(row?.provider || row?.auth_provider_snapshot || '').trim().toLowerCase();
  const executor = String(row?.executor_type || '').trim().toLowerCase();
  if (executor === 'openaicompatexecutor' || provider === 'openai-compatibility' || provider.startsWith('openai-compatible-')) {
    return false;
  }
  const combined = `${provider} ${executor}`;
  return combined.includes('claude') || combined.includes('anthropic');
}

export function computeCacheHitRate(row) {
  const totalTokens = Math.max(Number(row?.total_tokens ?? 0), 0);
  const inputTokens = Math.max(Number(row?.input_tokens ?? 0), 0);
  const outputTokens = Math.max(Number(row?.output_tokens ?? 0), 0);
  const cachedTokens = Math.max(Number(row?.cached_tokens ?? 0), 0);
  const cacheReadTokens = Math.max(Number(row?.cache_read_tokens ?? 0), 0);
  const cacheCreationTokens = Math.max(Number(row?.cache_creation_tokens ?? 0), 0);
  const hasUsage = totalTokens > 0 || inputTokens > 0 || outputTokens > 0
    || cachedTokens > 0 || cacheReadTokens > 0 || cacheCreationTokens > 0;
  if (!hasUsage) return null;

  if (row?.cache_hit_input_tokens != null && Number(row.cache_hit_input_tokens) <= 0) {
    return null;
  }

  const explicitRaw = row?.cache_hit_rate;
  const explicit = Number(explicitRaw);
  if (explicitRaw != null && explicitRaw !== '' && Number.isFinite(explicit)) {
    return Math.min(Math.max(explicit, 0), 1);
  }
  if (isIndependentCacheProvider(row)) {
    const denominator = inputTokens + cacheReadTokens + cacheCreationTokens;
    return denominator > 0 ? Math.min(cacheReadTokens / denominator, 1) : null;
  }
  const hit = Math.max(cachedTokens, cacheReadTokens);
  const denominator = Math.max(inputTokens, hit + cacheCreationTokens);
  return denominator > 0 ? Math.min(hit / denominator, 1) : null;
}

export function formatCacheHitRate(value, formatPercent, emptyValue = '—') {
  return value == null ? emptyValue : formatPercent(value);
}
