<script setup lang="ts">
import {
  ChevronLeft,
  ChevronRight,
  Copy,
  Download,
  ExternalLink,
  FileQuestion,
  Info,
  LoaderCircle,
  Maximize,
  Minimize,
  RotateCcw,
  ZoomIn,
  ZoomOut,
} from '@lucide/vue'
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import type { Entry } from '../api/models'
import { formatDate, formatSize, t } from '../lib/i18n'
import { downloadURL, MAX_TEXT_PREVIEW_BYTES, previewKind, previewURL } from '../lib/preview'

const props = defineProps<{ entries: Entry[]; index: number }>()
const emit = defineEmits<{ close: []; navigate: [index: number] }>()

const shell = ref<HTMLElement>()
const videoEl = ref<HTMLVideoElement>()
const audioEl = ref<HTMLAudioElement>()

const loading = ref(true)
const loadError = ref(false)
const buffering = ref(false)
const reloadToken = ref(0)
const scale = ref(1)
const panX = ref(0)
const panY = ref(0)
const dragging = ref(false)
const textContent = ref('')
const textTruncated = ref(false)
const showInfo = ref(false)
const isFullscreen = ref(false)
const copied = ref(false)

let textAbort: AbortController | undefined
let dragOrigin = { x: 0, y: 0, panX: 0, panY: 0 }
let prefetchTimer: ReturnType<typeof setTimeout> | undefined
let copiedTimer: ReturnType<typeof setTimeout> | undefined
let savedOverflow = ''

const current = computed<Entry | undefined>(() => props.entries[props.index])
const kind = computed(() => (current.value ? previewKind(current.value) : 'other'))
const url = computed(() => (current.value ? previewURL(current.value) : ''))
const mediaKey = computed(() =>
  current.value ? `${current.value.id}:${current.value.version}:${reloadToken.value}` : '',
)
const canPrev = computed(() => props.index > 0)
const canNext = computed(() => props.index < props.entries.length - 1)
const hasPrevNext = computed(() => props.entries.length > 1)

function resetMediaState(): void {
  loading.value = true
  loadError.value = false
  buffering.value = false
  scale.value = 1
  panX.value = 0
  panY.value = 0
  textContent.value = ''
  textTruncated.value = false
  copied.value = false
}

async function loadText(): Promise<void> {
  textAbort?.abort()
  if (kind.value !== 'text' || !current.value) return
  const controller = new AbortController()
  textAbort = controller
  try {
    const response = await fetch(url.value, {
      credentials: 'same-origin',
      headers: { Range: `bytes=0-${MAX_TEXT_PREVIEW_BYTES}` },
      signal: controller.signal,
    })
    if (!response.ok && response.status !== 206) throw new Error('HTTP ' + response.status)
    const reader = response.body?.getReader()
    const chunks: Uint8Array[] = []
    let received = 0
    let truncated = current.value.size > MAX_TEXT_PREVIEW_BYTES
    if (reader) {
      while (received < MAX_TEXT_PREVIEW_BYTES) {
        const { done, value } = await reader.read()
        if (done || !value) break
        const remaining = MAX_TEXT_PREVIEW_BYTES - received
        const slice = value.byteLength > remaining ? value.slice(0, remaining) : value
        chunks.push(slice)
        received += slice.byteLength
        if (value.byteLength > remaining) {
          truncated = true
          break
        }
      }
      if (truncated) await reader.cancel().catch(() => {})
    } else {
      const buf = new Uint8Array(await response.arrayBuffer())
      chunks.push(buf.slice(0, MAX_TEXT_PREVIEW_BYTES))
      truncated = truncated || buf.byteLength > MAX_TEXT_PREVIEW_BYTES
    }
    if (controller.signal.aborted) return
    const merged = new Uint8Array(chunks.reduce((sum, c) => sum + c.byteLength, 0))
    let offset = 0
    for (const chunk of chunks) {
      merged.set(chunk, offset)
      offset += chunk.byteLength
    }
    textContent.value = new TextDecoder('utf-8').decode(merged)
    textTruncated.value = truncated
    loading.value = false
  } catch (err) {
    if ((err as { name?: string })?.name === 'AbortError' || controller.signal.aborted) return
    loadError.value = true
    loading.value = false
  }
}

function onMediaReady(): void {
  loading.value = false
  loadError.value = false
  buffering.value = false
}
function onMediaError(): void {
  loading.value = false
  buffering.value = false
  loadError.value = true
}
function retry(): void {
  reloadToken.value++
  resetMediaState()
  if (kind.value === 'text') void loadText()
}
function prev(): void {
  if (canPrev.value) emit('navigate', props.index - 1)
}
function next(): void {
  if (canNext.value) emit('navigate', props.index + 1)
}
function seekBy(seconds: number): void {
  const el = videoEl.value ?? audioEl.value
  if (el && Number.isFinite(el.duration)) {
    el.currentTime = Math.max(0, Math.min(el.duration, el.currentTime + seconds))
  }
}
function togglePlay(): void {
  const el = videoEl.value ?? audioEl.value
  if (!el) return
  if (el.paused) void el.play().catch(() => {})
  else el.pause()
}
function zoomBy(factor: number): void {
  if (kind.value !== 'image') return
  const nextScale = Math.max(0.2, Math.min(10, scale.value * factor))
  scale.value = nextScale
  if (nextScale <= 1) {
    panX.value = 0
    panY.value = 0
  }
}
function resetZoom(): void {
  scale.value = 1
  panX.value = 0
  panY.value = 0
}
function onWheel(event: WheelEvent): void {
  const factor = Math.exp(-event.deltaY * 0.0015)
  zoomBy(factor)
}
function onImageDoubleClick(): void {
  if (scale.value > 1.05) resetZoom()
  else scale.value = 2.5
}
function onPointerDown(event: PointerEvent): void {
  if (kind.value !== 'image' || scale.value <= 1) return
  dragging.value = true
  dragOrigin = { x: event.clientX, y: event.clientY, panX: panX.value, panY: panY.value }
  ;(event.currentTarget as HTMLElement).setPointerCapture(event.pointerId)
}
function onPointerMove(event: PointerEvent): void {
  if (!dragging.value) return
  panX.value = dragOrigin.panX + (event.clientX - dragOrigin.x)
  panY.value = dragOrigin.panY + (event.clientY - dragOrigin.y)
}
function onPointerUp(): void {
  dragging.value = false
}
async function toggleFullscreen(): Promise<void> {
  try {
    if (document.fullscreenElement) await document.exitFullscreen()
    else await shell.value?.requestFullscreen()
  } catch {
    // Fullscreen may be denied by browser policy; controls still work inline.
  }
}
function onFullscreenChange(): void {
  isFullscreen.value = Boolean(document.fullscreenElement)
}
function downloadCurrent(): void {
  if (!current.value) return
  const a = document.createElement('a')
  a.href = downloadURL(current.value)
  a.download = current.value.name
  a.rel = 'noopener'
  document.body.appendChild(a)
  a.click()
  a.remove()
}
async function copyLink(): Promise<void> {
  if (!current.value) return
  try {
    await navigator.clipboard.writeText(location.origin + downloadURL(current.value))
    copied.value = true
    if (copiedTimer) clearTimeout(copiedTimer)
    copiedTimer = setTimeout(() => {
      copied.value = false
    }, 1800)
  } catch {
    downloadCurrent()
  }
}

function onKeydown(event: KeyboardEvent): void {
  const target = event.target as HTMLElement | null
  if (target && ['INPUT', 'TEXTAREA', 'SELECT'].includes(target.tagName)) return
  switch (event.key) {
    case 'Escape':
      if (document.fullscreenElement) {
        event.preventDefault()
        document.exitFullscreen().catch(() => {})
      } else {
        event.preventDefault()
        emit('close')
      }
      break
    case 'ArrowLeft':
      event.preventDefault()
      if (kind.value === 'video' || kind.value === 'audio') seekBy(-5)
      else prev()
      break
    case 'ArrowRight':
      event.preventDefault()
      if (kind.value === 'video' || kind.value === 'audio') seekBy(5)
      else next()
      break
    case 'PageUp':
      event.preventDefault()
      prev()
      break
    case 'PageDown':
      event.preventDefault()
      next()
      break
    case ' ':
      if (kind.value === 'video' || kind.value === 'audio') {
        event.preventDefault()
        togglePlay()
      }
      break
    case 'f':
    case 'F':
      void toggleFullscreen()
      break
    case 'i':
    case 'I':
      showInfo.value = !showInfo.value
      break
    case '+':
    case '=':
      zoomBy(1.2)
      break
    case '-':
      zoomBy(1 / 1.2)
      break
    case '0':
      resetZoom()
      break
  }
}

function scheduleAdjacentPrefetch(): void {
  if (prefetchTimer) clearTimeout(prefetchTimer)
  prefetchTimer = setTimeout(() => {
    for (const idx of [props.index - 1, props.index + 1]) {
      const neighbor = props.entries[idx]
      if (neighbor && previewKind(neighbor) === 'image' && neighbor.size < 50 * 1024 * 1024) {
        const img = new Image()
        img.decoding = 'async'
        img.src = previewURL(neighbor)
      }
    }
  }, 350)
}

watch(
  () => props.index,
  () => {
    resetMediaState()
    if (kind.value === 'text') void loadText()
    scheduleAdjacentPrefetch()
  },
)
watch(kind, (value) => {
  if (value !== 'text') textAbort?.abort()
})

onMounted(() => {
  savedOverflow = document.body.style.overflow
  document.body.style.overflow = 'hidden'
  document.addEventListener('fullscreenchange', onFullscreenChange)
  window.addEventListener('keydown', onKeydown)
  nextTick(() => shell.value?.focus())
  if (kind.value === 'text') void loadText()
  scheduleAdjacentPrefetch()
})

onBeforeUnmount(() => {
  textAbort?.abort()
  if (prefetchTimer) clearTimeout(prefetchTimer)
  if (copiedTimer) clearTimeout(copiedTimer)
  document.body.style.overflow = savedOverflow
  document.removeEventListener('fullscreenchange', onFullscreenChange)
  window.removeEventListener('keydown', onKeydown)
  if (document.fullscreenElement === shell.value) document.exitFullscreen().catch(() => {})
})
</script>

<template>
  <Teleport to="body">
    <div ref="shell" class="preview-shell" tabindex="-1" role="dialog" aria-modal="true" :aria-label="t('preview')">
      <header class="preview-topbar">
        <div class="preview-title">
          <strong :title="current?.name">{{ current?.name }}</strong>
          <span class="muted">
            {{ current ? formatSize(current.size) : '' }}
            <template v-if="entries.length > 1"> · {{ index + 1 }} / {{ entries.length }}</template>
          </span>
        </div>
        <div class="preview-actions">
          <template v-if="kind === 'image'">
            <button class="preview-icon-btn" type="button" :title="t('zoomOut')" :aria-label="t('zoomOut')" @click="zoomBy(1 / 1.2)">
              <ZoomOut :size="18" />
            </button>
            <button class="preview-zoom-label" type="button" :title="t('resetZoom')" @click="resetZoom">
              {{ Math.round(scale * 100) }}%
            </button>
            <button class="preview-icon-btn" type="button" :title="t('zoomIn')" :aria-label="t('zoomIn')" @click="zoomBy(1.2)">
              <ZoomIn :size="18" />
            </button>
          </template>
          <button class="preview-icon-btn" type="button" :title="copied ? '✓' : t('copyDownloadLink')" :aria-label="t('copyDownloadLink')" @click="copyLink">
            <Copy :size="18" />
          </button>
          <button class="preview-icon-btn" type="button" :title="t('download')" :aria-label="t('download')" @click="downloadCurrent">
            <Download :size="18" />
          </button>
          <a class="preview-icon-btn" :href="url" target="_blank" rel="noopener" :title="t('openInNewTab')" :aria-label="t('openInNewTab')">
            <ExternalLink :size="18" />
          </a>
          <button class="preview-icon-btn" :class="{ active: showInfo }" type="button" :title="t('fileInfo')" :aria-label="t('fileInfo')" @click="showInfo = !showInfo">
            <Info :size="18" />
          </button>
          <button class="preview-icon-btn" type="button" :title="t('fullscreen')" :aria-label="t('fullscreen')" @click="toggleFullscreen">
            <Minimize v-if="isFullscreen" :size="18" />
            <Maximize v-else :size="18" />
          </button>
          <button class="preview-close" type="button" :aria-label="t('close')" @click="emit('close')">✕</button>
        </div>
      </header>

      <div class="preview-stage" :class="'kind-' + kind" @click.self="emit('close')">
        <button v-if="hasPrevNext" class="preview-nav prev" type="button" :disabled="!canPrev" :title="t('previousFile')" :aria-label="t('previousFile')" @click="prev">
          <ChevronLeft :size="26" />
        </button>

        <div v-if="loading" class="preview-center-state">
          <LoaderCircle :size="34" class="spin" aria-hidden="true" />
        </div>

        <div v-if="loadError" class="preview-center-state preview-error-card" @click.stop>
          <FileQuestion :size="42" aria-hidden="true" />
          <strong>{{ t('previewLoadFailed') }}</strong>
          <p>{{ t('previewLoadFailedHint') }}</p>
          <div class="preview-error-actions">
            <button type="button" class="button filled" @click="retry">
              <RotateCcw :size="16" aria-hidden="true" /> {{ t('retryUpload') }}
            </button>
            <button type="button" class="button text on-dark" @click="downloadCurrent">
              <Download :size="16" aria-hidden="true" /> {{ t('download') }}
            </button>
          </div>
        </div>

        <template v-if="current && !loadError">
          <img
            v-if="kind === 'image'"
            :key="mediaKey"
            :src="url"
            :alt="current.name"
            class="preview-image"
            :class="{ pannable: scale > 1, dragging }"
            :style="{ transform: `translate(${panX}px, ${panY}px) scale(${scale})`, visibility: loading ? 'hidden' : 'visible' }"
            draggable="false"
            @load="onMediaReady"
            @error="onMediaError"
            @wheel.prevent="onWheel"
            @dblclick="onImageDoubleClick"
            @pointerdown="onPointerDown"
            @pointermove="onPointerMove"
            @pointerup="onPointerUp"
            @pointercancel="onPointerUp"
          />
          <div v-else-if="kind === 'video'" class="preview-video-wrap" @click.stop>
            <video
              :key="mediaKey"
              ref="videoEl"
              :src="url"
              class="preview-video"
              controls
              playsinline
              preload="metadata"
              @loadedmetadata="onMediaReady"
              @canplay="onMediaReady"
              @playing="onMediaReady"
              @waiting="buffering = true"
              @error="onMediaError"
            ></video>
            <span v-if="buffering && !loading" class="preview-buffering">
              <LoaderCircle :size="14" class="spin" aria-hidden="true" /> {{ t('loading') }}
            </span>
          </div>
          <div v-else-if="kind === 'audio'" class="preview-audio-card" @click.stop>
            <div class="preview-audio-disc" :class="{ spinning: audioEl && !audioEl.paused }">♪</div>
            <h3>{{ current.name }}</h3>
            <p class="muted">{{ formatSize(current.size) }}</p>
            <audio
              :key="mediaKey"
              ref="audioEl"
              :src="url"
              controls
              preload="metadata"
              @loadedmetadata="onMediaReady"
              @canplay="onMediaReady"
              @playing="buffering = false"
              @waiting="buffering = true"
              @error="onMediaError"
            ></audio>
          </div>
          <div v-else-if="kind === 'text' && !loading" class="preview-text-wrap" @click.stop>
            <pre class="preview-text">{{ textContent }}</pre>
            <p v-if="textTruncated" class="preview-truncated-note">{{ t('textTruncated') }}</p>
          </div>
          <div v-else-if="kind === 'other'" class="preview-center-state preview-error-card" @click.stop>
            <FileQuestion :size="42" aria-hidden="true" />
            <strong>{{ t('unsupportedPreview') }}</strong>
            <p>{{ t('unsupportedPreviewHint') }}</p>
            <button type="button" class="button filled" @click="downloadCurrent">
              <Download :size="16" aria-hidden="true" /> {{ t('download') }}
            </button>
          </div>
        </template>

        <button v-if="hasPrevNext" class="preview-nav next" type="button" :disabled="!canNext" :title="t('nextFile')" :aria-label="t('nextFile')" @click="next">
          <ChevronRight :size="26" />
        </button>

        <aside v-if="showInfo && current" class="preview-info-card" @click.stop>
          <h3>{{ t('fileInfo') }}</h3>
          <dl>
            <dt>{{ t('colName') }}</dt>
            <dd class="break-path">{{ current.name }}</dd>
            <dt>{{ t('colSize') }}</dt>
            <dd>{{ formatSize(current.size) }}</dd>
            <dt>{{ t('colModified') }}</dt>
            <dd>{{ formatDate(current.modTime) }}</dd>
            <dt>{{ t('location') }}</dt>
            <dd class="break-path">{{ current.path }}</dd>
          </dl>
        </aside>
      </div>

      <footer class="preview-hint muted">
        <span v-if="kind === 'image'">{{ t('previewImageHint') }}</span>
        <span v-else-if="kind === 'video' || kind === 'audio'">{{ t('previewMediaHint') }}</span>
        <span v-else>{{ t('previewOtherHint') }}</span>
        <span>{{ t('previewSwitchHint') }}</span>
      </footer>
    </div>
  </Teleport>
</template>
