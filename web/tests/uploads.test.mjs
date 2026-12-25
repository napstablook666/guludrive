import assert from 'node:assert/strict'
import { test } from 'node:test'
import { watch } from 'vue'

// The queue imports navigation, which reads the current browser route on load.
globalThis.location = { hash: '#/files' }
globalThis.window = new EventTarget()
const { enqueueUploads, uploadItems, uploadsRunning, retryUpload, clearFinishedUploads } =
  await import('../src/state/uploads.ts')
const { clearUploadLog, startUploadLog, uploadLogLimit, uploadLogText } = await import('../src/state/uploadLog.ts')
const { advanceSessionGeneration, responseError } = await import('../src/api/client.ts')

function logRecords() {
  return uploadLogText.value.split('\n').slice(1).map((line) => JSON.parse(line))
}

function captureRequests(t, mkdirStatus = () => 201, respond) {
  const requests = []
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    if (url === '/api/buckets') return Response.json({ buckets: [] })
    const { path } = JSON.parse(init.body)
    requests.push([init.method, url, path])
    // Like app.mkdir, reject bucket paths on the ordinary directory endpoint.
    const status = path.lastIndexOf('/') === 0 ? 400 : mkdirStatus(path)
    return Response.json({}, { status })
  })
  globalThis.XMLHttpRequest = class {
    upload = {}
    headers = new Headers()
    open(method, url) {
      this.method = method
      this.url = new URL(url, 'http://localhost')
    }
    setRequestHeader(name, value) { this.headers.set(name, value) }
    send(file) {
      requests.push([this.method, this.url.pathname, this.url.searchParams.get('path'), file.size])
      if (respond) return respond(this, file)
      this.upload.onload()
      this.status = 201
      this.responseText = JSON.stringify({ entry: { name: file.name } })
      this.onload()
    }
  }
  t.after(() => {
    delete globalThis.XMLHttpRequest
    clearFinishedUploads()
    clearUploadLog()
  })
  return requests
}

async function runQueue(start) {
  start()
  if (uploadsRunning.value) {
    await new Promise((resolve) => watch(uploadsRunning, resolve, { once: true }))
  }
}

test('ordinary files go directly to PUT in both a bucket and an existing folder', async (t) => {
  const requests = captureRequests(t)
  const file = new File([new Uint8Array(1_700_000)], '照片 #1.jpg', { type: 'image/jpeg' })
  for (const path of ['/photos', '/photos/手机相册']) {
    await runQueue(() => enqueueUploads([{ file }], path))
    assert.deepEqual(requests.splice(0), [['PUT', '/api/files', `${path}/${file.name}`, file.size]])
    assert.equal(uploadItems[0].state, 'uploaded')
  }
})

test('parallel folder uploads create only shared relative directories, parent first', async (t) => {
  const requests = captureRequests(t, (path) => path === '/photos/已有/旅行' ? 409 : 201)
  const files = ['a.jpg', 'b.jpg'].map((name) => {
    const file = new File(['abc'], name)
    file.webkitRelativePath = `旅行/海边/${name}`
    return { file }
  })
  await runQueue(() => enqueueUploads(files, '/photos/已有'))
  assert.deepEqual(requests.slice(0, 2), [
    ['POST', '/api/directories', '/photos/已有/旅行'],
    ['POST', '/api/directories', '/photos/已有/旅行/海边'],
  ])
  assert.deepEqual(requests.slice(2).sort(), [
    ['PUT', '/api/files', '/photos/已有/旅行/海边/a.jpg', 3],
    ['PUT', '/api/files', '/photos/已有/旅行/海边/b.jpg', 3],
  ])
})

test('a rejected subdirectory stops the PUT and retry stays below the selected folder', async (t) => {
  let status = 400
  const requests = captureRequests(t, () => status)
  const file = new File(['abc'], 'file.txt')
  file.webkitRelativePath = 'new/file.txt'
  await runQueue(() => enqueueUploads([{ file }], '/docs/inbox'))
  assert.equal(uploadItems[0].state, 'failed')
  assert.deepEqual(requests.splice(0), [['POST', '/api/directories', '/docs/inbox/new']])
  status = 201
  await runQueue(() => retryUpload(uploadItems[0].id))
  assert.deepEqual(requests, [
    ['POST', '/api/directories', '/docs/inbox/new'],
    ['PUT', '/api/files', '/docs/inbox/new/file.txt', 3],
  ])
  assert.equal(uploadItems[0].state, 'uploaded')
  const [first, second] = logRecords()
  assert.equal(first.request, 'POST /api/directories')
  assert.equal(first.sentBytes, 0)
  assert.equal(first.httpStatus, 400)
  assert.equal(first.id, second.id)
  assert.equal(second.attempt, 2)
  assert.equal(second.request, 'PUT /api/files')
  assert.equal(second.result, 'uploaded')
  assert.equal(second.sentBytes, 3)
})

test('the shared log distinguishes a remote rejection after PUT from a local 400', async (t) => {
  const file = new File([new Uint8Array(1_700_000)], 'private.jpg', { type: 'image/jpeg' })
  let remote = true
  captureRequests(t, undefined, (xhr) => {
    xhr.upload.onload()
    xhr.status = remote ? 502 : 400
    xhr.responseText = JSON.stringify(remote ? {
      code: 'remote_operation_failed', uploadStage: 'commit', writtenBytes: file.size,
      operation: 'commit_upload', stage: 'http_response', reason: 'rejected', upstreamStatus: 400,
      bodyFormat: 'protobuf', errorReason: 'INVALID_ARGUMENT', rpcCode: 3,
      violationFields: ['4.3[0]', 'private', 'private@example.com'],
      message: 'Bearer private', url: 'https://private.invalid',
    } : { error: 'private', uploadStage: 'write_body', uploadCause: 'unexpected_eof', writtenBytes: 8192 })
    xhr.onload()
  })
  await runQueue(() => enqueueUploads([{ file }], '/private'))
  remote = false
  await runQueue(() => retryUpload(uploadItems[0].id))
  const [commit, short] = logRecords()
  assert.equal(commit.httpStatus, 502)
  assert.equal(commit.request, 'PUT /api/files')
  assert.equal(commit.type, 'image/jpeg')
  assert.equal(commit.sentBytes, file.size)
  assert.equal(commit.writtenBytes, file.size)
  assert.equal(commit.uploadStage, 'commit')
  assert.equal(commit.operation, 'commit_upload')
  assert.equal(commit.stage, 'http_response')
  assert.equal(commit.reason, 'rejected')
  assert.equal(commit.upstreamStatus, 400)
  assert.equal(commit.bodyFormat, 'protobuf')
  assert.equal(commit.rpcCode, 3)
  assert.equal(commit.errorReason, 'INVALID_ARGUMENT')
  assert.deepEqual(commit.violationFields, ['4.3[0]'])
  assert.equal(short.httpStatus, 400)
  assert.equal(short.sentBytes, file.size)
  assert.equal(short.writtenBytes, 8192)
  assert.equal(short.uploadCause, 'unexpected_eof')
  assert.doesNotMatch(uploadLogText.value, /private|Bearer|https?:|\.jpg|@/)
})

test('partial transmission and malformed success are not reported as uploads', async (t) => {
  const file = new File(['private'], 'private.txt', { type: 'text/private' })
  let offline = true
  captureRequests(t, undefined, (xhr) => {
    if (offline) {
      xhr.upload.onprogress({ loaded: 2, total: file.size, lengthComputable: true })
      xhr.onerror()
    } else {
      xhr.status = 200
      xhr.responseText = '<html>private</html>'
      xhr.onload()
    }
  })
  await runQueue(() => enqueueUploads([{ file }], '/private'))
  offline = false
  await runQueue(() => retryUpload(uploadItems[0].id))
  const [network, invalid] = logRecords()
  assert.equal(network.code, 'network_error')
  assert.equal(network.sentBytes, 2)
  assert.equal(network.httpStatus, undefined)
  assert.equal(invalid.code, 'invalid_response')
  assert.equal(invalid.httpStatus, 200)
  assert.equal(uploadItems[0].state, 'failed')
  assert.doesNotMatch(uploadLogText.value, /private/)
})

test('preflight logs are bounded, allowlisted, and ignore late results from a previous login', () => {
  const failure = responseError(503, {
    code: 'outcome_uncertain', operation: 'upload', stage: 'private', reason: 'private',
    bodyFormat: 'private', errorReason: 'PRIVATE', rpcCode: 17, upstreamStatus: 999,
    uploadStage: 'private', uploadCause: 'private', writtenBytes: 'private',
  })
  for (let i = 1; i <= uploadLogLimit + 1; i++) startUploadLog('/private', i).finish('failed', failure)
  const records = logRecords()
  assert.equal(records.length, uploadLogLimit)
  assert.equal(records[0].fileCount, 2)
  assert.equal(records[0].request, 'GET /api/files')
  assert.equal(records[0].code, 'outcome_uncertain')
  assert.doesNotMatch(uploadLogText.value, /private|rpcCode|upstreamStatus|writtenBytes/i)
  const late = startUploadLog('/private', 1)
  advanceSessionGeneration()
  clearUploadLog()
  late.finish('failed', failure)
  assert.equal(uploadLogText.value, '')
})
