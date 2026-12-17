<template>
  <Teleport to="body">
    <div v-if="open" class="modal-backdrop" role="presentation" @click.self="onCancel">
      <div
        ref="dialogRef"
        class="modal-dialog card confirm-modal"
        role="alertdialog"
        aria-modal="true"
        :aria-labelledby="titleId"
        :aria-describedby="message ? messageId : undefined"
        tabindex="-1"
      >
        <div class="modal-head">
          <div>
            <h2 :id="titleId">{{ resolvedTitle }}</h2>
            <p v-if="message" :id="messageId" class="muted confirm-message">{{ message }}</p>
          </div>
        </div>
        <div class="confirm-actions">
          <button type="button" class="btn confirm-cancel-btn" @click="onCancel">{{ resolvedCancelLabel }}</button>
          <button
            type="button"
            :class="['btn', variant === 'danger' ? 'danger' : 'primary']"
            @click="onConfirm"
          >
            {{ resolvedConfirmLabel }}
          </button>
        </div>
      </div>
    </div>
  </Teleport>
</template>

<script setup>
import { computed, onBeforeUnmount, onMounted, ref, useId, watch } from 'vue';
import { useI18n } from 'vue-i18n';
import { focusInitialIn, trapTabKeydown } from '../utils/focusTrap.js';

const props = defineProps({
  open: { type: Boolean, default: false },
  title: { type: String, default: '' },
  message: { type: String, default: '' },
  confirmLabel: { type: String, default: '' },
  cancelLabel: { type: String, default: '' },
  variant: { type: String, default: 'primary' },
});

const emit = defineEmits(['confirm', 'cancel']);
const { t } = useI18n();

const titleId = useId();
const messageId = useId();
const dialogRef = ref(null);
let previousFocus = null;
let rafId = 0;

const resolvedTitle = computed(() => props.title || t('common.confirm'));
const resolvedConfirmLabel = computed(() => props.confirmLabel || t('common.confirm'));
const resolvedCancelLabel = computed(() => props.cancelLabel || t('common.cancel'));

watch(() => props.open, (isOpen) => {
  if (rafId) {
    cancelAnimationFrame(rafId);
    rafId = 0;
  }
  if (isOpen) {
    previousFocus = typeof document !== 'undefined' && document.activeElement instanceof HTMLElement
      ? document.activeElement
      : null;
    if (typeof requestAnimationFrame === 'function') {
      rafId = requestAnimationFrame(() => {
        rafId = 0;
        focusInitialIn(dialogRef.value, '.confirm-cancel-btn');
      });
    }
  } else if (previousFocus) {
    const el = previousFocus;
    previousFocus = null;
    if (typeof el.focus === 'function') el.focus();
  }
});

function onKeydown(event) {
  if (!props.open) return;
  if (event.key === 'Escape') {
    event.preventDefault();
    event.stopImmediatePropagation();
    onCancel();
    return;
  }
  if (event.key === 'Tab') {
    trapTabKeydown(event, dialogRef.value);
  }
}

onMounted(() => {
  if (typeof window !== 'undefined') window.addEventListener('keydown', onKeydown, true);
});
onBeforeUnmount(() => {
  if (rafId) cancelAnimationFrame(rafId);
  if (typeof window !== 'undefined') window.removeEventListener('keydown', onKeydown, true);
});

function onConfirm() {
  emit('confirm');
}

function onCancel() {
  emit('cancel');
}
</script>
