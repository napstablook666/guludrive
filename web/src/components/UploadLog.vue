<script setup lang="ts">
import { Copy, FileText } from '@lucide/vue'
import { nextTick, ref } from 'vue'
import { copyText } from '../lib/clipboard'
import { t } from '../lib/i18n'
import { notify } from '../state/feedback'
import { clearUploadLog, uploadLogLimit, uploadLogText } from '../state/uploadLog'
import BaseDialog from './BaseDialog.vue'

const preview = ref('')
const field = ref<HTMLTextAreaElement>()
const manual = ref(false)

function showLog(text: string, select = false): void {
  manual.value = select
  preview.value = text
}

async function copyLog(): Promise<void> {
  const text = preview.value || uploadLogText.value
  if (await copyText(text, field.value)) {
    preview.value = ''
    notify('uploadLogCopied')
    return
  }
  showLog(text, true)
  await nextTick()
  field.value?.focus()
  field.value?.select()
}

function clear(): void {
  preview.value = ''
  clearUploadLog()
}
</script>

<template>
  <div v-if="uploadLogText" class="upload-log-actions" data-upload-log>
    <button type="button" class="button text compact-btn" data-view-upload-log @click="showLog(uploadLogText)">
      <FileText :size="16" aria-hidden="true" />{{ t('uploadLog') }}
    </button>
    <button type="button" class="button tonal compact-btn" data-copy-upload-log @click="copyLog">
      <Copy :size="16" aria-hidden="true" />{{ t('copyUploadLog') }}
    </button>
    <BaseDialog v-if="preview" :title="t('uploadLog')" @close="preview = ''">
      <p class="muted small-text">{{ t('uploadLogHelp', { count: uploadLogLimit }) }}</p>
      <textarea
        ref="field"
        class="upload-log-text"
        data-upload-log-text
        readonly
        spellcheck="false"
        :aria-label="t('uploadLog')"
        :value="preview"
      ></textarea>
      <p v-if="manual" class="field-error" role="status">{{ t('copyFallback') }}</p>
      <footer class="dialog-actions">
        <button type="button" class="button text" data-clear-upload-log @click="clear">{{ t('clearUploadLog') }}</button>
        <button type="button" class="button filled" @click="copyLog">
          <Copy :size="16" aria-hidden="true" />{{ t('copyUploadLog') }}
        </button>
      </footer>
    </BaseDialog>
  </div>
</template>
