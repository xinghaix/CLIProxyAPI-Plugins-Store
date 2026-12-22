import { describe, expect, it } from 'vitest';
import { buildFusedQuotaCapsule, prioritizeQuotaWindows } from './quotaPills.js';

describe('quotaPills single-line fused capsule', () => {
  it('prioritizes Gemini model group ahead of Claude/GPT for Antigravity', () => {
    const windows = [
      { key: 'cg-5h', groupId: 'claude-and-gpt-models', groupLabel: 'Claude 和 GPT 模型', bucketLabel: '5 小时限额', label: 'Claude 和 GPT 模型 · 5 小时限额', kind: 'five_hour', remainingPercent: 0 },
      { key: 'cg-7d', groupId: 'claude-and-gpt-models', groupLabel: 'Claude 和 GPT 模型', bucketLabel: '周限额', label: 'Claude 和 GPT 模型 · 周限额', kind: 'weekly', remainingPercent: 45 },
      { key: 'gm-5h', groupId: 'gemini-models', groupLabel: 'Gemini 模型', bucketLabel: '5 小时限额', label: 'Gemini 模型 · 5 小时限额', kind: 'five_hour', remainingPercent: 86 },
      { key: 'gm-7d', groupId: 'gemini-models', groupLabel: 'Gemini 模型', bucketLabel: '周限额', label: 'Gemini 模型 · 周限额', kind: 'weekly', remainingPercent: 92 },
    ];

    const prioritized = prioritizeQuotaWindows(windows);
    expect(prioritized.map((w) => w.key)).toEqual(['gm-5h', 'gm-7d', 'cg-5h', 'cg-7d']);

    const desktop = buildFusedQuotaCapsule(windows, { providerTag: 'ANTIGRAVITY', compactMobile: false });
    expect(desktop.segments.map((s) => `${s.displayLabel} ${s.remainingPercent}%`)).toEqual([
      'Gemini 5h 86%',
      '7d 92%',
    ]);
    expect(desktop.hiddenCount).toBe(2);
    expect(desktop.hiddenTone).toBe('danger');
    expect(desktop.capsuleTone).toBe('danger');
    expect(desktop.tooltip).toContain('Gemini 模型 · 5 小时限额 86%');
    expect(desktop.tooltip).toContain('Claude 和 GPT 模型 · 5 小时限额 0%');

    const mobile = buildFusedQuotaCapsule(windows, { providerTag: 'ANTIGRAVITY', compactMobile: true });
    expect(mobile.segments.map((s) => `${s.displayLabel} ${s.remainingPercent}%`)).toEqual([
      'Gemini 5h 86%',
    ]);
    expect(mobile.hiddenCount).toBe(3);
    expect(mobile.hiddenTone).toBe('danger');
  });

  it('collapses second Antigravity group into +1 when only 1 window per group does not fit on one line', () => {
    const windows = [
      { key: 'cg-5h', groupId: 'claude-and-gpt-models', groupLabel: 'Claude 和 GPT 模型', bucketLabel: '5 小时限额', label: 'Claude 和 GPT 模型 · 5 小时限额', kind: 'five_hour', remainingPercent: 40 },
      { key: 'gm-5h', groupId: 'gemini-models', groupLabel: 'Gemini 模型', bucketLabel: '5 小时限额', label: 'Gemini 模型 · 5 小时限额', kind: 'five_hour', remainingPercent: 86 },
    ];

    const desktop = buildFusedQuotaCapsule(windows, { providerTag: 'ANTIGRAVITY', compactMobile: false });
    expect(desktop.segments.map((s) => s.displayLabel)).toEqual(['Gemini 5h']);
    expect(desktop.hiddenCount).toBe(1);
    expect(desktop.hiddenTone).toBe('');
  });

  it('renders 2-3 standard windows inline for short provider tags like CODEX and CLAUDE', () => {
    const claudeWindows = [
      { key: '5h', kind: 'five_hour', label: '5 小时限额', remainingPercent: 14 },
      { key: '7d', kind: 'weekly', label: '周限额', remainingPercent: 61 },
      { key: '1m', kind: 'monthly', label: '月限额', remainingPercent: 72 },
    ];
    const desktop = buildFusedQuotaCapsule(claudeWindows, { providerTag: 'CLAUDE', compactMobile: false });
    expect(desktop.segments.map((s) => `${s.displayLabel} ${s.remainingPercent}%`)).toEqual([
      '5h 14%',
      '7d 61%',
      '1M 72%',
    ]);
    expect(desktop.hiddenCount).toBe(0);
    expect(desktop.capsuleTone).toBe('danger');

    const mobile = buildFusedQuotaCapsule(claudeWindows, { providerTag: 'CLAUDE', compactMobile: true });
    expect(mobile.segments.map((s) => `${s.displayLabel} ${s.remainingPercent}%`)).toEqual([
      '5h 14%',
      '7d 61%',
    ]);
    expect(mobile.hiddenCount).toBe(1);
    expect(mobile.hiddenTone).toBe('');
  });

  it('returns null when no finite remainingPercent windows exist', () => {
    expect(buildFusedQuotaCapsule([], { providerTag: 'CODEX' })).toBeNull();
    expect(buildFusedQuotaCapsule([{ key: 'x', label: '5h', remainingPercent: null }])).toBeNull();
  });
});
