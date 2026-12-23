package com.guludrive.android

import android.content.ContentResolver
import android.content.Intent
import android.content.pm.ActivityInfo
import android.net.Uri
import android.os.Bundle
import android.provider.OpenableColumns
import androidx.activity.ComponentActivity
import androidx.activity.compose.BackHandler
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.compose.setContent
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.foundation.gestures.rememberTransformableState
import androidx.compose.foundation.gestures.transformable
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.unit.dp
import androidx.core.content.FileProvider
import androidx.lifecycle.lifecycleScope
import androidx.annotation.OptIn
import androidx.media3.common.AudioAttributes
import androidx.media3.common.util.UnstableApi
import java.io.IOException
import androidx.media3.common.MediaItem
import androidx.media3.common.PlaybackException
import androidx.media3.common.Player
import androidx.media3.datasource.HttpDataSource
import androidx.media3.datasource.okhttp.OkHttpDataSource
import androidx.media3.exoplayer.ExoPlayer
import androidx.media3.ui.PlayerView
import androidx.compose.ui.viewinterop.AndroidView
import kotlinx.coroutines.Job
import kotlinx.coroutines.launch
import java.io.File
import java.util.Locale

internal data class PlaybackEvidence(
    val state: Int,
    val isPlaying: Boolean,
    val positionMs: Long,
    val renderedPositionUs: Long
)

private data class PendingPlayback(val entry: Entry, val head: HeadInfo, val canSeek: Boolean, val resumeAt: Long, val generation: Long)

@OptIn(UnstableApi::class)
class MainActivity : ComponentActivity() {
    private val prefs by lazy { getSharedPreferences("guludrive", MODE_PRIVATE) }
    private var address by mutableStateOf("")
    private var api by mutableStateOf<ApiClient?>(null)
    private var loggedIn by mutableStateOf(false)
    private var setupPending by mutableStateOf(false)
    private var currentPath by mutableStateOf("/")
    private var action by mutableStateOf<String?>(null)
    private var input by mutableStateOf("")
    private var movePath by mutableStateOf("/")
    private var moveDirectories by mutableStateOf<List<Entry>>(emptyList())
    private var moveLoading by mutableStateOf(false)
    private var moveError by mutableStateOf<String?>(null)
    private var movePickerJob: Job? = null
    private var moveGeneration = 0L
    private var entries by mutableStateOf<List<Entry>>(emptyList())
    private var loading by mutableStateOf(false)
    private var busy by mutableStateOf(false)
    private var uploadProgress by mutableStateOf<Pair<Long, Long>?>(null)
    private var message by mutableStateOf<String?>(null)
    private var previewError by mutableStateOf<String?>(null)
    private var dialogError by mutableStateOf<String?>(null)
    private var selected by mutableStateOf<Entry?>(null)
    private var preview by mutableStateOf<Entry?>(null)

    private var previewText by mutableStateOf<String?>(null)
    private var previewBytes by mutableStateOf<ByteArray?>(null)
    private var playerEntry by mutableStateOf<Entry?>(null)
    private var player by mutableStateOf<ExoPlayer?>(null)
    private var canSeek by mutableStateOf(false)
    private var pendingPlayback by mutableStateOf<PendingPlayback?>(null)
    private var fullscreen by mutableStateOf(false)

    private var playbackEnded = false
    private var playbackStoppedInBackground = false
    private var pageJob: Job? = null
    private var itemJob: Job? = null
    private var operationJob: Job? = null
    private var pageGeneration = 0L
    private var itemGeneration = 0L

    private var foreground = false
    private var playbackState by mutableIntStateOf(Player.STATE_IDLE)
    private var playbackIsPlaying by mutableStateOf(false)
    private var playbackDuration by mutableLongStateOf(0L)
    private var firstFrameShown by mutableStateOf(false)
    @Volatile private var renderedVideoPositionUs = -1L
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        foreground = true
        address = prefs.getString("address", "") ?: ""
        setContent {
            GulUDriveTheme {
                val dark = androidx.compose.foundation.isSystemInDarkTheme()
                SideEffect {
                    androidx.core.view.WindowCompat.getInsetsController(window, window.decorView).apply {
                        isAppearanceLightStatusBars = !dark
                        isAppearanceLightNavigationBars = !dark
                    }
                }
                Surface(Modifier.fillMaxSize().safeDrawingPadding()) { AppUi() }
            }
        }
    }

    private fun client(raw: String): ApiClient = ApiClient(raw) { unauthorized ->
        runOnUiThread {
            if (api !== unauthorized) return@runOnUiThread
            closePlayer()
            itemJob?.cancel(); pageJob?.cancel()
            api = null; loggedIn = false; entries = emptyList(); selected = null; currentPath = "/"; pendingPlayback = null
            action = null; setupPending = false
            operationJob?.cancel(); movePickerJob?.cancel()
            pageGeneration++; itemGeneration++; moveGeneration++
            busy = false; loading = false; uploadProgress = null
            preview = null; previewText = null; previewBytes = null
            message = "登录已失效，请重新登录"
        }
    }

    private fun load(path: String = currentPath, preserveMessage: Boolean = false) {
        val c = api ?: return
        val requested = ApiClient.canonicalPath(path)
        val generation = ++pageGeneration
        pageJob?.cancel()
        pageJob = lifecycleScope.launch {
            loading = true; if (!preserveMessage) message = null
            try {
                val result = c.listing(requested)
                if (api === c && generation == pageGeneration) { currentPath = requested; entries = result.entries }
            } catch (e: Exception) {
                if (api === c && generation == pageGeneration) message = e.message ?: "加载失败"
            } finally { if (generation == pageGeneration) loading = false }
        }
    }

    @Composable private fun AppUi() {
        val context = LocalContext.current
        var username by remember { mutableStateOf("") }
        var password by remember { mutableStateOf("") }
        var filter by remember { mutableStateOf("") }
        var sortMode by remember { mutableIntStateOf(0) }
        var setupClient by remember { mutableStateOf<ApiClient?>(null) }
        var setupUser by remember { mutableStateOf("") }
        var setupPassword by remember { mutableStateOf("") }
        var setupConfirmPassword by remember { mutableStateOf("") }
        LaunchedEffect(action) { dialogError = null }

        val pickFile = rememberLauncherForActivityResult(ActivityResultContracts.OpenDocument()) { uri ->
            if (uri != null && !busy) {
                operationJob?.cancel()
                operationJob = lifecycleScope.launch {
                    val c = api ?: return@launch
                    val originPage = pageGeneration
                    busy = true; uploadProgress = null
                    try {
                        val name = displayName(context.contentResolver, uri)
                        val mime = context.contentResolver.getType(uri) ?: "application/octet-stream"
                        val length = context.contentResolver.openAssetFileDescriptor(uri, "r")?.use { it.length } ?: -1L
                        context.contentResolver.openInputStream(uri)?.use { stream -> c.upload(currentPath, name, stream, mime, length) { sent, total -> runOnUiThread { if (api === c && pageGeneration == originPage) uploadProgress = sent to total } } } ?: error("无法读取文件")
                        if (api === c && pageGeneration == originPage) load()
                    } catch (e: Exception) { if (api === c && pageGeneration == originPage) message = e.message ?: "上传失败" }
                    finally { if (api === c) { busy = false; uploadProgress = null } }
                }
            }
        }

        BackHandler(enabled = fullscreen || playerEntry != null || preview != null || currentPath != "/") {
            when { fullscreen -> toggleFullscreen(); playerEntry != null -> closePlayer(); preview != null -> clearPreview(); else -> load(ApiClient.parent(currentPath)) }
        }

        Column(Modifier.fillMaxSize().padding(if (fullscreen) 0.dp else 16.dp)) {
            if (!fullscreen) {
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Text("GulUDrive", style = MaterialTheme.typography.headlineSmall, modifier = Modifier.weight(1f))
                    if (loggedIn) TextButton(onClick = { action = "settings"; input = address }) { Text("服务") }
                    if (loggedIn) TextButton(onClick = { action = "logout" }) { Text("注销") }
                }
            }
            if (!loggedIn) {
                Column(Modifier.weight(1f).fillMaxWidth().verticalScroll(rememberScrollState())) {
                    Spacer(Modifier.height(18.dp))
                    OutlinedTextField(address, { address = it }, label = { Text("服务地址") }, singleLine = true, modifier = Modifier.fillMaxWidth().testTag("serviceAddress"))
                    OutlinedTextField(username, { username = it }, label = { Text("用户名") }, singleLine = true, modifier = Modifier.fillMaxWidth().testTag("username"))
                    OutlinedTextField(password, { password = it }, label = { Text("密码") }, singleLine = true, visualTransformation = PasswordVisualTransformation(), modifier = Modifier.fillMaxWidth().testTag("password"))
                    Button(enabled = !busy, onClick = {
                        busy = true
                        lifecycleScope.launch {
                            try {
                                val c = client(address)
                                if (c.setupState()) {
                                    c.login(username, password); api = c; loggedIn = true; currentPath = "/"
                                    prefs.edit().putString("address", c.canonicalAddress).apply(); password = ""; load("/")
                                } else { setupClient = c; setupUser = username; setupPassword = password; setupConfirmPassword = ""; setupPending = true }
                            } catch (e: Exception) { message = e.message ?: "连接失败" } finally { busy = false }
                        }
                    }, modifier = Modifier.fillMaxWidth().testTag("connectButton")) { Text(if (busy) "连接中…" else "连接并登录") }
                    message?.let { Text(it, color = MaterialTheme.colorScheme.error); TextButton(onClick = { message = null }) { Text("清除错误") } }
                    Text("首次使用会先显示服务端初始化确认；会话 Cookie 只保存在内存中。", style = MaterialTheme.typography.bodySmall)
                }
            }
            else if (playerEntry != null) PlayerScreen(playerEntry!!)
            else if (preview != null) PreviewScreen(preview!!, previewText, context)
            else {
                val pathParts = currentPath.trim('/').split('/').filter { it.isNotEmpty() }
                var pathMenuOpen by remember(currentPath) { mutableStateOf(false) }
                Column(Modifier.fillMaxWidth().testTag("currentDirectory")) {
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        TextButton(onClick = { load("/") }) { Text("所有桶") }
                        Text("/")
                        TextButton(onClick = { pathMenuOpen = true }, modifier = Modifier.weight(1f)) {
                            Text(currentPath.trim('/').ifBlank { "根目录" }, maxLines = 1)
                        }
                        DropdownMenu(expanded = pathMenuOpen, onDismissRequest = { pathMenuOpen = false }) {
                            TextButton(onClick = { pathMenuOpen = false; load("/") }) { Text("所有桶") }
                            pathParts.forEachIndexed { index, part ->
                                val destination = "/" + pathParts.take(index + 1).joinToString("/")
                                DropdownMenuItem(
                                    text = { Text(destination, maxLines = 1) },
                                    onClick = { pathMenuOpen = false; load(destination) }
                                )
                            }
                        }
                    }
                    Text("当前路径：$currentPath", style = MaterialTheme.typography.bodySmall, maxLines = 1)
                    TextButton(onClick = { action = "goto"; input = currentPath }) { Text("跳转到路径") }
                }
                Row(verticalAlignment = Alignment.CenterVertically) {
                    OutlinedTextField(filter, { filter = it }, label = { Text("搜索当前目录") }, singleLine = true, modifier = Modifier.weight(1f))
                    TextButton(onClick = { sortMode = (sortMode + 1) % 3 }) { Text(listOf("名称↑", "修改时间↓", "大小↓")[sortMode]) }
                }
                Row {
                    TextButton(onClick = { load() }) { Text("刷新") }
                    TextButton(onClick = { action = "mkdir"; input = "" }) { Text("新建目录") }
                    if (currentPath == "/") TextButton(onClick = { action = "bucket"; input = "" }) { Text("新建桶") }
                    TextButton(enabled = !busy, onClick = { pickFile.launch(arrayOf("*/*")) }) { Text("上传") }
                }
                uploadProgress?.let { (sent, total) ->
                    if (total > 0) LinearProgressIndicator(progress = sent.toFloat() / total, modifier = Modifier.fillMaxWidth()) else LinearProgressIndicator(modifier = Modifier.fillMaxWidth())
                    Text("上传中 ${formatSize(sent)}${if (total > 0) " / ${formatSize(total)}" else ""}")
                }
                if (currentPath != "/") TextButton(onClick = { load(ApiClient.parent(currentPath)) }) { Text("‹ 返回上一级") }
                if (loading) LinearProgressIndicator(Modifier.fillMaxWidth())
                message?.let { Text(it, color = MaterialTheme.colorScheme.error); TextButton(onClick = { load() }) { Text("重试") } }
                val visible = entries.filter { it.name.contains(filter, ignoreCase = true) }.let { list -> when (sortMode) { 0 -> list.sortedBy { e -> e.name.lowercase() }; 1 -> list.sortedByDescending { e -> e.modTime }; else -> list.sortedByDescending { e -> e.size } } }
                if (!loading && visible.isEmpty() && message == null) Text(if (filter.isBlank()) "此目录为空" else "没有匹配的条目")
                LazyColumn(Modifier.weight(1f).testTag("fileList")) {
                    items(visible, key = { it.path }) { entry ->
                        Row(Modifier.fillMaxWidth().clickable { open(entry) }.padding(vertical = 12.dp), verticalAlignment = Alignment.CenterVertically) {
                            Text(if (entry.isDir) "▰" else glyph(entry), modifier = Modifier.padding(end = 12.dp))
                            Column(Modifier.weight(1f)) { Text(entry.name, style = MaterialTheme.typography.titleSmall); Text(if (entry.isDir) "目录 · ${entry.modTime}" else "${entry.contentType.ifBlank { "文件" }} · ${formatSize(entry.size)} · ${entry.modTime}", style = MaterialTheme.typography.bodySmall) }
                            TextButton(onClick = { selected = entry }) { Text("⋮") }
                        }; HorizontalDivider()
                    }
                }
            }
        }

        if (setupPending) AlertDialog(
            onDismissRequest = { setupPending = false; setupClient = null; setupPassword = ""; setupConfirmPassword = "" },
            title = { Text("初始化服务管理员") },
            text = { Column {
                Text("服务尚未初始化。确认后将创建首个管理员并登录。")
                Text("用户名：$setupUser", style = MaterialTheme.typography.bodySmall)
                OutlinedTextField(setupConfirmPassword, { setupConfirmPassword = it }, label = { Text("再次输入密码") }, singleLine = true, visualTransformation = PasswordVisualTransformation())
                if (setupConfirmPassword.isNotEmpty() && setupConfirmPassword != setupPassword) Text("两次输入的密码不一致", color = MaterialTheme.colorScheme.error)
            } },
            confirmButton = { TextButton(enabled = !busy && setupPassword.isNotEmpty() && setupConfirmPassword == setupPassword, onClick = {
                busy = true
                lifecycleScope.launch {
                    try {
                        val c = setupClient ?: return@launch
                        c.setup(setupUser, setupPassword); c.login(setupUser, setupPassword)
                        api = c; loggedIn = true; currentPath = "/"; setupPending = false
                        prefs.edit().putString("address", c.canonicalAddress).apply()
                        setupPassword = ""; setupConfirmPassword = ""; password = ""; load("/")
                    } catch (e: Exception) { message = e.message ?: "初始化失败" } finally { busy = false }
                }
            }) { Text("确认并登录") } },
            dismissButton = { TextButton(onClick = { setupPending = false; setupClient = null; setupPassword = ""; setupConfirmPassword = "" }) { Text("取消") } }
        )

        if (selected != null && action == null) AlertDialog(onDismissRequest = { selected = null }, title = { Text(selected!!.name) }, text = { Text("${if (selected!!.isDir) "目录" else "${selected!!.contentType.ifBlank { "文件" }} · ${formatSize(selected!!.size)}"}\n修改时间：${selected!!.modTime}\n${selected!!.path}") }, confirmButton = { Row {
            TextButton(onClick = { action = "rename"; input = selected!!.name }) { Text("重命名") }; TextButton(onClick = { beginMove(selected!!) }) { Text("移动") }; TextButton(onClick = { action = "delete" }) { Text("删除", color = MaterialTheme.colorScheme.error) }
        } }, dismissButton = { TextButton(onClick = { selected = null }) { Text("关闭") } })

        if (pendingPlayback != null) AlertDialog(onDismissRequest = { pendingPlayback = null }, title = { Text("继续播放？") }, text = { Text("检测到此文件上次播放到 ${formatDuration(pendingPlayback!!.resumeAt)}。当前服务地址、路径和 ETag 均匹配。") }, confirmButton = { TextButton(onClick = { val p = pendingPlayback!!; pendingPlayback = null; startPlayback(p.entry, p.head, true, p.resumeAt, p.generation) }) { Text("继续") } }, dismissButton = { TextButton(onClick = { val p = pendingPlayback!!; pendingPlayback = null; startPlayback(p.entry, p.head, p.canSeek, 0L, p.generation) }) { Text("从头播放") } })

        if (action != null) {
            val kind = action!!
            AlertDialog(onDismissRequest = { action = null }, title = { Text(when (kind) { "rename" -> "重命名"; "move" -> "移动到目录"; "delete" -> "确认删除"; "mkdir" -> "新建目录"; "bucket" -> "新建桶"; "logout" -> "注销登录"; "goto" -> "跳转到路径"; else -> "服务设置" }) }, text = { Column {
                if (kind == "delete") Text(if (selected?.isDir == true) "删除目录 ${selected?.name} 及其全部内容？此操作不可撤销。" else "删除 ${selected?.name}？此操作不可撤销。")
                else if (kind == "settings") OutlinedTextField(input, { input = it }, label = { Text("服务地址") })
                else if (kind == "goto") OutlinedTextField(input, { input = it }, label = { Text("绝对路径，如 /bucket/folder") })
                else if (kind == "move") Column {
                    Text("目标：$movePath", style = MaterialTheme.typography.titleSmall)
                    Row {
                        TextButton(onClick = { movePath = "/"; loadMoveDirectories(selected!!) }) { Text("根目录") }
                        TextButton(enabled = movePath != "/", onClick = { movePath = ApiClient.parent(movePath).ifBlank { "/" }; loadMoveDirectories(selected!!) }) { Text("上一级") }
                        TextButton(onClick = { input = movePath }) { Text("移动到此处") }
                    }
                    if (moveLoading) LinearProgressIndicator(Modifier.fillMaxWidth())
                    moveError?.let { Text(it, color = MaterialTheme.colorScheme.error) }
                    if (!moveLoading && moveError == null && moveDirectories.isEmpty()) Text("此目录没有可选子目录", style = MaterialTheme.typography.bodySmall)
                    LazyColumn(Modifier.heightIn(max = 280.dp)) {
                        items(moveDirectories, key = { it.path }) { directory ->
                            TextButton(onClick = { movePath = directory.path; input = directory.path; loadMoveDirectories(selected!!) }) {
                                Text("📁 ${directory.name}", maxLines = 1)
                            }
                        }
                    }
                    } else OutlinedTextField(input, { input = it }, label = { Text("名称") })
                dialogError?.let { Text(it, Modifier.testTag("managementError"), color = MaterialTheme.colorScheme.error) }
            } }, confirmButton = { TextButton(enabled = !busy && (kind != "move" || (!moveLoading && moveError == null)), onClick = {
                busy = true; dialogError = null; operationJob?.cancel()
                operationJob = lifecycleScope.launch {
                    val c = api
                    val operationPage = pageGeneration
                    val operationItem = itemGeneration
                    try {
                        when (kind) {
                            "rename" -> selected?.let { c?.rename(it, input) }
                            "move" -> selected?.let { c?.move(it, ApiClient.canonicalPath(movePath).trimEnd('/') + "/" + it.name) }
                            "delete" -> selected?.let { c?.delete(it) }
                            "mkdir" -> c?.createDirectory(currentPath.trimEnd('/') + "/" + ApiClient.validateBasename(input))
                            "bucket" -> c?.createBucket(input)
                            "goto" -> { load(ApiClient.canonicalPath(input)); action = null; selected = null; busy = false; return@launch }
                            "settings" -> { closePlayer(); itemJob?.cancel(); pageJob?.cancel(); api?.cookies?.clear(); api = null; loggedIn = false; entries = emptyList(); selected = null; preview = null; previewText = null; previewBytes = null; currentPath = "/"; pendingPlayback = null; action = null; busy = false; address = ApiClient.normalizeAddress(input).toString(); prefs.edit().putString("address", address).apply() }
                            "logout" -> {
                                closePlayer(); itemJob?.cancel(); pageJob?.cancel()
                                try { c?.logout() } finally { if (api === c) { api = null; loggedIn = false; entries = emptyList(); selected = null; preview = null; previewText = null; previewBytes = null; currentPath = "/"; action = null; busy = false } }
                            }
                        }
                        if (kind in setOf("rename", "move", "delete", "mkdir", "bucket") && (operationPage != pageGeneration || operationItem != itemGeneration)) return@launch
                        if (api !== c) return@launch
                        if (selected != null && preview?.path == selected?.path && kind in setOf("rename", "move", "delete")) clearPreview()
                        selected = null; action = null
                        if (loggedIn) load()
                    } catch (e: Exception) {
                        if (api !== c || operationPage != pageGeneration || operationItem != itemGeneration) return@launch
                        val failure = e.message ?: "操作失败"
                        if (e is ApiFailure && e.status in 409..412) {
                            if (selected != null && preview?.path == selected?.path) clearPreview()
                            action = null
                            selected = null
                            load(currentPath, preserveMessage = true)
                            message = "条目已变化，列表已刷新；请重新选择并确认操作。$failure"
                        } else { dialogError = failure; message = failure }
                    } finally { if (api === c) busy = false }
                }
            }) { Text(if (kind == "delete") "删除" else "保存", color = if (kind == "delete") MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.primary) } }, dismissButton = { TextButton(onClick = { action = null }) { Text("取消") } })
        }
    }

    private fun beginMove(entry: Entry) {
        movePath = ApiClient.parent(entry.path).trimEnd('/').ifBlank { "/" }
        input = movePath
        action = "move"
        loadMoveDirectories(entry)
    }

    private fun loadMoveDirectories(source: Entry) {
        val c = api ?: return
        val generation = ++moveGeneration
        moveDirectories = emptyList()
        moveLoading = true
        moveError = null
        movePickerJob?.cancel()
        movePickerJob = lifecycleScope.launch {
            try {
                val listing = c.listing(movePath)
                if (api === c && generation == moveGeneration && action == "move") {
                    moveDirectories = listing.entries.filter { it.isDir && it.path != source.path && !(source.isDir && it.path.startsWith(source.path.trimEnd('/') + "/")) }
                }
            } catch (e: Exception) {
                if (api === c && generation == moveGeneration) moveError = e.message ?: "无法读取目标目录"
            } finally {
                if (api === c && generation == moveGeneration) moveLoading = false
            }
        }
    }

    private fun open(entry: Entry) {
        if (entry.isDir) { load(entry.path); return }
        val type = entry.contentType.lowercase(Locale.ROOT)
        if (type.startsWith("video/")) { play(entry); return }
        preview = entry; previewText = null; previewBytes = null; previewError = null; message = null
        val isText = type.startsWith("text/") || type.contains("json") || entry.name.endsWith(".txt", true) || entry.name.endsWith(".md", true)
        val isImage = type.startsWith("image/")
        if (!isText && !isImage) { message = "此类型没有应用内预览，可用下方外部应用打开"; return }
        val generation = ++itemGeneration; itemJob?.cancel()
        itemJob = lifecycleScope.launch {
            val c = api ?: return@launch
            try {
                val bytes = c.content(entry, if (isImage) 32 * 1024 * 1024 else 2 * 1024 * 1024)
                if (api === c && generation == itemGeneration && preview?.path == entry.path) {
                    if (isText) previewText = bytes.decodeUtf8Strict() else previewBytes = bytes
                }
            } catch (e: Exception) {
                if (api === c && generation == itemGeneration && preview?.path == entry.path) previewError = e.message ?: "预览失败"
            }
        }
    }

    @Composable private fun PreviewScreen(entry: Entry, text: String?, context: android.content.Context) {
        var scale by remember(entry.path) { mutableFloatStateOf(1f) }; var offsetX by remember(entry.path) { mutableFloatStateOf(0f) }; var offsetY by remember(entry.path) { mutableFloatStateOf(0f) }
        var showImageToolbar by remember(entry.path) { mutableStateOf(true) }
        val transform = rememberTransformableState { zoom, pan, _ -> scale = (scale * zoom).coerceIn(1f, 5f); offsetX += pan.x; offsetY += pan.y }
        Column(Modifier.fillMaxSize()) {
            if (!entry.contentType.startsWith("image/") || showImageToolbar) {
                Column(Modifier.fillMaxWidth()) {
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        TextButton(onClick = { clearPreview() }) { Text("‹ 返回") }
                        Text(entry.name, Modifier.weight(1f), maxLines = 1)
                        TextButton(onClick = { selected = entry; dialogError = null }) { Text("管理") }
                    }
                    Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.End) {
                        TextButton(onClick = { retryPreview(entry) }) { Text("重试") }
                        TextButton(onClick = { shareEntry(entry, context) }) { Text("打开/分享") }
                    }
                }
            }
            previewError?.let { error ->
                Text(error, Modifier.padding(horizontal = 16.dp).testTag("previewError"), color = MaterialTheme.colorScheme.error)
                Row(Modifier.padding(horizontal = 16.dp)) {
                    TextButton(onClick = { retryPreview(entry) }) { Text("重试") }
                    TextButton(onClick = { shareEntry(entry, context) }) { Text("下载并用外部应用打开") }
                }
            }
            when {
                entry.contentType.startsWith("image/") && previewBytes != null -> { val image = remember(entry.path, previewBytes) { previewBytes?.decodePreviewBitmap() }; if (image == null) Text("无法解码图片") else Image(image, entry.name, Modifier.fillMaxSize().graphicsLayer(scaleX = scale, scaleY = scale, translationX = offsetX, translationY = offsetY).transformable(transform).clickable { showImageToolbar = !showImageToolbar }) }
                text != null -> verticalScrollText(text)
                message != null -> Column(Modifier.padding(16.dp)) {
                    Text("${entry.contentType.ifBlank { "未知类型" }} · ${formatSize(entry.size)}", style = MaterialTheme.typography.bodyMedium)
                    Text(message!!, color = MaterialTheme.colorScheme.error)
                    TextButton(onClick = { retryPreview(entry) }) { Text("重试") }
                    TextButton(onClick = { shareEntry(entry, context) }) { Text("下载并用外部应用打开") }
                }
                previewError != null -> Spacer(Modifier.height(1.dp))
                else -> CircularProgressIndicator(Modifier.padding(24.dp))
            }
        }
    }

    private fun retryPreview(entry: Entry) { previewError = null; preview = null; previewText = null; previewBytes = null; open(entry) }
    private fun clearPreview() { itemJob?.cancel(); preview = null; previewText = null; previewBytes = null; previewError = null; message = null }

    private fun shareEntry(entry: Entry, context: android.content.Context) {
        val c = api ?: return; itemJob?.cancel()
        itemJob = lifecycleScope.launch {
            try {
                if (api !== c) return@launch
                val file = File(cacheDir, "share-${entry.id}-${entry.name.replace(Regex("[^A-Za-z0-9._-]"), "_")}")
                c.downloadTo(entry, file)
                if (api !== c) return@launch
                val uri = FileProvider.getUriForFile(context, "${BuildConfig.APPLICATION_ID}.files", file)
                startActivity(Intent(Intent.ACTION_VIEW).setDataAndType(uri, entry.contentType.ifBlank { "application/octet-stream" }).addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION))
            } catch (e: Exception) { if (api === c) { val failure = e.message ?: "下载或打开失败；请安装兼容应用后重试"; if (preview?.path == entry.path) previewError = failure else message = failure } }
        }
    }

    @Composable private fun PlayerScreen(entry: Entry) {
        var position by remember(entry.path) { mutableLongStateOf(player?.currentPosition ?: 0L) }
        LaunchedEffect(player) {
            while (true) { position = player?.currentPosition ?: 0L; kotlinx.coroutines.delay(500) }
        }
        val playerColors = if (fullscreen) darkColorScheme(primary = androidx.compose.ui.graphics.Color(0xFF9BD9B7)) else MaterialTheme.colorScheme
        MaterialTheme(colorScheme = playerColors) {
            Surface(
                modifier = Modifier.fillMaxSize(),
                color = if (fullscreen) androidx.compose.ui.graphics.Color.Black else MaterialTheme.colorScheme.background,
                contentColor = if (fullscreen) androidx.compose.ui.graphics.Color.White else MaterialTheme.colorScheme.onBackground
            ) {
                Column(Modifier.fillMaxSize()) {
                    if (!fullscreen) {
                        Row(verticalAlignment = Alignment.CenterVertically) {
                            TextButton(onClick = { closePlayer() }) { Text("‹ 返回") }
                            Text(entry.name, Modifier.weight(1f), maxLines = 1)
                            TextButton(modifier = Modifier.testTag("fullscreenToggle"), onClick = { toggleFullscreen() }) { Text("全屏 / 旋转") }
                        }
                    }
                    Box(Modifier.fillMaxWidth().weight(1f).testTag("fullscreenPlayer")) {
                        AndroidView(
                            factory = { ctx -> android.view.TextureView(ctx).apply { setBackgroundColor(android.graphics.Color.BLACK) } },
                            update = { view ->
                                val attachedPlayer = view.tag as? ExoPlayer
                                if (attachedPlayer !== player) {
                                    attachedPlayer?.clearVideoTextureView(view)
                                    player?.setVideoTextureView(view)
                                    view.tag = player
                                }
                            },
                            onRelease = { view ->
                                (view.tag as? ExoPlayer)?.clearVideoTextureView(view)
                                view.tag = null
                            },
                            modifier = Modifier.fillMaxSize().background(androidx.compose.ui.graphics.Color.Black)
                                .testTag("videoSurface").semantics { stateDescription = if (firstFrameShown) "首帧已显示" else "等待首帧" }
                        )
                        if (fullscreen) {
                            Row(
                                Modifier.align(Alignment.TopCenter).fillMaxWidth()
                                    .background(androidx.compose.ui.graphics.Color.Black.copy(alpha = 0.65f)).padding(horizontal = 16.dp),
                                verticalAlignment = Alignment.CenterVertically
                            ) {
                                Text(entry.name, Modifier.weight(1f), maxLines = 1)
                                TextButton(modifier = Modifier.testTag("fullscreenToggle"), onClick = { toggleFullscreen() }) { Text("退出全屏") }
                            }
                            Column(
                                Modifier.align(Alignment.BottomCenter).fillMaxWidth()
                                    .background(androidx.compose.ui.graphics.Color.Black.copy(alpha = 0.65f)).padding(horizontal = 16.dp)
                            ) { PlaybackControls(entry, position) }
                        }
                    }
                    if (!fullscreen) PlaybackControls(entry, position)
                }
            }
        }
    }
    @Composable private fun PlaybackControls(entry: Entry, position: Long) {
        val duration = playbackDuration
        Text("${formatDuration(position)} / ${formatDuration(duration)}", Modifier.padding(horizontal = 12.dp).testTag("playbackTime"))
        if (playbackState == Player.STATE_BUFFERING || playbackState == Player.STATE_IDLE) {
            Row(verticalAlignment = Alignment.CenterVertically) { CircularProgressIndicator(Modifier.size(18.dp), strokeWidth = 2.dp); Text(if (playbackState == Player.STATE_IDLE) "正在连接媒体…" else "缓冲中…", Modifier.padding(start = 8.dp)) }
        }
        if (canSeek && duration > 0) Slider(modifier = Modifier.testTag("seekSlider"), value = position.coerceIn(0, duration).toFloat(), onValueChange = { player?.seekTo(it.toLong()) }, valueRange = 0f..duration.toFloat())
        Row(verticalAlignment = Alignment.CenterVertically) {
            TextButton(modifier = Modifier.testTag("playbackToggle"), onClick = { player?.let { if (it.isPlaying) it.pause() else it.play() } }) { Text(if (playbackIsPlaying) "暂停" else "播放") }
            Text(if (canSeek) "已验证 Range/206 · 可拖动进度" else "顺序播放 · seek 与恢复已禁用", Modifier.padding(12.dp))
        }
        message?.let { Text(it, color = MaterialTheme.colorScheme.error); TextButton(onClick = { retryPlayback(entry) }) { Text("重试") } }
    }

    private fun retryPlayback(entry: Entry) {
        firstFrameShown = false
        val c = api ?: return
        val generation = ++itemGeneration
        itemJob?.cancel()
        itemJob = lifecycleScope.launch {
            try {
                val refreshed = c.listing(ApiClient.parent(entry.path)).entries.firstOrNull { ApiClient.canonicalPath(it.path) == ApiClient.canonicalPath(entry.path) }
                if (api !== c || generation != itemGeneration) return@launch
                if (refreshed == null) { closePlayer(); message = "条目已删除或移动，请返回刷新目录" }
                else play(refreshed, true)
            } catch (e: Exception) { if (api === c && generation == itemGeneration) message = e.message ?: "刷新媒体条目失败" }
        }
    }

    private fun play(entry: Entry, retry: Boolean = false) {
        if (player != null) closePlayer()
        val generation = ++itemGeneration; itemJob?.cancel()
        itemJob = lifecycleScope.launch {
            val c = api ?: return@launch
            if (!foreground) return@launch
            player?.release(); player = null; playerEntry = entry; message = null; canSeek = false
            try {
                val head = c.head(entry); val range = c.probeRange(entry, head).supportsRange
                val key = positionKey(c, entry, head.etag); val saved = if (!range) 0L else prefs.getLong(key, 0L)
                if (api !== c || generation != itemGeneration || playerEntry?.path != entry.path) return@launch
                if (saved > 0L && !retry) pendingPlayback = PendingPlayback(entry, head, range, saved, generation) else startPlayback(entry, head, range, if (retry) saved else 0L, generation)
            } catch (e: Exception) { if (api === c && generation == itemGeneration) message = e.message ?: "视频加载失败" }
        }
    }

    private fun startPlayback(entry: Entry, head: HeadInfo, range: Boolean, position: Long, generation: Long) {
        val c = api ?: return
        if (!foreground) return
        if (api !== c || generation != itemGeneration || playerEntry?.path != entry.path) return
        if (position > 0 && !range) return
        player?.release(); player = null; canSeek = range; playbackEnded = false
        playbackState = Player.STATE_IDLE; playbackIsPlaying = false; playbackDuration = 0L; firstFrameShown = false
        renderedVideoPositionUs = -1L
        val mediaHttp = c.http.newBuilder().addNetworkInterceptor { chain ->
            val request = chain.request()
            val response = chain.proceed(request)
            val expected = request.header("If-Range")
            val changed = expected != null && response.code in 200..206 && response.header("ETag") != expected
            val invalidRange = range && request.header("Range") != null && response.code in 200..205
            val invalidPartial = range && response.code == 206 && !isValidPartialResponse(
                request.header("Range"), response.header("Content-Range"), head.length
            )
            if (changed || invalidRange || invalidPartial) {
                response.close()
                throw IOException("媒体版本或 Range 已变化，请刷新条目后重新打开")
            }
            response
        }.build()
        val factory = OkHttpDataSource.Factory(mediaHttp).setUserAgent("GulUDrive-Android")
        if (range) factory.setDefaultRequestProperties(mapOf("If-Range" to head.etag))
        player = ExoPlayer.Builder(this).setMediaSourceFactory(androidx.media3.exoplayer.source.DefaultMediaSourceFactory(factory)).build().also { exo ->
            exo.setMediaItem(MediaItem.Builder().setUri(c.mediaUrl(entry).toString()).setMimeType(entry.contentType).build())
            exo.addListener(object : Player.Listener {
                override fun onIsPlayingChanged(isPlaying: Boolean) { if (foreground && api === c && player === exo) playbackIsPlaying = isPlaying }
                override fun onPlaybackStateChanged(playbackState: Int) { if (foreground && api === c && player === exo) { this@MainActivity.playbackState = playbackState; playbackDuration = exo.duration.takeIf { it > 0 } ?: 0L; if (playbackState == Player.STATE_ENDED) playbackEnded = true } }
                override fun onTimelineChanged(timeline: androidx.media3.common.Timeline, reason: Int) { if (foreground && api === c && player === exo) playbackDuration = exo.duration.takeIf { it > 0 } ?: 0L }
                override fun onRenderedFirstFrame() { if (foreground && api === c && player === exo) firstFrameShown = true }
                override fun onPlayerError(error: PlaybackException) {
                    if (!foreground || api !== c || player !== exo) return

                    val changedMedia = generateSequence<Throwable>(error) { it.cause }.any { it.message?.contains("媒体版本或 Range 已变化") == true }
                    val status = generateSequence<Throwable>(error) { it.cause }
                        .filterIsInstance<HttpDataSource.InvalidResponseCodeException>()
                        .firstOrNull()?.responseCode
                    message = when {
                        changedMedia -> "媒体版本已变化，请刷新条目后重新打开"
                        status == 401 -> "登录已失效，请重新登录"
                        status == 403 -> "服务拒绝访问此媒体"
                        status == 404 || status == 416 -> "媒体条目或范围已变化，请刷新后重新打开"
                        status != null && status in 500..599 -> "服务暂不可用（$status），可重试"
                        error.errorCode == PlaybackException.ERROR_CODE_IO_NETWORK_CONNECTION_FAILED || error.errorCode == PlaybackException.ERROR_CODE_IO_NETWORK_CONNECTION_TIMEOUT -> "网络连接失败，请重试"
                        else -> "播放失败：${error.errorCodeName}；格式或设备解码器可能不支持"
                    }
                }

            })
            exo.setVideoFrameMetadataListener { presentationTimeUs, _, _, _ ->
                renderedVideoPositionUs = presentationTimeUs
            }
            exo.setAudioAttributes(AudioAttributes.DEFAULT, true)
            exo.prepare(); if (range && position > 0) exo.seekTo(position); exo.playWhenReady = true
        }
    }

    internal fun playbackEvidence(): PlaybackEvidence = PlaybackEvidence(
        player?.playbackState ?: Player.STATE_IDLE,
        player?.isPlaying == true,
        player?.currentPosition ?: 0L,
        renderedVideoPositionUs
    )

    private fun positionKey(c: ApiClient, entry: Entry, etag: String): String = "position:${c.canonicalAddress}:${ApiClient.canonicalPath(entry.path)}:$etag"
    private fun toggleFullscreen() {
        fullscreen = !fullscreen
        val controller = androidx.core.view.WindowCompat.getInsetsController(window, window.decorView)
        if (fullscreen) { controller.hide(androidx.core.view.WindowInsetsCompat.Type.systemBars()); requestedOrientation = ActivityInfo.SCREEN_ORIENTATION_LANDSCAPE }
        else { controller.show(androidx.core.view.WindowInsetsCompat.Type.systemBars()); requestedOrientation = ActivityInfo.SCREEN_ORIENTATION_UNSPECIFIED }
    }

    private fun closePlayer() {
        val e = playerEntry; val c = api; val active = player
        if (e != null && c != null && active != null) prefs.edit().putLong(positionKey(c, e, e.etag), if (playbackEnded) 0L else active.currentPosition).apply()
        if (fullscreen) toggleFullscreen(); itemJob?.cancel(); pendingPlayback = null
        active?.release(); player = null; playerEntry = null; canSeek = false
        firstFrameShown = false; playbackIsPlaying = false
    }

    override fun onStart() {
        super.onStart()
        foreground = true
        if (playerEntry != null && playbackStoppedInBackground) {
            playbackStoppedInBackground = false
            pendingPlayback = null
            message = "后台已暂停播放，请点击重试继续播放"
        }
    }

    override fun onStop() {
        foreground = false
        itemGeneration++
        itemJob?.cancel()
        playbackStoppedInBackground = playerEntry != null
        player?.pause()
        val e = playerEntry; val c = api; val active = player
        if (e != null && c != null && active != null) prefs.edit().putLong(positionKey(c, e, e.etag), if (playbackEnded) 0L else active.currentPosition).apply()
        super.onStop()
    }

    override fun onDestroy() {
        foreground = false
        pageJob?.cancel(); itemJob?.cancel(); operationJob?.cancel(); movePickerJob?.cancel()
        player?.release()
        super.onDestroy()
    }
}

@Composable private fun GulUDriveTheme(content: @Composable () -> Unit) {
    val dark = androidx.compose.foundation.isSystemInDarkTheme()
    val green = androidx.compose.ui.graphics.Color(0xFF22664E)
    val colors = if (dark) darkColorScheme(
        primary = androidx.compose.ui.graphics.Color(0xFF9BD9B7), onPrimary = androidx.compose.ui.graphics.Color(0xFF003826),
        secondary = androidx.compose.ui.graphics.Color(0xFFB4CCB9), background = androidx.compose.ui.graphics.Color(0xFF101914),
        onBackground = androidx.compose.ui.graphics.Color(0xFFDCE8DE), surface = androidx.compose.ui.graphics.Color(0xFF18231C),
        onSurface = androidx.compose.ui.graphics.Color(0xFFDCE8DE)
    ) else lightColorScheme(
        primary = green, onPrimary = androidx.compose.ui.graphics.Color.White, secondary = androidx.compose.ui.graphics.Color(0xFF4F6F5A),
        background = androidx.compose.ui.graphics.Color(0xFFF5F8F5), onBackground = androidx.compose.ui.graphics.Color(0xFF17251B),
        surface = androidx.compose.ui.graphics.Color.White, onSurface = androidx.compose.ui.graphics.Color(0xFF17251B)
    )
    MaterialTheme(colorScheme = colors, content = content)
}

private fun displayName(resolver: ContentResolver, uri: Uri): String = resolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME), null, null, null)?.use { if (it.moveToFirst()) it.getString(0) else "upload.bin" } ?: "upload.bin"
private fun glyph(e: Entry) = when { e.contentType.startsWith("video/") -> "▶"; e.contentType.startsWith("image/") -> "▧"; e.contentType.startsWith("text/") -> "≡"; else -> "◻" }
private fun formatSize(size: Long): String = if (size >= 1_000_000) "%.1f MB".format(size / 1_000_000.0) else if (size >= 1000) "%.1f KB".format(size / 1000.0) else "$size B"
private fun formatDuration(ms: Long): String = "%d:%02d".format(ms / 60000, (ms / 1000) % 60)
