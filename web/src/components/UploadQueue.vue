<script setup lang="ts">
import { ChevronDown, ChevronUp, RotateCw, Upload, X } from '@lucide/vue'
import { computed, ref } from 'vue'
import { formatSize, t } from '../lib/i18n'
import {
  cancelUpload,
  clearFinishedUploads,
  retryUpload,
  uploadCompleted,
  uploadItems,
  uploadsRunning,
} from '../state/uploads'

const collapsed = ref(false)
const failedCount = computed(() => uploadItems.filter((item) => item.state === 'failed').length)
</script>

<template>
  <section v-if="uploadItems.length" class="upload-queue" :aria-label="t('uploads')">
    <header>
      <button class="upload-summary" :aria-expanded="!collapsed" @click="collapsed = !collapsed">
        <Upload :size="18" :class="{ 'upload-active-icon': uploadsRunning }" aria-hidden="true" />
        <strong>{{ t('uploads') }}</strong>
        <span>{{ uploadCompleted }} / {{ uploadItems.length }}</span>
        <span v-if="failedCount" class="upload-failed-badge">{{ failedCount }}</span>
        <ChevronDown v-if="collapsed" :size="17" aria-hidden="true" />
        <ChevronUp v-else :size="17" aria-hidden="true" />
      </button>
      <button
        class="icon-button"
        :title="t('clearFinished')"
        :aria-label="t('clearFinished')"
        @click="clearFinishedUploads"
      >
        <X :size="18" aria-hidden="true" />
      </button>
    </header>
    <div v-show="!collapsed" class="upload-items">
      <div v-for="item in uploadItems" :key="item.id" class="upload-item">
        <div class="upload-item-top">
          <span class="truncate" :title="item.path">{{ item.name }}</span>
          <span class="muted upload-item-status">
            <template v-if="item.state === 'uploading' || item.state === 'publishing'">
              {{ item.percent }}% ·
            </template>
            {{
              t(
                item.state === 'cancelled'
                  ? 'uploadCancelled'
                  : item.state === 'failed'
                    ? 'uploadFailed'
                    : item.state,
              )
            }}
          </span>
          <button
            v-if="item.state === 'failed' || item.state === 'cancelled'"
            class="icon-button small"
            :title="t('retryUpload')"
            :aria-label="t('retryUpload') + ' · ' + item.name"
            @click="retryUpload(item.id)"
          >
            <RotateCw :size="14" aria-hidden="true" />
          </button>
          <button
            v-if="['queued', 'uploading', 'publishing'].includes(item.state)"
            class="icon-button small"
            :aria-label="t('stopUpload') + ' · ' + item.name"
            @click="cancelUpload(item.id)"
          >
            <X :size="16" aria-hidden="true" />
          </button>
        </div>
        <progress
          v-if="item.state !== 'failed' && item.state !== 'cancelled'"
          :class="{ indeterminate: item.state === 'publishing' }"
          :value="item.state === 'publishing' ? undefined : item.percent"
          max="100"
          :aria-label="t('uploadProgress', { name: item.name, percent: item.percent })"
        ></progress>
        <div v-if="item.state === 'uploading'" class="upload-bytes muted">
          {{ formatSize(item.loaded) }} / {{ formatSize(item.size) }}
        </div>
        <p v-if="item.error" class="field-error">{{ item.error }}</p>
      </div>
    </div>
  </section>
</template>
