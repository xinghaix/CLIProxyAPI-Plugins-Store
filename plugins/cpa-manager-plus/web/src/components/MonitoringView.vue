<template>
  <section class="monitoring-page">
    <div class="card filter-card monitoring-filterbar">
      <div class="filterbar-title">
        <div class="eyebrow">{{ t('monitoring.eyebrow') }}</div>
        <h2>{{ t('monitoring.title') }}</h2>
      </div>
      <div class="filterbar-controls primary-filters">
        <select v-model="timeRange" class="control compact">
          <option value="today">{{ t('monitoring.timeRange.today') }}</option>
          <option value="7d">{{ t('monitoring.timeRange.d7') }}</option>
          <option value="14d">{{ t('monitoring.timeRange.d14') }}</option>
          <option value="30d">{{ t('monitoring.timeRange.d30') }}</option>
          <option value="all">{{ t('monitoring.timeRange.all') }}</option>
          <option value="custom">{{ t('monitoring.timeRange.custom') }}</option>
        </select>
        <select v-model="liveRefreshMode" class="control compact">
          <option value="live">{{ t('monitoring.autoRefresh.live') }}</option>
          <option value="off">{{ t('monitoring.autoRefresh.off') }}</option>
        </select>
        <input v-model.trim="searchQuery" class="control wide"
               :placeholder="t('monitoring.searchPlaceholder')" @keyup.enter="eventPage = 1; refresh(true)"/>
      </div>
      <div class="filterbar-actions">
        <button class="btn primary" @click="refresh(true)" :disabled="loading || !ready">{{
            loading ? t('common.loading') : t('common.refresh')
          }}
        </button>
        <button class="btn" @click="exportEventsCsv" :disabled="!eventRows.length">{{ t('monitoring.exportCsv') }}</button>
        <button class="btn" @click="resetFilters">{{ t('monitoring.reset') }}</button>
      </div>
      <div class="filterbar-controls secondary-filters">
        <select v-model="filters.status" class="control compact">
          <option value="all">{{ t('monitoring.filters.allStatuses') }}</option>
          <option value="success">{{ t('monitoring.filters.successOnly') }}</option>
          <option value="failed">{{ t('monitoring.filters.failedOnly') }}</option>
        </select>
        <select v-model="filters.provider" class="control compact">
          <option value="all">{{ t('monitoring.filters.allProviders') }}</option>
          <option v-for="item in optionProviders" :key="item" :value="item">{{ item }}</option>
        </select>
        <select v-model="filters.model" class="control compact">
          <option value="all">{{ t('monitoring.filters.allModels') }}</option>
          <option v-for="item in optionModels" :key="item" :value="item">{{ item }}</option>
        </select>
        <select v-model="filters.account" class="control compact">
          <option value="all">{{ t('monitoring.filters.allAccounts') }}</option>
          <option v-for="item in optionAccounts" :key="item.value" :value="item.value">{{ item.label }}</option>
        </select>
        <select v-model="filters.apiKeyHash" class="control compact">
          <option value="all">{{ t('monitoring.filters.allApiKeys') }}</option>
          <option v-for="item in optionApiKeys" :key="item.value" :value="item.value">{{ item.label }}</option>
        </select>
      </div>
    </div>

    <div v-if="timeRange === 'custom'" class="card filter-card custom-range-bar">
      <label>{{ t('monitoring.customStart') }} <input v-model="customStart" type="datetime-local" class="control"/></label>
      <label>{{ t('monitoring.customEnd') }} <input v-model="customEnd" type="datetime-local" class="control"/></label>
      <button class="btn" @click="eventPage = 1; refresh(true)">{{ t('common.apply') }}</button>
    </div>

    <section v-if="error" class="notice error">{{ error }}</section>
    <section v-if="!ready" class="notice">{{ t('monitoring.missingKey') }}</section>

    <MetricGrid :cards="summaryCards"/>

    <div class="monitor-tabs card">
      <div class="monitor-tabs-list">
        <button v-for="tab in dataTabs" :key="tab.key" :class="['tab', {active: activeDataTab === tab.key}]"
                @click="activeDataTab = tab.key">{{ tab.label }} <span>{{ tab.count }}</span></button>
      </div>
      <div class="monitor-tabs-right">
        <span v-if="activeMonitorNote" class="monitor-tabs-note">{{ activeMonitorNote }}</span>
        <div
          v-if="activeDataTab === 'events' || activeDataTab === 'accounts'"
          class="mobile-view-toggle"
          role="group"
          :aria-label="t('monitoring.mobileView.ariaLabel')"
        >
          <button
            type="button"
            :class="['mobile-view-btn', { active: mobileViewMode === 'list' }]"
            :aria-pressed="mobileViewMode === 'list'"
            @click="setMobileViewMode('list')"
          >{{ t('monitoring.mobileView.list') }}</button>
          <button
            type="button"
            :class="['mobile-view-btn', { active: mobileViewMode === 'card' }]"
            :aria-pressed="mobileViewMode === 'card'"
            @click="setMobileViewMode('card')"
          >{{ t('monitoring.mobileView.card') }}</button>
        </div>
      </div>
    </div>
    <DataCard v-if="activeDataTab === 'events'">
      <div class="table-wrap monitor-table event-stream-table" :class="{ 'hide-on-mobile-cards': mobileViewMode === 'card' }">
        <table>
          <colgroup>
            <col class="col-ev-time" />
            <col class="col-ev-source" />
            <col class="col-ev-model" />
            <col class="col-ev-effort" />
            <col class="col-ev-status" />
            <col class="col-ev-rate" />
            <col class="col-ev-latency" />
            <col class="col-ev-tps" />
            <col class="col-ev-usage" />
            <col class="col-ev-cache" />
            <col class="col-ev-cost" />
          </colgroup>
          <thead>
          <tr>
            <th :title="t('monitoring.eventHints.timeHeader')">{{ t('monitoring.eventColumns.time') }}</th>
            <th :title="t('monitoring.eventHints.sourceHeader')">{{ t('monitoring.eventColumns.sourceApiKey') }}</th>
            <th :title="t('monitoring.eventHints.modelHeader')">{{ t('monitoring.eventColumns.model') }}</th>
            <th :title="t('monitoring.eventHints.effortHeader')">{{ t('monitoring.eventColumns.effort') }}</th>
            <th :title="t('monitoring.eventHints.statusHeader')">{{ t('monitoring.eventColumns.requestStatus') }}</th>
            <th :title="t('monitoring.eventHints.healthHeader')">{{ t('monitoring.eventColumns.health') }}</th>
            <th :title="t('monitoring.eventHints.latencyHeader')">{{ t('monitoring.eventColumns.latency') }}</th>
            <th :title="t('monitoring.eventHints.tpsHeader')">{{ t('monitoring.eventColumns.tps') }}</th>
            <th :title="t('monitoring.eventHints.usageHeader')">{{ t('monitoring.eventColumns.usage') }}</th>
            <th :title="t('monitoring.eventHints.cacheHeader')">{{ t('monitoring.eventColumns.cache') }}</th>
            <th :title="t('monitoring.eventHints.costHeader')">{{ t('monitoring.eventColumns.cost') }}</th>
          </tr>
          </thead>
          <tbody>
          <tr v-for="row in pagedEvents" :key="row.id" @click="selectedEvent = row.raw" class="clickable">
            <td class="event-time-cell" :title="t('monitoring.eventHints.timeHeader')">
              <div>{{ formatDate(row.timestampMs) }}</div>
              <div>{{ formatTime(row.timestampMs) }}</div>
            </td>
            <td class="event-source-cell" :title="t('monitoring.eventHints.sourceHeader')">
              <template v-if="row.isOAuth">
                <div class="event-source-identity">
                  <strong v-if="row.sourceIsApiKey" class="sensitive-value">
                    <span class="source-primary-text" :title="isEventKeyExpanded(row, 'source') ? row.sourceName : eventApiKeyDisplay(row.sourceName, false)">
                      {{ eventApiKeyDisplay(row.sourceName, isEventKeyExpanded(row, 'source')) }}
                    </span>
                    <button
                      type="button"
                      class="sensitive-value-toggle"
                      :aria-expanded="isEventKeyExpanded(row, 'source')"
                      :aria-label="isEventKeyExpanded(row, 'source') ? t('monitoring.labels.collapseApiKey') : t('monitoring.labels.expandApiKey')"
                      @click.stop="toggleEventKey(row, 'source')"
                    >{{ isEventKeyExpanded(row, 'source') ? t('monitoring.labels.collapse') : t('monitoring.labels.expand') }}</button>
                  </strong>
                  <strong v-else class="source-primary-text" :title="row.sourceName">{{ row.sourceName }}</strong>
                </div>
                <div class="source-meta-line">
                  <span v-if="row.providerChip.tag" :class="['provider-chip', row.providerChip.chip]">{{ row.providerChip.tag }}</span>
                  <template v-if="row.supportsQuota">
                    <button
                      v-if="row.quotaCapsule"
                      type="button"
                      class="q-fused-capsule"
                      :class="[row.quotaCapsule.capsuleTone ? `tone-${row.quotaCapsule.capsuleTone}` : '', { 'is-compact': isCompactViewport }]"
                      :title="`${row.quotaCapsule.tooltip} · ${t('monitoring.quotaDrawer.clickToOpen')}`"
                      :aria-label="t('monitoring.quotaDrawer.openAria', { name: row.sourceName })"
                      @click.stop="openOAuthQuotaDrawer(row.raw, { fromEvent: row.raw })"
                    >
                      <span
                        v-for="seg in row.quotaCapsule.segments"
                        :key="seg.key"
                        class="q-seg"
                        :class="seg.tone ? `seg-${seg.tone}` : ''"
                      >
                        <span class="q-seg-lbl">{{ seg.displayLabel }}</span>
                        <span class="q-seg-pct">{{ seg.remainingPercent }}%</span>
                        <span class="q-seg-bar" aria-hidden="true"><i :style="{ width: `${seg.barWidth}%` }"></i></span>
                      </span>
                      <span
                        v-if="row.quotaCapsule.hiddenCount > 0"
                        class="q-seg-more"
                        :class="row.quotaCapsule.hiddenTone ? `more-${row.quotaCapsule.hiddenTone}` : ''"
                      >+{{ row.quotaCapsule.hiddenCount }}</span>
                    </button>
                    <button
                      v-else
                      type="button"
                      class="quota-trigger-pill"
                      :title="t('monitoring.quotaDrawer.clickToProbe')"
                      :aria-label="t('monitoring.quotaDrawer.openAria', { name: row.sourceName })"
                      @click.stop="openOAuthQuotaDrawer(row.raw, { fromEvent: row.raw })"
                    >
                      <svg class="quota-trigger-icon" width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                        <path d="M12 14l4-4"/><path d="M3.34 19a10 10 0 1 1 17.32 0"/>
                      </svg>
                      <span>{{ t('monitoring.quotaDrawer.shortTrigger') }}</span>
                    </button>
                  </template>
                </div>
              </template>
              <template v-else>
                <div class="event-source-identity">
                  <strong v-if="row.apiKeyDisplay.showExpand" class="sensitive-value">
                    <span class="source-primary-text is-mono" :title="row.apiKeyDisplay.fullTitle">{{ row.apiKeyDisplay.primary }}</span>
                    <button
                      type="button"
                      class="sensitive-value-toggle"
                      :aria-expanded="isEventKeyExpanded(row, 'source')"
                      :aria-label="isEventKeyExpanded(row, 'source') ? t('monitoring.labels.collapseApiKey') : t('monitoring.labels.expandApiKey')"
                      @click.stop="toggleEventKey(row, 'source')"
                    >{{ isEventKeyExpanded(row, 'source') ? t('monitoring.labels.collapse') : t('monitoring.labels.expand') }}</button>
                  </strong>
                  <strong v-else class="source-primary-text" :class="{ 'is-mono': row.apiKeyDisplay.isKeyFallback }" :title="row.apiKeyDisplay.fullTitle">{{ row.apiKeyDisplay.primary }}</strong>
                </div>
                <div v-if="row.providerChip.tag || row.apiKeyDisplay.secondary" class="source-meta-line">
                  <span v-if="row.providerChip.tag" :class="['provider-chip', row.providerChip.chip]">{{ row.providerChip.tag }}</span>
                  <span v-if="row.apiKeyDisplay.secondary" class="source-endpoint-text" :title="row.resolvedBaseUrl || row.apiKeyDisplay.secondary">{{ row.apiKeyDisplay.secondary }}</span>
                  <span v-else-if="row.providerChip.showName && row.providerChip.name.toLowerCase() !== row.apiKeyDisplay.primary.toLowerCase()" class="provider-chip-name">{{ row.providerChip.name }}</span>
                </div>
              </template>
            </td>
            <td class="event-model-cell">
              <button
                v-if="row.hasModelDetails"
                type="button"
                class="event-model-route"
                :class="{ 'has-response-mismatch': row.responseModelMismatch }"
                :title="row.model"
                :aria-label="row.hints.model"
                :aria-expanded="modelRouteTooltip.visible && modelRouteTooltip.row?.id === row.id"
                :aria-describedby="modelRouteTooltip.visible && modelRouteTooltip.row?.id === row.id ? 'event-model-tooltip' : undefined"
                @keydown.esc.stop="hideModelRouteTooltip(true)"
                @click.stop="toggleModelRouteTooltip($event, row)"
                @mouseenter="showModelRouteTooltip($event, row)"
                @mouseleave="hideModelRouteTooltip"
              >
                <span class="event-model-name">{{ row.model }}</span>
                <span class="event-model-route-icon" aria-hidden="true">
                  <svg viewBox="2 3 10.2 10" width="13" height="13" fill="none">
                    <path d="M2.5 3.5h4.2c2.3 0 2.3 3.5 0 3.5H7M11.5 10.5H7.3c-2.3 0-2.3-3.5 0-3.5H7" stroke="currentColor" stroke-width="1.2" stroke-linecap="round"/>
                    <path d="M9.7 8.7 11.5 10.5 9.7 12.3" stroke="currentColor" stroke-width="1.2" stroke-linecap="round" stroke-linejoin="round"/>
                  </svg>
                </span>
              </button>
              <span v-else class="event-model-name" :title="row.model">{{ row.model }}</span>
            </td>
            <td class="event-effort-cell" :title="row.hints.model">
              <div><span class="event-metric-label">{{ t('monitoring.eventMeta.intensityLabel') }}</span> {{ row.intensityDisplay }}</div>
              <div><span class="event-metric-label">{{ t('monitoring.eventMeta.tierLabel') }}</span> {{ row.tierDisplay }}</div>
            </td>
            <td class="event-status-cell" :title="row.hints.status">
              <div class="event-status-grid">
                <span
                  v-if="row.failed"
                  class="event-status-kicker bad-text failure-trigger"
                  role="button"
                  tabindex="0"
                  @click.stop="toggleFailureTooltip($event, row)"
                  @keydown.enter.stop.prevent="toggleFailureTooltip($event, row)"
                  @keydown.space.stop.prevent="toggleFailureTooltip($event, row)"
                  @keydown.esc.stop="hideFailureTooltip(true)"
                  @mouseenter="showFailureTooltip($event, row)"
                  @mouseleave="hideFailureTooltip"
                >{{ t('monitoring.labels.failed') }}</span>
                <span v-else class="event-status-kicker good-text">{{ t('monitoring.labels.success') }}</span>
                <div class="event-status-marks">
                  <span :class="['pattern-bar', row.failed ? 'bad' : 'good']"></span>
                  <span :class="['event-protocol-tag', `is-${row.protocol}`]">
                    {{ row.protocolLabel }}
                    <span v-if="row.httpStatus" class="event-protocol-code">{{ row.httpStatus }}</span>
                  </span>
                </div>
                <span class="event-status-kicker muted">{{ t('monitoring.eventMeta.recent') }}</span>
                <div class="event-status-marks">
                  <div class="recent-status" :aria-label="row.hints.status">
                    <span v-for="(success, idx) in row.recentPattern" :key="idx"
                          :class="['pattern-bar', success ? 'good' : 'bad']"></span>
                    <span v-if="!row.recentPattern.length">{{ EMPTY_VALUE }}</span>
                  </div>
                </div>
              </div>
            </td>
            <td class="event-stack-cell" :title="row.hints.health">
              <strong :class="successRateClass(row.successRate)">{{ fmtPct(row.successRate) }}</strong>
              <div class="muted small-text">{{ row.callsSub }}</div>
            </td>
            <td class="event-stack-cell" :title="row.hints.speed">
              <div :class="latencyClass(row.ttftMs)">
                <span class="event-metric-label">{{ t('monitoring.labels.firstToken') }}</span> {{ fmtSeconds(row.ttftMs) }}
              </div>
              <div :class="latencyClass(row.latencyMs)">
                <span class="event-metric-label">{{ t('monitoring.labels.elapsed') }}</span> {{ fmtSeconds(row.latencyMs) }}
              </div>
            </td>
            <td class="event-tps-cell" :title="row.hints.speed">
              <strong v-if="row.tps != null">{{ fmtTps(row.tps) }}</strong>
              <span v-else>{{ EMPTY_VALUE }}</span>
            </td>
            <td class="usage-cell" :title="row.hints.usage">
              <strong>{{ fmtCompact(row.totalTokens) }}</strong>
              <div class="muted small-text usage-breakdown">{{ row.usageText }}</div>
            </td>
            <td :title="row.hints.cost"><strong>{{ fmtCacheHitRate(row.cacheHitRate) }}</strong></td>
            <td class="event-cost-cell" :title="row.costTooltip">
              <strong>{{ row.costText }}</strong>
              <span class="cost-estimate-meta">{{ row.costMeta }}</span>
            </td>
          </tr>
          </tbody>
        </table>
      </div>
      <div v-if="mobileViewMode === 'card' && pagedEvents.length" class="mobile-cards-only mobile-event-cards">
        <article
          v-for="row in pagedEvents"
          :key="`card-${row.id}`"
          class="mobile-event-card clickable"
          @click="selectedEvent = row.raw"
        >
          <div class="mobile-card-head">
            <div class="mobile-card-identity">
              <template v-if="row.isOAuth">
                <strong class="source-primary-text">{{ row.sourceIsApiKey ? eventApiKeyDisplay(row.sourceName, isEventKeyExpanded(row, 'source')) : row.sourceName }}</strong>
                <button
                  v-if="row.sourceIsApiKey"
                  type="button"
                  class="sensitive-value-toggle"
                  @click.stop="toggleEventKey(row, 'source')"
                >{{ isEventKeyExpanded(row, 'source') ? t('monitoring.labels.collapse') : t('monitoring.labels.expand') }}</button>
              </template>
              <template v-else>
                <strong class="source-primary-text" :class="{ 'is-mono': row.apiKeyDisplay.isKeyFallback }" :title="row.apiKeyDisplay.fullTitle">{{ row.apiKeyDisplay.primary }}</strong>
                <button
                  v-if="row.apiKeyDisplay.showExpand"
                  type="button"
                  class="sensitive-value-toggle"
                  @click.stop="toggleEventKey(row, 'source')"
                >{{ isEventKeyExpanded(row, 'source') ? t('monitoring.labels.collapse') : t('monitoring.labels.expand') }}</button>
              </template>
            </div>
            <span :class="['event-protocol-tag', row.failed ? 'is-failed' : `is-${row.protocol}`]">
              {{ row.failed ? t('monitoring.labels.failed') : t('monitoring.labels.success') }}
              <span v-if="row.httpStatus" class="event-protocol-code">{{ row.httpStatus }}</span>
            </span>
          </div>
          <div class="mobile-card-meta-row">
            <div class="source-meta-line">
              <span v-if="row.providerChip.tag" :class="['provider-chip', row.providerChip.chip]">{{ row.providerChip.tag }}</span>
              <template v-if="row.supportsQuota">
                <button
                  v-if="row.quotaCapsule"
                  type="button"
                  class="q-fused-capsule"
                  :class="row.quotaCapsule.capsuleTone ? `tone-${row.quotaCapsule.capsuleTone}` : ''"
                  :title="`${row.quotaCapsule.tooltip} · ${t('monitoring.quotaDrawer.clickToOpen')}`"
                  @click.stop="openOAuthQuotaDrawer(row.raw, { fromEvent: row.raw })"
                >
                  <span
                    v-for="seg in row.quotaCapsule.segments"
                    :key="seg.key"
                    class="q-seg"
                    :class="seg.tone ? `seg-${seg.tone}` : ''"
                  >
                    <span class="q-seg-lbl">{{ seg.displayLabel }}</span>
                    <span class="q-seg-pct">{{ seg.remainingPercent }}%</span>
                    <span class="q-seg-bar" aria-hidden="true"><i :style="{ width: `${seg.barWidth}%` }"></i></span>
                  </span>
                  <span
                    v-if="row.quotaCapsule.hiddenCount > 0"
                    class="q-seg-more"
                    :class="row.quotaCapsule.hiddenTone ? `more-${row.quotaCapsule.hiddenTone}` : ''"
                  >+{{ row.quotaCapsule.hiddenCount }}</span>
                </button>
                <button
                  v-else
                  type="button"
                  class="quota-trigger-pill"
                  @click.stop="openOAuthQuotaDrawer(row.raw, { fromEvent: row.raw })"
                >
                  <svg class="quota-trigger-icon" width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                    <path d="M12 14l4-4"/><path d="M3.34 19a10 10 0 1 1 17.32 0"/>
                  </svg>
                  <span>{{ t('monitoring.quotaDrawer.shortTrigger') }}</span>
                </button>
              </template>
              <span v-else-if="!row.isOAuth && row.apiKeyDisplay.secondary" class="source-endpoint-text">{{ row.apiKeyDisplay.secondary }}</span>
            </div>
            <span class="muted small-text mobile-card-time">{{ formatTime(row.timestampMs) }}</span>
          </div>
          <div class="mobile-card-model-row">
            <strong class="event-model-name" :title="row.model">{{ row.model }}</strong>
            <span class="muted small-text">{{ row.intensityDisplay }} · {{ row.tierDisplay }}</span>
          </div>
          <div class="mobile-card-metrics">
            <div><span class="muted">{{ t('monitoring.eventColumns.latency') }}</span><strong>{{ fmtSeconds(row.latencyMs) }}</strong></div>
            <div><span class="muted">{{ t('monitoring.eventColumns.usage') }}</span><strong>{{ fmtCompact(row.totalTokens) }}</strong></div>
            <div><span class="muted">{{ t('monitoring.eventColumns.tps') }} / {{ t('monitoring.eventColumns.cache') }}</span><strong>{{ row.tps != null ? fmtTps(row.tps) : EMPTY_VALUE }} · {{ fmtCacheHitRate(row.cacheHitRate) }}</strong></div>
            <div class="mobile-card-metric-right"><span class="muted">{{ t('monitoring.eventColumns.cost') }}</span><strong>{{ row.costText }}</strong></div>
          </div>
        </article>
      </div>
      <div v-if="!pagedEvents.length" class="empty">{{ t('monitoring.empty.events') }}</div>
      <PaginationBar :page="eventPage" :page-size="eventPageSize" :total="eventRows.length"
                     @page="eventPage = $event"/>
      <Teleport to="body">
        <div v-if="failureTooltip.visible" class="failure-tooltip-popover" :style="failureTooltip.style"
             @mouseenter="keepFailureTooltip" @mouseleave="hideFailureTooltip">
          <button type="button" class="failure-tooltip-copy" @click.stop="copyFailureText"
                  :aria-label="t('monitoring.labels.copy')"
                  :title="failureCopied ? t('monitoring.credentials.drawer.copied') : t('monitoring.labels.copy')">
            {{ failureCopied ? '✓' : '⎘' }}
          </button>
          <div v-if="failureTooltip.row?.failStatusCode" class="failure-tooltip-status">HTTP
            {{ failureTooltip.row.failStatusCode }}
          </div>
          <div v-if="failureTooltip.row?.failSummary" class="failure-tooltip-body">
            {{ decodeHtmlEntities(failureTooltip.row.failSummary) }}
          </div>
        </div>
        <div v-if="modelRouteTooltip.visible" id="event-model-tooltip" role="tooltip" class="event-model-tooltip" :style="modelRouteTooltip.style"
             @mouseenter="keepModelRouteTooltip" @mouseleave="hideModelRouteTooltip">
          <div class="event-model-tooltip-row">
            <span>{{ t('monitoring.eventMeta.requestedModel') }}</span>
            <strong class="event-model-tip-chip is-requested">{{ modelRouteTooltip.row?.model }}</strong>
          </div>
          <div class="event-model-tooltip-row">
            <span>{{ t('monitoring.eventMeta.billedModel') }}</span>
            <strong class="event-model-tip-chip is-actual">{{ modelRouteTooltip.row?.mappedModel }}</strong>
          </div>
          <div v-if="modelRouteTooltip.row?.showResponseModel" class="event-model-tooltip-row">
            <span>{{ t('monitoring.eventMeta.responseModel') }}</span>
            <strong class="event-model-tip-chip is-response" :title="modelRouteTooltip.row.responseModel">{{ modelRouteTooltip.row.responseModel }}</strong>
          </div>
          <div v-if="modelRouteTooltip.row?.showResponseModel && modelRouteTooltip.row.responseModelSource" class="muted small-text">
            {{ t('monitoring.eventMeta.responseModelSource') }}: {{ t('monitoring.eventMeta.responseModelSources.' + modelRouteTooltip.row.responseModelSource) }}
          </div>
          <div v-if="modelRouteTooltip.row?.responseModelConflict" class="event-model-conflict">
            <div>{{ t('monitoring.eventMeta.responseModelConflict') }}</div>
            <div v-if="modelRouteTooltip.row.observedResponseModel" class="event-model-tooltip-row">
              <span>{{ t('monitoring.eventMeta.observedResponseModel') }}</span>
              <strong class="event-model-tip-chip" :title="modelRouteTooltip.row.observedResponseModel">{{ modelRouteTooltip.row.observedResponseModel }}</strong>
            </div>
          </div>
        </div>
      </Teleport>
    </DataCard>

    <DataCard v-if="activeDataTab === 'accounts'">
      <div v-if="accountApiKeyRows.length" class="table-wrap monitor-table account-api-key-table" :class="{ 'hide-on-mobile-cards': mobileViewMode === 'card' }">
        <table>
          <colgroup>
            <col class="col-acc-id" />
            <col class="col-acc-provider" />
            <col class="col-acc-calls" />
            <col class="col-acc-rate" />
            <col class="col-acc-tokens" />
            <col class="col-acc-cost" />
            <col class="col-acc-latency" />
            <col class="col-acc-last" />
            <col class="col-acc-actions" />
          </colgroup>
          <thead>
          <tr>
            <th>{{ t('monitoring.accountColumns.accountApiKey') }}</th>
            <th>{{ t('monitoring.accountColumns.provider') }}</th>
            <th>{{ t('monitoring.accountColumns.requests') }}</th>
            <th>{{ t('monitoring.accountColumns.successRate') }}</th>
            <th>{{ t('monitoring.accountColumns.token') }}</th>
            <th>{{ t('monitoring.accountColumns.cost') }}</th>
            <th>{{ t('monitoring.accountColumns.latency') }}</th>
            <th>{{ t('monitoring.accountColumns.lastSeen') }}</th>
            <th>{{ t('monitoring.accountColumns.actions') }}</th>
          </tr>
          </thead>
          <tbody>
          <tr v-for="row in accountApiKeyRows" :key="row.id" :class="['clickable', { 'selected-row': row.id === selectedAccountId }]"
              @click="selectAccountAPIKey(row)">
            <td class="account-id-cell">
              <template v-if="isOAuthAuthType(row.auth_type)">
                <div class="event-source-identity">
                  <strong v-if="isAccountSourceApiKey(row)" class="sensitive-value">
                    <span class="source-primary-text" :title="isAccountSourceExpanded(row) ? accountSource(row) : eventApiKeyDisplay(accountSource(row), false)">
                      {{ eventApiKeyDisplay(accountSource(row), isAccountSourceExpanded(row)) }}
                    </span>
                    <button
                      type="button"
                      class="sensitive-value-toggle"
                      :aria-expanded="isAccountSourceExpanded(row)"
                      :aria-label="isAccountSourceExpanded(row) ? t('monitoring.labels.collapseApiKey') : t('monitoring.labels.expandApiKey')"
                      @click.stop="toggleAccountSource(row)"
                    >{{ isAccountSourceExpanded(row) ? t('monitoring.labels.collapse') : t('monitoring.labels.expand') }}</button>
                  </strong>
                  <strong v-else class="source-primary-text" :title="accountSource(row)">{{ accountSource(row) }}</strong>
                </div>
                <div v-if="accountFileName(row)" class="muted small-text account-sub-line" :title="accountFileName(row)">{{ accountFileName(row) }}</div>
              </template>
              <template v-else>
                <div class="event-source-identity">
                  <strong v-if="accountApiKeyDisplay(row).showExpand" class="sensitive-value">
                    <span class="source-primary-text is-mono" :title="accountApiKeyDisplay(row).fullTitle">{{ accountApiKeyDisplay(row).primary }}</span>
                    <button
                      type="button"
                      class="sensitive-value-toggle"
                      :aria-expanded="isAccountSourceExpanded(row)"
                      :aria-label="isAccountSourceExpanded(row) ? t('monitoring.labels.collapseApiKey') : t('monitoring.labels.expandApiKey')"
                      @click.stop="toggleAccountSource(row)"
                    >{{ isAccountSourceExpanded(row) ? t('monitoring.labels.collapse') : t('monitoring.labels.expand') }}</button>
                  </strong>
                  <strong v-else class="source-primary-text" :class="{ 'is-mono': accountApiKeyDisplay(row).isKeyFallback }" :title="accountApiKeyDisplay(row).fullTitle">{{ accountApiKeyDisplay(row).primary }}</strong>
                </div>
                <div v-if="accountApiKeyDisplay(row).secondary" class="muted small-text account-sub-line is-mono" :title="resolvedApiKeyBaseUrl(row) || accountApiKeyDisplay(row).secondary">{{ accountApiKeyDisplay(row).secondary }}</div>
              </template>
            </td>
            <td class="account-provider-cell">
              <div class="source-meta-line source-meta-line-flush">
                <span v-if="accountProviderChip(row).tag" :class="['provider-chip', accountProviderChip(row).chip]">{{ accountProviderChip(row).tag }}</span>
                <template v-if="accountSupportsQuota(row)">
                  <button
                    v-if="accountQuotaCapsule(row)"
                    type="button"
                    class="q-fused-capsule"
                    :class="[accountQuotaCapsule(row).capsuleTone ? `tone-${accountQuotaCapsule(row).capsuleTone}` : '', { 'is-compact': isCompactViewport }]"
                    :title="`${accountQuotaCapsule(row).tooltip} · ${t('monitoring.quotaDrawer.clickToOpen')}`"
                    :aria-label="t('monitoring.quotaDrawer.openAria', { name: accountSource(row) })"
                    @click.stop="openOAuthQuotaDrawer(row)"
                  >
                    <span
                      v-for="seg in accountQuotaCapsule(row).segments"
                      :key="seg.key"
                      class="q-seg"
                      :class="seg.tone ? `seg-${seg.tone}` : ''"
                    >
                      <span class="q-seg-lbl">{{ seg.displayLabel }}</span>
                      <span class="q-seg-pct">{{ seg.remainingPercent }}%</span>
                      <span class="q-seg-bar" aria-hidden="true"><i :style="{ width: `${seg.barWidth}%` }"></i></span>
                    </span>
                    <span
                      v-if="accountQuotaCapsule(row).hiddenCount > 0"
                      class="q-seg-more"
                      :class="accountQuotaCapsule(row).hiddenTone ? `more-${accountQuotaCapsule(row).hiddenTone}` : ''"
                    >+{{ accountQuotaCapsule(row).hiddenCount }}</span>
                  </button>
                  <button
                    v-else
                    type="button"
                    class="quota-trigger-pill"
                    :title="t('monitoring.quotaDrawer.clickToProbe')"
                    :aria-label="t('monitoring.quotaDrawer.openAria', { name: accountSource(row) })"
                    @click.stop="openOAuthQuotaDrawer(row)"
                  >
                    <svg class="quota-trigger-icon" width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                      <path d="M12 14l4-4"/><path d="M3.34 19a10 10 0 1 1 17.32 0"/>
                    </svg>
                    <span>{{ t('monitoring.quotaDrawer.shortTrigger') }}</span>
                  </button>
                </template>
                <span v-else-if="accountProviderChip(row).showName" class="provider-chip-name">{{ accountProviderChip(row).name }}</span>
                <span v-else-if="!accountProviderChip(row).tag">{{ row.auth_provider_snapshot || EMPTY_VALUE }}</span>
              </div>
            </td>
            <td>{{ fmtInt(row.calls) }}</td>
            <td><strong :class="successRateClass(row.success_rate)">{{ fmtPct(row.success_rate) }}</strong></td>
            <td>{{ fmtCompact(row.total_tokens) }}</td>
            <td :title="aggregateCostCoverage(row)">
              <strong>{{ aggregateCostText(row) }}</strong>
              <small v-if="Number(row.unpriced_calls || 0) > 0" class="cost-aggregate-meta">{{ t('monitoring.costEstimate.unpricedShort', {count: fmtInt(row.unpriced_calls)}) }}</small>
            </td>
            <td>{{ fmtDuration(row.average_latency_ms) }}</td>
            <td class="account-last-cell">{{ formatDateTime(row.last_seen_ms) }}</td>
            <td class="account-actions-cell">
              <div class="account-actions-group">
                <button
                  v-if="accountSupportsQuota(row)"
                  type="button"
                  class="quota-trigger-pill"
                  @click.stop="openOAuthQuotaDrawer(row)"
                >{{ t('monitoring.quotaDrawer.shortTrigger') }}</button>
                <button type="button" class="btn btn-xs" @click.stop="filterAccountAPIKey(row)">{{ t('monitoring.labels.filter') }}</button>
              </div>
            </td>
          </tr>
          </tbody>
        </table>
      </div>
      <div v-if="mobileViewMode === 'card' && accountApiKeyRows.length" class="mobile-cards-only mobile-account-cards">
        <article
          v-for="row in accountApiKeyRows"
          :key="`acc-card-${row.id}`"
          class="mobile-event-card clickable"
          :class="{ 'selected-row': row.id === selectedAccountId }"
          @click="selectAccountAPIKey(row)"
        >
          <div class="mobile-card-head">
            <div class="mobile-card-identity">
              <template v-if="isOAuthAuthType(row.auth_type)">
                <strong class="source-primary-text">{{ isAccountSourceApiKey(row) ? eventApiKeyDisplay(accountSource(row), isAccountSourceExpanded(row)) : accountSource(row) }}</strong>
                <button v-if="isAccountSourceApiKey(row)" type="button" class="sensitive-value-toggle" @click.stop="toggleAccountSource(row)">
                  {{ isAccountSourceExpanded(row) ? t('monitoring.labels.collapse') : t('monitoring.labels.expand') }}
                </button>
              </template>
              <template v-else>
                <strong class="source-primary-text" :class="{ 'is-mono': accountApiKeyDisplay(row).isKeyFallback }">{{ accountApiKeyDisplay(row).primary }}</strong>
                <button v-if="accountApiKeyDisplay(row).showExpand" type="button" class="sensitive-value-toggle" @click.stop="toggleAccountSource(row)">
                  {{ isAccountSourceExpanded(row) ? t('monitoring.labels.collapse') : t('monitoring.labels.expand') }}
                </button>
              </template>
            </div>
            <button type="button" class="btn btn-xs" @click.stop="filterAccountAPIKey(row)">{{ t('monitoring.labels.filter') }}</button>
          </div>
          <div class="mobile-card-meta-row">
            <div class="source-meta-line">
              <span v-if="accountProviderChip(row).tag" :class="['provider-chip', accountProviderChip(row).chip]">{{ accountProviderChip(row).tag }}</span>
              <template v-if="accountSupportsQuota(row)">
                <button
                  v-if="accountQuotaCapsule(row)"
                  type="button"
                  class="q-fused-capsule"
                  :class="accountQuotaCapsule(row).capsuleTone ? `tone-${accountQuotaCapsule(row).capsuleTone}` : ''"
                  @click.stop="openOAuthQuotaDrawer(row)"
                >
                  <span v-for="seg in accountQuotaCapsule(row).segments" :key="seg.key" class="q-seg" :class="seg.tone ? `seg-${seg.tone}` : ''">
                    <span class="q-seg-lbl">{{ seg.displayLabel }}</span>
                    <span class="q-seg-pct">{{ seg.remainingPercent }}%</span>
                    <span class="q-seg-bar" aria-hidden="true"><i :style="{ width: `${seg.barWidth}%` }"></i></span>
                  </span>
                  <span v-if="accountQuotaCapsule(row).hiddenCount > 0" class="q-seg-more" :class="accountQuotaCapsule(row).hiddenTone ? `more-${accountQuotaCapsule(row).hiddenTone}` : ''">+{{ accountQuotaCapsule(row).hiddenCount }}</span>
                </button>
                <button v-else type="button" class="quota-trigger-pill" @click.stop="openOAuthQuotaDrawer(row)">
                  <svg class="quota-trigger-icon" width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                    <path d="M12 14l4-4"/><path d="M3.34 19a10 10 0 1 1 17.32 0"/>
                  </svg>
                  <span>{{ t('monitoring.quotaDrawer.shortTrigger') }}</span>
                </button>
              </template>
              <span v-else-if="!isOAuthAuthType(row.auth_type) && accountApiKeyDisplay(row).secondary" class="source-endpoint-text">{{ accountApiKeyDisplay(row).secondary }}</span>
            </div>
            <strong :class="successRateClass(row.success_rate)">{{ fmtPct(row.success_rate) }}</strong>
          </div>
          <div class="mobile-card-metrics">
            <div><span class="muted">{{ t('monitoring.accountColumns.requests') }}</span><strong>{{ fmtInt(row.calls) }}</strong></div>
            <div><span class="muted">{{ t('monitoring.accountColumns.token') }}</span><strong>{{ fmtCompact(row.total_tokens) }}</strong></div>
            <div><span class="muted">{{ t('monitoring.accountColumns.latency') }}</span><strong>{{ fmtDuration(row.average_latency_ms) }}</strong></div>
            <div class="mobile-card-metric-right"><span class="muted">{{ t('monitoring.accountColumns.cost') }}</span><strong>{{ aggregateCostText(row) }}</strong></div>
          </div>
        </article>
      </div>
      <div v-if="!accountApiKeyRows.length" class="empty">{{ t('monitoring.empty.accounts') }}</div>
    </DataCard>

    <div v-if="activeDataTab === 'accounts' && selectedAccount && !accountSupportsQuota(selectedAccount)" style="margin-top:16px">
      <DataCard :title="t('monitoring.cards.sourceDetail')" :subtitle="accountDetailSubtitle(selectedAccount)">
        <DetailGrid :items="buildAccountDetail(selectedAccount)"/>
      </DataCard>
    </div>

    <DataCard v-if="activeDataTab === 'models'">
      <SimpleTable
        :rows="modelRows"
        :columns="modelColumns"
        selectable
        :selected-id="selectedModelId"
        @select="selectModel"
        @filter="applyModelFilter"
      />
    </DataCard>

    <Teleport to="body">
      <div v-if="selectedEvent" class="modal-backdrop" @click.self="selectedEvent = null">
        <div
          ref="detailModalRef"
          class="modal-dialog card"
          role="dialog"
          aria-modal="true"
          aria-labelledby="monitoring-event-detail-title"
          tabindex="-1"
        >
          <div class="modal-head">
            <div><h2 id="monitoring-event-detail-title">{{ t('monitoring.cards.requestDetail') }}</h2>
              <p class="muted">{{ formatDateTime(selectedEvent.timestamp_ms) }} ·
                {{ selectedEvent.event_hash || selectedEvent.request_id || EMPTY_VALUE }}</p></div>
            <div class="modal-head-actions">
              <button
                v-if="accountSupportsQuota(selectedEvent)"
                type="button"
                class="btn"
                @click="openQuotaFromSelectedEvent"
              >{{ t('monitoring.quotaDrawer.openFromEvent') }}</button>
              <button type="button" class="btn detail-modal-close" @click="selectedEvent = null">{{ t('common.close') }}</button>
            </div>
          </div>
          <MetricGrid :cards="eventDetailCards"/>
          <div class="detail-grid">
            <div><h3>{{ t('monitoring.labels.basic') }}</h3>
              <pre>{{ pretty(eventBaseDetail) }}</pre>
            </div>
            <div><h3>{{ t('monitoring.labels.responseMetadata') }}</h3>
              <pre>{{ pretty(selectedEvent.response_metadata || {}) }}</pre>
            </div>
            <div><h3>{{ t('monitoring.labels.errorQuotaTrace') }}</h3>
              <pre>{{ pretty(eventHeaderDetail) }}</pre>
            </div>
          </div>
        </div>
      </div>
    </Teleport>

    <CredentialQuotaDrawer
      :open="quotaDrawerOpen"
      :credential="drawerCredential"
      :history="drawerHistory"
      :history-from-ms="drawerHistoryFromMs"
      :history-to-ms="drawerHistoryToMs"
      :window-cards="drawerWindowCards"
      :probing="drawerProbing"
      :action-notice="drawerNotice"
      :time-zone="analyticsTimeZone"
      :context-label="drawerContextLabel"
      :show-open-event="Boolean(drawerSourceEvent)"
      :health="drawerHealth"
      :subscription-summary="drawerSubscriptionSummary"
      :show-filter-action="Boolean(drawerTargetRow)"
      :show-inspection-action="inspectionTabVisible"
      :probe-meta-text="drawerProbeMetaText"
      :format-compact="formatDrawerCompact"
      :format-percent="formatDrawerPercent"
      :format-cost-text="formatDrawerCostText"
      @close="closeQuotaDrawer"
      @refresh-quota="refreshQuotaDrawer({ force: true })"
      @filter-events="filterFromQuotaDrawer"
      @open-inspection="openInspectionFromQuotaDrawer"
      @open-event="openEventFromQuotaDrawer"
    />
  </section>
</template>

<script setup>
import {computed, defineComponent, h, inject, onBeforeUnmount, onMounted, ref, watch} from 'vue';
import {useI18n} from 'vue-i18n';
import { LIVE_EVENTS_KEY } from '../utils/liveEvents.js';
import {
  formatCompactNumber,
  formatCredentialCost,
  formatPlanType as formatOAuthPlanType,
  formatSuccessRate,
  formatWindowRange,
  isProbeFailure,
  maskEmail,
  planLabelFrom,
  probeFailureMessage,
  resolveAvailability,
} from '../utils/credentialPresentation.js';
import DataCard from './DataCard.vue';
import MetricGrid from './MetricGrid.vue';
import CredentialQuotaDrawer from './credentials/CredentialQuotaDrawer.vue';
import {
  buildConfigProviderIndex,
  eventApiKeyDisplay,
  isSensitiveSource,
  lookupConfigProviderMeta,
  maskSecretSummary,
  resolveApiKeySourceDisplay,
  shortHash,
} from '../utils/apiKeyDisplay.js';
import { buildFusedQuotaCapsule } from '../utils/quotaPills.js';
import { isOAuthAuthType, providerChip, supportsOAuthQuota } from '../utils/providerTag.js';
import { EMPTY_VALUE, formatCompactDateTime, formatDate, formatDateTime, formatInt, formatTime } from '../utils/localeFormat.js';
import { computeCacheHitRate, formatCacheHitRate } from '../utils/cacheHitRate.js';
import { requestProtocol, requestProtocolLabel } from '../utils/requestProtocol.js';
import { buildUsageIOC, cacheTokenCount } from '../utils/usageBreakdown.js';
import { aggregateCostCoverage as formatAggregateCostCoverage, aggregateCostText as formatAggregateCostText, eventCostAmount as formatEventCostAmount, eventCostMeta as formatEventCostMeta, eventCostTooltip as formatEventCostTooltip } from '../utils/costEstimateDisplay.js';
import { canApplySelectedFilter, rowIdentity } from '../utils/rowFilter.js';
import { buildEventHints, buildModelMeta, formatCacheSub, formatCallsSub, formatTpsSub, hasModelRouteDetails, hasResponseModelConflict, hasResponseModelDifference, hasResponseModelMismatch, mappedModelName, requestedModelName, responseModelName, responseModelSource } from '../utils/eventStreamDisplay.js';
import {
  decodeHtmlEntities as decodeHtmlEntitiesUtil,
  formatQuotaResetRelative as formatQuotaResetRelativeValue,
  formatQuotaStatusMessage,
  normalizeQuotaWindows,
} from '../utils/quotaDisplay.js';
import {
  buildAccountWindowUsageTargets,
  credentialQuotaWindowsFromProbe,
  normalizeUsageRequestKey,
  resolveWindowUsagePresentation,
} from '../utils/quotaWindowRanges.js';
import { focusInitialIn, trapTabKeydown } from '../utils/focusTrap.js';
import {
  QUOTA_ERROR_COOLDOWN_MS,
  QUOTA_PROBE_COOLDOWN_MS,
  getOrCreateQuotaRequest,
  getQuotaCacheEntry,
  quotaCacheKey,
  setQuotaCacheEntry,
} from '../utils/quotaCache.js';

const MOBILE_VIEW_STORAGE_KEY = 'cpa-manager-plus:monitoring-mobile-view';
const OAUTH_INVENTORY_TTL_MS = 60_000;

const props = defineProps({
  ready: {type: Boolean, default: false},
  proxyCall: {type: Function, required: true},
  fetchHostConfig: {type: Function, default: null},
  inspectionTabVisible: {type: Boolean, default: false},
});
const emit = defineEmits(['open-inspection']);
const API_KEY_AUTO_COLLAPSE_MS = 5000;

const {t, locale} = useI18n();

const data = ref(null);
const loading = ref(false);
let refreshSequence = 0;
const error = ref('');
const timeRange = ref('today');
const customStart = ref(toLocalInput(startOfTodayMs()));
const customEnd = ref(toLocalInput(Date.now()));
const searchQuery = ref('');
const liveRefreshMode = ref('live');
const liveEvents = inject(LIVE_EVENTS_KEY, null);
let stopLiveSub = null;
const activeDataTab = ref('events');
const selectedEvent = ref(null);
const detailModalRef = ref(null);
const failureCopied = ref(false);
let failureCopyTimer = null;
const eventPage = ref(1);
const eventPageSize = ref(50);
const selectedAccountId = ref('');
const selectedQuotaKey = ref('');
const quotaLoading = ref(false);
const accountQuota = ref(emptyAccountQuota());
const selectedModelId = ref('');
const expandedEventKeys = ref(new Set());
const expandedAccountSources = ref(new Set());
const eventKeyCollapseTimers = new Map();
const accountSourceCollapseTimers = new Map();
const filters = ref(defaultFilters());
const failureTooltip = ref({visible: false, row: null, style: {}});
const modelRouteTooltip = ref({visible: false, row: null, style: {}});
const quotaNowMs = ref(Date.now());
const quotaCacheTick = ref(0);
const mobileViewMode = ref(loadInitialMobileViewMode());
const isCompactViewport = ref(readIsCompactViewport());
const oauthInventory = ref([]);
const configProviderIndex = ref(null);
const configProviderTick = ref(0);
const analyticsTimeZone = ref('');
let oauthInventoryFetchedAt = 0;
let oauthInventoryInflight = null;
let configProviderFetchedAt = 0;
let configProviderInflight = null;
const quotaDrawerOpen = ref(false);
const drawerTargetRow = ref(null);
const drawerSourceEvent = ref(null);
const drawerProbing = ref(false);
const drawerNotice = ref('');
const drawerProbeResult = ref(null);
const drawerProbeFetchedAt = ref(0);
const drawerWindows = ref([]);
const drawerUsageByRequestKey = ref(new Map());
let drawerGeneration = 0;
let compactMediaQuery = null;
let failureHideTimer = null;
let modelRouteHideTimer = null;
let quotaClockTimer = null;

function loadInitialMobileViewMode() {
  try {
    const stored = window?.localStorage?.getItem(MOBILE_VIEW_STORAGE_KEY);
    if (stored === 'card' || stored === 'list') return stored;
  } catch {}
  return 'list';
}

function setMobileViewMode(mode) {
  const normalized = mode === 'card' ? 'card' : 'list';
  mobileViewMode.value = normalized;
  try {
    window?.localStorage?.setItem(MOBILE_VIEW_STORAGE_KEY, normalized);
  } catch {}
}

function readIsCompactViewport() {
  try {
    if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
      return window.matchMedia('(max-width: 720px)').matches;
    }
    if (typeof window !== 'undefined' && Number.isFinite(window.innerWidth)) {
      return window.innerWidth <= 720;
    }
  } catch {}
  return false;
}

function handleCompactViewportChange(ev) {
  isCompactViewport.value = Boolean(ev?.matches);
}

const dataTabs = computed(() => [
  {key: 'events', label: t('monitoring.tabs.events'), count: eventRows.value.length, note: ''},
  {key: 'accounts', label: t('monitoring.tabs.accounts'), count: accountApiKeyRows.value.length, note: t('monitoring.cards.accountsSubtitle')},
  {key: 'models', label: t('monitoring.tabs.models'), count: modelRows.value.length, note: t('monitoring.cards.modelsSubtitle')},
]);
const activeMonitorNote = computed(() => dataTabs.value.find((tab) => tab.key === activeDataTab.value)?.note || '');

const summary = computed(() => data.value?.summary || {});
const eventRows = computed(() => (data.value?.events?.items || []).map((row, idx) => ({...row, __id: idx})));
const summaryCards = computed(() => {
  const s = summary.value;
  const totalCacheTokens = Number(s.cache_tokens ?? cacheTokenCount(s));
  const cacheHitRate = computeCacheHitRate(s);
  const tokenMix = (n) => s.total_tokens > 0 ? `${fmtPct(n / s.total_tokens)}` : EMPTY_VALUE;
  return [
    {label: t('monitoring.kpi.totalCalls'), value: fmtInt(s.total_calls), sub: t('monitoring.kpi.accountsSub', {count: accountCount.value})},
    {label: t('monitoring.kpi.successRate'), value: fmtPct(s.success_rate), sub: fmtDuration(s.average_latency_ms)},
    {label: t('monitoring.kpi.failureTotal'), value: fmtInt(s.failure_calls), sub: t('monitoring.kpi.monitorGroupsSub', {count: failedGroupCount.value})},
    {
      label: t('monitoring.kpi.estimatedCost'),
      value: Number(s.priced_calls || 0) > 0 ? fmtMoney(s.total_cost) : EMPTY_VALUE,
      sub: t('monitoring.costEstimate.coverage', {priced: fmtInt(s.priced_calls), unpriced: fmtInt(s.unpriced_calls)})
    },
    {label: t('monitoring.kpi.totalTokens'), value: fmtCompact(s.total_tokens), sub: t('monitoring.kpi.reasoningSub', {value: fmtCompact(s.reasoning_tokens)})},
    {label: t('monitoring.kpi.inputTokens'), value: fmtCompact(s.input_tokens), sub: t('monitoring.kpi.shareSub', {value: tokenMix(Number(s.input_tokens ?? 0))})},
    {label: t('monitoring.kpi.outputTokens'), value: fmtCompact(s.output_tokens), sub: t('monitoring.kpi.shareSub', {value: tokenMix(Number(s.output_tokens ?? 0))})},
    {label: t('monitoring.kpi.cacheTokens'), value: fmtCompact(totalCacheTokens), sub: t('monitoring.kpi.hitRateSub', {value: fmtCacheHitRate(cacheHitRate)})},
  ];
});
const eventGroupMap = computed(() => buildEventGroupMap(eventRows.value));
const failedGroupCount = computed(() => {
  let count = 0;
  for (const group of eventGroupMap.value.values()) {
    if ((group.failureCalls ?? 0) > 0) count++;
  }
  return count;
});
const accountCount = computed(() => accountApiKeyRows.value.length || accountRows.value.length);
const eventTableRows = computed(() => eventRows.value.map(row => buildEventTableRow(row, eventGroupMap.value)));
const pagedEvents = computed(() => pageRows(eventRows.value, eventPage.value, eventPageSize.value).map(row => buildEventTableRow(row, eventGroupMap.value)));
const modelRows = computed(() => data.value?.model_stats || data.value?.model_share || []);
const channelRows = computed(() => data.value?.channel_share || []);
const accountRows = computed(() => data.value?.account_stats || []);
const apiKeyRows = computed(() => data.value?.api_key_stats || []);
const accountApiKeyRows = computed(() => data.value?.account_api_key_stats || []);
const failureRows = computed(() => [...(data.value?.failure_sources || []), ...(data.value?.recent_failures || [])]);
const taskRows = computed(() => data.value?.task_buckets || []);

function formatAccountOptionLabel(row) {
  const value = String(row?.value || row?.account_snapshot || row?.id || row?.account || '').trim();
  const rawSource = String(row?.source || '').trim();
  const source = rawSource && rawSource !== 'unknown' && rawSource !== EMPTY_VALUE
    ? (isSensitiveSource(rawSource, row?.auth_type) ? maskSecretSummary(rawSource) : rawSource)
    : '';
  if (source && value && source !== value && value !== 'unknown') {
    return `${source} · ${value}`;
  }
  return source || value || String(row?.auth_label_snapshot || '').trim();
}

function formatApiKeyOptionLabel(row) {
  const hash = String(row?.api_key_hash || row?.value || row?.id || '').trim();
  if (!hash) return '';
  const short = shortHash(hash);
  const rawSource = String(row?.source || '').trim();
  const source = rawSource && rawSource !== 'unknown' && rawSource !== EMPTY_VALUE
    ? (isSensitiveSource(rawSource, row?.auth_type) ? maskSecretSummary(rawSource) : rawSource)
    : '';
  const acct = String(row?.account_snapshot || row?.auth_label_snapshot || '').trim();
  const suffix = source || (acct && acct !== 'unknown' && acct !== hash ? acct : '');
  return suffix ? `${short} · ${suffix}` : short;
}

const optionModels = computed(() => unique([
  ...(data.value?.filter_options?.model_stats || []).map(x => x.model),
  ...modelRows.value.map(x => x.model),
  filters.value.model !== 'all' ? filters.value.model : '',
]));
const optionProviders = computed(() => unique([
  ...(data.value?.filter_options?.providers || []),
  ...eventRows.value.map(x => x.auth_provider_snapshot || x.provider),
  filters.value.provider !== 'all' ? filters.value.provider : '',
]));
const optionAccounts = computed(() => {
  const candidates = [
    ...(data.value?.filter_options?.accounts || []),
    ...accountRows.value,
    ...(data.value?.filter_options?.auth_files || []).map(v => ({ value: v, account_snapshot: v })),
  ];
  if (filters.value.account && filters.value.account !== 'all') {
    candidates.push({ value: filters.value.account, account_snapshot: filters.value.account });
  }
  return uniqueObjects(candidates.map(row => {
    const value = String(row?.value || row?.id || row?.account_snapshot || row?.account || '').trim();
    return {
      value,
      label: formatAccountOptionLabel(row) || value,
    };
  }));
});
const optionApiKeys = computed(() => {
  const candidates = [
    ...(data.value?.filter_options?.api_keys || []),
    ...apiKeyRows.value,
  ];
  if (filters.value.apiKeyHash && filters.value.apiKeyHash !== 'all') {
    candidates.push({ api_key_hash: filters.value.apiKeyHash });
  }
  return uniqueObjects(candidates.map(row => {
    const value = String(row?.api_key_hash || row?.value || row?.id || '').trim();
    return {
      value,
      label: formatApiKeyOptionLabel(row) || value,
    };
  }));
});

const modelColumns = computed(() => [
  ['model', t('monitoring.modelColumns.model')],
  ['calls', t('monitoring.modelColumns.requests')],
  ['success_calls', t('monitoring.modelColumns.success')],
  ['failure_calls', t('monitoring.modelColumns.failure')],
  ['success_rate', t('monitoring.modelColumns.successRate'), 'pct'],
  ['total_tokens', t('monitoring.modelColumns.token'), 'usage'],
  ['cost', t('monitoring.modelColumns.cost'), 'money'],
  ['actions', t('monitoring.accountColumns.actions'), 'filter'],
]);

const eventDetailCards = computed(() => selectedEvent.value ? [
  {label: t('monitoring.labels.status'), value: selectedEvent.value.failed ? t('monitoring.labels.failed') : t('monitoring.labels.success')},
  {label: t('monitoring.labels.token'), value: fmtInt(selectedEvent.value.total_tokens ?? 0)},
  {label: t('monitoring.labels.latency'), value: fmtMs(selectedEvent.value.latency_ms)},
  {label: t('monitoring.labels.cost'), value: fmtMoney(eventCostAmount(selectedEvent.value)), sub: eventCostMeta(selectedEvent.value)},
] : []);
const eventBaseDetail = computed(() => {
  if (!selectedEvent.value) return {};
  const picked = decodeDetailObject(pickObject(selectedEvent.value, ['request_id', 'event_hash', 'timestamp_ms', 'model', 'alias', 'requested_model', 'resolved_model', 'response_model', 'host_response_model', 'observed_response_model', 'response_model_source', 'response_model_conflict', 'endpoint', 'method', 'path', 'protocol', 'executor_type', 'auth_index', 'source', 'provider_name', 'account_id', 'base_url', 'source_hash', 'api_key_hash', 'account_snapshot', 'auth_label_snapshot', 'auth_provider_snapshot', 'auth_project_id_snapshot', 'input_tokens', 'output_tokens', 'cached_tokens', 'cache_read_tokens', 'cache_creation_tokens', 'cache_input_mode', 'cache_hit_tokens', 'cache_hit_input_tokens', 'cache_hit_rate', 'reasoning_effort', 'service_tier', 'response_service_tier', 'cost_estimate', 'reasoning_tokens', 'total_tokens', 'latency_ms', 'ttft_ms', 'failed', 'fail_status_code', 'fail_summary']));
  if (!isOAuthAuthType(selectedEvent.value.auth_type)) {
    const provName = resolvedApiKeyProviderName(selectedEvent.value);
    const baseUrl = resolvedApiKeyBaseUrl(selectedEvent.value);
    if (provName && !picked.provider_name) picked.provider_name = provName;
    if (baseUrl && !picked.base_url) picked.base_url = baseUrl;
  }
  return picked;
});
const eventHeaderDetail = computed(() => selectedEvent.value ? decodeDetailObject(pickObject(selectedEvent.value, ['header_quota_recover_at_ms', 'header_quota_used_percent', 'header_quota_plan_type', 'header_error_kind', 'header_error_code', 'header_trace_id'])) : {});

watch(timeRange, () => {
  eventPage.value = 1;
  refresh(true);
});
watch(filters, () => {
  eventPage.value = 1;
  refresh(true);
}, {deep: true});
// Auto-refresh replaces normalized rows; keep open popups bound to live metadata.
// Do not cancel a pending pointer-leave timer just because new data arrived.
watch(pagedEvents, (rows) => {
  if (modelRouteTooltip.value.visible) {
    const row = rows.find(row => row.id === modelRouteTooltip.value.row?.id);
    if (row?.hasModelDetails) modelRouteTooltip.value.row = row;
    else hideModelRouteTooltip(true);
  }
  if (failureTooltip.value.visible) {
    const row = rows.find(row => row.id === failureTooltip.value.row?.id);
    if (row?.failed) failureTooltip.value.row = row;
    else {
      keepFailureTooltip();
      failureTooltip.value.visible = false;
    }
  }
});
watch([activeDataTab, eventPage, eventPageSize], () => {
  hideModelRouteTooltip(true);
  keepFailureTooltip();
  failureTooltip.value.visible = false;
});
watch([() => eventRows.value.length, eventPageSize], ([total, size]) => {
  const maxPage = Math.max(1, Math.ceil(total / Math.max(1, size)));
  if (eventPage.value > maxPage) eventPage.value = maxPage;
});
watch(selectedEvent, (ev) => {
  if (ev && typeof requestAnimationFrame === 'function') {
    requestAnimationFrame(() => focusInitialIn(detailModalRef.value, '.detail-modal-close'));
  }
});
watch(liveRefreshMode, (mode) => {
  if (mode === 'live' && props.ready) {
    refresh(false);
  }
});
watch(() => props.ready, (ready) => {
  if (!ready) return;
  if (!data.value) refresh(true);
});
function applyExternalFilterPayload(payload) {
  if (!payload || typeof payload !== 'object') return false;
  const next = defaultFilters();
  let changed = false;
  if (payload.model && payload.model !== 'all') {
    next.model = String(payload.model);
    changed = true;
  }
  if (payload.provider && payload.provider !== 'all') {
    next.provider = String(payload.provider);
    changed = true;
  }
  if (payload.apiKeyHash && payload.apiKeyHash !== 'all') {
    next.apiKeyHash = String(payload.apiKeyHash);
    changed = true;
  }
  if ((payload.account && payload.account !== 'all') || (payload.authFile && payload.authFile !== 'all')) {
    next.account = String(payload.account || payload.authFile);
    changed = true;
  }
  if (payload.status && payload.status !== 'all') {
    next.status = String(payload.status);
    changed = true;
  }
  if (!changed) return false;
  filters.value = next;
  activeDataTab.value = 'events';
  return true;
}

function consumePendingMonitoringFilter(directPayload = null) {
  if (directPayload && applyExternalFilterPayload(directPayload)) {
    try {
      window.sessionStorage?.removeItem('cpa-manager-plus:pending-monitoring-filter');
    } catch {}
    return true;
  }
  try {
    const raw = window.sessionStorage?.getItem('cpa-manager-plus:pending-monitoring-filter');
    if (!raw) return false;
    window.sessionStorage?.removeItem('cpa-manager-plus:pending-monitoring-filter');
    return applyExternalFilterPayload(JSON.parse(raw));
  } catch {
    return false;
  }
}

function handleExternalOpenMonitoring(event) {
  consumePendingMonitoringFilter(event?.detail || null);
}

function handleDetailEscape(event) {
  if (!selectedEvent.value) return;
  if (event?.key === 'Escape') {
    event.preventDefault();
    selectedEvent.value = null;
    return;
  }
  if (event?.key === 'Tab') {
    trapTabKeydown(event, detailModalRef.value);
  }
}

onMounted(() => {
  window.addEventListener?.('cpa-manager-plus:open-monitoring', handleExternalOpenMonitoring);
  window.addEventListener?.('keydown', handleDetailEscape);
  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    compactMediaQuery = window.matchMedia('(max-width: 720px)');
    isCompactViewport.value = Boolean(compactMediaQuery.matches);
    compactMediaQuery.addEventListener?.('change', handleCompactViewportChange);
  }
  const appliedPending = consumePendingMonitoringFilter();
  quotaClockTimer = window.setInterval(() => {
    quotaNowMs.value = Date.now();
  }, 30000);
  stopLiveSub = liveEvents?.subscribe(['usage', 'prices'], () => {
    if (props.ready && liveRefreshMode.value === 'live') {
      void refresh(false);
    }
  }) || null;
  if (props.ready) {
    if (!appliedPending) refresh(true);
  }
});
onBeforeUnmount(() => {
  window.removeEventListener?.('cpa-manager-plus:open-monitoring', handleExternalOpenMonitoring);
  window.removeEventListener?.('keydown', handleDetailEscape);
  compactMediaQuery?.removeEventListener?.('change', handleCompactViewportChange);
  compactMediaQuery = null;
  if (stopLiveSub) {
    stopLiveSub();
    stopLiveSub = null;
  }
  clearKeyCollapseTimers();
  if (quotaClockTimer) window.clearInterval(quotaClockTimer);
  quotaClockTimer = null;
  if (failureHideTimer) clearTimeout(failureHideTimer);
  if (modelRouteHideTimer) clearTimeout(modelRouteHideTimer);
  if (failureCopyTimer) clearTimeout(failureCopyTimer);
});

function analyticsHasOAuthRows(analyticsData) {
  const items = analyticsData?.events?.items;
  if (Array.isArray(items) && items.some((row) => isOAuthAuthType(row?.auth_type))) return true;
  const accounts = analyticsData?.account_api_key_stats;
  if (Array.isArray(accounts) && accounts.some((row) => isOAuthAuthType(row?.auth_type))) return true;
  return false;
}

async function loadOAuthInventory({ force = false } = {}) {
  if (!props.ready || !props.proxyCall) return oauthInventory.value;
  const now = Date.now();
  if (!force && oauthInventoryFetchedAt > 0 && now - oauthInventoryFetchedAt < OAUTH_INVENTORY_TTL_MS) {
    return oauthInventory.value;
  }
  if (oauthInventoryInflight) return oauthInventoryInflight;
  const request = (async () => {
    try {
      const resp = await props.proxyCall({ method: 'GET', path: '/v0/management/monitoring/oauth-credentials' });
      const items = Array.isArray(resp?.items) ? resp.items : [];
      oauthInventory.value = items.filter((item) => isOAuthAuthType(item?.authType));
      if (resp?.time_zone) analyticsTimeZone.value = String(resp.time_zone).trim();
      oauthInventoryFetchedAt = Date.now();
      quotaCacheTick.value += 1;
      return oauthInventory.value;
    } catch {
      return oauthInventory.value;
    } finally {
      if (oauthInventoryInflight === request) oauthInventoryInflight = null;
    }
  })();
  oauthInventoryInflight = request;
  return request;
}

function analyticsHasApiKeyRows(analyticsData) {
  const items = analyticsData?.events?.items;
  if (Array.isArray(items) && items.some((row) => row && !isOAuthAuthType(row.auth_type))) return true;
  const accounts = analyticsData?.account_api_key_stats;
  if (Array.isArray(accounts) && accounts.some((row) => row && !isOAuthAuthType(row.auth_type))) return true;
  return false;
}

async function loadConfigProviderIndex({ force = false } = {}) {
  if (!props.ready || typeof props.fetchHostConfig !== 'function') return configProviderIndex.value;
  const now = Date.now();
  if (!force && configProviderFetchedAt > 0 && now - configProviderFetchedAt < OAUTH_INVENTORY_TTL_MS) {
    return configProviderIndex.value;
  }
  if (configProviderInflight) return configProviderInflight;
  const request = (async () => {
    try {
      const cfg = await props.fetchHostConfig();
      if (cfg && typeof cfg === 'object') {
        configProviderIndex.value = buildConfigProviderIndex(cfg);
        configProviderFetchedAt = Date.now();
        configProviderTick.value += 1;
      }
      return configProviderIndex.value;
    } catch {
      return configProviderIndex.value;
    } finally {
      if (configProviderInflight === request) configProviderInflight = null;
    }
  })();
  configProviderInflight = request;
  return request;
}

async function refresh(force = false) {
  if (!props.ready) return;
  if (loading.value && !force) return;
  const sequence = ++refreshSequence;
  loading.value = true;
  error.value = '';
  try {
    const analyticsData = await props.proxyCall({method: 'POST', path: '/v0/management/monitoring/analytics', body: buildAnalyticsRequest()});
    if (sequence !== refreshSequence) return;
    if (analyticsData && analyticsData.error) {
      error.value = String(analyticsData.error);
    }
    if (analyticsData?.time_zone) {
      analyticsTimeZone.value = String(analyticsData.time_zone).trim();
    }
    data.value = analyticsData;
    if (analyticsHasOAuthRows(analyticsData)) {
      void loadOAuthInventory();
    }
    if (analyticsHasApiKeyRows(analyticsData)) {
      void loadConfigProviderIndex({ force });
    }
  } catch (e) {
    if (sequence === refreshSequence) error.value = e.message || String(e);
  } finally {
    if (sequence === refreshSequence) loading.value = false;
  }
}

function buildAnalyticsRequest() {
  const {fromMs, toMs} = resolveRange();
  const f = {};
  if (filters.value.model !== 'all') f.models = [filters.value.model];
  if (filters.value.provider !== 'all') f.providers = [filters.value.provider];
  if (filters.value.account !== 'all') f.accounts = [filters.value.account];
  if (filters.value.apiKeyHash !== 'all') f.api_key_hashes = [filters.value.apiKeyHash];
  if (filters.value.projectId) f.project_ids = [filters.value.projectId];
  if (filters.value.requestType) f.request_types = [filters.value.requestType];
  if (filters.value.status === 'success') f.include_failed = false;
  if (filters.value.status === 'failed') f.failed_only = true;
  if (Number(filters.value.minLatencyMs) > 0) f.min_latency_ms = Number(filters.value.minLatencyMs);
  if (filters.value.cacheStatus) f.cache_status = filters.value.cacheStatus;
  if (filters.value.headerTraceId) f.header_trace_ids = [filters.value.headerTraceId];
  const request = {
    from_ms: fromMs,
    to_ms: toMs,
    now_ms: Date.now(),
    time_zone: Intl.DateTimeFormat().resolvedOptions().timeZone || '',
    include: {
      summary: true,
      summary_comparison: true,
      hourly_distribution: true,
      model_share: true,
      channel_share: true,
      model_stats: true,
      failure_sources: true,
      account_stats: true,
      api_key_stats: true,
      filter_options: true,
      heatmap: true,
      anomaly_points: true,
      task_buckets: true,
      recent_failures: 30,
      events_page: {limit: 3000},
      granularity: shouldUseHour(fromMs, toMs) ? 'hour' : 'day',
    },
  };
  if (searchQuery.value) request.search_query = searchQuery.value;
  if (Object.keys(f).length) request.filters = f;
  return request;
}

function resolveRange() {
  const now = Date.now();
  if (timeRange.value === 'today') return {fromMs: startOfTodayMs(), toMs: now};
  if (timeRange.value === '7d') return {fromMs: now - 7 * 86400000, toMs: now};
  if (timeRange.value === '14d') return {fromMs: now - 14 * 86400000, toMs: now};
  if (timeRange.value === '30d') return {fromMs: now - 30 * 86400000, toMs: now};
  if (timeRange.value === 'custom') {
    const start = Date.parse(customStart.value);
    const end = Date.parse(customEnd.value);
    const validStart = Number.isFinite(start) ? start : now - 86400000;
    const validEnd = Number.isFinite(end) ? end : now;
    return validStart < validEnd
      ? {fromMs: validStart, toMs: validEnd}
      : {fromMs: Math.min(validStart, validEnd) - 60000, toMs: Math.max(validStart, validEnd)};
  }
  return {fromMs: 0, toMs: now};
}

function resetFilters() {
  const prevJson = JSON.stringify(filters.value);
  filters.value = defaultFilters();
  searchQuery.value = '';
  if (JSON.stringify(filters.value) === prevJson) {
    eventPage.value = 1;
    refresh(true);
  }
}

function eventKeyId(row, field) {
  return `${row.id}:${field}`;
}

function isEventKeyExpanded(row, field) {
  return expandedEventKeys.value.has(eventKeyId(row, field));
}

function toggleEventKey(row, field) {
  const key = eventKeyId(row, field);
  const next = new Set(expandedEventKeys.value);
  if (next.has(key)) {
    next.delete(key);
    clearKeyCollapseTimer(eventKeyCollapseTimers, key);
  } else {
    next.add(key);
    scheduleKeyCollapse(expandedEventKeys, eventKeyCollapseTimers, key);
  }
  expandedEventKeys.value = next;
}

function accountSource(row) {
  return String(row?.source || '').trim() || EMPTY_VALUE;
}

function accountSourceKey(row) {
  return row?.id || accountSource(row);
}

function isAccountSourceApiKey(row) {
  return isSensitiveSource(accountSource(row), row?.auth_type);
}

function accountDetailSubtitle(row) {
  if (!row) return EMPTY_VALUE;
  if (!isOAuthAuthType(row.auth_type)) {
    const info = accountApiKeyDisplay(row);
    return info.secondary ? `${info.primary} · ${info.secondary}` : info.primary;
  }
  const source = accountSource(row);
  return isSensitiveSource(source, row?.auth_type) ? maskSecretSummary(source) : source;
}

function resolvedApiKeyProviderName(row) {
  void configProviderTick.value;
  if (!row) return '';
  const meta = lookupConfigProviderMeta(configProviderIndex.value, row);
  if (meta?.providerName) return meta.providerName;
  return String(row.provider_name || row.account_id || '').trim();
}

function resolvedApiKeyBaseUrl(row) {
  void configProviderTick.value;
  if (!row) return '';
  const meta = lookupConfigProviderMeta(configProviderIndex.value, row);
  if (meta?.baseUrl) return meta.baseUrl;
  return String(row.base_url || '').trim();
}

function accountApiKeyDisplay(row) {
  return resolveApiKeySourceDisplay({
    providerName: resolvedApiKeyProviderName(row),
    baseUrl: resolvedApiKeyBaseUrl(row),
    source: accountSource(row),
    authType: row?.auth_type || '',
    expanded: isAccountSourceExpanded(row),
  });
}

function accountFileName(row) {
  const inv = lookupOAuthInventory(row);
  if (inv?.fileName) return inv.fileName;
  const authId = String(row?.auth_id || row?.auth_file_snapshot || '').trim();
  if (authId && authId !== accountSource(row) && !authId.startsWith('auth-index::')) {
    return authId.split('/').pop() || authId;
  }
  return '';
}

const oauthInventoryIndex = computed(() => {
  const byIndex = new Map();
  const byId = new Map();
  const byFile = new Map();
  const byEmailProvider = new Map();
  for (const item of oauthInventory.value) {
    if (item.authIndex) byIndex.set(String(item.authIndex).trim(), item);
    if (item.authId) byId.set(String(item.authId).trim(), item);
    if (item.fileName) {
      byFile.set(String(item.fileName).trim().toLowerCase(), item);
    }
    const prov = String(item.provider || '').trim().toLowerCase();
    for (const candidate of [item.email, item.displayName, item.source]) {
      const clean = String(candidate || '').trim().toLowerCase();
      if (clean && clean !== 'unknown') {
        const key = `${prov}|${clean}`;
        if (!byEmailProvider.has(key)) byEmailProvider.set(key, item);
      }
    }
  }
  return { byIndex, byId, byFile, byEmailProvider };
});

function lookupOAuthInventory(row) {
  if (!row) return null;
  const idx = oauthInventoryIndex.value;
  const authIndex = String(row.auth_index || row.authIndex || '').trim();
  if (authIndex && idx.byIndex.has(authIndex)) return idx.byIndex.get(authIndex);
  const authId = String(row.auth_id || row.authId || row.auth_file_snapshot || '').trim();
  if (authId && idx.byId.has(authId)) return idx.byId.get(authId);
  if (authId) {
    const base = authId.split('/').pop().toLowerCase();
    if (idx.byFile.has(base)) return idx.byFile.get(base);
  }
  const fileName = String(row.file_name || row.fileName || '').trim().toLowerCase();
  if (fileName && idx.byFile.has(fileName)) return idx.byFile.get(fileName);
  const prov = String(row.auth_provider_snapshot || row.provider || '').trim().toLowerCase();
  for (const candidate of [row.source, row.account_snapshot, row.email]) {
    const clean = String(candidate || '').trim().toLowerCase();
    if (clean && clean !== 'unknown') {
      const hit = idx.byEmailProvider.get(`${prov}|${clean}`);
      if (hit) return hit;
    }
  }
  return null;
}

function canonicalQuotaIdentityRow(row, inventoryItem = null) {
  const inv = inventoryItem || lookupOAuthInventory(row);
  return {
    id: row?.id || inv?.rowKey || '',
    auth_provider_snapshot: row?.auth_provider_snapshot || row?.provider || inv?.provider || '',
    provider: row?.provider || row?.auth_provider_snapshot || inv?.provider || '',
    auth_type: row?.auth_type || inv?.authType || 'oauth',
    auth_id: row?.auth_id || row?.auth_file_snapshot || inv?.authId || '',
    auth_index: row?.auth_index || inv?.authIndex || '',
    file_name: row?.file_name || inv?.fileName || '',
    source: row?.source || inv?.source || inv?.email || '',
  };
}

function accountSupportsQuota(row) {
  if (!row) return false;
  return supportsOAuthQuota(row.auth_provider_snapshot || row.provider, row.auth_type);
}

function resolveQuotaWindowsForRow(row) {
  // Touch reactive tick so probes/inventory updates recompute capsules immediately.
  void quotaCacheTick.value;
  if (!accountSupportsQuota(row)) return [];
  const inv = lookupOAuthInventory(row);
  const keyRow = canonicalQuotaIdentityRow(row, inv);
  const provider = keyRow.auth_provider_snapshot || keyRow.provider || '';
  const cached = getQuotaCacheEntry(quotaCacheKey(keyRow), quotaNowMs.value);
  if (cached?.result && !isProbeFailure(cached.result)) {
    const wins = credentialQuotaWindowsFromProbe(cached.result, quotaNowMs.value, provider);
    if (wins.length) return wins;
  }
  if (inv?.quotaWindows) {
    return credentialQuotaWindowsFromProbe(inv, quotaNowMs.value, provider);
  }
  return [];
}

function accountQuotaCapsule(row) {
  if (!accountSupportsQuota(row)) return null;
  const windows = resolveQuotaWindowsForRow(row);
  if (!windows.length) return null;
  const chip = accountProviderChip(row);
  return buildFusedQuotaCapsule(windows, {
    providerTag: chip?.tag || '',
    compactMobile: isCompactViewport.value,
  });
}

function isAccountSourceExpanded(row) {
  return expandedAccountSources.value.has(accountSourceKey(row));
}

function toggleAccountSource(row) {
  const key = accountSourceKey(row);
  const next = new Set(expandedAccountSources.value);
  if (next.has(key)) {
    next.delete(key);
    clearKeyCollapseTimer(accountSourceCollapseTimers, key);
  } else {
    next.add(key);
    scheduleKeyCollapse(expandedAccountSources, accountSourceCollapseTimers, key);
  }
  expandedAccountSources.value = next;
}

function clearKeyCollapseTimer(timers, key) {
  const timer = timers.get(key);
  if (timer) clearTimeout(timer);
  timers.delete(key);
}

function scheduleKeyCollapse(expandedKeys, timers, key) {
  clearKeyCollapseTimer(timers, key);
  timers.set(key, setTimeout(() => {
    const next = new Set(expandedKeys.value);
    next.delete(key);
    expandedKeys.value = next;
    timers.delete(key);
  }, API_KEY_AUTO_COLLAPSE_MS));
}

function clearKeyCollapseTimers() {
  for (const [key] of eventKeyCollapseTimers) clearKeyCollapseTimer(eventKeyCollapseTimers, key);
  for (const [key] of accountSourceCollapseTimers) clearKeyCollapseTimer(accountSourceCollapseTimers, key);
}

function selectAccountAPIKey(row) {
  selectedAccountId.value = row?.id || '';
  selectedQuotaKey.value = row ? quotaCacheKey(row) : '';
  quotaLoading.value = false;
  accountQuota.value = emptyAccountQuota();
  if (!accountSupportsQuota(row)) return;
  void openOAuthQuotaDrawer(row);
}

function findMatchingAccountStatsRow(row) {
  if (!row) return null;
  const rows = accountApiKeyRows.value || [];
  if (row.id && rows.some((r) => r.id === row.id)) {
    return rows.find((r) => r.id === row.id) || null;
  }
  return rows.find((r) => sameAccountIdentity(row, r)) || null;
}

function mergeDrawerUsageResponseItems(nextMap, payloadTargets, items) {
  const expected = new Map();
  for (const target of payloadTargets) {
    expected.set(target.request_key, target);
    expected.set(normalizeUsageRequestKey(target.request_key), target);
  }
  for (const item of Array.isArray(items) ? items : []) {
    const rawKey = item?.request_key;
    const normKey = normalizeUsageRequestKey(rawKey);
    const target = expected.get(rawKey) || expected.get(normKey);
    if (target && item.from_ms === target.from_ms && item.to_ms === target.to_ms && item.period === target.period) {
      const canonical = item.request_key === target.request_key ? item : { ...item, request_key: target.request_key };
      nextMap.set(target.request_key, canonical);
    }
  }
}

async function openOAuthQuotaDrawer(row, { fromEvent = null } = {}) {
  if (!accountSupportsQuota(row)) return;
  const matchingAccount = findMatchingAccountStatsRow(row);
  const target = matchingAccount || row;
  if (matchingAccount?.id) {
    selectedAccountId.value = matchingAccount.id;
  }
  drawerTargetRow.value = target;
  drawerSourceEvent.value = fromEvent || null;
  drawerNotice.value = '';
  drawerUsageByRequestKey.value = new Map();
  quotaDrawerOpen.value = true;

  // Ensure OAuth inventory metadata is available when opening from Events/Accounts.
  if (!oauthInventory.value.length && props.ready) {
    await loadOAuthInventory();
  }
  if (!quotaDrawerOpen.value || drawerTargetRow.value !== target) return;

  const inv = lookupOAuthInventory(target);
  const keyRow = canonicalQuotaIdentityRow(target, inv);
  const key = quotaCacheKey(keyRow);
  selectedQuotaKey.value = key;
  const cached = getQuotaCacheEntry(key);
  if (cached?.result) {
    drawerProbeResult.value = cached.result;
    drawerProbeFetchedAt.value = cached.fetchedAt || Date.now();
    applyQuotaResultForDisplay(cached.result);
    await refreshQuotaDrawer({ force: false });
    return;
  }
  drawerProbeResult.value = null;
  drawerProbeFetchedAt.value = 0;
  if (inv?.quotaWindows) {
    drawerWindows.value = credentialQuotaWindowsFromProbe(inv, Date.now(), keyRow.provider);
  } else {
    drawerWindows.value = [];
  }
  await refreshQuotaDrawer({ force: false });
}

async function refreshQuotaDrawer({ force = true } = {}) {
  const target = drawerTargetRow.value;
  if (!target || !props.proxyCall) return;
  const generation = ++drawerGeneration;
  const isCurrent = () => generation === drawerGeneration && quotaDrawerOpen.value && drawerTargetRow.value === target;

  const inv = lookupOAuthInventory(target);
  const keyRow = canonicalQuotaIdentityRow(target, inv);
  const key = quotaCacheKey(keyRow);
  const rowKey = inv?.rowKey || keyRow.auth_index || keyRow.auth_id || keyRow.file_name || key;
  drawerProbing.value = true;
  drawerNotice.value = '';
  try {
    let probe = null;
    let usingInventorySnapshot = false;
    const cached = !force ? getQuotaCacheEntry(key) : null;
    if (cached?.result) {
      probe = cached.result;
      drawerProbeFetchedAt.value = cached.fetchedAt || Date.now();
    } else {
      const invWindows = !force && inv?.quotaWindows
        ? credentialQuotaWindowsFromProbe(inv, Date.now(), keyRow.provider)
        : [];
      const invValid = invWindows.length > 0 && invWindows.every(
        (w) => !w.stale && !(w.cycleEndMs != null && w.cycleEndMs <= Date.now()) && w.modelScope && w.modelScope !== 'unknown',
      );
      if (invValid) {
        usingInventorySnapshot = true;
        probe = { quotaWindows: invWindows.map((w) => w.raw || w), planType: inv.planLabel || '' };
      } else {
        const response = await getOrCreateQuotaRequest(key, () => fetchQuotaResult(keyRow));
        const fetchedAt = Date.now();
        setQuotaCacheEntry(key, response.result, response.cooldownMs, fetchedAt);
        quotaCacheTick.value += 1;
        probe = response.result;
        drawerProbeFetchedAt.value = fetchedAt;
      }
    }
    if (!isCurrent()) return;
    drawerProbeResult.value = usingInventorySnapshot ? null : probe;
    if (probe) applyQuotaResultForDisplay(probe);
    quotaNowMs.value = Date.now();
    const credForTargets = {
      rowKey,
      provider: keyRow.provider,
      authIndex: keyRow.auth_index,
      authId: keyRow.auth_id,
      fileName: keyRow.file_name,
      displayName: inv?.displayName || accountSource(target),
      email: inv?.email || '',
      source: keyRow.source,
    };
    const { windows, targets } = buildAccountWindowUsageTargets(credForTargets, probe || {}, quotaNowMs.value);
    drawerWindows.value = windows;
    if (!usingInventorySnapshot && isProbeFailure(probe)) {
      drawerNotice.value = t('monitoring.credentials.refreshFailed', { error: probeFailureMessage(probe) || t('monitoring.authCard.noQuota') });
    }
    drawerUsageByRequestKey.value = new Map();
    const payloadTargets = targets.map(({ definition, ...item }) => item);
    if (payloadTargets.length) {
      try {
        const resp = await props.proxyCall({
          method: 'POST',
          path: '/v0/management/monitoring/account-window-usage',
          body: { windows: payloadTargets },
        });
        if (!isCurrent()) return;
        const next = new Map();
        mergeDrawerUsageResponseItems(next, payloadTargets, resp?.items);
        drawerUsageByRequestKey.value = next;
      } catch (err) {
        if (isCurrent()) {
          drawerNotice.value = t('monitoring.credentials.usageFailed', { error: err?.message || String(err) });
        }
      }
    }
  } catch (err) {
    if (isCurrent()) {
      drawerNotice.value = t('monitoring.credentials.refreshFailed', { error: err?.message || String(err) });
    }
  } finally {
    if (isCurrent()) {
      drawerProbing.value = false;
    }
  }
}

function closeQuotaDrawer() {
  quotaDrawerOpen.value = false;
  drawerNotice.value = '';
}

function filterFromQuotaDrawer() {
  const target = drawerTargetRow.value;
  closeQuotaDrawer();
  if (target) filterAccountAPIKey(target);
}

function openInspectionFromQuotaDrawer() {
  closeQuotaDrawer();
  emit('open-inspection');
}

function openEventFromQuotaDrawer() {
  const ev = drawerSourceEvent.value;
  closeQuotaDrawer();
  if (ev) selectedEvent.value = ev;
}

function openQuotaFromSelectedEvent() {
  const ev = selectedEvent.value;
  if (!accountSupportsQuota(ev)) return;
  selectedEvent.value = null;
  void openOAuthQuotaDrawer(ev, { fromEvent: ev });
}

const drawerCredential = computed(() => {
  const target = drawerTargetRow.value;
  if (!target) return null;
  const inv = lookupOAuthInventory(target);
  const probe = drawerProbeResult.value;
  const meta = probe?.authMetadata || inv?.metadata || {};
  const provider = String(target.auth_provider_snapshot || target.provider || inv?.provider || meta.provider || '').trim();
  const authType = String(target.auth_type || inv?.authType || meta.authType || 'oauth').trim();
  const email = inv?.email || meta.email || (isSensitiveSource(accountSource(target), authType) ? accountSource(target) : '');
  const displayName = inv?.displayName || email || accountSource(target);
  const fileName = inv?.fileName || probe?.fileName || meta.name || accountFileName(target);
  const rowKey = inv?.rowKey || target.auth_index || target.auth_id || fileName || target.id || 'drawer-cred';
  const baseCred = {
    rowKey,
    provider,
    authType: formatAuthType(authType),
    providerChip: providerChip(provider, authType),
    displayName,
    maskedEmail: email ? maskEmail(email) : (isSensitiveSource(displayName, authType) ? maskSecretSummary(displayName) : displayName),
    fileName,
    path: inv?.path || meta.path || fileName,
    status: inv?.status || probe?.status || meta.status || '',
    disabled: Boolean(inv?.disabled || probe?.disabled || meta.disabled),
    unavailable: Boolean(inv?.unavailable || meta.unavailable),
    statusMessage: formatQuotaStatusMessage(inv?.statusMessage || meta.statusMessage || ''),
    priority: inv?.priority ?? meta.priority ?? null,
    weight: inv?.weight ?? meta.weight ?? null,
    projectId: inv?.projectId || meta.projectId || '',
    accountId: inv?.accountId || meta.account || '',
    note: inv?.note || meta.note || '',
    lastRefresh: inv?.lastRefresh ? formatMetadataDate(inv.lastRefresh) : (meta.lastRefresh ? formatMetadataDate(meta.lastRefresh) : ''),
    updatedAt: inv?.updatedAt ? formatMetadataDate(inv.updatedAt) : (meta.updatedAt ? formatMetadataDate(meta.updatedAt) : ''),
    quotaWindows: drawerWindows.value,
    probe,
  };
  const availability = resolveAvailability(baseCred, probe, t);
  const rawPlan = planLabelFrom(probe, inv || { planType: target.plan_type || target.planType });
  return {
    ...baseCred,
    planLabel: formatOAuthPlanType(rawPlan, provider),
    availabilityLabel: availability.label,
    availabilityTone: availability.tone,
    probeFailed: isProbeFailure(probe),
  };
});

const drawerHistory = computed(() => {
  const target = drawerTargetRow.value;
  if (!target) return null;
  const inv = lookupOAuthInventory(target);
  if (inv?.history && Number(inv.history.requests || 0) > 0) {
    return inv.history;
  }
  const acct = findMatchingAccountStatsRow(target) || target;
  if (acct && Number(acct.calls || 0) > 0) {
    return {
      requests: Number(acct.calls || 0),
      tokens: Number(acct.total_tokens || 0),
      cost: Number(acct.total_cost ?? acct.cost ?? 0),
      successRate: acct.success_rate ?? null,
      costComplete: acct.cost_complete !== false && !(Number(acct.unpriced_calls || 0) > 0),
      unpricedCalls: Number(acct.unpriced_calls || 0),
      lastSeenMs: acct.last_seen_ms ?? null,
    };
  }
  return inv?.history || null;
});

const drawerHistoryToMs = computed(() => {
  const target = drawerTargetRow.value;
  if (!target) return 0;
  const inv = lookupOAuthInventory(target);
  if (inv?.history && Number(inv.history.requests || 0) > 0) return quotaNowMs.value;
  return resolveRange().toMs;
});

const drawerHistoryFromMs = computed(() => {
  const target = drawerTargetRow.value;
  if (!target) return 0;
  const inv = lookupOAuthInventory(target);
  if (inv?.history && Number(inv.history.requests || 0) > 0) {
    return Math.max(1, quotaNowMs.value - 90 * 24 * 3600 * 1000);
  }
  return resolveRange().fromMs;
});

const drawerWindowCards = computed(() => {
  const cred = drawerCredential.value;
  if (!cred || !drawerWindows.value.length) return [];
  const fmt = (ms) => formatCompactDateTime(ms, locale.value, analyticsTimeZone.value || undefined);
  return drawerWindows.value.map((definition) => {
    const presentation = resolveWindowUsagePresentation(definition, drawerUsageByRequestKey.value, cred.rowKey, quotaNowMs.value);
    return {
      key: definition.key,
      kind: definition.kind,
      label: definition.label,
      groupId: definition.groupId || '',
      groupLabel: definition.groupLabel || '',
      bucketLabel: definition.bucketLabel || definition.label,
      models: Array.isArray(definition.models) ? definition.models : [],
      remainingPercent: definition.remainingPercent,
      usedPercent: definition.usedPercent,
      resetLabel: definition.resetAtMs ? fmt(definition.resetAtMs) : '',
      previous: presentation.previous,
      current: presentation.current,
      forecast: presentation.forecast,
      previousPeriod: presentation.previousPeriod,
      previousRangeLabel: formatWindowRange(presentation.previousFromMs, presentation.previousToMs, fmt),
      currentRangeLabel: formatWindowRange(presentation.currentFromMs, presentation.currentToMs, fmt),
    };
  });
});

const drawerHealth = computed(() => {
  const target = drawerTargetRow.value;
  if (!target) return null;
  const acct = findMatchingAccountStatsRow(target);
  const blocks = accountHealthBlocks(acct || target);
  if (!blocks.some((b) => b !== null)) return null;
  return {
    blocks,
    successCalls: Number(acct?.success_calls ?? blocks.filter((b) => b === true).length),
    failureCalls: Number(acct?.failure_calls ?? blocks.filter((b) => b === false).length),
    successRate: acct?.success_rate ?? null,
  };
});

const drawerSubscriptionSummary = computed(() => {
  const probe = drawerProbeResult.value;
  const meta = probe?.quotaMetadata || {};
  const renewalRaw = probe?.subscriptionActiveUntil || meta.subscriptionActiveUntil || null;
  const resetCount = probe?.resetCreditsAvailableCount ?? meta.resetCreditsAvailableCount ?? null;
  const resetErr = probe?.resetCreditsError || meta.resetCreditsError || '';
  const extra = probe?.extraUsage || meta.extraUsage || null;
  const renewalLabel = renewalRaw ? formatMetadataDate(renewalRaw) : '';
  const extraUsageLabel = extra?.is_enabled ? formatExtraUsage(extra) : '';
  if (!renewalLabel && resetCount == null && !extraUsageLabel && !resetErr) return null;
  return {
    renewalLabel,
    resetCreditsCount: resetCount,
    resetCreditsError: resetErr,
    extraUsageLabel,
  };
});

const drawerContextLabel = computed(() => {
  const ev = drawerSourceEvent.value;
  if (!ev) return '';
  const timeText = ev.timestamp_ms ? formatTime(ev.timestamp_ms) : '';
  const modelText = requestedModelName(ev) || ev.model || '';
  return t('monitoring.quotaDrawer.fromEventContext', {
    time: timeText || EMPTY_VALUE,
    model: modelText || EMPTY_VALUE,
  });
});

const drawerProbeMetaText = computed(() => {
  if (drawerProbing.value) return t('monitoring.authCard.querying');
  if (!drawerProbeFetchedAt.value) return '';
  const ageSec = Math.max(0, Math.round((quotaNowMs.value - drawerProbeFetchedAt.value) / 1000));
  if (ageSec < 60) return t('monitoring.quotaDrawer.probedJustNow');
  return t('monitoring.quotaDrawer.probedMinutesAgo', { minutes: Math.floor(ageSec / 60) });
});

function formatDrawerCompact(value) {
  return formatCompactNumber(value);
}

function formatDrawerPercent(value) {
  return formatSuccessRate(value);
}

function formatDrawerCostText(metrics) {
  return formatCredentialCost(metrics, t('monitoring.costEstimate.estimateUnavailable'));
}

function accountProviderChip(row) {
  return providerChip(row?.auth_provider_snapshot || row?.provider, row?.auth_type);
}

function accountRecentPattern(row) {
  return eventRows.value
    .filter(event => sameAccountIdentity(event, row))
    .slice(0, 20)
    .map(event => !event.failed)
    .reverse();
}

function accountHealthBlocks(row) {
  const pattern = accountRecentPattern(row);
  const idleCount = Math.max(0, 20 - pattern.length);
  return Array.from({length: 20}, (_, index) => index < idleCount ? null : pattern[index - idleCount]);
}

function sameAccountIdentity(event, row) {
  const eventProvider = String(event?.auth_provider_snapshot || event?.provider || '').trim().toLowerCase();
  const rowProvider = String(row?.auth_provider_snapshot || row?.provider || '').trim().toLowerCase();
  if (eventProvider && rowProvider && eventProvider !== rowProvider) return false;
  const eventType = String(event?.auth_type || '').trim().toLowerCase();
  const rowType = String(row?.auth_type || '').trim().toLowerCase();
  if (eventType && rowType && eventType !== rowType) return false;
  if (row?.auth_index) return String(event?.auth_index || '') === String(row.auth_index);
  if (row?.auth_id) return String(event?.auth_file_snapshot || event?.auth_id || '') === String(row.auth_id);
  if (row?.api_key_hash && row.api_key_hash !== 'unknown') {
    return String(event?.api_key_hash || '') === String(row.api_key_hash);
  }
  return String(event?.source || '').trim() === accountSource(row);
}

function matchInspectionResult(results, row) {
  const rawSource = String(row?.source || '').trim().toLowerCase();
  const source = rawSource && rawSource !== 'unknown' && rawSource !== EMPTY_VALUE.toLowerCase() ? rawSource : '';
  const provider = String(row?.auth_provider_snapshot || '').trim().toLowerCase();
  const authType = String(row?.auth_type || '').trim().toLowerCase();
  const authIndex = String(row?.auth_index || '').trim();
  const authId = String(row?.auth_id || '').trim();
  const sameIdentity = (item) => {
    if (provider && String(item.provider || '').trim().toLowerCase() !== provider) return false;
    if (authType && item.authType && String(item.authType).trim().toLowerCase() !== authType) return false;
    return true;
  };
  const items = (results || []).filter(sameIdentity);
  return items.find(item => authIndex && String(item.authIndex || '').trim() === authIndex)
    || items.find(item => authId && String(item.authId || '').trim() === authId)
    || (source && items.find(item => String(item.displayAccount || '').trim().toLowerCase() === source))
    || (source && source.length >= 3 && items.find(item => String(item.fileName || '').trim().toLowerCase().includes(source)))
    || null;
}

function emptyAccountQuota() {
  return {
    planType: '', fileName: '', disabled: false, authMetadata: null,
    subscriptionActiveUntil: null, resetCreditsAvailableCount: null,
    resetCreditsApplicableAvailableCount: null, resetCredits: [], resetCreditsError: '',
    extraUsage: null, groups: [], windows: [], quotaMode: '', message: '',
  };
}

const hasQuotaSummary = computed(() => {
  const quota = accountQuota.value;
  return Boolean(
    quota.planType || quota.subscriptionActiveUntil || quota.resetCreditsAvailableCount != null ||
    quota.extraUsage || quota.groups.length || quota.windows.length
  );
});

function quotaResultHasData(result) {
  const metadata = result?.quotaMetadata || {};
  const windows = (Array.isArray(result?.quotaWindows) && result.quotaWindows.length > 0)
    || (Array.isArray(metadata.windows) && metadata.windows.length > 0);
  const groups = Array.isArray(metadata.groups) && metadata.groups.some(group => Array.isArray(group?.buckets) && group.buckets.length > 0);
  const extraUsage = (result?.extraUsage && typeof result.extraUsage === 'object')
    || (metadata.extraUsage && typeof metadata.extraUsage === 'object');
  return Boolean(
    result?.planType || metadata.planType || result?.subscriptionActiveUntil || metadata.subscriptionActiveUntil ||
    result?.resetCreditsAvailableCount != null || metadata.resetCreditsAvailableCount != null ||
    (Array.isArray(result?.resetCredits) && result.resetCredits.length > 0) ||
    (Array.isArray(metadata.resetCredits) && metadata.resetCredits.length > 0) ||
    extraUsage || windows || groups
  );
}

function remainingTextFromWindow(window, remaining) {
  if (typeof window.remainingText === 'string' && window.remainingText.trim()) return window.remainingText;
  if (Number.isFinite(remaining)) return t('monitoring.authCard.remaining', { value: remaining });
  return '';
}

function numberOrNullValue(value) {
  const number = Number(value);
  return Number.isFinite(number) ? number : null;
}

function clampPercent(value) {
  const number = numberOrNullValue(value);
  return number == null ? null : Math.max(0, Math.min(100, number));
}

function quotaGroupsFromResult(result) {
  const meta = result?.quotaMetadata || {};
  const groups = Array.isArray(meta.groups) ? meta.groups : [];
  return groups.map((group, groupIndex) => ({
    id: group?.id || `quota-group-${groupIndex}`,
    label: group?.label || t('monitoring.authCard.quota'),
    description: group?.description || '',
    buckets: (Array.isArray(group?.buckets) ? group.buckets : []).map((bucket, bucketIndex) => {
      const fraction = numberOrNullValue(bucket?.remainingFraction);
      const remainingPercent = clampPercent(bucket?.remainingPercent ?? (fraction == null ? null : fraction * 100)) ?? 0;
      return {
        id: bucket?.id || `${groupIndex}-${bucketIndex}`,
        label: bucket?.label || bucket?.id || t('monitoring.authCard.quota'),
        remainingPercent,
        resetAt: bucket?.resetAt || '',
      };
    }),
  })).filter(group => group.buckets.length);
}

function formatQuotaAmount(value) {
  const number = numberOrNullValue(value);
  if (number == null) return '';
  return new Intl.NumberFormat(locale.value || undefined, {style: 'currency', currency: 'USD'}).format(number / 100);
}

function quotaWindowsFromResult(result) {
  const rawWindows = Array.isArray(result?.quotaWindows)
    ? result.quotaWindows
    : (Array.isArray(result?.quotaMetadata?.windows) ? result.quotaMetadata.windows : []);
  return normalizeQuotaWindows({...(result || {}), quotaWindows: rawWindows}).map((window, index) => {
    const raw = window.raw || rawWindows.find((w) => w?.id && w.id === window.id) || rawWindows[index] || {};
    const remainingPercent = clampPercent(raw.remainingPercent ?? (window.hasUsedPercent ? 100 - window.usedPercent : null));
    const used = numberOrNullValue(raw.used);
    const limit = numberOrNullValue(raw.limit);
    const remaining = numberOrNullValue(raw.remaining);
    const amountWindow = ['monthly', 'on-demand'].includes(String(raw.kind || '').toLowerCase());
    const amountLabel = amountWindow && limit != null
      ? `${formatQuotaAmount(remaining ?? Math.max(0, limit - (used || 0)))} / ${formatQuotaAmount(limit)}`
      : '';
    const usedLabel = raw.kind === 'product' && window.hasUsedPercent
      ? t('monitoring.authCard.usedPercent', {value: Math.round(window.usedPercent)})
      : (used != null && limit != null && !amountWindow ? `${fmtCompact(used)} / ${fmtCompact(limit)}` : '');
    return {
      ...window,
      kind: raw.kind || '',
      used,
      limit,
      hasRemainingPercent: Number.isFinite(remainingPercent),
      remainingPercent: Number.isFinite(remainingPercent) ? remainingPercent : 0,
      amountLabel,
      usedLabel,
      description: raw.description || '',
      remainingText: remainingTextFromWindow(window, window.remaining),
    };
  });
}

function formatAuthType(value) {
  const type = String(value || '').trim().toLowerCase();
  if (type === 'oauth' || type === 'oauth2') return 'OAuth';
  if (type === 'apikey' || type === 'api_key' || type === 'api-key' || type === 'api') return 'API Key';
  return value || EMPTY_VALUE;
}

function formatBytes(value) {
  const bytes = numberOrNullValue(value);
  if (bytes == null) return EMPTY_VALUE;
  if (bytes < 1024) return `${Math.round(bytes)} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  if (bytes < 1024 * 1024 * 1024) return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
  return `${(bytes / (1024 * 1024 * 1024)).toFixed(1)} GB`;
}

function formatMetadataDate(value) {
  if (value == null || value === '') return EMPTY_VALUE;
  let timestamp = numberOrNullValue(value);
  if (timestamp != null) {
    if (timestamp > 0 && timestamp < 1e11) timestamp *= 1000;
  } else {
    timestamp = Date.parse(String(value));
  }
  if (!Number.isFinite(timestamp)) return String(value);
  return new Date(timestamp).toLocaleString(locale.value || undefined, {hour12: false});
}

function formatQuotaReset(value) {
  if (!value) return '';
  const formatted = formatMetadataDate(value);
  return formatted === EMPTY_VALUE ? String(value) : formatted;
}

function formatQuotaResetRelative(value) {
  return formatQuotaResetRelativeValue(value, quotaNowMs.value, locale.value);
}

function formatPlanType(value, provider = '') {
  const formatted = formatOAuthPlanType(value, provider);
  return formatted || EMPTY_VALUE;
}

function formatExtraUsage(extra) {
  const used = numberOrNullValue(extra?.used_credits ?? extra?.usedCredits);
  const limit = numberOrNullValue(extra?.monthly_limit ?? extra?.monthlyLimit);
  if (used == null && limit == null) return EMPTY_VALUE;
  const format = value => value == null ? EMPTY_VALUE : new Intl.NumberFormat(locale.value || undefined, {style: 'currency', currency: 'USD'}).format(value / 100);
  return `${format(used)} / ${format(limit)}`;
}

function quotaTone(remainingPercent) {
  const remaining = numberOrNullValue(remainingPercent);
  if (remaining != null && remaining < 20) return 'bad';
  if (remaining != null && remaining < 35) return 'warn';
  return '';
}

function quotaWindowLabel(window) {
  return window?.label || window?.kind || t('monitoring.authCard.quota');
}

function isSelectedQuotaKey(key) {
  return Boolean(key && selectedQuotaKey.value === key);
}

function applyQuotaResultForDisplay(result) {
  applyQuotaResult(result || {});
  if (!hasQuotaSummary.value && !accountQuota.value.message) {
    accountQuota.value.message = t('monitoring.authCard.noQuota');
  }
}

function applyCachedQuotaResult(key, entry) {
  if (!isSelectedQuotaKey(key)) return;
  applyQuotaResultForDisplay(entry?.result || {});
}

function applyQuotaResult(result) {
  const quota = result?.quotaMetadata || {};
  const rawAuthMetadata = result?.authMetadata || {
    id: result?.authId || selectedAccount.value?.auth_id || '',
    authIndex: result?.authIndex || selectedAccount.value?.auth_index || '',
    name: result?.fileName || '',
    email: result?.displayAccount || accountSource(selectedAccount.value),
    provider: result?.provider || selectedAccount.value?.auth_provider_snapshot || '',
    authType: result?.authType || selectedAccount.value?.auth_type || '',
    disabled: Boolean(result?.disabled),
  };
  const authMetadata = {
    ...rawAuthMetadata,
    statusMessage: formatQuotaStatusMessage(rawAuthMetadata?.statusMessage),
  };
  accountQuota.value = {
    ...emptyAccountQuota(),
    planType: result?.planType || quota.planType || '',
    fileName: result?.fileName || authMetadata?.name || '',
    disabled: Boolean(result?.disabled || authMetadata?.disabled),
    authMetadata,
    subscriptionActiveUntil: result?.subscriptionActiveUntil || quota.subscriptionActiveUntil || null,
    resetCreditsAvailableCount: result?.resetCreditsAvailableCount ?? quota.resetCreditsAvailableCount ?? null,
    resetCreditsApplicableAvailableCount: result?.resetCreditsApplicableAvailableCount ?? quota.resetCreditsApplicableAvailableCount ?? null,
    resetCredits: Array.isArray(result?.resetCredits) ? result.resetCredits : (Array.isArray(quota.resetCredits) ? quota.resetCredits : []),
    resetCreditsError: result?.resetCreditsError || quota.resetCreditsError || '',
    extraUsage: result?.extraUsage || quota.extraUsage || null,
    groups: quotaGroupsFromResult(result || {}),
    windows: quotaWindowsFromResult(result || {}),
    quotaMode: quota.mode || '',
    message: formatQuotaStatusMessage(quota.quotaError || result?.errorDetail || result?.actionReason || result?.error || ''),
  };
}

async function loadLatestInspectionResult(row) {
  const runsResp = await props.proxyCall({ method: 'GET', path: '/v0/management/codex-inspection/runs', query: 'limit=8' });
  const runs = Array.isArray(runsResp?.items) ? runsResp.items : [];
  const completed = runs.find(run => run.status === 'completed');
  if (!completed?.id) return null;
  const detail = await props.proxyCall({ method: 'GET', path: `/v0/management/codex-inspection/runs/${completed.id}` });
  return matchInspectionResult(detail?.results || [], row);
}

async function fetchQuotaResult(row) {
  let probed = null;
  try {
    probed = await props.proxyCall({
      method: 'POST',
      path: '/v0/management/account-quota-probe',
      body: {
        authId: row.auth_id || '',
        authIndex: row.auth_index || '',
        authType: row.auth_type || '',
        provider: row.auth_provider_snapshot || '',
        source: String(row?.source || '').trim() === 'unknown' ? '' : String(row?.source || '').trim(),
        fileName: row.file_name || '',
      },
    });

    // A current failure is authoritative; old healthy metadata must not hide it.
    if (probed && (isProbeFailure(probed) || quotaResultHasData(probed))) {
      return {result: probed, cooldownMs: isProbeFailure(probed) ? QUOTA_ERROR_COOLDOWN_MS : QUOTA_PROBE_COOLDOWN_MS};
    }

    const stored = await loadLatestInspectionResult(row);
    if (stored && quotaResultHasData(stored)) {
      return {result: stored, cooldownMs: QUOTA_PROBE_COOLDOWN_MS};
    }

    if (probed && !probed.error) {
      return {result: probed, cooldownMs: QUOTA_PROBE_COOLDOWN_MS};
    }

    return {
      result: {...(stored || {}), error: probed?.error || t('monitoring.authCard.noQuota')},
      cooldownMs: QUOTA_ERROR_COOLDOWN_MS,
    };
  } catch (error) {
    return {
      result: {actionReason: error.message || String(error), error: error.message || String(error)},
      cooldownMs: QUOTA_ERROR_COOLDOWN_MS,
    };
  }
}

async function queryAccountQuota(row, {force = false} = {}) {
  if (!row || !props.proxyCall) return;
  const key = quotaCacheKey(row);
  const cached = getQuotaCacheEntry(key);
  if (!force && cached) {
    applyCachedQuotaResult(key, cached);
    return cached.result;
  }

  if (isSelectedQuotaKey(key)) quotaLoading.value = true;
  try {
    const response = await getOrCreateQuotaRequest(key, () => fetchQuotaResult(row));
    setQuotaCacheEntry(key, response.result, response.cooldownMs);
    quotaCacheTick.value += 1;
    if (isSelectedQuotaKey(key)) applyQuotaResultForDisplay(response.result);
    return response.result;
  } catch (error) {
    const result = {actionReason: error.message || String(error), error: error.message || String(error)};
    setQuotaCacheEntry(key, result, QUOTA_ERROR_COOLDOWN_MS);
    quotaCacheTick.value += 1;
    if (isSelectedQuotaKey(key)) applyQuotaResultForDisplay(result);
    return result;
  } finally {
    if (isSelectedQuotaKey(key)) quotaLoading.value = false;
  }
}

function filterAccountAPIKey(row) {
  const prevJson = JSON.stringify(filters.value);
  const acctCandidate = String(row?.auth_index || row?.auth_id || row?.id || '').trim();
  const keyCandidate = String(row?.api_key_hash || '').trim();
  const source = accountSource(row);
  if (row?.auth_type === 'apikey' && keyCandidate && keyCandidate !== 'unknown') {
    filters.value.apiKeyHash = keyCandidate;
    filters.value.account = 'all';
    searchQuery.value = '';
  } else if (acctCandidate && acctCandidate !== 'unknown') {
    filters.value.account = acctCandidate;
    filters.value.apiKeyHash = 'all';
    searchQuery.value = '';
  } else {
    filters.value.account = 'all';
    filters.value.apiKeyHash = 'all';
    searchQuery.value = source === EMPTY_VALUE || source === 'unknown' ? '' : source;
  }
  activeDataTab.value = 'events';
  if (JSON.stringify(filters.value) === prevJson) {
    eventPage.value = 1;
    refresh(true);
  }
}

function setAccountFilter(row) {
  const prev = filters.value.account;
  filters.value.account = row.id || row.account_snapshot || row.account || 'all';
  activeDataTab.value = 'events';
  if (filters.value.account === prev) refresh(true);
}

function setApiKeyFilter(row) {
  const prev = filters.value.apiKeyHash;
  filters.value.apiKeyHash = row.api_key_hash || row.id || 'all';
  activeDataTab.value = 'events';
  if (filters.value.apiKeyHash === prev) refresh(true);
}

function selectModel(row) {
  selectedModelId.value = rowIdentity(row);
}

function applyModelFilter(row) {
  if (!canApplySelectedFilter(selectedModelId.value, row)) return;
  setModelFilter(row);
}

function setModelFilter(row) {
  const prev = filters.value.model;
  filters.value.model = row.model || 'all';
  activeDataTab.value = 'events';
  if (filters.value.model === prev) refresh(true);
}

function showFailureTooltip(event, row) {
  if (failureHideTimer) {
    clearTimeout(failureHideTimer);
    failureHideTimer = null;
  }
  hideModelRouteTooltip(true);
  const el = event.currentTarget;
  const rect = el.getBoundingClientRect();
  const left = Math.max(12, Math.min(rect.left, window.innerWidth - 440 - 12));
  const spaceBelow = window.innerHeight - rect.bottom - 12;
  const placement = spaceBelow >= 200 || spaceBelow >= rect.top ? 'below' : 'above';
  failureTooltip.value = {
    visible: true,
    row,
    style: placement === 'below'
        ? {top: `${rect.bottom + 8}px`, left: `${left}px`, maxWidth: '420px'}
        : {bottom: `${window.innerHeight - rect.top + 8}px`, left: `${left}px`, maxWidth: '420px'},
  };
}

function toggleFailureTooltip(event, row) {
  if (failureTooltip.value.visible && failureTooltip.value.row?.id === row.id) {
    hideFailureTooltip();
  } else {
    showFailureTooltip(event, row);
  }
}

function keepFailureTooltip() {
  if (failureHideTimer) {
    clearTimeout(failureHideTimer);
    failureHideTimer = null;
  }
}

function hideFailureTooltip() {
  if (failureHideTimer) clearTimeout(failureHideTimer);
  failureHideTimer = setTimeout(() => {
    failureTooltip.value.visible = false;
  }, 120);
}

function showModelRouteTooltip(event, row) {
  if (modelRouteHideTimer) {
    clearTimeout(modelRouteHideTimer);
    modelRouteHideTimer = null;
  }
  keepFailureTooltip();
  failureTooltip.value.visible = false;
  const el = event.currentTarget;
  const rect = el.getBoundingClientRect();
  const left = Math.max(12, Math.min(rect.left, window.innerWidth - 420 - 12));
  const spaceBelow = window.innerHeight - rect.bottom - 12;
  const estimatedHeight = 120 + (row.showResponseModel ? 70 : 0) + (row.responseModelConflict ? 130 : 0);
  const placement = spaceBelow >= estimatedHeight || spaceBelow >= rect.top ? 'below' : 'above';
  modelRouteTooltip.value = {
    visible: true,
    row,
    style: placement === 'below'
      ? {top: `${rect.bottom + 8}px`, left: `${left}px`}
      : {bottom: `${window.innerHeight - rect.top + 8}px`, left: `${left}px`},
  };
}

function toggleModelRouteTooltip(event, row) {
  if (modelRouteTooltip.value.visible && modelRouteTooltip.value.row?.id === row.id) {
    hideModelRouteTooltip(true);
  } else {
    showModelRouteTooltip(event, row);
  }
}

function keepModelRouteTooltip() {
  if (modelRouteHideTimer) {
    clearTimeout(modelRouteHideTimer);
    modelRouteHideTimer = null;
  }
}

function hideModelRouteTooltip(immediate = false) {
  if (modelRouteHideTimer) clearTimeout(modelRouteHideTimer);
  if (immediate === true) {
    modelRouteTooltip.value.visible = false;
    modelRouteHideTimer = null;
    return;
  }
  modelRouteHideTimer = setTimeout(() => {
    modelRouteTooltip.value.visible = false;
  }, 120);
}

function copyFailureText() {
  const row = failureTooltip.value.row;
  if (!row) return;
  const parts = [];
  if (row.failStatusCode) parts.push(`HTTP ${row.failStatusCode}`);
  if (row.failSummary) parts.push(decodeHtmlEntities(row.failSummary));
  const text = parts.join('\n');
  if (navigator.clipboard) {
    navigator.clipboard.writeText(text).then(() => {
      failureCopied.value = true;
      if (failureCopyTimer) clearTimeout(failureCopyTimer);
      failureCopyTimer = setTimeout(() => { failureCopied.value = false; }, 1500);
    }).catch(() => {
    });
  }
}

function decodeHtmlEntities(str) {
  return decodeHtmlEntitiesUtil(str);
}

function decodeDetailObject(obj) {
  if (!obj || typeof obj !== 'object') return obj;
  const result = {};
  for (const [key, value] of Object.entries(obj)) {
    result[key] = typeof value === 'string' ? decodeHtmlEntities(value) : value;
  }
  return result;
}

function exportEventsCsv() {
  const cols = ['timestamp_ms', 'failed', 'protocol', 'executor_type', 'provider', 'source', 'model', 'alias', 'requested_model', 'resolved_model', 'response_model', 'reasoning_effort', 'service_tier', 'response_service_tier', 'auth_index', 'account_snapshot', 'api_key_hash', 'input_tokens', 'output_tokens', 'reasoning_tokens', 'cached_tokens', 'cache_read_tokens', 'cache_creation_tokens', 'total_tokens', 'cache_hit_tokens', 'cache_hit_input_tokens', 'cache_hit_rate', 'ttft_ms', 'latency_ms', 'cost', 'fail_status_code', 'fail_summary', 'header_trace_id'];
  const csv = [cols.join(','), ...eventRows.value.map(row => cols.map(c => csvCell(row[c])).join(','))].join('\n');
  const blob = new Blob([csv], {type: 'text/csv;charset=utf-8'});
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = `monitoring-events-${Date.now()}.csv`;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

function buildEventGroupMap(events) {
  const sortedAsc = [...(events || [])].sort(
    (a, b) => Number(a.timestamp_ms || 0) - Number(b.timestamp_ms || 0) || Number(b.__id ?? 0) - Number(a.__id ?? 0)
  );
  const map = new Map();
  const sw = new Map();
  const slidingByStream = new Map();
  for (const event of sortedAsc) {
    const key = eventGroupKey(event);
    const prev = sw.get(key) ?? {total: 0, success: 0, pattern: []};
    const requestCount = prev.total + 1;
    const successCount = prev.success + (event.failed ? 0 : 1);
    const pattern = [...prev.pattern, !event.failed].slice(-10);
    sw.set(key, {total: requestCount, success: successCount, pattern});

    const group = map.get(key) ?? {calls: 0, successCalls: 0, failureCalls: 0};
    group.calls += 1;
    group.successCalls += event.failed ? 0 : 1;
    group.failureCalls += event.failed ? 1 : 0;
    map.set(key, group);

    let streamWindow = slidingByStream.get(key);
    if (!streamWindow) {
      streamWindow = new Map();
      slidingByStream.set(key, streamWindow);
    }
    const eventId = event.event_hash || event.request_id || `${event.timestamp_ms}-${event.__id}`;
    streamWindow.set(eventId, {
      requestCount,
      successRate: requestCount > 0 ? successCount / requestCount : 1,
      recentPattern: pattern,
    });
  }
  map._slidingWindow = slidingByStream;
  return map;
}

function isSeparateReasoningProvider(row) {
  const provider = String(row?.auth_provider_snapshot || row?.provider || '').trim().toLowerCase();
  const executor = String(row?.executor_type || '').trim().toLowerCase();
  if (executor === 'openaicompatexecutor' || provider === 'openai-compatibility' || provider.startsWith('openai-compatible-')) {
    return false;
  }
  const combined = `${provider} ${executor}`;
  return combined.includes('gemini') || combined.includes('aistudio') || combined.includes('antigravity') || combined.includes('vertex') || combined.includes('interaction');
}

function buildEventTableRow(row, groupMap) {
  const key = eventGroupKey(row);
  const eventId = row.event_hash || row.request_id || `${row.timestamp_ms}-${row.__id}`;
  const sliding = groupMap._slidingWindow?.get(key)?.get(eventId);
  const latencyMs = positiveNumberOrNull(row.latency_ms);
  const outputTokens = Number(row.output_tokens || 0) + (isSeparateReasoningProvider(row) ? Number(row.reasoning_tokens || 0) : 0);
  const sourceName = String(row.source || '').trim() || EMPTY_VALUE;
  const isOAuth = isOAuthAuthType(row.auth_type);
  const supportsQuota = accountSupportsQuota(row);
  const chip = providerChip(row.auth_provider_snapshot || row.provider, row.auth_type);
  const expandedSource = expandedEventKeys.value.has(`${eventId}:source`);
  const resolvedBaseUrl = isOAuth ? '' : resolvedApiKeyBaseUrl(row);
  const resolvedProviderName = isOAuth ? '' : resolvedApiKeyProviderName(row);
  const apiKeyDisplay = isOAuth
    ? null
    : resolveApiKeySourceDisplay({
        providerName: resolvedProviderName,
        baseUrl: resolvedBaseUrl,
        source: sourceName,
        authType: row.auth_type || '',
        expanded: expandedSource,
      });
  const quotaWindows = supportsQuota ? resolveQuotaWindowsForRow(row) : [];
  const quotaCapsule = supportsQuota && quotaWindows.length
    ? buildFusedQuotaCapsule(quotaWindows, {
        providerTag: chip?.tag || '',
        compactMobile: isCompactViewport.value,
      })
    : null;
  const resolvedIntensity = String(row.reasoning_effort || '').trim();
  const resolvedTier = String(row.response_service_tier || row.service_tier || '').trim();
  const built = {
    id: eventId,
    raw: row,
    isOAuth,
    supportsQuota,
    sourceName,
    sourceIsApiKey: isSensitiveSource(sourceName, row.auth_type),
    apiKeyDisplay,
    resolvedBaseUrl,
    resolvedProviderName,
    quotaCapsule,
    provider: row.auth_provider_snapshot || row.provider || EMPTY_VALUE,
    providerChip: chip,
    apiKeyHash: row.api_key_hash || EMPTY_VALUE,
    model: requestedModelName(row) || EMPTY_VALUE,
    alias: String(row.alias || '').trim(),
    mappedModel: mappedModelName(row),
    resolvedModel: mappedModelName(row),
    responseModel: responseModelName(row),
    hostResponseModel: String(row.host_response_model || '').trim(),
    observedResponseModel: String(row.observed_response_model || '').trim(),
    responseModelSource: responseModelSource(row),
    responseModelConflict: hasResponseModelConflict(row),
    showResponseModel: hasResponseModelDifference(row),
    responseModelMismatch: hasResponseModelMismatch({
      model: requestedModelName(row) || EMPTY_VALUE,
      mappedModel: mappedModelName(row),
      responseModel: responseModelName(row),
      ...row,
    }),
    hasModelDetails: hasModelRouteDetails(row),
    intensity: resolvedIntensity || '-',
    intensityDisplay: resolvedIntensity || EMPTY_VALUE,
    tier: resolvedTier || 'default',
    tierDisplay: resolvedTier || EMPTY_VALUE,
    recentPattern: (sliding?.recentPattern || []).slice(-5),
    failed: Boolean(row.failed),
    protocol: requestProtocol(row),
    protocolLabel: requestProtocolLabel(row, t),
    httpStatus: positiveNumberOrNull(row.http_status_code ?? row.status_code ?? row.response_status_code ?? row.fail_status_code),
    successRate: sliding?.successRate ?? (row.failed ? 0 : 1),
    totalCalls: sliding?.requestCount ?? 1,
    tps: latencyMs && latencyMs > 0 ? outputTokens / (latencyMs / 1000) : null,
    ttftMs: positiveNumberOrNull(row.ttft_ms),
    latencyMs,
    timestampMs: row.timestamp_ms,
    totalTokens: Number(row.total_tokens || 0),
    usageText: buildUsageText(row),
    cacheHitRate: computeCacheHitRate(row),
    cost: eventCostAmount(row),
    costMeta: eventCostMeta(row),
    costTooltip: '',
    failStatusCode: positiveNumberOrNull(row.fail_status_code),
    failSummary: row.fail_summary || '',
  };
  built.modelMeta = buildModelMeta(built, t);
  built.callsSub = formatCallsSub(fmtInt(built.totalCalls), t);
  built.tpsSub = formatTpsSub(fmtTps(built.tps), t);
  built.cacheSub = formatCacheSub(fmtCacheHitRate(built.cacheHitRate), t);
  built.costText = fmtMoney(built.cost);
  built.hints = buildEventHints({
    ...built,
    successRateText: fmtPct(built.successRate),
    totalCallsText: fmtInt(built.totalCalls),
    ttftText: fmtSeconds(built.ttftMs),
    latencyText: fmtSeconds(built.latencyMs),
    tpsText: fmtTps(built.tps),
    totalTokensText: fmtCompact(built.totalTokens),
    costText: fmtMoney(built.cost),
    cacheText: fmtCacheHitRate(built.cacheHitRate),
  }, t);
  built.costTooltip = eventCostTooltip(row) || built.hints.cost;
  return built;
}

function eventGroupKey(row) {
  const source = String(row.source || '').trim() || 'unknown';
  const provider = row.auth_provider_snapshot || row.provider || '';
  const authType = row.auth_type || '';
  const stableIdentity = row.auth_index || row.auth_file_snapshot || row.api_key_hash || source;
  const model = row.model || '';
  return [source, provider, authType, stableIdentity, model].join('::');
}

function numberOrNull(v) {
  if (v == null || v === '') return null;
  const n = Number(v);
  return Number.isFinite(n) ? n : null;
}

function positiveNumberOrNull(v) {
  if (v == null || v === '') return null;
  const n = Number(v);
  return Number.isFinite(n) && n > 0 ? n : null;
}

function buildUsageText(row) {
  return buildUsageIOC(row, fmtCompact);
}

function fmtCacheHitRate(value) {
  return formatCacheHitRate(value, fmtPct, EMPTY_VALUE);
}

function eventCostAmount(row) {
  return formatEventCostAmount(row);
}

function eventCostMeta(row) {
  return formatEventCostMeta(row, t);
}

function eventCostTooltip(row) {
  return formatEventCostTooltip(row, t);
}

function aggregateCostCoverage(row) {
  return formatAggregateCostCoverage(row, t, fmtInt);
}

function aggregateCostText(row) {
  return formatAggregateCostText(row, fmtMoney, EMPTY_VALUE);
}

function pretty(v) {
  return JSON.stringify(v ?? {}, null, 2);
}

function defaultFilters() {
  return {status: 'all', provider: 'all', model: 'all', account: 'all', apiKeyHash: 'all'};
}

function startOfTodayMs() {
  const d = new Date();
  d.setHours(0, 0, 0, 0);
  return d.getTime();
}

function toLocalInput(ms) {
  const d = new Date(ms);
  const pad = n => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function shouldUseHour(fromMs, toMs) {
  return toMs - fromMs <= 48 * 3600000;
}

function pageRows(rows, page, size) {
  return rows.slice((page - 1) * size, page * size);
}

function unique(values) {
  return Array.from(new Set(values.map(v => String(v || '').trim()).filter(Boolean))).sort();
}

function uniqueObjects(items) {
  const seen = new Set();
  return items.filter(item => item.value && !seen.has(item.value) && seen.add(item.value));
}

function fmtInt(v) {
  const n = Number(v || 0);
  if (!Number.isFinite(n)) return EMPTY_VALUE;
  return formatInt(n);
}

function fmtPct(v) {
  if (v == null || Number.isNaN(Number(v))) return EMPTY_VALUE;
  const n = Number(v);
  return `${(n <= 1 ? n * 100 : n).toFixed(1)}%`;
}

function fmtMoney(v) {
  if (v == null || Number.isNaN(Number(v))) return EMPTY_VALUE;
  return '$' + Number(v).toFixed(4);
}

function fmtMs(v) {
  if (v == null || Number.isNaN(Number(v))) return EMPTY_VALUE;
  return `${Math.round(Number(v))} ms`;
}

function fmtDuration(v) {
  const n = Number(v);
  if (v == null || !Number.isFinite(n)) return EMPTY_VALUE;
  if (n < 1000) return `${Math.round(n)} ms`;
  const sec = n / 1000;
  if (sec < 60) return `${sec.toFixed(sec < 10 ? 1 : 0)} s`;
  const min = Math.floor(sec / 60);
  const rem = Math.round(sec % 60);
  return `${min}m ${rem}s`;
}

function fmtSeconds(v) {
  if (v == null || Number.isNaN(Number(v))) return EMPTY_VALUE;
  const seconds = (Number(v) / 1000).toFixed(Number(v) >= 10000 ? 1 : 2);
  return `${seconds.replace(/\.?0+$/, '')} s`;
}

function fmtTps(v) {
  if (v == null || Number.isNaN(Number(v))) return EMPTY_VALUE;
  return Number(v).toFixed(Number(v) >= 10 ? 0 : 1);
}

function fmtCompact(v) {
  const n = Number(v || 0);
  if (!Number.isFinite(n)) return EMPTY_VALUE;
  if (Math.abs(n) >= 1000000) return `${(n / 1000000).toFixed(1)}M`;
  if (Math.abs(n) >= 1000) return `${(n / 1000).toFixed(1)}K`;
  return fmtInt(n);
}

function successRateClass(v) {
  const n = Number(v);
  if (!Number.isFinite(n)) return '';
  return n >= 0.95 ? 'good-text' : n >= 0.85 ? 'warn-text' : 'bad-text';
}

function latencyTone(v) {
  const n = Number(v);
  if (!Number.isFinite(n)) return 'good';
  return n >= 30000 ? 'bad' : n >= 10000 ? 'warn' : 'good';
}

function latencyClass(v) {
  return `${latencyTone(v)}-text`;
}

function pickObject(obj, keys) {
  return Object.fromEntries(keys.map(k => [k, obj?.[k]]).filter(([, v]) => v !== undefined));
}

function csvCell(v) {
  const s = v == null ? '' : String(v);
  return /[",\r\n]/.test(s) ? `"${s.replaceAll('"', '""')}"` : s;
}

defineExpose({refresh, applyExternalFilterPayload, consumePendingMonitoringFilter});

const SimpleTable = defineComponent({
  props: {
    rows: {type: Array, default: () => []},
    columns: {type: Array, default: () => []},
    selectable: {type: Boolean, default: false},
    selectedId: {type: [String, Number], default: ''}
  },
  emits: ['select', 'filter'],
  setup(props, {emit}) {
    const {t: ti18n} = useI18n();
    return () => {
      if (!props.rows.length) return h('div', {class: 'empty'}, ti18n('common.noData'));
      const head = h('thead', h('tr', props.columns.map(col => h('th', col[1]))));
      const body = h('tbody', props.rows.slice(0, 250).map((row, idx) => {
        const rowId = rowIdentity(row, idx);
        const isSelected = canApplySelectedFilter(props.selectedId, {id: rowId});
        return h('tr', {
              class: props.selectable ? ['clickable', isSelected ? 'selected-row' : ''].filter(Boolean).join(' ') : 'clickable',
              key: rowId,
              onClick: () => emit('select', row)
            }, props.columns.map(col => {
              if (col[2] === 'filter') {
                return h('td', h('button', {
                  type: 'button',
                  class: 'btn btn-xs',
                  onClick: (event) => {
                    event.stopPropagation();
                    emit('select', row);
                    emit('filter', row);
                  },
                }, ti18n('monitoring.labels.filter')));
              }
              return h('td', renderCell(row[col[0]], col[2], row));
            }));
      }));
      return h('div', {class: 'table-wrap monitor-table'}, h('table', [head, body]));
    };
  }
});
function renderProviderValue(chip) {
  if (!chip?.tag) return h('strong', {class: 'config-meta-value'}, EMPTY_VALUE);
  const children = [h('span', {class: ['provider-chip', chip.chip]}, chip.tag)];
  if (chip.showName) children.push(h('span', {class: 'provider-chip-name'}, chip.name));
  return h('span', {class: 'provider-cell detail-provider-cell'}, children);
}

const DetailGrid = defineComponent({
  props: {items: {type: Array, default: () => []}},
  setup(props) {
    const {t: ti18n} = useI18n();
    return () => h('div', {class: 'config-meta-grid'}, props.items.map((item, idx) => {
      const value = item.providerChip
        ? renderProviderValue(item.providerChip)
        : item.sensitive
          ? h('strong', {class: 'sensitive-value sensitive-value-block'}, [
              h('code', {class: 'sensitive-value-content'}, item.value),
              h('button', {
                type: 'button',
                class: 'sensitive-value-toggle',
                'aria-expanded': item.expanded,
                'aria-label': item.expanded ? ti18n('monitoring.labels.collapseApiKey') : ti18n('monitoring.labels.expandApiKey'),
                onClick: event => {
                  event.stopPropagation();
                  item.onToggle?.();
                },
              }, item.expanded ? ti18n('monitoring.labels.collapse') : ti18n('monitoring.labels.expand')),
            ])
          : h('strong', {class: 'config-meta-value'}, item.value);
      return h('div', {key: idx, class: item.wide ? 'config-field-wide' : ''}, [h('span', item.label), value]);
    }));
  }
});
const selectedAccount = computed(() => accountApiKeyRows.value.find(r => r.id === selectedAccountId.value) || null);

function buildAccountDetail(row) {
  if (!row) return [];
  const source = accountSource(row);
  const sensitive = isSensitiveSource(source, row.auth_type);
  const expanded = isAccountSourceExpanded(row);
  const items = [];
  const providerName = resolvedApiKeyProviderName(row);
  const baseUrl = resolvedApiKeyBaseUrl(row);
  if (providerName) {
    items.push({ label: t('monitoring.labels.providerName'), value: providerName, wide: true });
  }
  if (baseUrl) {
    items.push({ label: t('monitoring.labels.baseUrl'), value: baseUrl, wide: true });
  }
  items.push(
    {
      label: t('monitoring.labels.source'),
      value: sensitive ? eventApiKeyDisplay(source, expanded) : source,
      wide: true,
      sensitive,
      expanded,
      onToggle: sensitive ? () => toggleAccountSource(row) : null,
    },
    {label: t('monitoring.accountColumns.provider'), value: row.auth_provider_snapshot || EMPTY_VALUE, providerChip: accountProviderChip(row), wide: true},
    {label: t('monitoring.labels.requests'), value: fmtInt(row.calls)},
    {label: t('monitoring.labels.successRate'), value: fmtPct(row.success_rate)},
    {label: t('monitoring.labels.token'), value: fmtCompact(row.total_tokens)},
    {label: t('monitoring.labels.cost'), value: aggregateCostText(row)},
    {label: t('monitoring.labels.latency'), value: fmtMs(row.average_latency_ms)},
    {
      label: t('monitoring.labels.lastSeen'),
      value: formatDateTime(row.last_seen_ms)
    },
    {
      label: t('monitoring.labels.planType'),
      value: (row.plan_type || row.planType || EMPTY_VALUE)
    },
  );
  return items;
}

const PaginationBar = defineComponent({
  props: {page: Number, pageSize: Number, total: Number},
  emits: ['page'],
  setup(props, {emit}) {
    const {t: ti18n} = useI18n();
    return () => {
      const pages = Math.max(1, Math.ceil((props.total || 0) / (props.pageSize || 50)));
      return h('div', {class: 'pager'}, [
        h('span', ti18n('monitoring.pagination.summary', {page: props.page, pages, total: props.total || 0})),
        h('button', {class: 'btn', disabled: props.page <= 1, onClick: () => emit('page', props.page - 1)}, ti18n('monitoring.pagination.prev')),
        h('button', {
          class: 'btn',
          disabled: props.page >= pages,
          onClick: () => emit('page', props.page + 1)
        }, ti18n('monitoring.pagination.next')),
      ]);
    };
  }
});

function renderCell(v, type, row) {
  if (type === 'usage') {
    return h('div', {class: 'usage-cell'}, [
      h('strong', fmtCompact(row?.total_tokens)),
      h('div', {class: 'muted small-text usage-breakdown'}, buildUsageIOC(row, fmtCompact)),
    ]);
  }
  if (type === 'pct') return fmtPct(v);
  if (type === 'money') {
    const pricedCalls = Number(row?.priced_calls || 0);
    const unpricedCalls = Number(row?.unpriced_calls || 0);
    const title = `${t('monitoring.costEstimate.apiEquivalent')} · ${aggregateCostCoverage(row)} · ${t('monitoring.costEstimate.subscriptionNote')}`;
    return h('span', {class: 'cost-aggregate-cell', title}, [
      h('strong', pricedCalls > 0 ? fmtMoney(v) : EMPTY_VALUE),
      unpricedCalls > 0 ? h('small', {class: 'cost-aggregate-meta'}, t('monitoring.costEstimate.unpricedShort', {count: fmtInt(unpricedCalls)})) : null,
    ]);
  }
  if (type === 'ms') return fmtMs(v);
  if (type === 'time') return formatDateTime(v);
  if (type === 'int') return fmtInt(v);
  if (type === 'hash') return shortHash(v);
  if (Array.isArray(v)) return v.join(', ');
  if (v && typeof v === 'object') return JSON.stringify(v);
  return v == null || v === '' ? EMPTY_VALUE : String(v);
}
</script>
