import { decodeHtmlEntities } from './quotaDisplay.js';

/** Convert used_percent (0–100) to remaining percent for window-keeper badges. */
export function remainingPercentFromUsed(usedPercent) {
  const used = Number(usedPercent);
  if (!Number.isFinite(used)) return null;
  const clampedUsed = Math.max(0, Math.min(100, Math.round(used)));
  return 100 - clampedUsed;
}

/**
 * Badge/card text: "{label}剩余 {percent}%" / "{label} remaining {percent}%".
 * When blocking (full), callers should show the full label instead.
 */
export function formatWindowRemainingText(label, usedPercent, remainingWord = '剩余') {
  const remaining = remainingPercentFromUsed(usedPercent);
  if (remaining == null) return String(label || '');
  const word = remainingWord == null ? '' : String(remainingWord);
  // Chinese locales use no space before the word: 5小时限额剩余 98%
  // English uses a leading space in remainingWord: " remaining"
  return `${label || ''}${word} ${remaining}%`;
}

/**
 * Attempt detail text for UI: unescape HTML entities once so req/resp bodies
 * show normal JSON quotes instead of &#34;. Raw JSON is unchanged.
 */
export function formatAttemptText(value) {
  if (value == null || value === '') return '';
  return decodeHtmlEntities(String(value));
}
