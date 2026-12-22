package com.guludrive.android

import android.content.ContentResolver
import android.content.pm.ActivityInfo
import android.net.Uri
import android.os.Bundle
import android.provider.OpenableColumns
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.compose.BackHandler
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.unit.dp
import androidx.lifecycle.lifecycleScope
import androidx.media3.common.MediaItem
import androidx.media3.common.PlaybackException
import androidx.media3.common.Player
import androidx.media3.datasource.okhttp.OkHttpDataSource
import androidx.media3.exoplayer.ExoPlayer
import androidx.media3.ui.PlayerView
import androidx.compose.ui.viewinterop.AndroidView
import kotlinx.coroutines.launch
import java.util.Locale

class MainActivity : ComponentActivity() {
    private val prefs by lazy { getSharedPreferences("guludrive", MODE_PRIVATE) }
    private var address by mutableStateOf("")
    private var api by mutableStateOf<ApiClient?>(null)
    private var loggedIn by mutableStateOf(false)
    private var currentPath by mutableStateOf("/")
    private var entries by mutableStateOf<List<Entry>>(emptyList())
    private var loading by mutableStateOf(false)
    private var message by mutableStateOf<String?>(null)
    private var selected by mutableStateOf<Entry?>(null)
    private var preview by mutableStateOf<Entry?>(null)
    private var previewText by mutableStateOf<String?>(null)
    private var previewBytes by mutableStateOf<ByteArray?>(null)
    private var playerEntry by mutableStateOf<Entry?>(null)
    private var player by mutableStateOf<ExoPlayer?>(null)
    private var canSeek by mutableStateOf(false)
    private var resumeAt by mutableLongStateOf(0L)

    private var fullscreen by mutableStateOf(false)
    private var playbackEnded = false
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        address = prefs.getString("address", "") ?: ""
        setContent { MaterialTheme { Surface(Modifier.fillMaxSize().safeDrawingPadding()) { AppUi() } } }
    }

    private fun client(raw: String): ApiClient = ApiClient(raw) { runOnUiThread {
        closePlayer()
        api?.cookies?.clear()
        loggedIn = false; message = "登录已失效，请重新登录"
    } }

    private fun load(path: String = currentPath) = lifecycleScope.launch {
        val c = api ?: return@launch
        loading = true; message = null
        try { val result = c.listing(path); currentPath = path; entries = result.entries }
        catch (e: Exception) { message = e.message ?: "加载失败" }
        finally { loading = false }
    }

    @Composable private fun AppUi() {
        val context = LocalContext.current
        var username by remember { mutableStateOf("") }
        var password by remember { mutableStateOf("") }
        var filter by remember { mutableStateOf("") }
        var action by remember { mutableStateOf<String?>(null) }
        var input by remember { mutableStateOf("") }
        var busy by remember { mutableStateOf(false) }

        val pickFile = rememberLauncherForActivityResult(ActivityResultContracts.OpenDocument()) { uri ->
            if (uri != null) lifecycleScope.launch {
                val c = api ?: return@launch
                try {
                    val name = displayName(context.contentResolver, uri)
                    val mime = context.contentResolver.getType(uri) ?: "application/octet-stream"
                    context.contentResolver.openInputStream(uri)?.use { c.upload(currentPath, name, it, mime) } ?: error("无法读取文件")
                    load()
                } catch (e: Exception) { message = e.message ?: "上传失败" }
            }
        }
        BackHandler(enabled = playerEntry != null || preview != null || currentPath != "/") {
            if (playerEntry != null) closePlayer() else if (preview != null) { preview = null; previewText = null } else load(ApiClient.parent(currentPath).trimEnd('/').ifEmpty { "/" })
        }

        Column(Modifier.fillMaxSize().padding(16.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Text("GulUDrive", style = MaterialTheme.typography.headlineSmall, modifier = Modifier.weight(1f))
                if (loggedIn) TextButton(onClick = { action = "settings"; input = address }) { Text("服务") }
                if (loggedIn) TextButton(onClick = { action = "logout" }) { Text("注销") }
            }
            if (!loggedIn) {
                Spacer(Modifier.height(18.dp))
                OutlinedTextField(address, { address = it }, label = { Text("服务地址") }, singleLine = true, modifier = Modifier.fillMaxWidth())
                OutlinedTextField(username, { username = it }, label = { Text("用户名") }, singleLine = true, modifier = Modifier.fillMaxWidth())
                OutlinedTextField(password, { password = it }, label = { Text("密码") }, singleLine = true, visualTransformation = PasswordVisualTransformation(), modifier = Modifier.fillMaxWidth())
                Button(enabled = !busy, onClick = {
                    busy = true
                    lifecycleScope.launch {
                        try {
                            val c = client(address); val initialized = c.setupState()
                            if (!initialized) { c.setup(username, password); c.login(username, password) } else c.login(username, password)
                            api = c; loggedIn = true; password = ""; prefs.edit().putString("address", c.base.toString()).apply(); currentPath = "/"; load("/")
                        } catch (e: Exception) { message = e.message ?: "连接失败" } finally { busy = false }
                    }
                }, modifier = Modifier.fillMaxWidth()) { Text(if (busy) "连接中…" else "连接并登录") }
                message?.let { Text(it, color = MaterialTheme.colorScheme.error) }
                Text("首次运行会创建管理员。服务端会话仅保存在内存 Cookie 中。", style = MaterialTheme.typography.bodySmall)
            } else if (playerEntry != null) {
                PlayerScreen(playerEntry!!)
            } else if (preview != null) {
                PreviewScreen(preview!!, previewText)
            } else {
                Text(if (currentPath == "/") "所有桶" else currentPath, style = MaterialTheme.typography.titleMedium)
                OutlinedTextField(filter, { filter = it }, label = { Text("搜索当前目录") }, singleLine = true, modifier = Modifier.fillMaxWidth())
                Row {
                    TextButton(onClick = { load() }) { Text("刷新") }
                    TextButton(onClick = { action = "mkdir"; input = "" }) { Text("新建目录") }
                    if (currentPath == "/") TextButton(onClick = { action = "bucket"; input = "" }) { Text("新建桶") }
                    TextButton(onClick = { pickFile.launch(arrayOf("*/*")) }) { Text("上传") }
                }
                if (currentPath != "/") TextButton(onClick = { load(ApiClient.parent(currentPath).trimEnd('/').ifEmpty { "/" }) }) { Text("‹ 返回上一级") }
                if (loading) LinearProgressIndicator(Modifier.fillMaxWidth())
                message?.let { Text(it, color = MaterialTheme.colorScheme.error); TextButton(onClick = { load() }) { Text("重试") } }
                if (!loading && entries.isEmpty() && message == null) Text("此目录为空")
                LazyColumn(Modifier.weight(1f)) {
                    items(entries.filter { it.name.contains(filter, ignoreCase = true) }, key = { it.path }) { entry ->
                        Row(Modifier.fillMaxWidth().clickable { open(entry) }.padding(vertical = 12.dp), verticalAlignment = Alignment.CenterVertically) {
                            Text(if (entry.isDir) "▰" else glyph(entry), modifier = Modifier.padding(end = 12.dp))
                            Column(Modifier.weight(1f)) {
                                Text(entry.name, style = MaterialTheme.typography.titleSmall)
                                Text(if (entry.isDir) "目录 · ${entry.modTime}" else "${entry.contentType.ifBlank { "文件" }} · ${formatSize(entry.size)} · ${entry.modTime}", style = MaterialTheme.typography.bodySmall)
                            }
                            TextButton(onClick = { selected = entry }) { Text("⋮") }
                        }
                        HorizontalDivider()
                    }
                }
            }
        }

        if (selected != null) AlertDialog(onDismissRequest = { selected = null }, title = { Text(selected!!.name) }, text = { Text("${selected!!.contentType} · ${formatSize(selected!!.size)}\n${selected!!.path}") }, confirmButton = {
            Row { TextButton(onClick = { action = "rename"; input = selected!!.name }) { Text("重命名") }; TextButton(onClick = { action = "move"; input = currentPath }) { Text("移动") }; TextButton(onClick = { action = "delete" }) { Text("删除") } }
        }, dismissButton = { TextButton(onClick = { selected = null }) { Text("关闭") } })
        if (action != null) {
            val kind = action!!
            AlertDialog(onDismissRequest = { action = null }, title = { Text(when (kind) { "rename" -> "重命名"; "move" -> "移动到目录"; "delete" -> "确认删除"; "mkdir" -> "新建目录"; "bucket" -> "新建桶"; "logout" -> "注销登录"; else -> "服务设置" }) }, text = {
                if (kind == "delete") Text(if (selected?.isDir == true) "删除目录 ${selected?.name} 及其全部内容？此操作不可撤销。" else "删除 ${selected?.name}？此操作不可撤销。")
                else if (kind == "settings") OutlinedTextField(address, { input = it }, label = { Text("服务地址") })
                else if (kind == "logout") Text("结束此服务的登录会话。")
                else OutlinedTextField(input, { input = it }, label = { Text(if (kind == "move") "目标目录完整路径" else "名称") })
            }, confirmButton = { TextButton(onClick = {
                lifecycleScope.launch {
                    try {
                        when (kind) {
                            "rename" -> selected?.let { api?.rename(it, input.trim()) }
                            "move" -> selected?.let { api?.move(it, input.trim().trimEnd('/') + "/" + it.name) }
                            "delete" -> selected?.let { api?.delete(it) }
                            "mkdir" -> api?.createDirectory(currentPath.trimEnd('/') + "/" + input.trim())
                            "bucket" -> api?.createBucket(input.trim())
                            "settings" -> { val next = client(input); api?.cookies?.clear(); api = next; address = input; prefs.edit().putString("address", next.base.toString()).apply(); loggedIn = false }
                            "logout" -> { api?.logout(); loggedIn = false; entries = emptyList() }
                        }
                        selected = null; action = null; if (loggedIn) load()
                    } catch (e: Exception) { message = e.message ?: "操作失败"; if (kind == "logout") { loggedIn = false; entries = emptyList() }; action = null }
                }
            }) { Text(if (kind == "delete") "删除" else "保存") } }, dismissButton = { TextButton(onClick = { action = null }) { Text("取消") } })
        }
    }

    private fun open(entry: Entry) {
        if (entry.isDir) { load(entry.path); return }
        val type = entry.contentType.lowercase(Locale.ROOT)
        if (type.startsWith("video/")) { play(entry); return }
        preview = entry; previewText = null; previewBytes = null; message = null
        val isText = type.startsWith("text/") || type.contains("json") || entry.name.endsWith(".txt", true) || entry.name.endsWith(".md", true)
        val isImage = type.startsWith("image/")
        if (!isText && !isImage) { message = "此类型暂不支持应用内预览"; return }
        val previewLimit = if (isImage) 32 * 1024 * 1024 else 2 * 1024 * 1024
        lifecycleScope.launch {
            try {
                val bytes = api!!.content(entry, previewLimit)
                if (isText) previewText = bytes.decodeUtf8Strict() else previewBytes = bytes
            } catch (e: Exception) { message = e.message ?: "预览失败" }
        }
    }

    @Composable private fun PreviewScreen(entry: Entry, text: String?) {
        Column(Modifier.fillMaxSize()) {
            TextButton(onClick = { preview = null; previewText = null; previewBytes = null }) { Text("‹ ${entry.name}") }
            when {
                entry.contentType.startsWith("image/") && previewBytes != null -> {
                    val image = remember(entry.path, previewBytes) { previewBytes?.decodePreviewBitmap() }
                    if (image == null) Text("无法解码图片") else androidx.compose.foundation.Image(bitmap = image, contentDescription = entry.name, modifier = Modifier.fillMaxSize())
                }
                text != null -> verticalScrollText(text)
                message != null -> Text(message!!)
                else -> CircularProgressIndicator()
            }
        }
    }

    @Composable private fun PlayerScreen(entry: Entry) {
        Column(Modifier.fillMaxSize()) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                TextButton(onClick = { closePlayer() }) { Text("‹ 返回") }
                Text(entry.name, Modifier.weight(1f), maxLines = 1)
                TextButton(onClick = { toggleFullscreen() }) { Text(if (fullscreen) "退出全屏" else "全屏 / 旋转") }
            }
            AndroidView(factory = { ctx -> PlayerView(ctx).apply {
                player = this@MainActivity.player
                useController = true
                findViewById<android.view.View>(androidx.media3.ui.R.id.exo_progress)?.isEnabled = canSeek
            } }, update = { view ->
                view.player = player
                view.findViewById<android.view.View>(androidx.media3.ui.R.id.exo_progress)?.isEnabled = canSeek
            }, modifier = Modifier.fillMaxWidth().weight(1f))
            Text(if (canSeek) "支持 Range · 可拖动进度" else "仅顺序播放 · 服务未提供 Range，进度拖动已禁用", Modifier.padding(12.dp))
            message?.let { Text(it, color = MaterialTheme.colorScheme.error); TextButton(onClick = { play(entry, true) }) { Text("重试") } }
        }
    }

    private fun play(entry: Entry, retry: Boolean = false) = lifecycleScope.launch {
        playerEntry = entry
        playbackEnded = false
        canSeek = false
        message = null
        try {
            val c = api ?: return@launch
            val (length, range) = c.head(entry); canSeek = range
            val prefsKey = "position:${c.base.host}:${entry.path}:${entry.etag}"
            resumeAt = if (!retry) prefs.getLong(prefsKey, 0) else 0
            player?.release()
            playerEntry = entry
            val factory = OkHttpDataSource.Factory(c.http).setUserAgent("GulUDrive-Android")
            player = ExoPlayer.Builder(this@MainActivity).setMediaSourceFactory(androidx.media3.exoplayer.source.DefaultMediaSourceFactory(factory)).build().also { exo ->
                exo.setMediaItem(MediaItem.Builder().setUri(c.base.newBuilder().addPathSegments("api/file").addQueryParameter("path", entry.path).build()).setMimeType(entry.contentType).build())
                exo.addListener(object : Player.Listener {
                    override fun onPlayerError(error: PlaybackException) { message = "播放失败：${error.errorCodeName}；检查格式、网络与设备解码能力" }
                    override fun onPlaybackStateChanged(playbackState: Int) { if (playbackState == Player.STATE_ENDED) playbackEnded = true }
                })
                exo.prepare(); if (resumeAt > 0) exo.seekTo(resumeAt); exo.playWhenReady = true
            }
            if (length <= 0) canSeek = false
        } catch (e: Exception) { message = e.message ?: "视频加载失败" }
    }
    private fun toggleFullscreen() {
        fullscreen = !fullscreen
        val controller = androidx.core.view.WindowCompat.getInsetsController(window, window.decorView)
        if (fullscreen) {
            controller.systemBarsBehavior = androidx.core.view.WindowInsetsControllerCompat.BEHAVIOR_SHOW_TRANSIENT_BARS_BY_SWIPE
            controller.hide(androidx.core.view.WindowInsetsCompat.Type.systemBars())
            requestedOrientation = ActivityInfo.SCREEN_ORIENTATION_LANDSCAPE
        } else {
            controller.show(androidx.core.view.WindowInsetsCompat.Type.systemBars())
            requestedOrientation = ActivityInfo.SCREEN_ORIENTATION_PORTRAIT
        }
    }

    private fun closePlayer() {
        if (fullscreen) {
            androidx.core.view.WindowCompat.getInsetsController(window, window.decorView).show(androidx.core.view.WindowInsetsCompat.Type.systemBars())
            fullscreen = false
        }
        playerEntry?.let { e -> api?.let { c -> prefs.edit().putLong("position:${c.base.host}:${e.path}:${e.etag}", if (playbackEnded) 0L else player?.currentPosition ?: resumeAt).apply() } }
        player?.release(); player = null; playerEntry = null; requestedOrientation = ActivityInfo.SCREEN_ORIENTATION_UNSPECIFIED
    }
    override fun onStop() {
        val activePlayer = player
        activePlayer?.pause()
        val entry = playerEntry
        val client = api
        if (activePlayer != null && entry != null && client != null) {
            prefs.edit().putLong("position:${client.base.host}:${entry.path}:${entry.etag}", if (playbackEnded) 0L else activePlayer.currentPosition).apply()
        }
        super.onStop()
    }
}

private fun displayName(resolver: ContentResolver, uri: Uri): String = resolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME), null, null, null)?.use { cursor -> if (cursor.moveToFirst()) cursor.getString(0) else "upload.bin" } ?: "upload.bin"
private fun glyph(e: Entry) = when { e.contentType.startsWith("video/") -> "▶"; e.contentType.startsWith("image/") -> "▧"; e.contentType.startsWith("text/") -> "≡"; else -> "◻" }
private fun formatSize(size: Long): String = if (size >= 1_000_000) "%.1f MB".format(size / 1_000_000.0) else if (size >= 1000) "%.1f KB".format(size / 1000.0) else "$size B"
