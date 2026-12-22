<template>
  <main class="page">
    <section class="toolbar">
      <nav class="tabs" :aria-label="$t('tabs.dashboard')">
        <button v-for="tab in tabs" :key="tab.key"
                :class="['tab', 'top-tab', {active: activeTab === tab.key}]"
                :aria-current="activeTab === tab.key ? 'page' : undefined"
                @click="selectTab(tab.key)">{{ tab.label }}
        </button>
      </nav>
    </section>

    <section v-if="authNotice" class="notice">{{ authNotice }}</section>
    <section v-if="activeError" class="notice error">{{ activeError }}</section>

    <section class="panel" v-if="activeTab === 'dashboard'">
      <DashboardView ref="dashboardView" :ready="!!resolvedCPAKey" :proxy-call="proxyCall"/>
    </section>

    <section class="panel" v-if="activeTab === 'monitoring'">
      <MonitoringView ref="monitoringView" :ready="!!resolvedCPAKey" :proxy-call="proxyCall" :fetch-host-config="fetchHostConfig" :inspection-tab-visible="showInspectionTab" @open-inspection="openInspectionTab"/>
    </section>

    <section class="panel" v-if="activeTab === 'credentials'">
      <CredentialsTab ref="credentialsView" :ready="!!resolvedCPAKey" :proxy-call="proxyCall"/>
    </section>

    <section class="panel" v-if="showInspectionTab && activeTab === 'inspection'">
      <InspectionView ref="inspectionView" :ready="!!resolvedCPAKey" :proxy-call="proxyCall"/>
    </section>

    <section class="panel" v-if="activeTab === 'config'">
      <DataCard :title="$t('config.credentials.title')" :subtitle="$t('config.credentials.subtitle')">
        <p class="muted">{{ $t('config.credentials.description') }}</p>
        <div class="keybar">
          <input v-model.trim="cpaKeyInput" type="password" autocomplete="off"
                 :placeholder="$t('config.credentials.keyPlaceholder')" @keyup.enter="saveCPAKey"/>
          <button class="btn primary" @click="saveCPAKey">{{ $t('config.credentials.saveAndCheck') }}</button>
          <button class="btn" @click="checkHealth" :disabled="loading">{{ $t('config.credentials.checkRuntime') }}</button>
          <button class="btn danger" @click="clearCPAKey">{{ $t('common.clear') }}</button>
        </div>
        <div class="config-health-row">
          <div :class="['health-pill', health.state]"><span class="dot"></span><span>{{ health.text }}</span></div>
        </div>
      </DataCard>

      <DataCard :title="$t('language.title')" :subtitle="$t('language.subtitle')">
        <div class="config-form-grid">
          <label class="config-field">
            <span class="config-field-label">{{ $t('language.label') }}</span>
            <select v-model="languageSelection" class="control">
              <option value="follow">{{ $t('language.followCPA') }}</option>
              <option value="en">English</option>
              <option value="zh-CN">简体中文</option>
              <option value="zh-TW">繁體中文（台灣）</option>
              <option value="ru">Русский</option>
            </select>
            <small class="muted">{{ languageStatus }}</small>
          </label>
        </div>
      </DataCard>

      <DataCard :title="$t('config.collector.title')" :subtitle="$t('config.collector.subtitle')">
        <div class="config-form-grid">
          <label class="config-field config-field-toggle">
            <span class="config-field-label">{{ $t('config.collector.label') }}</span>
            <button type="button" role="switch" :aria-checked="mgrMonitoringEnabled"
                    :class="['toggle-switch', {on: mgrMonitoringEnabled}]"
                    @click="mgrMonitoringEnabled = !mgrMonitoringEnabled"
                    :disabled="mgrSaving || !mgrConfigLoaded">
              <span class="toggle-knob"></span>
            </button>
            <small class="muted">{{ mgrMonitoringEnabled ? $t('common.enabled') : $t('common.disabled') }}</small>
          </label>
        </div>
        <p class="muted small-text" style="margin-top:8px">{{ $t('config.collector.description') }}</p>
      </DataCard>

      <DataCard :title="$t('config.legacyAccountOps.title')" :subtitle="$t('config.legacyAccountOps.subtitle')">
        <p class="muted small-text">{{ $t('config.legacyAccountOps.description') }}</p>
        <div class="config-form-grid" style="margin-top:8px">
          <label class="config-field config-field-toggle">
            <span class="config-field-label">{{ $t('config.legacyAccountOps.autoBan') }}</span>
            <button type="button" role="switch" :aria-checked="mastersAutoBan"
                    :class="['toggle-switch', {on: mastersAutoBan}]"
                    @click="toggleMaster('autoBan')"
                    :disabled="mastersSaving || !resolvedCPAKey">
              <span class="toggle-knob"></span>
            </button>
            <small class="muted">{{ mastersAutoBan ? $t('common.enabled') : $t('common.disabled') }}</small>
          </label>
          <label class="config-field config-field-toggle">
            <span class="config-field-label">{{ $t('config.legacyAccountOps.inspection') }}</span>
            <button type="button" role="switch" :aria-checked="mastersInspection"
                    :class="['toggle-switch', {on: mastersInspection}]"
                    @click="toggleMaster('inspection')"
                    :disabled="mastersSaving || !resolvedCPAKey">
              <span class="toggle-knob"></span>
            </button>
            <small class="muted">{{ mastersInspection ? $t('common.enabled') : $t('common.disabled') }}</small>
          </label>
        </div>
        <p v-if="mastersMessage" class="notice config-save-ok" style="margin-top:8px">{{ mastersMessage }}</p>
        <p v-if="mastersError" class="notice error" style="margin-top:8px">{{ mastersError }}</p>
      </DataCard>

      <DataCard :title="$t('config.accountAuthorization.title')" :subtitle="$t('config.accountAuthorization.subtitle')">
        <div class="config-form-grid">
          <label class="config-field">
            <span class="config-field-label">{{ $t('config.accountAuthorization.baseUrl') }}</span>
            <input v-model.trim="mgrCPABaseInput" class="control" placeholder="http://127.0.0.1:8317"
                   :disabled="mgrSaving || !mgrConfigLoaded"/>
            <small class="muted">{{ $t('config.accountAuthorization.currentBinding', {value: mgrBoundCPABase || $t('config.accountAuthorization.unbound')}) }}</small>
          </label>
          <div class="config-field">
            <label for="mgr-cpa-key-input" class="config-field-label">{{ $t('config.accountAuthorization.managementKey') }}</label>
            <div class="keybar">
              <input id="mgr-cpa-key-input" v-model.trim="mgrCPAKeyInput" :type="mgrCPAKeyVisible ? 'text' : 'password'"
                     autocomplete="new-password" :placeholder="$t('config.accountAuthorization.keyPlaceholder')"
                     :disabled="mgrSaving || !mgrConfigLoaded"/>
              <button type="button" class="btn" @click="mgrCPAKeyVisible = !mgrCPAKeyVisible"
                      :disabled="mgrSaving || !mgrConfigLoaded">
                {{ mgrCPAKeyVisible ? $t('common.hide') : $t('common.show') }}
              </button>
              <button type="button" class="btn" @click="mgrCPAKeyInput = ''; mgrCPAKeyVisible = false"
                      :disabled="mgrSaving || !mgrCPAKeyInput">{{ $t('common.clear') }}
              </button>
            </div>
            <small class="muted">{{ (mgrHasBoundKey && mgrBoundCPABase) ? $t('config.accountAuthorization.bound') : $t('config.accountAuthorization.unbound') }}</small>
          </div>
        </div>
        <p class="muted small-text" style="margin-top:8px">{{ $t('config.accountAuthorization.description') }}</p>
      </DataCard>

      <DataCard :title="$t('config.runtime.title')" :subtitle="$t('config.runtime.subtitle')">
        <div class="config-meta-grid">
          <div><span>{{ $t('config.runtime.source') }}</span><strong>{{ mgrConfigSourceLabel }}</strong></div>
          <div><span>{{ $t('config.runtime.dataDir') }}</span><strong>{{ mgrLoadedConfig?.dataDir || '—' }}</strong></div>
          <div><span>{{ $t('config.runtime.queueCapacity') }}</span><strong>{{ mgrLoadedConfig?.collector?.queueCapacity ?? '—' }}</strong></div>
          <div><span>{{ $t('config.runtime.batchSize') }}</span><strong>{{ mgrLoadedConfig?.collector?.batchSize ?? '—' }}</strong></div>
        </div>
        <p class="muted small-text" style="margin-top:8px">{{ $t('config.runtime.description') }}</p>
      </DataCard>

      <div class="config-save-block">
        <p v-if="!mgrConfigLoaded && resolvedCPAKey" class="muted small-text">{{ $t('config.save.loading') }}</p>
        <p v-else-if="mgrConfigLoaded && !mgrDirty" class="muted small-text">{{ $t('config.save.clean') }}</p>
        <p v-if="configSaveMessage" class="notice config-save-ok">{{ configSaveMessage }}</p>
        <div class="config-actions-bar">
          <button class="btn primary" @click="saveManagerConfig" :disabled="mgrSaving || !mgrConfigLoaded || !mgrDirty">
            {{ mgrSaving ? $t('common.loading') : $t('config.save.savePlugin') }}
          </button>
          <button class="btn" @click="loadConfig" :disabled="mgrSaving || !resolvedCPAKey">{{ $t('config.save.reload') }}</button>
        </div>
      </div>
    </section>

    <section class="panel" v-if="activeTab === 'model-prices'">
      <ModelPricesView ref="modelPricesView" :ready="!!resolvedCPAKey" :proxy-call="proxyCall"/>
    </section>
    <section class="panel" v-if="showAccountActionsTab && activeTab === 'account-actions'">
      <AccountActionsView ref="accountActionsView" :ready="!!resolvedCPAKey" :proxy-call="proxyCall"/>
    </section>
    <section class="panel" v-if="activeTab === 'window-keeper'">
      <WindowKeeperView ref="windowKeeperView" :ready="!!resolvedCPAKey" :proxy-call="proxyCall"/>
    </section>
  </main>
</template>

<script setup>
import {computed, nextTick, onBeforeUnmount, onMounted, provide, reactive, ref, watch} from 'vue';
import {useI18n} from 'vue-i18n';
import DataCard from './components/DataCard.vue';
import MonitoringView from './components/MonitoringView.vue';
import DashboardView from './components/DashboardView.vue';
import ModelPricesView from './components/ModelPricesView.vue';
import AccountActionsView from './components/AccountActionsView.vue';
import InspectionView from './components/InspectionView.vue';
import WindowKeeperView from './components/WindowKeeperView.vue';
import CredentialsTab from './components/credentials/CredentialsTab.vue';
import {isAccountOpsTabVisible} from './features.js';

import {EVENTS_WAIT, formatHealthText, HEALTH, LEGACY_SESSION_KEY, PROXY, readCPAAuthStoreKey, SESSION_KEY} from './utils/data.js';
import {createLiveEventBus, LIVE_EVENTS_KEY} from './utils/liveEvents.js';
import {DEFAULT_CPA_MANAGEMENT_BASE_URL, buildManagerConfigSaveBody} from './utils/managerConfigSave.js';
import {destroyThemeBridge, initThemeBridge} from './themeBridge.js';
import {
  clearManualLocaleOverride,
  destroyLocaleBridge,
  localeModeRef,
  localeRef,
  setManualLocale,
} from './localeBridge.js';

initThemeBridge();

const {t} = useI18n();
const localeKeys = {en: 'language.English', 'zh-CN': 'language.zhCN', 'zh-TW': 'language.zhTW', ru: 'language.Russian'};
const mastersAutoBan = ref(false);
const mastersInspection = ref(false);
const mastersSaving = ref(false);
const mastersMessageKey = ref('');
const mastersError = ref('');
const mastersMessage = computed(() => mastersMessageKey.value ? t(mastersMessageKey.value) : '');
const accountOpsMasters = computed(() => ({
  autoBan: mastersAutoBan.value,
  inspection: mastersInspection.value,
}));
const showAccountActionsTab = computed(() => isAccountOpsTabVisible('account-actions', accountOpsMasters.value));
const showInspectionTab = computed(() => isAccountOpsTabVisible('inspection', accountOpsMasters.value));
const allTabs = computed(() => [
  {key: 'dashboard', label: t('tabs.dashboard')},
  {key: 'monitoring', label: t('tabs.monitoring')},
  {key: 'credentials', label: t('tabs.credentials')},
  {key: 'model-prices', label: t('tabs.modelPrices')},
  ...(showAccountActionsTab.value ? [{key: 'account-actions', label: t('tabs.accountActions')}] : []),
  ...(showInspectionTab.value ? [{key: 'inspection', label: t('tabs.inspection')}] : []),
  {key: 'window-keeper', label: t('tabs.windowKeeper')},
  {key: 'config', label: t('tabs.config')},
]);
const tabs = computed(() => allTabs.value);
const activeTab = ref('dashboard');
const languageSelection = computed({
  get: () => localeModeRef.value === 'follow' ? 'follow' : localeRef.value,
  set: (value) => {
    if (value === 'follow') clearManualLocaleOverride();
    else setManualLocale(value);
  },
});
const currentLanguageLabel = computed(() => t(localeKeys[localeRef.value] || 'language.English'));
const languageStatus = computed(() => localeModeRef.value === 'follow'
  ? t('language.following')
  : t('language.effective', {language: currentLanguageLabel.value}));
const loading = ref(false);
const health = reactive({state: '', text: t('auth.notChecked'), messageKey: 'auth.notChecked', response: null});
const initialStoredKey = (sessionStorage.getItem(SESSION_KEY) || '').trim();
const cpaKeyInput = ref(initialStoredKey);
const savedCPAKey = ref(initialStoredKey);
const authVersion = ref(0);
let healthSeq = 0;
let configSeq = 0;
let refreshSeq = 0;
const errors = reactive({});
const configData = ref(null);
const dashboardView = ref(null);
const monitoringView = ref(null);
const credentialsView = ref(null);
const modelPricesView = ref(null);
const accountActionsView = ref(null);
const inspectionView = ref(null);
const windowKeeperView = ref(null);

// Local runtime config state
const mgrSaving = ref(false);
const mgrCPABaseInput = ref('');
const mgrCPAKeyInput = ref('');
const mgrCPAKeyVisible = ref(false);
const mgrMonitoringEnabled = ref(true);
const mgrBoundCPABase = ref('');
const mgrHasBoundKey = ref(false);
const mgrConfigSource = ref('');
const mgrLoadedConfig = ref(null);
const mgrConfigLoaded = ref(false);
const configSaveMessageKey = ref('');
const configSaveMessage = computed(() => configSaveMessageKey.value ? t(configSaveMessageKey.value) : '');

const mgrConfigSourceLabel = computed(() => {
  if (mgrConfigSource.value === 'plugin') return t('config.runtime.localRuntime');
  if (mgrConfigSource.value === 'env') return t('config.runtime.environment');
  if (mgrConfigSource.value === 'db') return t('config.runtime.database');
  return mgrConfigLoaded.value ? t('config.runtime.localRuntime') : t('config.runtime.notLoaded');
});
const mgrDirty = computed(() => {
  if (!mgrConfigLoaded.value) return false;
  const c = mgrLoadedConfig.value || {};
  const conn = c.cpaConnection || {};
  const col = c.collector || {};
  if (mgrCPABaseInput.value !== (conn.cpaBaseUrl || '')) return true;
  if (mgrCPAKeyInput.value.trim()) return true;
  return mgrMonitoringEnabled.value !== (col.enabled !== false);
});

const resolvedCPAKey = computed(() => {
  void authVersion.value;
  const saved = (savedCPAKey.value || '').trim();
  if (saved) return saved;
  const session = (sessionStorage.getItem(SESSION_KEY) || '').trim();
  if (session) return session;
  const store = readCPAAuthStoreKey();
  if (store) return store;
  return (sessionStorage.getItem(LEGACY_SESSION_KEY) || '').trim();
});
const authNotice = computed(() => resolvedCPAKey.value ? '' : t('auth.notice'));
const activeError = computed(() => errors[activeTab.value] || '');

const liveEvents = createLiveEventBus({
  endpoint: EVENTS_WAIT,
  getHeaders: () => authHeaders(false),
  timeoutSeconds: 20,
});
provide(LIVE_EVENTS_KEY, liveEvents);
let stopConfigLiveSub = null;

function authHeaders(json = true) {
  const headers = json ? {
    'Content-Type': 'application/json',
    'Accept': 'application/json'
  } : {'Accept': 'application/json'};
  const key = resolvedCPAKey.value;
  if (!key) return headers;
  const clean = key.replace(/^Bearer\s+/i, '');
  headers.Authorization = 'Bearer ' + clean;
  headers['X-Management-Key'] = clean;
  return headers;
}

async function readJSONResponse(res) {
  const text = await res.text();
  if (!text) return null;
  try {
    return JSON.parse(text);
  } catch {
    return text;
  }
}

function formatError(status, body) {
  if (body && typeof body === 'object') {
    const code = body.code ? `[${body.code}] ` : '';
    const msg = body.error || body.message || body.msg || '';
    if (msg) {
      const message = code + msg;
      if (status === 401) return t('errors.authentication', {message});
      if (status === 403) return t('errors.forbidden', {message});
      if (status === 409) return t('errors.conflict', {message});
      return message;
    }
  }
  if (typeof body === 'string' && body.trim()) return body.trim();
  if (status === 401) return t('errors.authenticationHint');
  if (status === 403) return t('errors.forbiddenHint');
  return t('errors.http', {status});
}

async function proxyCall(payloadOrMethod, maybePath, maybeQuery, maybeBody) {
  if (!resolvedCPAKey.value) throw new Error(t('errors.missingManagementKey'));
  let payload;
  if (typeof payloadOrMethod === 'string') {
    payload = {
      method: payloadOrMethod,
      path: maybePath,
      query: typeof maybeQuery === 'string' ? maybeQuery : '',
      body: maybeBody !== undefined ? maybeBody : (typeof maybeQuery === 'object' && maybeQuery !== null ? maybeQuery : undefined),
    };
  } else {
    payload = payloadOrMethod;
  }
  const res = await fetch(PROXY, {method: 'POST', headers: authHeaders(true), body: JSON.stringify(payload)});
  const body = await readJSONResponse(res);
  if (!res.ok) throw new Error(formatError(res.status, body));
  return body;
}

async function fetchHostConfig() {
  if (!resolvedCPAKey.value) return null;
  try {
    const v8Res = await fetch('/v8/management/config/api-keys', { headers: authHeaders(false) });
    if (v8Res.ok) {
      const v8Body = await readJSONResponse(v8Res);
      if (v8Body && typeof v8Body === 'object') {
        return { 'api-keys': v8Body };
      }
    }
  } catch {
    // Fall back to legacy /v0/management/config below.
  }
  try {
    const res = await fetch('/v0/management/config', { headers: authHeaders(false) });
    if (!res.ok) return null;
    const body = await readJSONResponse(res);
    return body && typeof body === 'object' ? body : null;
  } catch {
    return null;
  }
}

async function checkHealth() {
  const seq = ++healthSeq;
  if (!resolvedCPAKey.value) {
    health.state = 'err';
    health.response = null;
    health.messageKey = 'auth.missingKey';
    health.text = t(health.messageKey);
    return;
  }
  health.state = '';
  health.response = null;
  health.messageKey = 'common.loading';
  health.text = t(health.messageKey);
  try {
    const res = await fetch(HEALTH, {headers: authHeaders(false)});
    const body = await readJSONResponse(res);
    if (seq !== healthSeq) return;
    health.response = {status: res.status, body, ok: Boolean(res.ok && body?.ok)};
    health.messageKey = '';
    if (health.response.ok) {
      health.state = 'ok';
      health.text = formatHealthText(body);
      if (body?.revision?.seq) liveEvents.setRevision(body.revision.seq);
    } else {
      health.state = 'err';
      health.text = formatError(res.status, body) || formatHealthText(body);
    }
  } catch (e) {
    if (seq !== healthSeq) return;
    health.state = 'err';
    health.response = null;
    health.messageKey = 'auth.checkFailed';
    health.text = e.message || t(health.messageKey);
  }
}

function fallbackVisibleTab() {
  return 'dashboard';
}

async function selectTab(tab) {
  const target = isAccountOpsTabVisible(tab, accountOpsMasters.value) ? tab : fallbackVisibleTab();
  const wasSame = activeTab.value === target;
  activeTab.value = target;
  await nextTick();
  // Newly mounted tabs fetch in their own onMounted(); only trigger explicit
  // refresh when re-selecting the already active tab or entering Config.
  if (wasSame || target === 'config') {
    refreshActive();
  }
}

function openInspectionTab() {
  if (!showInspectionTab.value) return;
  selectTab('inspection');
}

async function refreshActive() {
  await nextTick();
  const targetTab = activeTab.value;
  const seq = ++refreshSeq;
  loading.value = true;
  errors[targetTab] = '';
  try {
    if (targetTab === 'dashboard') await (dashboardView.value ? dashboardView.value.refresh(true) : Promise.resolve());
    if (targetTab === 'monitoring') await (monitoringView.value ? monitoringView.value.refresh(true) : Promise.resolve());
    if (targetTab === 'credentials') await (credentialsView.value ? credentialsView.value.refresh() : Promise.resolve());
    if (targetTab === 'inspection') await (inspectionView.value ? inspectionView.value.refresh(true) : Promise.resolve());
    if (targetTab === 'config') await loadConfig();
    if (targetTab === 'model-prices') await (modelPricesView.value ? modelPricesView.value.refresh(true) : Promise.resolve());
    if (targetTab === 'account-actions') await (accountActionsView.value ? accountActionsView.value.refresh(true) : Promise.resolve());
    if (targetTab === 'window-keeper') await (windowKeeperView.value ? windowKeeperView.value.refresh(true) : Promise.resolve());
  } catch (e) {
    if (seq === refreshSeq) errors[targetTab] = e.message || String(e);
  } finally {
    if (seq === refreshSeq && activeTab.value === targetTab) {
      loading.value = false;
    }
  }
}

async function loadConfig() {
  if (!resolvedCPAKey.value) return;
  const seq = ++configSeq;
  mgrConfigLoaded.value = false;
  configSaveMessageKey.value = '';
  const resp = await proxyCall({method: 'GET', path: '/usage-service/config'});
  if (seq !== configSeq) return;
  configData.value = resp;
  const cfg = resp?.config || resp || {};
  mgrLoadedConfig.value = cfg;
  mgrConfigSource.value = resp?.source || 'plugin';
  mgrCPABaseInput.value = cfg.cpaConnection?.cpaBaseUrl || '';
  mgrBoundCPABase.value = cfg.cpaConnection?.cpaBaseUrl || '';
  mgrHasBoundKey.value = Boolean(
    cfg.cpaConnection?.hasManagementKey ?? cfg.cpaConnection?.managementKey,
  );
  mgrCPAKeyInput.value = '';
  mgrCPAKeyVisible.value = false;
  mgrMonitoringEnabled.value = cfg.collector?.enabled !== false;
  applyMastersFromConfig(cfg.legacyAccountOpsMasters);
  mgrConfigLoaded.value = true;
}

function applyMastersFromConfig(masters) {
  const m = masters || {};
  mastersAutoBan.value = Boolean(m.autoBan);
  mastersInspection.value = Boolean(m.inspection);
  // If current tab just became hidden, fall back.
  if (!isAccountOpsTabVisible(activeTab.value, {autoBan: mastersAutoBan.value, inspection: mastersInspection.value})) {
    activeTab.value = fallbackVisibleTab();
  }
}

async function loadMasters() {
  if (!resolvedCPAKey.value) return;
  try {
    const resp = await proxyCall({method: 'GET', path: '/v0/management/legacy-account-ops/masters'});
    applyMastersFromConfig(resp?.masters || resp);
  } catch (e) {
    // Non-fatal on first paint; config tab reload will retry.
    mastersError.value = e.message || String(e);
  }
}

async function toggleMaster(which) {
  if (!resolvedCPAKey.value || mastersSaving.value) return;
  const next = {
    autoBan: mastersAutoBan.value,
    inspection: mastersInspection.value,
  };
  if (which === 'autoBan') next.autoBan = !next.autoBan;
  if (which === 'inspection') next.inspection = !next.inspection;
  mastersSaving.value = true;
  mastersError.value = '';
  mastersMessageKey.value = '';
  try {
    const resp = await proxyCall({
      method: 'PUT',
      path: '/v0/management/legacy-account-ops/masters',
      body: next,
    });
    applyMastersFromConfig(resp?.masters || next);
    mastersMessageKey.value = 'config.legacyAccountOps.saved';
  } catch (e) {
    mastersError.value = e.message || String(e);
  } finally {
    mastersSaving.value = false;
  }
}

async function saveManagerConfig() {
  if (!mgrConfigLoaded.value) {
    errors.config = t('config.save.notLoaded');
    return;
  }
  if (!mgrDirty.value) return;
  mgrSaving.value = true;
  errors.config = '';
  configSaveMessageKey.value = '';
  try {
    // Prefer defaulting empty Base URL when a management key is present (same as windowkeeper).
    const keyEntered = (mgrCPAKeyInput.value || '').trim();
    if (!(mgrCPABaseInput.value || '').trim() && (keyEntered || mgrHasBoundKey.value)) {
      mgrCPABaseInput.value = DEFAULT_CPA_MANAGEMENT_BASE_URL;
    }
    const body = buildManagerConfigSaveBody({
      currentConfig: mgrLoadedConfig.value || {},
      cpaBaseURL: mgrCPABaseInput.value,
      managementKey: mgrCPAKeyInput.value,
      monitoringEnabled: mgrMonitoringEnabled.value,
    });
    // Local runtime expects outer {"config": ...}; only dirty sections are included.
    await proxyCall({method: 'PUT', path: '/usage-service/config', body});
    await loadConfig();
    configSaveMessageKey.value = 'config.save.saved';
    checkHealth();
  } catch (e) {
    errors.config = e.message || String(e);
  } finally {
    mgrSaving.value = false;
  }
}

function saveCPAKey() {
  const key = (cpaKeyInput.value || '').trim().replace(/^Bearer\s+/i, '');
  if (key) {
    sessionStorage.setItem(SESSION_KEY, key);
  } else {
    sessionStorage.removeItem(SESSION_KEY);
  }
  cpaKeyInput.value = key;
  savedCPAKey.value = key;
  authVersion.value += 1;
  checkHealth();
  loadMasters();
  refreshActive();
}

function clearCPAKey() {
  cpaKeyInput.value = '';
  savedCPAKey.value = '';
  sessionStorage.removeItem(SESSION_KEY);
  sessionStorage.removeItem(LEGACY_SESSION_KEY);
  authVersion.value += 1;
  health.state = '';
  health.response = null;
  health.messageKey = 'auth.notChecked';
  health.text = t(health.messageKey);
}

async function handleOpenMonitoring(event) {
  const payload = event?.detail || null;
  const wasMonitoring = activeTab.value === 'monitoring';
  activeTab.value = 'monitoring';
  await nextTick();
  if (wasMonitoring && monitoringView.value?.consumePendingMonitoringFilter) {
    monitoringView.value.consumePendingMonitoringFilter(payload);
  }
}

function handleOpenTab(event) {
  const tab = event?.detail?.tab;
  if (!tab) return;
  selectTab(isAccountOpsTabVisible(tab, accountOpsMasters.value) ? tab : fallbackVisibleTab());
}

function passVerticalWheelToPage(event) {
  if (event.ctrlKey || event.defaultPrevented) return;
  if (event.target?.closest?.('.modal-dialog, .drawer')) return;
  const scroller = event.target?.closest?.('.table-wrap, .heatmap-grid-wrap, .run-history-list, .log-list, .history-list, .failure-list');
  if (!scroller) return;
  const dy = event.deltaY;
  const dx = event.deltaX;
  if (Math.abs(dy) <= Math.abs(dx)) return;
  const canScrollY = scroller.scrollHeight - scroller.clientHeight > 1;
  const atTop = scroller.scrollTop <= 0;
  const atBottom = scroller.scrollTop + scroller.clientHeight >= scroller.scrollHeight - 1;
  if (canScrollY && ((dy < 0 && !atTop) || (dy > 0 && !atBottom))) return;
  const page = document.scrollingElement || document.documentElement;
  const pageAtTop = page.scrollTop <= 0;
  const pageAtBottom = page.scrollTop + page.clientHeight >= page.scrollHeight - 1;
  if ((dy < 0 && pageAtTop) || (dy > 0 && pageAtBottom)) return;
  page.scrollTop += dy;
  event.preventDefault();
}

function handleStorageAuthSync() {
  authVersion.value += 1;
}

function handleVisibilitySync() {
  liveEvents.handleVisibilityChange();
}

function handlePageHideSync() {
  liveEvents.stop();
}

watch(resolvedCPAKey, (key) => {
  if (key) {
    liveEvents.start();
  } else {
    liveEvents.stop();
  }
}, {immediate: true});

watch(localeRef, () => {
  if (health.response) {
    health.text = health.response.ok
      ? formatHealthText(health.response.body)
      : formatError(health.response.status, health.response.body) || formatHealthText(health.response.body);
  } else if (health.messageKey) {
    health.text = t(health.messageKey);
  }
});

onMounted(() => {
  checkHealth();
  loadMasters();
  if (activeTab.value === 'config') refreshActive();
  stopConfigLiveSub = liveEvents.subscribe(['config'], () => {
    if (resolvedCPAKey.value) loadMasters();
  });
  if (resolvedCPAKey.value) liveEvents.start();
  window.addEventListener('cpa-manager-plus:open-monitoring', handleOpenMonitoring);
  window.addEventListener('cpa-manager-plus:open-tab', handleOpenTab);
  window.addEventListener('storage', handleStorageAuthSync);
  window.addEventListener('pagehide', handlePageHideSync);
  window.addEventListener('beforeunload', handlePageHideSync);
  document.addEventListener('visibilitychange', handleVisibilitySync);
  document.addEventListener('wheel', passVerticalWheelToPage, {passive: false, capture: true});
});
onBeforeUnmount(() => {
  if (stopConfigLiveSub) {
    stopConfigLiveSub();
    stopConfigLiveSub = null;
  }
  liveEvents.stop();
  window.removeEventListener('cpa-manager-plus:open-monitoring', handleOpenMonitoring);
  window.removeEventListener('cpa-manager-plus:open-tab', handleOpenTab);
  window.removeEventListener('storage', handleStorageAuthSync);
  window.removeEventListener('pagehide', handlePageHideSync);
  window.removeEventListener('beforeunload', handlePageHideSync);
  document.removeEventListener('visibilitychange', handleVisibilitySync);
  document.removeEventListener('wheel', passVerticalWheelToPage, {capture: true});
  destroyThemeBridge();
  destroyLocaleBridge();
});
</script>
