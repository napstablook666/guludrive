# WebDAV uploads that recover cleanly

## Existing WebDAV clients keep using `PUT`


AutoSync and Air Explorer can keep their current `/dav` mount and normal WebDAV `PUT` requests. The server reads the complete request body, syncs it to the private spool, records a durable job, and then returns the usual successful `PUT` response while carrier work and Google Photos submission continue in the background. The response includes `Upload-Job: /api/uploads/<id>` for clients that want to follow that job.

If the connection drops after the job is durable but before the response reaches the client, that job still runs. A repeated `PUT` to the same path conflicts until the job finishes; a standard WebDAV client can query the job only if it received the `Upload-Job` value, because the API has no path-based lookup.

A successful `PUT` now means **the full input is durably queued**. The queued spool is immediately exposed through `PROPFIND`, `GET`, and `HEAD`, with a stable `ETag`; publication keeps that validator when it replaces the pending spool with the remote-backed object. The existing standard WebDAV request shape stays unchanged: a PUT is accepted as one complete body, and an interrupted body is discarded rather than resumed by offset. AutoSync and Air Explorer can continue using `/dav` with their normal PUT flow, but transparent byte-offset resume is not claimed for those clients; that requires client support for the separate upload-session API below. The DAV handler regression fixture verifies a short/interrupted body is not committed. Once the full body is durably queued, a disconnect before the response does not cancel background processing.


The worker snapshots the upload policy when it begins planning the queued job. A settings change made before that point applies to the job; the policy and part plan remain fixed after they are saved in its manifest.
The durable spool and job survive a service restart. Once a Google Photos mutation has an unknown result, the task is marked `uncertain` and the mutation is not replayed automatically. Check the remote library before starting a new upload for an uncertain task.

Terminal `failed` and `conflict` jobs remain queryable but no longer reserve their path, so a client can retry a `PUT` or perform a path operation. `uncertain` remains reserved and blocks `PUT`, delete, copy, or move at that path: a remote mutation may have succeeded, so inspect the remote library before recovery. The current API has no operation to clear an uncertain reservation.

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

Schema version 3 and 4 databases migrate atomically to version 5 on the next service startup. Existing entries, accounts, jobs, Android ZIP packaging, and existing API routes keep their current formats. The resumable API is additive; no mount-path or client configuration change is required for standard WebDAV `PUT` clients.
