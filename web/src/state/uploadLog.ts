import { computed, shallowRef } from 'vue'
import { ApiError, sessionGeneration } from '../api/client.ts'
import { status } from './session.ts'

declare const __WEB_REVISION__: string
const webRevision = typeof __WEB_REVISION__ === 'string' ? __WEB_REVISION__ : 'dev'
const mediaTypes = new Set([
  'image/jpeg', 'image/png', 'image/webp', 'image/gif', 'image/heic', 'image/avif',
  'video/mp4', 'video/quicktime', 'application/pdf', 'application/zip', 'application/octet-stream', 'text/plain',
])

export const uploadLogLimit = 20
const records = shallowRef<string[]>([])
export const uploadLogText = computed(() => {
  if (!records.value.length) return ''
  const version = status.value?.version ?? ''
  const server = /^(dev(?:-[a-f0-9]{7,12})?|v?\d{1,5}\.\d{1,5}\.\d{1,5})$/.test(version) ? version : 'unknown'
  return [`GuluDrive upload log | web=${webRevision} server=${server}`, ...records.value].join('\n')
})

export function clearUploadLog(): void {
  records.value = []
}

function diagnostics(error: unknown) {
  if (error instanceof ApiError) {
    // responseError validates these fields. Never serialize the Error, its message or a response body.
    const {
      code, uploadStage, uploadCause, writtenBytes, operation, stage, reason,
      upstreamStatus, bodyFormat, rpcCode, errorReason, violationFields,
    } = error.failure
    return {
      httpStatus: error.status, code: code ?? 'http_error', uploadStage, uploadCause, writtenBytes,
      operation, stage, reason, upstreamStatus, bodyFormat, rpcCode, errorReason, violationFields,
    }
  }
  return { code: error instanceof TypeError ? 'network_error' : 'client_error' }
}

// Each attempt owns its timing, even when two uploads share a directory request.
// Only the final, bounded snapshots survive; no File objects, names, URLs or headers.
type UploadAttempt = {
  id: string
  attempt: number
  file: File
  condition: 'if_match' | 'if_none_match' | 'overwrite'
}

export function startUploadLog(baseDir: string, selection: number | UploadAttempt) {
  const job = typeof selection === 'number' ? undefined : selection
  const file = job?.file
  const generation = sessionGeneration()
  const start = Date.now()
  const depth = baseDir.split('/').filter(Boolean).length
  const mime = file?.type || 'application/octet-stream'
  let request = file ? 'POST /api/directories' : 'GET /api/files'
  let putAfterMs: number | undefined
  let sentAfterMs: number | undefined
  let sentBytes = 0
  return {
    beginPut() {
      request = 'PUT /api/files'
      putAfterMs = Date.now() - start
    },
    progress(loaded: number) {
      sentBytes = loaded
      if (loaded === file?.size) sentAfterMs ??= Date.now() - start
    },
    finish(result: 'uploaded' | 'failed' | 'cancelled', error?: unknown) {
      if (generation !== sessionGeneration()) return
      const record = JSON.stringify({
        startedAt: new Date(start).toISOString(), durationMs: Date.now() - start, request, result,
        id: job?.id, attempt: job?.attempt, condition: job?.condition, depth,
        fileCount: typeof selection === 'number' ? selection : undefined, sizeBytes: file?.size,
        type: file ? (mediaTypes.has(mime) ? mime : 'other') : undefined,
        putAfterMs, sentAfterMs, sentBytes,
        ...(result === 'failed' ? diagnostics(error) : {}),
      })
      records.value = [...records.value.slice(1 - uploadLogLimit), record]
    },
  }
}
