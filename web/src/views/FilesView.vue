<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  ChevronRight,
  Copy,
  Download,
  ExternalLink,
  File,
  FileUp,
  Folder,
  FolderOpen,
  Globe,
  HardDrive,
  Image,
  Info,
  Link2,
  LoaderCircle,
  Move,
  Music,
  Pencil,
  Plus,
  RefreshCw,
  Search,
  Trash2,
  Upload,
  Video,
  X,
} from '@lucide/vue'
import { api } from '../api/client'
import type { Entry, Listing } from '../api/models'
import type { FileOperation } from '../lib/operations'
import BaseDialog from '../components/BaseDialog.vue'
import ContextMenu from '../components/ContextMenu.vue'
import EntryList from '../components/EntryList.vue'
import ErrorBanner from '../components/ErrorBanner.vue'
import FileOperationDialog from '../components/FileOperationDialog.vue'
import FilePreview from '../components/FilePreview.vue'
import UploadDialog from '../components/UploadDialog.vue'
import { createDownloadLinkText, type DownloadLinkText } from '../lib/downloadLinks'
import { formatDate, formatSize, t } from '../lib/i18n'
import {
  downloadEntry,
  previewKind,
  previewURL,
  webdavURL,
} from '../lib/preview'
import { copyText } from '../lib/clipboard'
import { invalidateFolderTree, navigate, route, routeURL } from '../state/navigation'
import { describeError, notify, reportError } from '../state/feedback'
import { googleReady, refreshBuckets } from '../state/workspace'
import { uploadRevision } from '../state/uploads'
import { startUploadLog } from '../state/uploadLog'

type SortKey = 'name' | 'size' | 'modified'
type FilterKind = 'all' | 'image' | 'video' | 'audio' | 'text'
interface ContextState {
  x: number
  y: number
  entry: Entry | null
}

const listing = ref<Listing | null>(null)
const loading = ref(false)
const error = ref<unknown>(null)
const search = ref('')
const sortKey = ref<SortKey>('name')
const sortAsc = ref(true)
const filterKind = ref<FilterKind>('all')
const thumbnails = ref(true)
const viewMode = ref<'list' | 'grid'>(readViewPreference())
const selected = ref(new Set<string>())
const operation = ref<FileOperation | null>(null)
const operationEntries = ref<Entry[]>([])
const uploadFiles = ref<File[] | null>(null)
const uploadEntries = ref<Entry[]>([])
const preparingUpload = ref(false)
const contextMenu = ref<ContextState | null>(null)
const detailsEntry = ref<Entry | null>(null)
const previewIndex = ref<number | null>(null)
const downloadLinks = ref<DownloadLinkText | null>(null)
const copyLinkError = ref('')
const preparingLinks = ref(false)
const dragActive = ref(false)

const picker = ref<HTMLInputElement>()
const folderPicker = ref<HTMLInputElement>()
const searchInput = ref<HTMLInputElement>()
const scrollHost = ref<HTMLElement>()

let loadGeneration = 0
let loadController: AbortController | null = null
let uploadRefreshTimer: ReturnType<typeof setTimeout> | null = null
let dragDepth = 0

function readViewPreference(): 'list' | 'grid' {
  try {
    return localStorage.getItem('guludrive.files.view') === 'grid' ? 'grid' : 'list'
  } catch {
    return 'list'
  }
}
function setView(mode: 'list' | 'grid'): void {
  viewMode.value = mode
  try {
    localStorage.setItem('guludrive.files.view', mode)
  } catch {
    // Storage can be unavailable in restricted browser modes; state still works.
  }
}

const currentPath = computed(() => route.value.path)
const isRoot = computed(() => currentPath.value === '/')
const entries = computed(() => listing.value?.entries ?? [])
const canWriteHere = computed(() => !isRoot.value && googleReady.value && !preparingUpload.value)

const crumbs = computed(() => {
  if (isRoot.value) return [] as Array<{ name: string; path: string }>
  const segments = currentPath.value.split('/').filter(Boolean)
  const result: Array<{ name: string; path: string }> = []
  let path = ''
  for (const segment of segments) {
    path += '/' + segment
    result.push({ name: segment, path })
  }
  return result
})

const filtered = computed(() => {
  const query = search.value.trim().toLowerCase()
  const kind = filterKind.value
  const key = sortKey.value
  const direction = sortAsc.value ? 1 : -1
  return entries.value
    .filter((entry) => {
      if (query && !entry.name.toLowerCase().includes(query)) return false
      if (!query && kind !== 'all' && !entry.isDir && previewKind(entry) !== kind) return false
      return true
    })
    .sort((a, b) => {
      if (a.isDir !== b.isDir) return a.isDir ? -1 : 1
      let cmp = 0
      if (key === 'size') cmp = a.size - b.size
      else if (key === 'modified') cmp = Date.parse(a.modTime) - Date.parse(b.modTime)
      else cmp = a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: 'base' })
      if (cmp === 0) cmp = a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: 'base' })
      return cmp * direction
    })
})

const folderCount = computed(() => entries.value.filter((entry) => entry.isDir).length)
const fileCount = computed(() => entries.value.length - folderCount.value)
const folderBytes = computed(() => entries.value.reduce((sum, entry) => sum + (entry.isDir ? 0 : entry.size), 0))
const folderSummary = computed(() => {
  const parts: string[] = []
  if (folderCount.value) parts.push(t('summaryFolders', { count: folderCount.value }))
  if (fileCount.value) parts.push(t('summaryFiles', { count: fileCount.value }))
  if (fileCount.value && folderBytes.value) parts.push(formatSize(folderBytes.value))
  return parts.join(' · ')
})

const fileEntries = computed(() => filtered.value.filter((entry) => !entry.isDir))
const previewSafeIndex = computed(() => {
  if (previewIndex.value === null) return 0
  return Math.min(Math.max(previewIndex.value, 0), Math.max(fileEntries.value.length - 1, 0))
})
const selectedEntries = computed(() => {
  const lookup = new Set(selected.value)
  return entries.value.filter((entry) => lookup.has(entry.path))
})
const singleSelected = computed(() => (selectedEntries.value.length === 1 ? selectedEntries.value[0] : null))
const menuTargets = computed<Entry[]>(() => {
  const state = contextMenu.value
  if (!state) return []
  if (state.entry && !selected.value.has(state.entry.path)) return [state.entry]
  if (state.entry && selectedEntries.value.length) return selectedEntries.value
  return []
})
const menuFiles = computed(() => menuTargets.value.filter((entry) => !entry.isDir))

const sortModel = computed<string>({
  get: () => `${sortKey.value}-${sortAsc.value ? 'asc' : 'desc'}`,
  set: (value: string) => {
    const [key, dir] = value.split('-') as [SortKey, 'asc' | 'desc']
    sortKey.value = key
    sortAsc.value = dir === 'asc'
  },
})

async function load(): Promise<void> {
  const generation = ++loadGeneration
  loadController?.abort()
  const controller = new AbortController()
  loadController = controller
  loading.value = true
  error.value = null
  try {
    const result = await api.list(currentPath.value, controller.signal)
    if (generation !== loadGeneration || controller.signal.aborted) return
    listing.value = result
    pruneSelection()
    pruneDetails()
  } catch (err) {
    if (generation !== loadGeneration || controller.signal.aborted) return
    error.value = err
    listing.value = null
  } finally {
    if (generation === loadGeneration) loading.value = false
  }
}

function pruneSelection(): void {
  const valid = new Set(entries.value.map((entry) => entry.path))
  const next = new Set([...selected.value].filter((path) => valid.has(path)))
  if (next.size !== selected.value.size) selected.value = next
}

function pruneDetails(): void {
  if (!detailsEntry.value) return
  const fresh = entries.value.find((entry) => entry.path === detailsEntry.value?.path)
  detailsEntry.value = fresh ?? null
}

async function refreshNow(): Promise<void> {
  invalidateFolderTree(currentPath.value)
  await load()
  pruneDetails()
  await refreshBuckets().catch(() => undefined)
}

function goPath(event: MouseEvent, path: string): void {
  if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  event.preventDefault()
  if (path !== currentPath.value) navigate('files', path)
}

const anchorPath = ref('')
function toggle(entry: Entry): void {
  anchorPath.value = entry.path
  const next = new Set(selected.value)
  if (next.has(entry.path)) next.delete(entry.path)
  else next.add(entry.path)
  selected.value = next
}

function selectRange(entry: Entry): void {
  const list = filtered.value
  const target = list.findIndex((item) => item.path === entry.path)
  if (target < 0) return
  const start = list.findIndex((item) => item.path === anchorPath.value)
  if (start < 0) {
    toggle(entry)
    return
  }
  const from = Math.min(start, target)
  const to = Math.max(start, target)
  const next = new Set(selected.value)
  for (let i = from; i <= to; i++) next.add(list[i].path)
  selected.value = next
}

function toggleAll(): void {
  const visible = filtered.value
  if (visible.length && visible.every((entry) => selected.value.has(entry.path))) {
    clearSelection()
  } else {
    selected.value = new Set(visible.map((entry) => entry.path))
  }
}

function clearSelection(): void {
  selected.value = new Set()
}

function open(entry: Entry): void {
  contextMenu.value = null
  if (entry.isDir) {
    navigate('files', entry.path)
    return
  }
  const index = fileEntries.value.findIndex((item) => item.path === entry.path)
  previewIndex.value = index >= 0 ? index : 0
}

function selectAndShowOperation(op: FileOperation, targets?: Entry[]): void {
  contextMenu.value = null
  if (op === 'createBucket' || op === 'createDirectory') {
    operationEntries.value = []
    operation.value = op
    return
  }
  const chosen = targets ?? selectedEntries.value
  if (!chosen.length) return
  if (op === 'rename' && chosen.length !== 1) return
  operationEntries.value = chosen
  operation.value = op
}

async function changed(): Promise<void> {
  invalidateFolderTree()
  await load()
  pruneDetails()
  await refreshBuckets().catch(() => undefined)
}

function pickFiles(): void {
  if (!canWriteHere.value) return
  picker.value?.click()
}

function pickFolders(): void {
  if (!canWriteHere.value) return
  folderPicker.value?.click()
}

async function prepareUpload(files: File[]): Promise<void> {
  if (!files.length) return
  if (!canWriteHere.value) {
    reportError(new Error(t('chooseFolder')))
    return
  }
  preparingUpload.value = true
  const log = startUploadLog(currentPath.value, files.length)
  try {
    uploadEntries.value = (await api.list(currentPath.value)).entries
    uploadFiles.value = files
  } catch (err) {
    log.finish('failed', err)
    reportError(err)
  } finally {
    preparingUpload.value = false
  }
}

async function onPick(event: Event): Promise<void> {
  const input = event.target as HTMLInputElement
  const files = Array.from(input.files ?? [])
  input.value = ''
  await prepareUpload(files)
}

function download(item: Entry): void {
  if (!item.isDir) downloadEntry(item)
  contextMenu.value = null
}

const linkAutoCopied = ref(true)
const allVisibleSelected = computed(
  () => filtered.value.length > 0 && filtered.value.every((entry) => selected.value.has(entry.path)),
)

async function copyDownloadLinks(items: Entry[]): Promise<void> {
  const files = items.filter((entry) => !entry.isDir)
  if (!files.length || preparingLinks.value) return
  contextMenu.value = null
  preparingLinks.value = true
  copyLinkError.value = ''
  try {
    const text = await createDownloadLinkText(files.slice(0, 20), api.createDownloadLink)
    if (!text) return
    downloadLinks.value = text
    linkAutoCopied.value = await copyText(text.text, undefined, {
      title: t('copyDownloadLinks'),
      close: t('close'),
    })
    if (linkAutoCopied.value) {
      if (text.count === 1) notify('downloadLinkCopied')
      else notify('downloadLinksCopied', { count: text.count })
    }
  } catch (err) {
    copyLinkError.value = describeError(err)
  } finally {
    preparingLinks.value = false
  }
}

async function copyLinksAgain(): Promise<void> {
  if (!downloadLinks.value) return
  linkAutoCopied.value = await copyText(downloadLinks.value.text, undefined, {
    title: t('copyDownloadLinks'),
    close: t('close'),
  })
  if (linkAutoCopied.value) notify('copied')
}

async function copyWebDAV(path: string): Promise<void> {
  contextMenu.value = null
  const ok = await copyText(webdavURL(path), undefined, { title: t('webdavAddress'), close: t('close') })
  if (ok) notify('copied')
}

function kindLabel(entry: Entry): string {
  if (entry.isDir) return t('folder')
  const kind = previewKind(entry)
  if (kind === 'image') return t('filterImage')
  if (kind === 'video') return t('filterVideo')
  if (kind === 'audio') return t('filterAudio')
  if (kind === 'text') return t('filterText')
  return entry.path.includes('.') ? t('extFile', { ext: entry.path.slice(entry.path.lastIndexOf('.') + 1).toUpperCase() }) : t('file')
}

function clearFilters(): void {
  search.value = ''
  filterKind.value = 'all'
}

function previewSelection(): void {
  if (singleSelected.value) open(singleSelected.value)
}

function downloadSelected(): void {
  const item = singleSelected.value
  if (item && !item.isDir) download(item)
}

function copySelectedLinks(): void {
  void copyDownloadLinks(selectedEntries.value)
}

function menuOpen(): void {
  const entry = contextMenu.value?.entry
  if (entry) open(entry)
}

function menuDownload(): void {
  const entry = contextMenu.value?.entry
  if (entry) download(entry)
}

function menuRename(): void {
  const entry = contextMenu.value?.entry
  if (entry) selectAndShowOperation('rename', [entry])
}

function menuMove(): void {
  if (menuTargets.value.length) selectAndShowOperation('move', menuTargets.value)
}

function menuCopy(): void {
  if (menuTargets.value.length) selectAndShowOperation('copy', menuTargets.value)
}

function menuDelete(): void {
  if (menuTargets.value.length) selectAndShowOperation('delete', menuTargets.value)
}

function menuLinks(): void {
  void copyDownloadLinks(menuFiles.value)
}

function menuWebdav(): void {
  const state = contextMenu.value
  if (state?.entry) void copyWebDAV(state.entry.path)
}

function menuDetails(): void {
  const entry = contextMenu.value?.entry
  if (entry) showDetails(entry)
}

function onSort(key: SortKey): void {
  if (sortKey.value === key) sortAsc.value = !sortAsc.value
  else {
    sortKey.value = key
    sortAsc.value = key === 'name'
  }
}

function onContextMenu(entry: Entry, event: MouseEvent): void {
  event.preventDefault()
  event.stopPropagation()
  if (!selected.value.has(entry.path)) selected.value = new Set([entry.path])
  contextMenu.value = { x: event.clientX, y: event.clientY, entry }
}

function onBackgroundContextMenu(event: MouseEvent): void {
  const target = event.target as HTMLElement | null
  if (target?.closest('[data-entry-item], .context-menu, .browser-toolbar, .browser-actions-bar, .selection-bar, input, select, .details-panel')) {
    return
  }
  event.preventDefault()
  contextMenu.value = { x: event.clientX, y: event.clientY, entry: null }
}

function onCardBackgroundClick(event: MouseEvent): void {
  const target = event.target as HTMLElement | null
  if (target && target.closest('[data-entry-item], .fm-table-head, .fm-empty, .error-banner')) return
  if (selected.value.size) clearSelection()
}

function showDetails(entry: Entry): void {
  detailsEntry.value = entry
  contextMenu.value = null
}

function hasDragFiles(event: DragEvent): boolean {
  return Array.from(event.dataTransfer?.types ?? []).includes('Files')
}

function onDragEnter(event: DragEvent): void {
  if (!hasDragFiles(event)) return
  event.preventDefault()
  dragDepth++
  dragActive.value = true
}

function onDragOver(event: DragEvent): void {
  if (!hasDragFiles(event)) return
  event.preventDefault()
  if (event.dataTransfer) event.dataTransfer.dropEffect = canWriteHere.value ? 'copy' : 'none'
}

function onDragLeave(event: DragEvent): void {
  if (!hasDragFiles(event)) return
  dragDepth = Math.max(0, dragDepth - 1)
  if (dragDepth === 0) dragActive.value = false
}

interface WebkitFileEntry {
  isFile: boolean
  isDirectory: boolean
  name: string
  file?: (ok: (file: File) => void, fail?: (err: unknown) => void) => void
  createReader?: () => {
    readEntries: (ok: (entries: WebkitFileEntry[]) => void, fail?: (err: unknown) => void) => void
  }
}

function readEntryFiles(item: WebkitFileEntry, prefix: string): Promise<File[]> {
  if (item.isFile && item.file) {
    return new Promise<File[]>((resolve) => {
      item.file?.(
        (file) => {
          const relative = prefix + file.name
          if (relative !== file.name) {
            try {
              Object.defineProperty(file, 'webkitRelativePath', { value: relative, configurable: true })
            } catch {
              // Non-configurable in rare browsers; upload still works at current folder.
            }
          }
          resolve([file])
        },
        () => resolve([]),
      )
    })
  }
  if (item.isDirectory && item.createReader) {
    const reader = item.createReader()
    return new Promise<File[]>((resolve) => {
      const all: File[] = []
      const readBatch = (): void => {
        reader.readEntries(
          (batch) => {
            if (!batch.length) {
              resolve(all)
              return
            }
            Promise.all(batch.map((child) => readEntryFiles(child, prefix + item.name + '/'))).then((groups) => {
              for (const group of groups) all.push(...group)
              readBatch()
            })
          },
          () => resolve(all),
        )
      }
      readBatch()
    })
  }
  return Promise.resolve([])
}

async function onDrop(event: DragEvent): Promise<void> {
  event.preventDefault()
  dragDepth = 0
  dragActive.value = false
  if (!hasDragFiles(event)) return
  if (isRoot.value) {
    reportError(new Error(t('chooseFolder')))
    return
  }
  if (!canWriteHere.value) return
  const items = event.dataTransfer?.items
  const tasks: Array<Promise<File[]>> = []
  if (items) {
    for (const item of Array.from(items)) {
      if (item.kind !== 'file') continue
      const entry = (item as DataTransferItem & { webkitGetAsEntry?: () => unknown }).webkitGetAsEntry?.() as WebkitFileEntry | null | undefined
      if (entry) tasks.push(readEntryFiles(entry, ''))
    }
  }
  if (tasks.length) {
    const groups = await Promise.all(tasks)
    await prepareUpload(groups.flat())
  } else {
    await prepareUpload(Array.from(event.dataTransfer?.files ?? []))
  }
}

function isTypingTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false
  const tag = target.tagName
  return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || target.isContentEditable
}

function onKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape' && contextMenu.value) {
    contextMenu.value = null
    return
  }
  if (previewIndex.value !== null || operation.value || uploadFiles.value || downloadLinks.value || contextMenu.value) return
  if (document.querySelector('dialog[open]')) return
  if (isTypingTarget(event.target)) {
    if (event.key === 'Escape' && event.target === searchInput.value) searchInput.value?.blur()
    return
  }
  if (event.key === '/') {
    event.preventDefault()
    searchInput.value?.focus()
    return
  }
  if (event.key === 'Escape') {
    if (detailsEntry.value) detailsEntry.value = null
    else clearSelection()
    return
  }
  if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === 'a') {
    event.preventDefault()
    selected.value = new Set(filtered.value.map((entry) => entry.path))
    return
  }
  if (event.key === 'Delete' && selectedEntries.value.length && googleReady.value) {
    event.preventDefault()
    selectAndShowOperation('delete')
    return
  }
  if (event.key === 'F2' && singleSelected.value) {
    event.preventDefault()
    selectAndShowOperation('rename')
    return
  }
  if (event.key === 'Enter' && singleSelected.value) {
    event.preventDefault()
    open(singleSelected.value)
  }
}

watch(currentPath, () => {
  selected.value = new Set()
  contextMenu.value = null
  detailsEntry.value = null
  previewIndex.value = null
  search.value = ''
  void load().then(() => nextTick(() => scrollHost.value?.scrollTo({ top: 0 })))
})

watch(uploadFiles, (value) => {
  if (value === null) uploadEntries.value = []
})

watch(uploadRevision, () => {
  if (uploadRefreshTimer) clearTimeout(uploadRefreshTimer)
  uploadRefreshTimer = setTimeout(() => {
    uploadRefreshTimer = null
    if (!operation.value) void load()
  }, 600)
})

onMounted(() => {
  void load()
  window.addEventListener('keydown', onKeydown)
})
onBeforeUnmount(() => {
  loadGeneration++
  loadController?.abort()
  if (uploadRefreshTimer) clearTimeout(uploadRefreshTimer)
  window.removeEventListener('keydown', onKeydown)
})
</script>
<template>
  <section class="files-workspace">
    <div
      class="workspace-grid"
      :class="{ 'with-details': detailsEntry !== null }"
      @contextmenu="onBackgroundContextMenu"
    >
      <div
        class="files-pane"
        :class="{ 'drag-active': dragActive }"
        @dragenter="onDragEnter"
        @dragover="onDragOver"
        @dragleave="onDragLeave"
        @drop="onDrop"
      >
        <input ref="picker" type="file" multiple hidden @change="onPick" />
        <input ref="folderPicker" type="file" webkitdirectory directory multiple hidden @change="onPick" />

        <Transition name="fade">
          <div v-if="dragActive" class="drop-overlay">
            <div class="drop-card">
              <Upload :size="42" stroke-width="1.6" aria-hidden="true" />
              <strong>{{ canWriteHere ? t('dropToUpload') : t('chooseFolder') }}</strong>
              <span>{{ t('dropHint') }}</span>
            </div>
          </div>
        </Transition>

        <div v-if="selectedEntries.length" class="selection-bar workspace-selection">
          <label class="select-all-check" :title="t('selectAll')">
            <input type="checkbox" :checked="allVisibleSelected" @change="toggleAll" />
          </label>
          <span class="selection-count">{{ t('selected', { count: selectedEntries.length }) }}</span>
          <div class="selection-actions">
            <button
              v-if="singleSelected && !singleSelected.isDir"
              type="button"
              class="button text small-btn"
              @click="previewSelection"
            >
              <Image :size="15" aria-hidden="true" />
              <span>{{ t('preview') }}</span>
            </button>
            <button
              v-if="singleSelected && !singleSelected.isDir"
              type="button"
              class="button text small-btn"
              @click="downloadSelected"
            >
              <Download :size="15" aria-hidden="true" />
              <span>{{ t('download') }}</span>
            </button>
            <button
              v-if="selectedEntries.some((entry) => !entry.isDir)"
              type="button"
              class="button text small-btn"
              :disabled="preparingLinks"
              @click="copySelectedLinks"
            >
              <Link2 :size="15" aria-hidden="true" />
              <span>{{ selectedEntries.length === 1 ? t('copyDownloadLink') : t('copyDownloadLinks') }}</span>
            </button>
            <button
              v-if="singleSelected && googleReady"
              type="button"
              class="button text small-btn"
              @click="selectAndShowOperation('rename')"
            >
              <Pencil :size="15" aria-hidden="true" />
              <span>{{ t('rename') }}</span>
            </button>
            <template v-if="googleReady">
              <button type="button" class="button text small-btn" @click="selectAndShowOperation('move')">
                <Move :size="15" aria-hidden="true" />
                <span>{{ t('move') }}</span>
              </button>
              <button type="button" class="button text small-btn" @click="selectAndShowOperation('copy')">
                <Copy :size="15" aria-hidden="true" />
                <span>{{ t('copy') }}</span>
              </button>
              <button type="button" class="button text small-btn danger" @click="selectAndShowOperation('delete')">
                <Trash2 :size="15" aria-hidden="true" />
                <span>{{ t('delete') }}</span>
              </button>
            </template>
          </div>
          <button type="button" class="icon-button small" :aria-label="t('clearSelection')" :title="t('clearSelection')" @click="clearSelection">
            <X :size="16" aria-hidden="true" />
          </button>
        </div>

        <div class="files-card browser-card" :class="{ 'is-refreshing': loading && entries.length }" @click="onCardBackgroundClick">
          <div class="browser-breadcrumbs">
            <nav class="crumbs" :aria-label="t('location')">
              <a :href="routeURL('files', '/')" class="button text root-crumb" @click="goPath($event, '/')">
                <HardDrive :size="16" aria-hidden="true" />
                <span>{{ t('files') }}</span>
              </a>
              <template v-for="(crumb, index) in crumbs" :key="crumb.path">
                <ChevronRight :size="14" aria-hidden="true" />
                <a
                  :href="routeURL('files', crumb.path)"
                  class="button text"
                  :aria-current="index === crumbs.length - 1 ? 'page' : undefined"
                  :title="crumb.path"
                  @click="goPath($event, crumb.path)"
                >
                  <span>{{ crumb.name }}</span>
                </a>
              </template>
            </nav>
            <div class="browser-summary">{{ folderSummary }}</div>
          </div>

          <div class="browser-toolbar">
            <label class="search-box browser-search">
              <Search :size="17" aria-hidden="true" />
              <input ref="searchInput" v-model="search" type="search" :placeholder="t('search')" :aria-label="t('search')" />
              <button
                v-if="search"
                type="button"
                class="icon-button tiny"
                :aria-label="t('clearSearch')"
                :title="t('clearSearch')"
                @click="search = ''"
              >
                <X :size="14" aria-hidden="true" />
              </button>
            </label>
            <div class="browser-controls">
              <select v-model="filterKind" class="compact-select filter-select" :aria-label="t('details')">
                <option value="all">{{ t('filterAll') }}</option>
                <option value="image">{{ t('filterImage') }}</option>
                <option value="video">{{ t('filterVideo') }}</option>
                <option value="audio">{{ t('filterAudio') }}</option>
                <option value="text">{{ t('filterText') }}</option>
              </select>
              <select v-model="sortModel" class="compact-select sort-select" :aria-label="t('sort')">
                <option value="name-asc">{{ t('sortName') }} · {{ t('sortAsc') }}</option>
                <option value="name-desc">{{ t('sortName') }} · {{ t('sortDesc') }}</option>
                <option value="modified-desc">{{ t('sortNewest') }}</option>
                <option value="modified-asc">{{ t('colModified') }} · {{ t('sortAsc') }}</option>
                <option value="size-desc">{{ t('sortLargest') }}</option>
                <option value="size-asc">{{ t('colSize') }} · {{ t('sortAsc') }}</option>
              </select>
              <div class="segmented-toggle" role="group" :aria-label="t('viewList') + ' / ' + t('viewGrid')">
                <button
                  type="button"
                  class="seg-btn"
                  :class="{ active: viewMode === 'list' }"
                  :title="t('viewList')"
                  :aria-label="t('viewList')"
                  :aria-pressed="viewMode === 'list'"
                  @click="setView('list')"
                >
                  <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" aria-hidden="true">
                    <path d="M8 6h13M8 12h13M8 18h13" />
                    <circle cx="3.5" cy="6" r="1" fill="currentColor" />
                    <circle cx="3.5" cy="12" r="1" fill="currentColor" />
                    <circle cx="3.5" cy="18" r="1" fill="currentColor" />
                  </svg>
                </button>
                <button
                  type="button"
                  class="seg-btn"
                  :class="{ active: viewMode === 'grid' }"
                  :title="t('viewGrid')"
                  :aria-label="t('viewGrid')"
                  :aria-pressed="viewMode === 'grid'"
                  @click="setView('grid')"
                >
                  <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
                    <rect x="3" y="3" width="7" height="7" rx="1.5" />
                    <rect x="14" y="3" width="7" height="7" rx="1.5" />
                    <rect x="3" y="14" width="7" height="7" rx="1.5" />
                    <rect x="14" y="14" width="7" height="7" rx="1.5" />
                  </svg>
                </button>
              </div>
              <button
                type="button"
                class="icon-button small refresh-btn"
                :class="{ spinning: loading }"
                :title="t('refresh')"
                :aria-label="t('refresh')"
                :disabled="loading"
                @click="refreshNow"
              >
                <RefreshCw :size="17" aria-hidden="true" />
              </button>
            </div>
          </div>

          <div class="browser-actions-bar">
            <div class="primary-actions">
              <button
                type="button"
                class="button filled compact-btn"
                :disabled="!canWriteHere"
                :title="isRoot ? t('chooseFolder') : !googleReady ? t('connectFirst') : t('upload')"
                @click="pickFiles"
              >
                <Upload :size="16" aria-hidden="true" />
                <span>{{ t('upload') }}</span>
              </button>
              <button
                type="button"
                class="button tonal compact-btn"
                :disabled="!canWriteHere"
                :title="isRoot ? t('chooseFolder') : t('uploadFolder')"
                @click="pickFolders"
              >
                <FolderOpen :size="16" aria-hidden="true" />
                <span>{{ t('uploadFolder') }}</span>
              </button>
              <template v-if="googleReady">
                <button
                  v-if="!isRoot"
                  type="button"
                  class="button outlined compact-btn"
                  :disabled="preparingUpload"
                  @click="selectAndShowOperation('createDirectory')"
                >
                  <Plus :size="16" aria-hidden="true" />
                  <span>{{ t('newDirectory') }}</span>
                </button>
                <button v-else type="button" class="button outlined compact-btn" @click="selectAndShowOperation('createBucket')">
                  <Plus :size="16" aria-hidden="true" />
                  <span>{{ t('newBucket') }}</span>
                </button>
              </template>
            </div>
            <div v-if="!googleReady" class="connect-hint-inline">
              <span>{{ t('connectGoogleHint') }}</span>
            </div>
          </div>

          <div class="browser-body">
            <ErrorBanner v-if="error" :error="error" :busy="loading" @retry="load" />

            <div v-if="loading && !entries.length" class="fm-empty" role="status">
              <LoaderCircle class="spin-icon" :size="28" aria-hidden="true" />
              <p>{{ t('loadingFiles') }}</p>
            </div>

            <template v-else-if="filtered.length">
              <EntryList
                :entries="filtered"
                :selected="selected"
                :view="viewMode"
                :sort-key="sortKey"
                :sort-asc="sortAsc"
                :thumbnails="thumbnails"
                @toggle="toggle"
                @select-range="selectRange"
                @toggle-all="toggleAll"
                @open="open"
                @contextmenu="onContextMenu"
                @sort="onSort"
                @info="showDetails"
              />
            </template>

            <div v-else-if="!error" class="fm-empty">
              <FolderOpen v-if="!entries.length" :size="42" stroke-width="1.4" aria-hidden="true" />
              <Search v-else :size="38" stroke-width="1.5" aria-hidden="true" />
              <strong>{{ entries.length ? t('noMatches') : isRoot ? t('noBuckets') : t('emptyFolder') }}</strong>
              <p>{{ entries.length ? t('noMatchesHint') : isRoot ? t('noBucketsHint') : t('emptyFolderHint') }}</p>
              <div class="empty-actions">
                <button v-if="entries.length" type="button" class="button tonal compact-btn" @click="clearFilters">
                  {{ t('clearSearch') }}
                </button>
                <template v-else-if="googleReady">
                  <button v-if="!isRoot" type="button" class="button filled compact-btn" :disabled="!canWriteHere" @click="pickFiles">
                    <Upload :size="16" aria-hidden="true" />
                    <span>{{ t('chooseFiles') }}</span>
                  </button>
                  <button
                    type="button"
                    class="button outlined compact-btn"
                    @click="selectAndShowOperation(isRoot ? 'createBucket' : 'createDirectory')"
                  >
                    <Plus :size="16" aria-hidden="true" />
                    <span>{{ isRoot ? t('newBucket') : t('newDirectory') }}</span>
                  </button>
                </template>
              </div>
              <p v-if="!entries.length && !isRoot" class="muted-hint">{{ t('dropHint') }}</p>
            </div>
          </div>

          <div class="fm-statusbar">
            <span>{{ filtered.length !== entries.length ? t('items', { count: filtered.length }) + ' · ' + folderSummary : folderSummary }}</span>
            <span class="statusbar-hint">{{ t('footerHint') }}</span>
          </div>
        </div>
      </div>

      <Transition name="panel-slide">
        <aside v-if="detailsEntry" class="details-panel">
          <div class="details-head">
            <h2>{{ t('fileInfo') }}</h2>
            <button type="button" class="icon-button small" :aria-label="t('close')" :title="t('close')" @click="detailsEntry = null">
              <X :size="17" aria-hidden="true" />
            </button>
          </div>

          <div class="details-hero">
            <img
              v-if="previewKind(detailsEntry) === 'image' && detailsEntry.size <= 25 * 1024 * 1024"
              class="details-preview"
              :src="previewURL(detailsEntry)"
              :alt="detailsEntry.name"
              loading="lazy"
            />
            <div v-else class="details-hero-icon" :class="'kind-' + previewKind(detailsEntry)">
              <Folder v-if="detailsEntry.isDir" :size="40" stroke-width="1.5" aria-hidden="true" />
              <Video v-else-if="previewKind(detailsEntry) === 'video'" :size="36" stroke-width="1.5" aria-hidden="true" />
              <Music v-else-if="previewKind(detailsEntry) === 'audio'" :size="36" stroke-width="1.5" aria-hidden="true" />
              <File v-else :size="36" stroke-width="1.5" aria-hidden="true" />
            </div>
            <p class="details-name" :title="detailsEntry.name">{{ detailsEntry.name }}</p>
            <span class="type-chip">{{ kindLabel(detailsEntry) }}</span>
          </div>

          <div class="details-actions">
            <button v-if="!detailsEntry.isDir" type="button" class="button filled compact-btn" @click="open(detailsEntry)">
              <ExternalLink :size="15" aria-hidden="true" />
              <span>{{ t('preview') }}</span>
            </button>
            <button v-if="!detailsEntry.isDir" type="button" class="button tonal compact-btn" @click="download(detailsEntry)">
              <Download :size="15" aria-hidden="true" />
              <span>{{ t('download') }}</span>
            </button>
            <button v-else type="button" class="button filled compact-btn" @click="open(detailsEntry)">
              <FolderOpen :size="15" aria-hidden="true" />
              <span>{{ t('open') }}</span>
            </button>
          </div>

          <dl class="details-list">
            <div v-if="!detailsEntry.isDir" class="detail-row">
              <dt>{{ t('size') }}</dt>
              <dd>{{ formatSize(detailsEntry.size) }}</dd>
            </div>
            <div class="detail-row">
              <dt>{{ t('colModified') }}</dt>
              <dd>{{ formatDate(detailsEntry.modTime) }}</dd>
            </div>
            <div class="detail-row">
              <dt>{{ t('colType') }}</dt>
              <dd>{{ kindLabel(detailsEntry) }}</dd>
            </div>
            <div class="detail-row">
              <dt>{{ t('location') }}</dt>
              <dd class="mono-path">{{ detailsEntry.path }}</dd>
            </div>
          </dl>

          <div class="details-links">
            <button v-if="!detailsEntry.isDir" type="button" class="button text compact-btn wide" :disabled="preparingLinks" @click="copyDownloadLinks([detailsEntry])">
              <Link2 :size="15" aria-hidden="true" />
              <span>{{ t('copyDownloadLink') }}</span>
            </button>
            <button type="button" class="button text compact-btn wide" @click="copyWebDAV(detailsEntry.path)">
              <Globe :size="15" aria-hidden="true" />
              <span>{{ t('copyWebdav') }}</span>
            </button>
          </div>

          <div v-if="googleReady" class="details-links border-top">
            <button v-if="!detailsEntry.isDir" type="button" class="button text compact-btn wide" @click="selectAndShowOperation('rename', [detailsEntry])">
              <Pencil :size="15" aria-hidden="true" />
              <span>{{ t('rename') }}</span>
            </button>
            <button type="button" class="button text compact-btn wide" @click="selectAndShowOperation('move', [detailsEntry])">
              <Move :size="15" aria-hidden="true" />
              <span>{{ t('move') }}</span>
            </button>
            <button type="button" class="button text compact-btn wide" @click="selectAndShowOperation('copy', [detailsEntry])">
              <Copy :size="15" aria-hidden="true" />
              <span>{{ t('copy') }}</span>
            </button>
            <button type="button" class="button text compact-btn wide danger" @click="selectAndShowOperation('delete', [detailsEntry])">
              <Trash2 :size="15" aria-hidden="true" />
              <span>{{ t('delete') }}</span>
            </button>
          </div>
        </aside>
      </Transition>
    </div>

    <ContextMenu v-if="contextMenu" :x="contextMenu.x" :y="contextMenu.y" @close="contextMenu = null">
      <template v-if="contextMenu.entry">
        <button type="button" class="menu-item" role="menuitem" @click="menuOpen">
          <FolderOpen v-if="contextMenu.entry.isDir" :size="16" aria-hidden="true" />
          <Image v-else :size="16" aria-hidden="true" />
          <span>{{ contextMenu.entry.isDir ? t('open') : t('preview') }}</span>
        </button>
        <button v-if="!contextMenu.entry.isDir" type="button" class="menu-item" role="menuitem" @click="menuDownload">
          <Download :size="16" aria-hidden="true" />
          <span>{{ t('download') }}</span>
        </button>
        <button
          v-if="menuFiles.length"
          type="button"
          class="menu-item"
          role="menuitem"
          :disabled="preparingLinks"
          @click="menuLinks"
        >
          <Link2 :size="16" aria-hidden="true" />
          <span>{{ menuTargets.length === 1 ? t('copyDownloadLink') : t('copyDownloadLinks') }}</span>
        </button>
        <button type="button" class="menu-item" role="menuitem" @click="menuWebdav">
          <Globe :size="16" aria-hidden="true" />
          <span>{{ t('copyWebdav') }}</span>
        </button>
        <button type="button" class="menu-item" role="menuitem" @click="menuDetails">
          <Info :size="16" aria-hidden="true" />
          <span>{{ t('details') }}</span>
        </button>
        <template v-if="googleReady">
          <div class="menu-sep" role="separator" />
          <button v-if="menuTargets.length === 1" type="button" class="menu-item" role="menuitem" @click="menuRename">
            <Pencil :size="16" aria-hidden="true" />
            <span>{{ t('rename') }}</span>
          </button>
          <button v-if="menuTargets.length" type="button" class="menu-item" role="menuitem" @click="menuMove">
            <Move :size="16" aria-hidden="true" />
            <span>{{ t('move') }}</span>
          </button>
          <button v-if="menuTargets.length" type="button" class="menu-item" role="menuitem" @click="menuCopy">
            <Copy :size="16" aria-hidden="true" />
            <span>{{ t('copy') }}</span>
          </button>
          <div v-if="menuTargets.length" class="menu-sep" role="separator" />
          <button v-if="menuTargets.length" type="button" class="menu-item danger" role="menuitem" @click="menuDelete">
            <Trash2 :size="16" aria-hidden="true" />
            <span>{{ t('delete') }}</span>
          </button>
        </template>
      </template>
      <template v-else>
        <button v-if="!isRoot" type="button" class="menu-item" role="menuitem" :disabled="!canWriteHere" @click="contextMenu = null; pickFiles()">
          <FileUp :size="16" aria-hidden="true" />
          <span>{{ t('upload') }}</span>
        </button>
        <button v-if="!isRoot" type="button" class="menu-item" role="menuitem" :disabled="!canWriteHere" @click="contextMenu = null; pickFolders()">
          <FolderOpen :size="16" aria-hidden="true" />
          <span>{{ t('uploadFolder') }}</span>
        </button>
        <button
          v-if="googleReady"
          type="button"
          class="menu-item"
          role="menuitem"
          @click="contextMenu = null; selectAndShowOperation(isRoot ? 'createBucket' : 'createDirectory')"
        >
          <Plus :size="16" aria-hidden="true" />
          <span>{{ isRoot ? t('newBucket') : t('newDirectory') }}</span>
        </button>
        <div v-if="isRoot || googleReady" class="menu-sep" role="separator" />
        <button type="button" class="menu-item" role="menuitem" @click="contextMenu = null; refreshNow()">
          <RefreshCw :size="16" aria-hidden="true" />
          <span>{{ t('refresh') }}</span>
        </button>
        <button type="button" class="menu-item" role="menuitem" @click="setView(viewMode === 'list' ? 'grid' : 'list'); contextMenu = null">
          <Image :size="16" aria-hidden="true" />
          <span>{{ viewMode === 'list' ? t('viewGrid') : t('viewList') }}</span>
        </button>
      </template>
    </ContextMenu>

    <FileOperationDialog
      v-if="operation"
      :operation="operation"
      :entries="operationEntries"
      :directory="currentPath"
      @close="operation = null"
      @changed="changed"
    />

    <UploadDialog
      v-if="uploadFiles"
      :files="uploadFiles"
      :entries="uploadEntries"
      :path="currentPath"
      @close="uploadFiles = null"
    />

    <FilePreview
      v-if="previewIndex !== null && fileEntries.length"
      :entries="fileEntries"
      :index="previewSafeIndex"
      @close="previewIndex = null"
      @navigate="previewIndex = $event"
    />

    <BaseDialog v-if="downloadLinks" :title="t('copyDownloadLinks')" @close="downloadLinks = null">
      <div class="link-result">
        <textarea :value="downloadLinks.text" rows="5" readonly spellcheck="false" />
        <p class="muted-text">{{ t('downloadLinkExpires', { time: formatDate(downloadLinks.expiresAt) }) }}</p>
        <p v-if="!linkAutoCopied" class="muted-text">{{ t('downloadLinkManual') }}</p>
        <p v-if="copyLinkError" class="form-error" role="alert">{{ copyLinkError }}</p>
        <div class="dialog-actions">
          <button type="button" class="button outlined" @click="downloadLinks = null">{{ t('close') }}</button>
          <button type="button" class="button filled" @click="copyLinksAgain">
            <Copy :size="15" aria-hidden="true" />
            <span>{{ t('copy') }}</span>
          </button>
        </div>
      </div>
    </BaseDialog>
  </section>
</template>
