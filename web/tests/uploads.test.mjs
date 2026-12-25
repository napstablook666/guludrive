import assert from 'node:assert/strict'
import { test } from 'node:test'
import { watch } from 'vue'

// The queue imports navigation, which reads the current browser route on load.
globalThis.location = { hash: '#/files' }
globalThis.window = new EventTarget()
const { enqueueUploads, uploadItems, uploadsRunning, retryUpload, clearFinishedUploads } =
  await import('../src/state/uploads.ts')

function captureRequests(t, mkdirStatus = () => 201) {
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
      this.status = 201
      this.responseText = JSON.stringify({ entry: { name: file.name } })
      this.onload()
    }
  }
  t.after(() => {
    delete globalThis.XMLHttpRequest
    clearFinishedUploads()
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
})
