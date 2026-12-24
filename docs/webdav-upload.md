# WebDAV uploads that recover cleanly

## Existing WebDAV clients keep using `PUT`

AutoSync and Air Explorer can keep their current `/dav` mount and normal WebDAV `PUT` requests. The server reads the complete request body, syncs it to the private spool, records a durable job, and then returns the usual successful `PUT` response while carrier work and Google Photos submission continue in the background. The response includes `Upload-Job: /api/uploads/<id>` for clients that want to follow that job.

A successful `PUT` now means **the full input is durably queued**. The file does not appear in `PROPFIND`, `GET`, or `HEAD` until remote publication succeeds. A connection lost before the full request body is accepted still requires a standard WebDAV client to retry the whole `PUT`; byte-offset resume is available through the upload-session API below.

The durable spool and job survive a service restart. Once a Google Photos mutation has an unknown result, the task is marked `uncertain` and the mutation is not replayed automatically. Check the remote library before starting a new upload for an uncertain task.

## Use the upload-session API for byte-offset resume

The API accepts a known total size and persists every accepted chunk before returning its new offset. A session expires 24 hours after its latest successful chunk. Chunks are limited to 8 MiB.

### 1. Create a session

```http
POST /api/uploads
Content-Type: application/json

{"path":"/bucket/archive.zip","size":73400320,"content_type":"application/zip"}
```

The response is `201 Created`, includes a `Location: /api/uploads/<id>` header, and returns an `UploadTask` with `id`, `path`, `state`, `size`, `offset`, and `updated`. `If-Match` and `If-None-Match` headers can guard replacement just like a file write.

### 2. Send chunks at the reported offset

```http
PATCH /api/uploads/<id>
Upload-Offset: 0
Content-Length: 8388608

<up to 8 MiB of file bytes>
```

A successful chunk returns `204 No Content` and the new `Upload-Offset`. On disconnect, query the current offset and continue from there:

```http
HEAD /api/uploads/<id>
```

A stale offset returns `412 Precondition Failed` and the current `Upload-Offset`; it does not append duplicate bytes. A short/interrupted chunk preserves the bytes that reached the spool, so the next request starts at the returned offset.

### 3. Queue publication and watch its state

```http
POST /api/uploads/<id>/complete
GET  /api/uploads/<id>
```

Completion returns `202 Accepted`. Poll the task until `state` is `published`. States such as `receiving`, `sealed`, `uploading`, `uploaded`, `attaching`, and `attached` describe progress. `uncertain`, `failed`, `conflict`, and `aborted` are terminal states that need attention; do not automatically create another upload for an `uncertain` task.

`DELETE /api/uploads/<id>` cancels a session that is still receiving bytes.

## Upgrade behavior

Schema version 3 databases migrate atomically to version 4 on the next service startup. Existing entries, accounts, jobs, Android ZIP packaging, and existing API routes keep their current formats. The resumable API is additive; no mount-path or client configuration change is required for standard WebDAV `PUT` clients.
