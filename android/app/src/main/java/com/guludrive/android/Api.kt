package com.guludrive.android

import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import okhttp3.Cookie
import okhttp3.CookieJar
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import org.json.JSONArray
import org.json.JSONObject
import java.io.IOException
import java.util.concurrent.TimeUnit

 data class Entry(
    val id: String, val path: String, val name: String, val isDir: Boolean,
    val size: Long, val modTime: String, val version: Long, val contentType: String
) {
    val etag get() = "\"$id-$version\""
}

data class Listing(val entry: Entry?, val entries: List<Entry>)

class ApiFailure(val status: Int, message: String) : IOException(message)

class SessionCookies : CookieJar {
    private val cookies = mutableMapOf<String, List<Cookie>>()
    @Synchronized override fun saveFromResponse(url: HttpUrl, cookies: List<Cookie>) {
        val old = this.cookies[url.host].orEmpty().filter { it.expiresAt > System.currentTimeMillis() }
        this.cookies[url.host] = (old + cookies).associateBy { Triple(it.name, it.domain, it.path) }.values.toList()
    }
    @Synchronized override fun loadForRequest(url: HttpUrl): List<Cookie> = cookies[url.host].orEmpty().filter { it.expiresAt > System.currentTimeMillis() && it.matches(url) }
    @Synchronized fun clear() = cookies.clear()
}

class ApiClient(address: String, private val onUnauthorized: () -> Unit = {}) {
    val base: HttpUrl = normalizeAddress(address)
    val cookies = SessionCookies()
    val http = OkHttpClient.Builder()
        .cookieJar(cookies)
        .followRedirects(false).followSslRedirects(false)
        .connectTimeout(15, TimeUnit.SECONDS).readTimeout(60, TimeUnit.SECONDS).writeTimeout(60, TimeUnit.SECONDS)
        .build()

    private suspend fun execute(request: Request): okhttp3.Response = kotlinx.coroutines.suspendCancellableCoroutine { continuation ->
        val call = http.newCall(request)
        continuation.invokeOnCancellation { call.cancel() }
        call.enqueue(object : okhttp3.Callback {
            override fun onFailure(call: okhttp3.Call, error: IOException) {
                if (continuation.isActive) continuation.resumeWith(Result.failure(error))
            }
            override fun onResponse(call: okhttp3.Call, response: okhttp3.Response) {
                if (continuation.isActive) continuation.resumeWith(Result.success(response)) else response.close()
            }
        })
    }

    private fun endpoint(path: String): HttpUrl = base.newBuilder().addPathSegments(path.removePrefix("/")).build()
    private suspend fun request(path: String, method: String = "GET", body: String? = null, query: Pair<String, String>? = null, etag: String? = null): Pair<okhttp3.Response, String> = withContext(Dispatchers.IO) {
        val url = (if (path == "/") base else endpoint(path)).newBuilder().apply { query?.let { addQueryParameter(it.first, it.second) } }.build()
        val builder = Request.Builder().url(url).header("Accept", "application/json")
        if (method != "GET" && method != "HEAD") builder.header("X-GuluDrive-Request", "1")
        if (etag != null) builder.header("If-Match", etag)
        val payload = body?.toRequestBody("application/json; charset=utf-8".toMediaType())
        builder.method(method, if (method == "GET" || method == "HEAD") null else payload ?: ByteArray(0).toRequestBody(null))
        val response = execute(builder.build())
        if (response.code == 401) onUnauthorized()
        val text = response.body?.string().orEmpty()
        if (!response.isSuccessful) {
            response.close()
            throw ApiFailure(response.code, when (response.code) {
                401 -> "登录已失效，请重新登录"
                403 -> "服务拒绝此操作"
                404 -> "条目不存在或已移动"
                409, 412 -> "条目已变化，请刷新后重试"
                413 -> "文件超过服务端限制"
                416 -> "文件范围已变化，请重新打开"
                429 -> "请求过于频繁，请稍后重试"
                in 500..599 -> "服务暂不可用 (${response.code})"
                else -> "请求失败 (${response.code})"
            })
        }
        response to text
    }

    suspend fun setupState(): Boolean = JSONObject(request("/api/setup").second).optBoolean("initialized", true)
    suspend fun login(username: String, password: String) {
        val payload = JSONObject().put("username", username).put("password", password).toString()
        request("/api/session", "POST", payload)
    }
    suspend fun setup(username: String, password: String) {
        val payload = JSONObject().put("username", username).put("password", password).toString()
        request("/api/setup", "POST", payload)
    }
    suspend fun logout() { try { request("/api/session", "DELETE") } finally { cookies.clear() } }
    suspend fun listing(path: String): Listing {
        if (path == "/") {
            val obj = JSONObject(request("/api/buckets").second)
            val entries = obj.optJSONArray("buckets").entries().map { item ->
                val name = item.optString("name", item.optString("bucket"))
                Entry(item.optString("id", name), "/$name", name, true, 0, item.optString("modTime"), item.optLong("version"), "")
            }
            return Listing(null, entries)
        }
        val obj = JSONObject(request("/api/files", query = "path" to path).second)
        val entry = obj.optJSONObject("entry")?.toEntry()
        return Listing(entry, obj.optJSONArray("entries").entries().map { it.toEntry() })
    }
    suspend fun head(entry: Entry): Pair<Long, Boolean> {
        val (response, _) = request("/api/file", "HEAD", query = "path" to entry.path)
        return (response.header("Content-Length")?.toLongOrNull() ?: entry.size) to (response.header("Accept-Ranges")?.equals("bytes", true) == true)
    }
    suspend fun content(entry: Entry, maxBytes: Int): ByteArray = withContext(Dispatchers.IO) {
        if (entry.size > maxBytes) throw ApiFailure(413, "文件超过预览上限")
        val url = endpoint("/api/file").newBuilder().addQueryParameter("path", entry.path).build()
        val res = execute(Request.Builder().url(url).get().build())
        if (res.code == 401) onUnauthorized()
        if (!res.isSuccessful) { val code = res.code; res.close(); throw ApiFailure(code, "文件读取失败 ($code)") }
        res.use { response ->
            val input = response.body?.byteStream() ?: return@use byteArrayOf()
            val output = java.io.ByteArrayOutputStream(minOf(maxBytes, 8192))
            val buffer = ByteArray(8192)
            while (true) {
                val read = input.read(buffer)
                if (read < 0) break
                if (output.size() + read > maxBytes) throw ApiFailure(413, "文件超过预览上限")
                output.write(buffer, 0, read)
            }
            output.toByteArray()
        }
    }
    suspend fun rename(entry: Entry, newName: String) = move(entry, parent(entry.path) + newName)
    suspend fun move(entry: Entry, destination: String) {
        val payload = JSONObject().put("source", entry.path).put("destination", destination).put("overwrite", false).put("recursive", entry.isDir).toString()
        request("/api/move", "POST", payload, etag = entry.etag)
    }
    suspend fun delete(entry: Entry) { request("/api/files", "DELETE", query = "path" to entry.path, etag = entry.etag) }
    suspend fun createDirectory(path: String) { request("/api/directories", "POST", JSONObject().put("path", path).toString()) }
    suspend fun createBucket(name: String) { request("/api/buckets", "POST", JSONObject().put("name", name).toString()) }
    suspend fun upload(path: String, name: String, input: java.io.InputStream, contentType: String) = withContext(Dispatchers.IO) {
        val url = endpoint("/api/files").newBuilder().addQueryParameter("path", path.trimEnd('/') + "/" + name).build()
        val body = object : okhttp3.RequestBody() {
            override fun contentType() = contentType.toMediaType()
            override fun contentLength() = -1L
            override fun writeTo(sink: okio.BufferedSink) {
                val buffer = ByteArray(8192)
                while (true) {
                    val count = input.read(buffer)
                    if (count < 0) break
                    sink.write(buffer, 0, count)
                }
            }
        }
        val req = Request.Builder().url(url).header("X-GuluDrive-Request", "1").header("If-None-Match", "*").put(body).build()
        val response = execute(req)
        if (response.code == 401) onUnauthorized()
        if (!response.isSuccessful) { val code = response.code; response.close(); throw ApiFailure(code, "上传失败 ($code)") }
        response.close()
    }

    companion object {
        fun normalizeAddress(raw: String): HttpUrl {
            val parsed = raw.trim().toHttpUrl()
            require(parsed.scheme == "http" || parsed.scheme == "https") { "请输入 http:// 或 https:// 服务地址" }
            require(parsed.username.isEmpty() && parsed.password.isEmpty() && parsed.query == null && parsed.fragment == null) { "服务地址不能包含账号、查询参数或片段" }
            return parsed.newBuilder().encodedPath(parsed.encodedPath.trimEnd('/') + "/").build()
        }
        fun parent(path: String): String = path.substringBeforeLast('/', "") + "/"
    }
}

private fun JSONObject.toEntry() = Entry(optString("id"), optString("path"), optString("name"), optBoolean("isDir"), optLong("size"), optString("modTime"), optLong("version"), optString("contentType"))
private fun JSONArray?.entries(): List<JSONObject> = if (this == null) emptyList() else (0 until length()).mapNotNull { optJSONObject(it) }
