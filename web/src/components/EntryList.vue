<script setup lang="ts">
import {
  ChevronRight,
  ChevronUp,
  ChevronDown,
  File,
  Folder,
  Info,
  Music,
  Video,
} from '@lucide/vue'
import { computed, reactive } from 'vue'
import type { Entry } from '../api/models'
import { entryKind, formatDate, formatSize, t } from '../lib/i18n'
import { canThumbnail, previewKind, previewURL, splitFileName } from '../lib/preview'

export type SortKey = 'name' | 'size' | 'modified'

const props = withDefaults(
  defineProps<{
    entries: Entry[]
    selected: Set<string>
    view?: 'list' | 'grid'
    sortKey?: SortKey
    sortAsc?: boolean
    thumbnails?: boolean
    disabled?: boolean
  }>(),
  {
    view: 'list',
    sortKey: 'name',
    sortAsc: true,
    thumbnails: true,
    disabled: false,
  },
)
const emit = defineEmits<{
  toggle: [entry: Entry]
  selectRange: [entry: Entry]
  toggleAll: []
  open: [entry: Entry]
  contextmenu: [entry: Entry, event: MouseEvent]
  sort: [key: SortKey]
  info: [entry: Entry]
}>()

const allSelected = computed(
  () => props.entries.length > 0 && props.entries.every((entry) => props.selected.has(entry.path)),
)
const partlySelected = computed(
  () => !allSelected.value && props.entries.some((entry) => props.selected.has(entry.path)),
)

const failedThumbs = reactive(new Set<string>())
const loadedThumbs = reactive(new Set<string>())
function thumbURL(entry: Entry): string {
  return previewURL(entry)
}
function useThumb(entry: Entry): boolean {
  return (
    props.thumbnails &&
    canThumbnail(entry) &&
    !failedThumbs.has(thumbURL(entry))
  )
}
function thumbReady(entry: Entry): boolean {
  return loadedThumbs.has(thumbURL(entry))
}
function onThumbLoad(entry: Entry): void {
  loadedThumbs.add(thumbURL(entry))
}
function onThumbError(entry: Entry): void {
  failedThumbs.add(thumbURL(entry))
}
function monogram(entry: Entry): string {
  const ext = splitFileName(entry.name).ext.slice(1)
  if (!ext) return ''
  return ext.length > 4 ? ext.slice(0, 4) : ext.toUpperCase()
}
function onRowClick(entry: Entry, event: MouseEvent): void {
  if (props.disabled) return
  if (event.shiftKey) emit('selectRange', entry)
  else if (event.ctrlKey || event.metaKey) emit('toggle', entry)
  else emit('open', entry)
}
function onContextMenu(entry: Entry, event: MouseEvent): void {
  event.preventDefault()
  emit('contextmenu', entry, event)
}
function emitMenu(entry: Entry, event: MouseEvent): void {
  event.preventDefault()
  event.stopPropagation()
  emit('contextmenu', entry, event)
}
</script>

<template>
  <div v-if="view === 'list'" class="fm-table">
    <div class="fm-table-head" role="row">
      <div class="fm-cell-check">
        <input
          type="checkbox"
          :checked="allSelected"
          :indeterminate.prop="partlySelected"
          :aria-label="t('selectAll')"
          :title="t('selectAll')"
          @change="emit('toggleAll')"
        />
      </div>
      <button type="button" class="fm-head-btn fm-head-name" @click="emit('sort', 'name')">
        <span>{{ t('colName') }}</span>
        <ChevronUp v-if="sortKey === 'name' && sortAsc" :size="14" aria-hidden="true" />
        <ChevronDown v-else-if="sortKey === 'name'" :size="14" aria-hidden="true" />
      </button>
      <button
        type="button"
        class="fm-head-btn col-size"
        @click="emit('sort', 'size')"
      >
        <span>{{ t('colSize') }}</span>
        <ChevronUp v-if="sortKey === 'size' && sortAsc" :size="14" aria-hidden="true" />
        <ChevronDown v-else-if="sortKey === 'size'" :size="14" aria-hidden="true" />
      </button>
      <button
        type="button"
        class="fm-head-btn col-modified"
        @click="emit('sort', 'modified')"
      >
        <span>{{ t('colModified') }}</span>
        <ChevronUp v-if="sortKey === 'modified' && sortAsc" :size="14" aria-hidden="true" />
        <ChevronDown v-else-if="sortKey === 'modified'" :size="14" aria-hidden="true" />
      </button>
      <span class="col-type fm-type-head">{{ t('colType') }}</span>
      <span class="fm-cell-actions fm-head-label"><span class="sr-only">{{ t('moreActions') }}</span></span>
    </div>

    <ul class="entry-list fm-entry-list" :aria-label="t('files')">
      <li v-for="entry in entries" :key="entry.id">
        <div
          class="entry-row fm-row"
          data-entry-item
          :class="{ selected: selected.has(entry.path), dir: entry.isDir }"
          role="button"
          tabindex="0"
          :aria-label="entry.name"
          :aria-pressed="selected.has(entry.path)"
          :title="entry.path"
          @click="onRowClick(entry, $event)"
          @keydown.enter.prevent="emit('open', entry)"
          @contextmenu="onContextMenu(entry, $event)"
        >
          <div class="fm-cell-check" @click.stop>
            <input
              type="checkbox"
              :checked="selected.has(entry.path)"
              :aria-label="entry.name"
              @change="emit('toggle', entry)"
            />
          </div>
          <div class="fm-name-cell">
            <span class="entry-tile fm-tile" :class="'kind-' + previewKind(entry)">
              <img
                v-if="useThumb(entry)"
                class="entry-thumb"
                :class="{ ready: thumbReady(entry) }"
                :src="thumbURL(entry)"
                :alt="entry.name"
                loading="lazy"
                decoding="async"
                @load="onThumbLoad(entry)"
                @error="onThumbError(entry)"
              />
              <Folder v-else-if="entry.isDir" :size="20" aria-hidden="true" />
              <Video v-else-if="previewKind(entry) === 'video'" :size="19" aria-hidden="true" />
              <Music v-else-if="previewKind(entry) === 'audio'" :size="19" aria-hidden="true" />
              <span v-else-if="monogram(entry)" class="tile-monogram">{{ monogram(entry) }}</span>
              <File v-else :size="19" aria-hidden="true" />
            </span>
            <span class="entry-body">
              <span class="entry-name" :title="entry.name">
                <span class="name-stem">{{ splitFileName(entry.name).stem }}</span>
                <span v-if="splitFileName(entry.name).ext" class="name-ext">{{ splitFileName(entry.name).ext }}</span>
              </span>
              <span class="entry-submeta">
                <span>{{ entry.isDir ? t('folder') : formatSize(entry.size) }}</span>
                <span class="meta-dot">·</span>
                <span>{{ formatDate(entry.modTime) }}</span>
              </span>
            </span>
          </div>
          <span class="col-size">{{ entry.isDir ? '—' : formatSize(entry.size) }}</span>
          <span class="col-modified">{{ formatDate(entry.modTime) }}</span>
          <span class="col-type"><span class="type-chip">{{ entryKind(entry) }}</span></span>
          <div class="fm-cell-actions" @click.stop>
            <button
              type="button"
              class="icon-button tiny"
              :aria-label="t('details')"
              :title="t('details')"
              @click.stop="emit('info', entry)"
            >
              <Info :size="16" aria-hidden="true" />
            </button>
            <button
              type="button"
              class="icon-button tiny"
              :aria-label="t('moreActions')"
              :title="t('moreActions')"
              @click="emitMenu(entry, $event)"
            >
              <svg width="17" height="17" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
                <circle cx="5" cy="12" r="1.7" />
                <circle cx="12" cy="12" r="1.7" />
                <circle cx="19" cy="12" r="1.7" />
              </svg>
            </button>
          </div>
        </div>
      </li>
    </ul>
  </div>

  <ul v-else class="fm-grid" :aria-label="t('files')">
    <li v-for="entry in entries" :key="entry.id">
      <div
        class="fm-card"
        data-entry-item
        :class="{ selected: selected.has(entry.path) }"
        role="button"
        tabindex="0"
        :aria-label="entry.name"
        :aria-pressed="selected.has(entry.path)"
        :title="entry.name"
        @click="onRowClick(entry, $event)"
        @keydown.enter.prevent="emit('open', entry)"
        @contextmenu="onContextMenu(entry, $event)"
      >
        <div class="fm-card-top">
          <label class="fm-card-check" @click.stop>
            <input
              type="checkbox"
              :checked="selected.has(entry.path)"
              :aria-label="entry.name"
              @change="emit('toggle', entry)"
            />
          </label>
          <button
            type="button"
            class="icon-button tiny fm-card-menu"
            :aria-label="t('moreActions')"
            :title="t('moreActions')"
            @click="emitMenu(entry, $event)"
          >
            <svg width="17" height="17" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
              <circle cx="5" cy="12" r="1.7" />
              <circle cx="12" cy="12" r="1.7" />
              <circle cx="19" cy="12" r="1.7" />
            </svg>
          </button>
        </div>
        <div class="fm-card-thumb" :class="'kind-' + previewKind(entry)">
          <img
            v-if="useThumb(entry)"
            class="fm-thumb-img"
            :class="{ ready: thumbReady(entry) }"
            :src="thumbURL(entry)"
            :alt="entry.name"
            loading="lazy"
            decoding="async"
            @load="onThumbLoad(entry)"
            @error="onThumbError(entry)"
          />
          <div v-else class="fm-thumb-fallback">
            <Folder v-if="entry.isDir" :size="46" stroke-width="1.5" aria-hidden="true" />
            <Video v-else-if="previewKind(entry) === 'video'" :size="40" stroke-width="1.5" aria-hidden="true" />
            <Music v-else-if="previewKind(entry) === 'audio'" :size="40" stroke-width="1.5" aria-hidden="true" />
            <span v-else-if="monogram(entry)" class="fm-monogram-lg">{{ monogram(entry) }}</span>
            <File v-else :size="40" stroke-width="1.5" aria-hidden="true" />
          </div>
          <span v-if="!entry.isDir" class="fm-card-badge">{{ monogram(entry) || t('file') }}</span>
        </div>
        <div class="fm-card-body">
          <div class="fm-card-name" :title="entry.name">
            <span class="name-stem">{{ splitFileName(entry.name).stem }}</span>
            <span v-if="splitFileName(entry.name).ext" class="name-ext">{{ splitFileName(entry.name).ext }}</span>
          </div>
          <div class="fm-card-meta">
            <span>{{ entry.isDir ? t('folder') : formatSize(entry.size) }}</span>
            <ChevronRight v-if="entry.isDir" :size="13" aria-hidden="true" />
          </div>
        </div>
      </div>
    </li>
  </ul>
</template>
