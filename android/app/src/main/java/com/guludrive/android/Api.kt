package com.guludrive.android

import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.coroutines.withContext
import okhttp3.Cookie
import okhttp3.CookieJar
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody
import okhttp3.RequestBody.Companion.toRequestBody
import okio.BufferedSink
import org.json.JSONObject
import java.io.ByteArrayOutputStream
import java.io.IOException
import java.io.InputStream
import java.util.concurrent.TimeUnit
import kotlin.coroutines.resume
import kotlin.coroutines.resumeWithException


data class Entry(
    val id: String,
    val path: String,
    val name: String,
    val isDir: Boolean,
    val size: Long,
    val modTime: String,
    val version: Long,
    val contentType: String
) {
    val etag: String get() = "\"$id-$version\""
}

data class Listing(val entry: Entry?, val entries: List<Entry>)
data class HeadInfo(val length: Long, val etag: String, val acceptRanges: Boolean)
data class RangeInfo(val head: HeadInfo, val supportsRange: Boolean)

class ApiFailure(val status: Int, message: String) : IOException(message)

class SessionCookies : CookieJar {
    private val cookies = mutableMapOf<String, List<Cookie>>()

    @Synchronized override fun saveFromResponse(url: HttpUrl, cookies: List<Cookie>) {
        val old = this.cookies[url.host].orEmpty().filter { it.expiresAt > System.currentTimeMillis() }
        this.cookies[url.host] = (old + cookies).associateBy { Triple(it.name, it.domain, it.path) }.values.toList()
    }

    @Synchronized override fun loadForRequest(url: HttpUrl): List<Cookie> =
        cookies[url.host].orEmpty().filter { it.expiresAt > System.currentTimeMillis() && it.matches(url) }

    @Synchronized fun clear() = cookies.clear()
}

class ApiClient(address: String, private val onUnauthorized: (ApiClient) -> Unit = {}) {
    val base: HttpUrl = normalizeAddress(address)
    val cookies = SessionCookies()
    val canonicalAddress: String get() = base.toString().trimEnd('/')
    val http: OkHttpClient = OkHttpClient.Builder()
        .cookieJar(cookies)
        .addInterceptor { chain ->
            val request = chain.request()
            val response = chain.proceed(request)
            if (BuildConfig.DEBUG) {
                android.util.Log.i(
                    "GuluHttpTrace",
                    "method=${request.method} path=${request.url.encodedPath} " +
                        "range=${request.header("Range") ?: "-"} ifRange=${request.header("If-Range") ?: "-"} " +
                        "status=${response.code} contentRange=${response.header("Content-Range") ?: "-"} " +
                        "etag=${response.header("ETag") ?: "-"}"
                )
            }
            if (response.code == 401) {
                cookies.clear()
                onUnauthorized(this@ApiClient)
            }
            response
        }
        .followRedirects(false)
        .followSslRedirects(false)
        .connectTimeout(15, TimeUnit.SECONDS)
        .readTimeout(60, TimeUnit.SECONDS)
        .writeTimeout(60, TimeUnit.SECONDS)
        .build()

    private suspend fun execute(request: Request): okhttp3.Response =
        suspendCancellableCoroutine { continuation ->
            val call = http.newCall(request)
            continuation.invokeOnCancellation { call.cancel() }
            call.enqueue(object : okhttp3.Callback {
                override fun onFailure(call: okhttp3.Call, error: IOException) {
                    if (continuation.isActive) continuation.resumeWithException(error)
                }

                override fun onResponse(call: okhttp3.Call, response: okhttp3.Response) {
                    if (continuation.isActive) continuation.resume(response) else response.close()
                }
            })
        }

    private fun endpoint(path: String): HttpUrl = base.newBuilder().addPathSegments(path.removePrefix("/")).build()

    private suspend fun jsonRequest(
        path: String,
        method: String = "GET",
        body: String? = null,
        query: Pair<String, String>? = null,
        etag: String? = null
    ): String = withContext(Dispatchers.IO) {
        val url = (if (path == "/") base else endpoint(path)).newBuilder().apply {
            query?.let { addQueryParameter(it.first, it.second) }
        }.build()
        val builder = Request.Builder().url(url).header("Accept", "application/json")
        if (method != "GET" && method != "HEAD") builder.header("X-GuluDrive-Request", "1")
        if (etag != null) builder.header("If-Match", etag)
        val payload = body?.toRequestBody("application/json; charset=utf-8".toMediaType())
        builder.method(method, if (method == "GET" || method == "HEAD") null else payload ?: ByteArray(0).toRequestBody(null))
        execute(builder.build()).use { response ->
            val text = response.body?.string().orEmpty()
            if (!response.isSuccessful) throw ApiFailure(response.code, messageFor(response.code))
            text
        }
    }

    private fun messageFor(code: Int): String = when (code) {
        401 -> "登录已失效，请重新登录"
        403 -> "服务拒绝此操作"
        404 -> "条目不存在或已移动"
        409, 412 -> "条目已变化，请刷新后重新确认"
        413 -> "文件超过服务端限制"
        416 -> "文件范围已变化，请重新打开"
        429 -> "请求过于频繁，请稍后重试"
        in 500..599 -> "服务暂不可用（$code），请重试"
        else -> "请求失败（$code）"
    }

    suspend fun setupState(): Boolean = JSONObject(jsonRequest("/api/setup")).optBoolean("initialized", true)

    suspend fun login(username: String, password: String) {
        jsonRequest("/api/session", "POST", JSONObject().put("username", username).put("password", password).toString())
    }

    suspend fun setup(username: String, password: String) {
        jsonRequest("/api/setup", "POST", JSONObject().put("username", username).put("password", password).toString())
    }

    suspend fun logout() {
        try { jsonRequest("/api/session", "DELETE") } finally { cookies.clear() }
    }

    suspend fun listing(path: String): Listing {
        val canonical = canonicalPath(path)
        if (canonical == "/") {
            val bucketArray = JSONObject(jsonRequest("/api/buckets")).optJSONArray("buckets")
            val actual = mutableListOf<Entry>()
            for (index in 0 until (bucketArray?.length() ?: 0)) {
                val bucket = bucketArray?.optJSONObject(index) ?: continue
                val name = bucket.optString("name", bucket.optString("bucket"))
                if (name.isBlank()) continue
                val entry = listing("/$name").entry
                if (entry != null) actual += entry
            }
            return Listing(null, actual.sortedBy { it.name.lowercase() })
        }
        val obj = JSONObject(jsonRequest("/api/files", query = "path" to canonical))
        val entry = obj.optJSONObject("entry")?.toEntry()
        return Listing(entry, obj.optJSONArray("entries").entries().sortedBy { it.name.lowercase() })
    }

    suspend fun head(entry: Entry): HeadInfo = withContext(Dispatchers.IO) {
        val url = endpoint("/api/file").newBuilder().addQueryParameter("path", entry.path).build()
        execute(Request.Builder().url(url).head().build()).use { response ->
            if (!response.isSuccessful) throw ApiFailure(response.code, messageFor(response.code))
            val info = HeadInfo(
                response.header("Content-Length")?.toLongOrNull() ?: entry.size,
                response.header("ETag") ?: throw ApiFailure(412, "服务未返回条目 ETag，请刷新后重试"),
                response.header("Accept-Ranges").equals("bytes", true)
            )
            if (info.etag != entry.etag) throw ApiFailure(412, "条目已变化，请刷新后重新打开")
            info
        }
    }

    suspend fun probeRange(entry: Entry, head: HeadInfo): RangeInfo = withContext(Dispatchers.IO) {
        if (!head.acceptRanges || head.length <= 0) return@withContext RangeInfo(head, false)
        val url = endpoint("/api/file").newBuilder().addQueryParameter("path", entry.path).build()
        val request = Request.Builder().url(url).header("Range", "bytes=0-0").header("If-Range", head.etag).build()
        execute(request).use { response ->
            if (response.code != 200 && response.code != 206) throw ApiFailure(response.code, messageFor(response.code))
            val exactRange = isValidPartialResponse("bytes=0-0", response.header("Content-Range"), head.length)
            val responseEtag = response.header("ETag") ?: throw ApiFailure(412, "媒体响应缺少 ETag，请刷新后重试")
            if (responseEtag != head.etag) throw ApiFailure(412, "媒体版本已变化，请刷新条目后重新打开")
            RangeInfo(head, response.code == 206 && exactRange)
        }
    }


    suspend fun content(entry: Entry, maxBytes: Int): ByteArray = withContext(Dispatchers.IO) {
        if (entry.size > maxBytes) throw ApiFailure(413, "文件超过预览上限（${maxBytes / (1024 * 1024)} MiB）")
        val url = endpoint("/api/file").newBuilder().addQueryParameter("path", entry.path).build()
        execute(Request.Builder().url(url).get().build()).use { response ->
            if (!response.isSuccessful) throw ApiFailure(response.code, messageFor(response.code))
            val input = response.body?.byteStream() ?: return@use byteArrayOf()
            readBounded(input, maxBytes)
        }
    }

    private fun readBounded(input: InputStream, maxBytes: Int): ByteArray {
        val output = ByteArrayOutputStream(minOf(maxBytes, 8192))
        val buffer = ByteArray(8192)
        while (true) {
            val read = input.read(buffer)
            if (read < 0) break
            if (output.size() + read > maxBytes) throw ApiFailure(413, "文件超过下载上限")
            output.write(buffer, 0, read)
        }
        return output.toByteArray()
    }

    suspend fun downloadTo(entry: Entry, destination: java.io.File, maxBytes: Long = 128L * 1024 * 1024) = withContext(Dispatchers.IO) {
        val url = endpoint("/api/file").newBuilder().addQueryParameter("path", entry.path).build()
        execute(Request.Builder().url(url).get().build()).use { response ->
            if (!response.isSuccessful) throw ApiFailure(response.code, messageFor(response.code))
            val input = response.body?.byteStream() ?: throw ApiFailure(502, "下载响应为空")
            destination.outputStream().buffered().use { output ->
                val buffer = ByteArray(64 * 1024)
                var total = 0L
                while (true) {
                    val count = input.read(buffer)
                    if (count < 0) break
                    total += count
                    if (total > maxBytes) throw ApiFailure(413, "文件超过外部打开上限")
                    output.write(buffer, 0, count)
                }
            }
        }
    }

    fun mediaUrl(entry: Entry): HttpUrl = endpoint("/api/file").newBuilder().addQueryParameter("path", entry.path).build()

    suspend fun rename(entry: Entry, newName: String) {
        move(entry, parent(entry.path) + validateBasename(newName))
    }

    suspend fun move(entry: Entry, destination: String) {
        val target = canonicalPath(destination)
        if (target == "/" || target.substringAfterLast('/').isBlank()) throw IllegalArgumentException("目标名称不能为空")
        val payload = JSONObject().put("source", entry.path).put("destination", target).put("overwrite", false).put("recursive", entry.isDir).toString()
        jsonRequest("/api/move", "POST", payload, etag = entry.etag)
    }

    suspend fun delete(entry: Entry) {
        jsonRequest("/api/files", "DELETE", query = "path" to entry.path, etag = entry.etag)
    }

    suspend fun createDirectory(path: String) {
        val target = canonicalPath(path)
        validateBasename(target.substringAfterLast('/'))
        jsonRequest("/api/directories", "POST", JSONObject().put("path", target).toString())
    }

    suspend fun createBucket(name: String) {
        jsonRequest("/api/buckets", "POST", JSONObject().put("name", validateBasename(name)).toString())
    }

    suspend fun upload(path: String, name: String, input: InputStream, contentType: String, length: Long = -1, onProgress: (Long, Long) -> Unit = { _, _ -> }) = withContext(Dispatchers.IO) {
        val safeName = validateBasename(name)
        val url = endpoint("/api/files").newBuilder().addQueryParameter("path", canonicalPath(path).trimEnd('/') + "/" + safeName).build()
        val body = object : RequestBody() {
            override fun contentType() = contentType.toMediaType()
            override fun contentLength() = length
            override fun writeTo(sink: BufferedSink) {
                var sent = 0L
                val buffer = ByteArray(8192)
                while (true) {
                    val count = input.read(buffer)
                    if (count < 0) break
                    sink.write(buffer, 0, count)
                    sent += count
                    onProgress(sent, length)
                }
            }
        }
        val request = Request.Builder().url(url).header("X-GuluDrive-Request", "1").header("If-None-Match", "*").put(body).build()
        execute(request).use { response -> if (!response.isSuccessful) throw ApiFailure(response.code, messageFor(response.code)) }
    }

    companion object {
        fun normalizeAddress(raw: String): HttpUrl {
            val parsed = raw.trim().toHttpUrl()
            require(parsed.scheme == "http" || parsed.scheme == "https") { "请输入 http:// 或 https:// 服务地址" }
            require(parsed.username.isEmpty() && parsed.password.isEmpty() && parsed.query == null && parsed.fragment == null) { "服务地址不能包含账号、查询参数或片段" }
            return parsed.newBuilder().encodedPath(parsed.encodedPath.trimEnd('/') + "/").build()
        }

        fun canonicalPath(raw: String): String {
            val value = raw.trim()
            require(value.startsWith("/")) { "路径必须以 / 开头" }
            val parts = value.split('/').filter { it.isNotEmpty() }
            require(parts.none { it == "." || it == ".." || it.contains('\\') }) { "路径包含非法段" }
            return "/" + parts.joinToString("/")
        }

        fun validateBasename(raw: String): String {
            val value = raw.trim()
            require(value.isNotEmpty() && value != "." && value != ".." && !value.contains('/') && !value.contains('\\')) { "名称必须是单一文件名或目录名" }
            return value
        }

        fun parent(path: String): String {
            val canonical = canonicalPath(path)
            val parent = canonical.substringBeforeLast('/', "")
            return if (parent.isEmpty()) "/" else "$parent/"
        }
    }
}

private fun JSONObject.toEntry() = Entry(optString("id"), optString("path"), optString("name"), optBoolean("isDir"), optLong("size"), optString("modTime"), optLong("version"), optString("contentType"))

private fun org.json.JSONArray?.entries(): List<Entry> = if (this == null) emptyList() else (0 until length()).mapNotNull { optJSONObject(it)?.toEntry() }
