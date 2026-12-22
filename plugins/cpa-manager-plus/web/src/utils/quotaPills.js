import { clampPercent, quotaBarTone, shortWindowLabel } from './credentialPresentation.js';

function normalizeText(value) {
  return String(value || '').trim().toLowerCase();
}

export function isGeminiWindowGroup(window) {
  const haystack = [window?.groupId, window?.groupLabel, window?.id, window?.label]
    .filter(Boolean)
    .join(' ')
    .toLowerCase();
  return haystack.includes('gemini');
}

function concisePeriodToken(window) {
  const kind = normalizeText(window?.kind);
  const raw = normalizeText(window?.bucketLabel || window?.label || window?.id || '');
  const haystack = `${kind} ${raw}`;
  if (kind === 'five_hour' || haystack.includes('five_hour') || haystack.includes('five-hour') || haystack.includes('5-hour') || haystack.includes('5 hour') || haystack.includes('5 小时') || haystack.includes('5h')) {
    return '5h';
  }
  if (kind === 'daily' || haystack.includes('daily') || haystack.includes('1d') || haystack.includes('24h') || haystack.includes('日限额') || haystack.includes('1 day')) {
    return '1d';
  }
  if (kind === 'weekly' || kind === 'seven_day' || haystack.includes('seven_day') || haystack.includes('seven-day') || haystack.includes('7-day') || haystack.includes('7day') || haystack.includes('weekly') || haystack.includes('周限额')) {
    return '7d';
  }
  if (kind === 'monthly' || haystack.includes('monthly') || haystack.includes('1month') || haystack.includes('月限额')) {
    return '1M';
  }
  const periodHours = Number(window?.durationSeconds ? window.durationSeconds / 3600 : (window?.periodHours ?? window?.raw?.periodHours));
  if (Number.isFinite(periodHours) && periodHours > 0) {
    if (periodHours === 5) return '5h';
    if (periodHours === 24) return '1d';
    if (periodHours === 168) return '7d';
    if (periodHours >= 672 && periodHours <= 744) return '1M';
    if (periodHours < 24) return `${Math.round(periodHours)}h`;
    return `${Math.round(periodHours / 24)}d`;
  }
  const fallback = String(shortWindowLabel(window?.bucketLabel || window?.label, window?.kind) || '').trim();
  return fallback.length <= 8 ? fallback : fallback.slice(0, 8);
}

function conciseGroupTag(window) {
  const groupId = normalizeText(window?.groupId);
  const groupLabel = String(window?.groupLabel || '').trim();
  const haystack = `${groupId} ${groupLabel.toLowerCase()}`;
  if (!groupId && !groupLabel) {
    const labelLower = normalizeText(window?.label);
    if (labelLower.includes('gemini')) return 'Gemini';
    if (labelLower.includes('claude') || labelLower.includes('gpt')) return 'Claude';
    return '';
  }
  if (haystack.includes('gemini')) return 'Gemini';
  if (haystack.includes('claude') || haystack.includes('gpt')) return 'Claude';
  if (!groupLabel) return '';
  const cleaned = groupLabel.replace(/模型|限额/g, '').trim();
  return cleaned.length <= 8 ? cleaned : cleaned.slice(0, 8);
}

function toneRank(tone) {
  if (tone === 'danger') return 3;
  if (tone === 'warn') return 2;
  if (tone === 'ok') return 1;
  return 0;
}

function worstToneOf(items) {
  let worst = '';
  for (const item of items) {
    if (toneRank(item.tone) > toneRank(worst)) {
      worst = item.tone;
    }
  }
  return worst;
}

/**
 * Prioritizes quota windows for display: when multiple model groups exist and a
 * Gemini group is present (e.g. Antigravity's Gemini vs Claude/GPT buckets),
 * Gemini group windows are placed first while preserving relative order inside each group.
 */
export function prioritizeQuotaWindows(windows) {
  if (!Array.isArray(windows) || windows.length <= 1) {
    return Array.isArray(windows) ? [...windows] : [];
  }
  const hasGemini = windows.some(isGeminiWindowGroup);
  const hasNonGemini = windows.some((w) => !isGeminiWindowGroup(w));
  if (!hasGemini || !hasNonGemini) {
    return [...windows];
  }
  const gemini = [];
  const others = [];
  for (const w of windows) {
    if (isGeminiWindowGroup(w)) gemini.push(w);
    else others.push(w);
  }
  return [...gemini, ...others];
}

/**
 * Builds the single-line fused segmented quota capsule model for Monitoring
 * Events and Accounts tables.
 *
 * Guarantees:
 * - Strictly single-line budget (never wraps onto a 3rd row)
 * - Gemini model group windows are shown first when multiple groups exist
 * - Overflow windows (including other model groups) collapse cleanly into `+N`
 * - Hidden critical/warn severity propagates to `hiddenTone` and `capsuleTone`
 */
export function buildFusedQuotaCapsule(windows, {
  providerTag = '',
  compactMobile = false,
  maxSegments = null,
} = {}) {
  const valid = (Array.isArray(windows) ? windows : []).filter(
    (w) => w && w.remainingPercent != null && w.remainingPercent !== '' && Number.isFinite(Number(w.remainingPercent)),
  );
  if (!valid.length) return null;

  const ordered = prioritizeQuotaWindows(valid);
  const distinctGroups = new Set(ordered.map((w) => conciseGroupTag(w)).filter(Boolean));
  const multiGroup = distinctGroups.size > 1;

  const normalized = ordered.map((w, idx) => {
    const pct = Math.round(clampPercent(w.remainingPercent));
    const tone = quotaBarTone(pct);
    const groupTag = conciseGroupTag(w);
    const period = concisePeriodToken(w);
    const fullLabel = String(w.label || (w.groupLabel && w.bucketLabel ? `${w.groupLabel} · ${w.bucketLabel}` : w.bucketLabel) || period || `W${idx + 1}`).trim();
    return {
      key: String(w.key || w.providerWindowId || w.id || idx),
      groupTag,
      period,
      fullLabel,
      remainingPercent: pct,
      barWidth: Math.max(pct, 4),
      tone,
    };
  });

  const tagLen = String(providerTag || '').trim().length;
  const longTag = tagLen >= 9; // e.g., ANTIGRAVITY
  const segmentCap = maxSegments ?? (compactMobile ? (longTag ? 1 : 2) : (longTag ? 2 : 3));
  const charBudget = compactMobile
    ? (longTag ? 19 : 23)
    : (longTag ? 28 : 33);

  const visible = [];
  let usedChars = 0;
  let prevGroupTag = '';

  for (let i = 0; i < normalized.length; i += 1) {
    if (visible.length >= segmentCap) break;
    const item = normalized[i];
    const showGroupPrefix = Boolean(item.groupTag) && (multiGroup || item.groupTag !== item.period) && item.groupTag !== prevGroupTag;
    const displayLabel = showGroupPrefix
      ? (item.period && item.period.toLowerCase() !== item.groupTag.toLowerCase() ? `${item.groupTag} ${item.period}` : item.groupTag)
      : (item.period || item.groupTag || item.fullLabel);
    const segCost = displayLabel.length + String(item.remainingPercent).length + 4; // "%", gaps, divider
    const remainingAfter = normalized.length - (i + 1);
    const moreCost = remainingAfter > 0 ? 4 : 0;

    if (visible.length > 0 && usedChars + segCost + moreCost > charBudget) {
      break;
    }
    visible.push({
      ...item,
      displayLabel,
    });
    usedChars += segCost;
    prevGroupTag = item.groupTag || prevGroupTag;
  }

  const hidden = normalized.slice(visible.length);
  const hiddenCount = hidden.length;
  const capsuleTone = worstToneOf(normalized);
  const hiddenTone = hiddenCount > 0 ? worstToneOf(hidden) : '';
  const tooltip = normalized.map((item) => `${item.fullLabel} ${item.remainingPercent}%`).join(' · ');

  return {
    segments: visible,
    hiddenCount,
    hiddenTone: hiddenTone === 'danger' || hiddenTone === 'warn' ? hiddenTone : '',
    capsuleTone,
    tooltip,
    totalCount: normalized.length,
  };
}
