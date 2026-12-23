package com.guludrive.android

import android.graphics.Bitmap
import androidx.test.platform.app.InstrumentationRegistry
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import okio.Buffer
import org.json.JSONArray
import org.json.JSONObject
import java.io.ByteArrayOutputStream
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit

/** Controlled HTTP contract fixture. Media bytes are generated only by GitHub Actions. */
class CloudApiFixture : AutoCloseable {
    data class Observation(
        val method: String, val path: String, val logicalPath: String?, val range: String?, val ifRange: String?,
        val authenticated: Boolean, val status: Int, val responseEtag: String?, val contentRange: String?
    )

    val server = MockWebServer()
    val observations = CopyOnWriteArrayList<Observation>()
    @Volatile var expired = false
    @Volatile var expireOnMediaRead = false
    @Volatile var mediaStatus = 200
    @Volatile var mediaReadStatus = 200
    @Volatile var delayHead = false
    @Volatile var invalidMediaRange = false
    @Volatile var mediaVersion = 1L
    @Volatile var conflictNextWrite = false
    @Volatile var uploadStatus = 201
    @Volatile var previewStatus = 200
    @Volatile var writeStatus = 200
    val headArrived = CountDownLatch(1)
    val releaseHead = CountDownLatch(1)
    private val entries = linkedMapOf<String, Entry>()
    private val bodies = mutableMapOf<String, ByteArray>()
    private var nextId = 100
    private val movie by lazy {
        InstrumentationRegistry.getInstrumentation().context.assets.open("cloud-fixture.mp4").use { it.readBytes() }
    }

    init {
        add(Entry("10", "/bucket", "bucket", true, 0, DATE, 2, ""))
        add(Entry("11", "/bucket/destination", "destination", true, 0, DATE, 1, ""))
        add(Entry("12", "/bucket/destination/nested", "nested", true, 0, DATE, 1, ""))
        add(Entry("20", "/bucket/readme.txt", "readme.txt", false, 13, DATE, 1, "text/plain"), "hello fixture".toByteArray())
        add(Entry("21", "/bucket/unknown.bin", "unknown.bin", false, 4, DATE, 1, "application/x-guludrive-fixture"), byteArrayOf(1, 2, 3, 4))
        val image = Bitmap.createBitmap(96, 96, Bitmap.Config.ARGB_8888).apply {
            for (y in 0 until height) for (x in 0 until width) {
                val color = when {
                    x in 40..55 && y in 40..55 -> 0xffff00ff.toInt()
                    x < width / 2 && y < height / 2 -> 0xff236b45.toInt()
                    x >= width / 2 && y < height / 2 -> 0xffffc107.toInt()
                    x < width / 2 -> 0xff1565c0.toInt()
                    else -> 0xffe64a19.toInt()
                }
                setPixel(x, y, color)
            }
        }
        val png = ByteArrayOutputStream().also { image.compress(Bitmap.CompressFormat.PNG, 100, it) }.toByteArray()
        image.recycle()
        add(Entry("22", "/bucket/cover.png", "cover.png", false, png.size.toLong(), DATE, 1, "image/png"), png)
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse = synchronized(this@CloudApiFixture) {
                dispatchRequest(request)
            }
        }
        server.start()
    }

    val address: String get() = server.url("/drive/").toString()

    private fun add(entry: Entry, body: ByteArray? = null) {
        entries[entry.path] = entry
        if (body != null) bodies[entry.path] = body
    }

    private fun dispatchRequest(request: RecordedRequest): MockResponse {
        val url = request.requestUrl ?: return MockResponse().setResponseCode(400)
        val route = url.encodedPath.removePrefix("/drive")
        val method = request.method.orEmpty()
        val authenticated = request.getHeader("Cookie").orEmpty().contains("guludrive_session_fixture=android-fixture")
        fun result(response: MockResponse, code: Int = 200): MockResponse {
            observations += Observation(method, route, url.queryParameter("path"), request.getHeader("Range"), request.getHeader("If-Range"), authenticated, code, response.headers["ETag"], response.headers["Content-Range"])
            return response.setResponseCode(code)
        }
        fun json(body: JSONObject, code: Int = 200): MockResponse {
            val response = MockResponse().addHeader("Content-Type", "application/json")
            if (method == "HEAD") response.addHeader("Content-Length", body.toString().toByteArray().size)
            else response.setBody(body.toString())
            return result(response, code)
        }
        fun failure(code: Int) = json(JSONObject().put("error", "Fixture HTTP $code"), code)

        if (method !in listOf("GET", "HEAD") && request.getHeader("X-GuluDrive-Request") != "1") return failure(403)
        if (route == "/api/setup") return json(JSONObject().put("initialized", true))
        if (route == "/api/session" && method == "POST") {
            expired = false
            return result(MockResponse().addHeader("Set-Cookie", "guludrive_session_fixture=android-fixture; Path=/drive/api; HttpOnly").setBody("{\"ok\":true}"))
        }
        if (!authenticated || expired) return failure(401)
        if (route == "/api/session" && method == "DELETE") {
            expired = true
            return json(JSONObject().put("ok", true))
        }
        if (route == "/api/move" || (route == "/api/files" && method == "DELETE")) {
            if (writeStatus != 200) return failure(writeStatus)
        }
        if (route == "/api/buckets") return json(JSONObject().put("buckets", JSONArray().put(JSONObject().put("id", 1).put("name", "bucket"))))
        if (route == "/api/move") {
            val body = JSONObject(request.body.readUtf8())
            val source = body.getString("source")
            val target = body.getString("destination")
            val entry = entries[source] ?: return failure(404)
            if (conflictNextWrite) { conflictNextWrite = false; entries[source] = entry.copy(version = entry.version + 1); return failure(412) }
            if (request.getHeader("If-Match") != entry.etag || entries.containsKey(target)) return failure(412)
            val moved = entry.copy(path = target, name = target.substringAfterLast('/'), version = entry.version + 1)
            entries.remove(source); entries[target] = moved
            bodies.remove(source)?.let { bodies[target] = it }
            return json(JSONObject().put("entry", moved.json()))
        }
        val path = url.queryParameter("path").orEmpty()
        if (route == "/api/files" && method == "PUT") {
            if (uploadStatus != 201) return failure(uploadStatus)
            if (request.getHeader("If-None-Match") != "*" || entries.containsKey(path)) return failure(412)
            val data = request.body.readByteArray()
            val entry = Entry((nextId++).toString(), path, path.substringAfterLast('/'), false, data.size.toLong(), DATE, 1, request.getHeader("Content-Type") ?: "application/octet-stream")
            add(entry, data)
            return json(JSONObject().put("entry", entry.json()), 201)
        }
        if (route == "/api/files") {
            val entry = mediaEntry(path) ?: entries[path] ?: return failure(404)
            if (method == "DELETE") {
                if (conflictNextWrite) { conflictNextWrite = false; entries[path] = entry.copy(version = entry.version + 1); return failure(412) }
                if (request.getHeader("If-Match") != entry.etag) return failure(412)
                entries.keys.filter { it == path || it.startsWith("$path/") }.forEach { entries.remove(it); bodies.remove(it) }
                return json(JSONObject().put("ok", true))
            }
            val children = if (entry.isDir) entries.values.filter { ApiClient.parent(it.path).trimEnd('/') == path } else emptyList()
            val list = JSONArray()
            children.forEach { list.put(it.json()) }
            if (path == "/bucket") {
                list.put(mediaEntry("/bucket/range.mp4")!!.json())
                list.put(mediaEntry("/bucket/sequential.mp4")!!.json())
            }
            return json(JSONObject().put("entry", entry.json()).put("entries", list))
        }
        if (route != "/api/file") return failure(404)
        val entry = mediaEntry(path) ?: entries[path] ?: return failure(404)
        val video = entry.contentType.startsWith("video/")
        if (!video && previewStatus != 200) return failure(previewStatus)
        if (video && mediaStatus != 200) return failure(mediaStatus)
        if (method == "HEAD" && video && delayHead) {
            headArrived.countDown()
            check(releaseHead.await(20, TimeUnit.SECONDS)) { "test did not release delayed HEAD" }
        }
        val data = if (video) movie else bodies[path] ?: return failure(404)
        val sequential = path.endsWith("sequential.mp4")
        val response = MockResponse().addHeader("Content-Type", entry.contentType).addHeader("ETag", entry.etag)
            .addHeader("Content-Disposition", "attachment").addHeader("Accept-Ranges", if (sequential) "none" else "bytes")
        if (method == "HEAD") return result(response.addHeader("Content-Length", data.size))
        val range = request.getHeader("Range")
        if (video && expireOnMediaRead && range != "bytes=0-0") { expired = true; return failure(401) }
        if (video && mediaReadStatus != 200 && range != "bytes=0-0") return failure(mediaReadStatus)
        if (!sequential && range != null && (request.getHeader("If-Range") == null || request.getHeader("If-Range") == entry.etag)) {
            val bounds = Regex("bytes=(\\d+)-(\\d*)").matchEntire(range) ?: return failure(416)
            val start = bounds.groupValues[1].toInt()
            val end = bounds.groupValues[2].toIntOrNull()?.coerceAtMost(data.lastIndex) ?: data.lastIndex
            if (start > end || start >= data.size) return failure(416)
            val responseStart = if (video && invalidMediaRange && range != "bytes=0-0") start + 1 else start
            response.addHeader("Content-Range", "bytes $responseStart-$end/${data.size}").setBody(Buffer().write(data, start, end - start + 1))
            if (video && end > start) response.throttleBody(64 * 1024L, 500, TimeUnit.MILLISECONDS)
            return result(response, 206)
        }
        response.setBody(Buffer().write(data))
        if (video) response.throttleBody(64 * 1024L, 500, TimeUnit.MILLISECONDS)
        return result(response)
    }

    private fun mediaEntry(path: String): Entry? = when (path) {
        "/bucket/range.mp4" -> Entry("30", path, "range.mp4", false, movie.size.toLong(), DATE, mediaVersion, "video/mp4")
        "/bucket/sequential.mp4" -> Entry("31", path, "sequential.mp4", false, movie.size.toLong(), DATE, mediaVersion, "video/mp4")
        else -> null
    }

    private fun Entry.json() = JSONObject().put("id", id).put("path", path).put("name", name).put("isDir", isDir)
        .put("size", size).put("modTime", modTime).put("version", version).put("contentType", contentType)

    fun trace(): String = JSONArray().apply {
        observations.forEach { put(JSONObject().put("method", it.method).put("path", it.path).put("logicalPath", it.logicalPath).put("range", it.range)
            .put("ifRange", it.ifRange).put("authenticated", it.authenticated).put("status", it.status)
            .put("responseEtag", it.responseEtag).put("contentRange", it.contentRange)) }
    }.toString(2)

    override fun close() {
        releaseHead.countDown()
        server.shutdown()
    }

    companion object { private const val DATE = "2026-01-01T00:00:00Z" }
}
