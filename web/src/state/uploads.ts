import { computed, reactive, ref } from 'vue'
import { api, ApiError } from '../api/client.ts'
import type { Entry } from '../api/models.ts'
import { uploadFile } from '../api/upload.ts'
import { joinPath, parentPath } from '../lib/paths.ts'
import { describeError } from './feedback.ts'
import { invalidateFolderTree } from './navigation.ts'
import { startUploadLog } from './uploadLog.ts'
import { refreshBuckets } from './workspace.ts'

export interface UploadCandidate {
  file: File
  existing?: Entry
  overwrite?: boolean
}

export type UploadState =
  | 'queued'
  | 'uploading'
  | 'publishing'
  | 'uploaded'
  | 'failed'
  | 'cancelled'
  | 'skipped'

export interface UploadItem {
  id: string
  name: string
  path: string
  size: number
  loaded: number
  percent: number
  state: UploadState
  error?: string
}

interface UploadJob {
  candidate: UploadCandidate
  baseDir: string
  subDir: string
  attempts: number
}

export const uploadItems = reactive<UploadItem[]>([])
export const uploadsRunning = ref(false)
export const uploadRevision = ref(0)
// Number of uploads that finished successfully (or were skipped).
export const uploadCompleted = computed(
  () => uploadItems.filter((item) => item.state === 'uploaded' || item.state === 'skipped').length,
)

const MAX_PARALLEL = 2
const pendingIds: string[] = []
const jobs = new Map<string, UploadJob>()
const controllers = new Map<string, AbortController>()
const createdDirs = new Set<string>()
const dirPromises = new Map<string, Promise<void>>()
let nextId = 1
let draining = false

function ensureDirectoryOne(dir: string): Promise<void> {
  if (dir === '/' || createdDirs.has(dir)) return Promise.resolve()
  const pending = dirPromises.get(dir)
  if (pending) return pending
  const task = api
    .createDirectory(dir)
    .then(() => {
      createdDirs.add(dir)
      invalidateFolderTree(parentPath(dir))
    })
    .catch((err: unknown) => {
      if (err instanceof ApiError && err.status === 409) {
        createdDirs.add(dir)
        return
      }
      throw err
    })
    .finally(() => {
      dirPromises.delete(dir)
    })
  dirPromises.set(dir, task)
  return task
}

// The selected directory already exists. Only a folder upload can add children;
// /api/directories rejects bucket paths such as /photos.
async function ensureSubdirectories(baseDir: string, subDir: string): Promise<void> {
  if (!subDir) return
  let current = baseDir
  for (const segment of subDir.split('/')) {
    current = joinPath(current, segment)
    await ensureDirectoryOne(current)
  }
}

export function enqueueUploads(candidates: UploadCandidate[], baseDir: string): void {
  for (const candidate of candidates) {
    const file = candidate.file
    const relativePath = file.webkitRelativePath || file.name
    const slash = relativePath.lastIndexOf('/')
    const subDir = slash >= 0 ? relativePath.slice(0, slash) : ''
    const path = joinPath(baseDir, relativePath)
    const id = String(Date.now()) + '-' + nextId++
    uploadItems.unshift({
      id,
      name: relativePath,
      path,
      size: file.size,
      loaded: 0,
      percent: 0,
      state: 'queued',
    })
    jobs.set(id, { candidate, baseDir, subDir, attempts: 0 })
    pendingIds.push(id)
  }
  pump()
}

export function cancelUpload(id: string): void {
  const item = uploadItems.find((entry) => entry.id === id)
  if (!item) return
  if (item.state === 'queued') {
    const index = pendingIds.indexOf(id)
    if (index >= 0) pendingIds.splice(index, 1)
    item.state = 'cancelled'
    return
  }
  if (item.state === 'uploading' || item.state === 'publishing') {
    item.state = 'cancelled'
    controllers.get(id)?.abort()
  }
}

export function retryUpload(id: string): void {
  const item = uploadItems.find((entry) => entry.id === id)
  const job = jobs.get(id)
  if (!item || !job || item.state === 'queued' || item.state === 'uploading' || item.state === 'publishing')
    return
  createdDirs.delete(parentPath(item.path))
  item.state = 'queued'
  item.error = undefined
  item.loaded = 0
  item.percent = 0
  pendingIds.push(id)
  pump()
}

export function clearFinishedUploads(): void {
  const keep: UploadItem[] = []
  for (const item of uploadItems) {
    if (item.state === 'queued' || item.state === 'uploading' || item.state === 'publishing') {
      keep.push(item)
    } else {
      jobs.delete(item.id)
    }
  }
  uploadItems.splice(0, uploadItems.length, ...keep)
}

async function runOne(id: string): Promise<void> {
  const item = uploadItems.find((entry) => entry.id === id)
  const job = jobs.get(id)
  if (!item || !job) return
  if (item.state === 'cancelled' || item.state !== 'queued') return

  const controller = new AbortController()
  controllers.set(id, controller)
  const { file, existing, overwrite } = job.candidate
  const log = startUploadLog(job.baseDir, {
    id, file, attempt: ++job.attempts,
    condition: existing ? 'if_match' : overwrite ? 'overwrite' : 'if_none_match',
  })
  try {
    item.error = undefined
    await ensureSubdirectories(job.baseDir, job.subDir)
    if (controller.signal.aborted || (item.state as UploadState) === 'cancelled') {
      item.state = 'cancelled'
      log.finish('cancelled')
      return
    }
    item.state = 'uploading'
    item.percent = 0
    log.beginPut()
    await uploadFile(
      file,
      item.path,
      existing,
      (loaded, total) => {
        log.progress(loaded)
        if (loaded === file.size) item.state = 'publishing'
        item.loaded = loaded
        item.percent = total > 0 ? Math.min(99, Math.round((loaded / total) * 100)) : 0
      },
      controller.signal,
      Boolean(overwrite),
    )
    // Reached only after the server finished segmenting, uploading, and committing.
    item.percent = 100
    item.loaded = item.size
    item.state = 'uploaded'
    log.finish('uploaded')
    invalidateFolderTree(parentPath(item.path))
    uploadRevision.value++
  } catch (err) {
    if (controller.signal.aborted || (err instanceof DOMException && err.name === 'AbortError')) {
      item.state = 'cancelled'
      log.finish('cancelled')
    } else {
      item.state = 'failed'
      log.finish('failed', err)
      item.error = describeError(err)
    }
  } finally {
    controllers.delete(id)
  }
}

function pump(): void {
  if (draining) return
  draining = true
  uploadsRunning.value = true
  void drain()
}

async function drain(): Promise<void> {
  try {
    const active = new Set<Promise<void>>()
    while (pendingIds.length > 0 || active.size > 0) {
      while (pendingIds.length > 0 && active.size < MAX_PARALLEL) {
        const id = pendingIds.shift()!
        let task: Promise<void>
        task = runOne(id).finally(() => {
          active.delete(task)
        })
        active.add(task)
      }
      if (active.size > 0) await Promise.race(active)
    }
  } finally {
    createdDirs.clear()
    draining = false
    uploadsRunning.value = false
    // A completely finished queue refreshes bucket stats once.
    refreshBuckets().catch(() => {})
    // New items enqueued during teardown are picked up immediately.
    if (pendingIds.length > 0) pump()
  }
}
