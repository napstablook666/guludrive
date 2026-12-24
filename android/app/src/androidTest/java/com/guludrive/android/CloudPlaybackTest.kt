package com.guludrive.android

import android.content.res.Configuration
import android.graphics.Bitmap
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.*
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.lifecycle.Lifecycle
import androidx.media3.common.Player
import androidx.test.platform.app.InstrumentationRegistry
import org.json.JSONObject
import org.junit.After
import org.junit.Assert.*
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TestName
import java.io.File
import java.util.concurrent.TimeUnit

/** Runs only on the GitHub-hosted emulator, against the installed debug APK. */
class CloudPlaybackTest {
    @get:Rule val compose = createAndroidComposeRule<MainActivity>()
    @get:Rule val testName = TestName()
    private lateinit var fixture: CloudApiFixture
    private val instrumentation get() = InstrumentationRegistry.getInstrumentation()
    private val evidenceDirectory get() = File(
        instrumentation.targetContext.getExternalFilesDir(null), "cloud-evidence/${testName.methodName}"
    ).apply { mkdirs() }

    @Before
    fun setUp() {
        fixture = CloudApiFixture()
        instrumentation.targetContext.getSharedPreferences("guludrive", 0).edit().clear().commit()
    }

    @After
    fun tearDown() {
        try {
            capture("final-or-failure")
            File(evidenceDirectory, "http-trace.json").writeText(fixture.trace())
            File(evidenceDirectory, "semantics.txt").writeText(compose.onRoot(useUnmergedTree = true).printToString())
        } finally {
            fixture.releaseHead.countDown()
            compose.activityRule.scenario.close()
            fixture.close()
        }
    }

    @Test
    fun decodedRangeVideoSeeksRotatesResumesAndRejectsStalePosition() {
        login()
        capture("file-list")
        openFile("range.mp4")
        awaitFirstFrame()
        compose.onNodeWithTag("seekSlider").assertIsDisplayed()
        capture("decoded-first-frame")
        compose.onNodeWithTag("playbackToggle").performClick()
        compose.onNodeWithTag("playbackToggle").assertTextContains("播放")
        capture("paused")
        compose.onNodeWithTag("playbackToggle").performClick()
        compose.onNodeWithTag("seekSlider").performSemanticsAction(SemanticsActions.SetProgress) { setProgress ->
            assertTrue(setProgress(65_000f))
        }
        compose.waitUntil(30_000) {
            fixture.observations.any {
                it.logicalPath == "/bucket/range.mp4" && it.method == "GET" && it.status == 206 &&
                    it.authenticated && rangeStart(it.range) > 1_000_000 && it.ifRange == "\"30-1\""
            }
        }
        compose.waitUntil(30_000) { positionSeconds() >= 64 }
        awaitRenderedPlayback("seek-rendered-ready", minimumSeconds = 64)
        capture("seek-after-authenticated-206")
        compose.activityRule.scenario.moveToState(Lifecycle.State.CREATED)
        compose.activityRule.scenario.moveToState(Lifecycle.State.RESUMED)
        awaitText("重试")
        compose.onNodeWithText("重试").performClick()
        awaitFirstFrame()
        compose.waitUntil(30_000) { positionSeconds() >= 64 }
        awaitRenderedPlayback("background-recovery-rendered-ready", minimumSeconds = 64)
        assertTrue("same-ETag foreground recovery must retain the saved seek position", positionSeconds() >= 64)
        assertTrue(fixture.observations.any { it.logicalPath == "/bucket/range.mp4" && it.method == "GET" && it.status == 206 && it.authenticated && rangeStart(it.range) > 1_000_000 })
        capture("background-recovery-keeps-seek-position")
        val headCount = fixture.observations.count { it.method == "HEAD" }
        compose.onNodeWithTag("fullscreenToggle").performClick()
        compose.waitUntil(10_000) { compose.activity.resources.configuration.orientation == Configuration.ORIENTATION_LANDSCAPE }
        compose.onNodeWithTag("fullscreenPlayer").assertIsDisplayed()
        compose.onNodeWithText("GulUDrive").assertDoesNotExist()
        compose.onNodeWithText("退出全屏").assertIsDisplayed()
        assertTrue(positionSeconds() >= 64)
        waitForVideoPixels()
        capture("landscape-fullscreen")
        back()
        compose.onNodeWithTag("videoSurface").assertExists()
        assertEquals(headCount, fixture.observations.count { it.method == "HEAD" })
        assertTrue(positionSeconds() >= 64)
        capture("fullscreen-back-keeps-player")
        back()
        openFile("range.mp4")
        awaitText("继续播放？")
        capture("resume-confirmation")
        compose.onNodeWithText("继续", useUnmergedTree = true).performClick()
        awaitFirstFrame()
        compose.waitUntil(30_000) { positionSeconds() >= 64 }
        awaitRenderedPlayback("saved-position-rendered-ready", minimumSeconds = 64)
        capture("resumed-at-saved-position")
        back()
        fixture.mediaVersion = 2L
        compose.onNodeWithText("刷新", useUnmergedTree = true).performClick()
        compose.waitForIdle()
        openFile("range.mp4")
        awaitFirstFrame()
        compose.onNodeWithText("继续播放？").assertDoesNotExist()
        assertTrue("new ETag must start at the beginning", positionSeconds() < 15)
        awaitRenderedPlayback("new-etag-rendered-ready", minimumSeconds = 0)
        capture("new-etag-starts-from-zero")
        assertTrue(fixture.observations.filter { it.path == "/api/file" }.all { it.authenticated })
    }

    @Test
    fun sequentialVideoDecodesWithoutSeekOrResume() {
        login()
        openFile("sequential.mp4")
        awaitFirstFrame()
        compose.onNodeWithTag("seekSlider").assertDoesNotExist()
        compose.onNodeWithText("顺序播放 · seek 与恢复已禁用").assertIsDisplayed()
        capture("sequential-first-frame")
        compose.onNodeWithTag("playbackToggle").performClick()
        compose.onNodeWithTag("playbackToggle").assertTextContains("播放")
        back()
        openFile("sequential.mp4")
        awaitFirstFrame()
        compose.onNodeWithText("继续播放？").assertDoesNotExist()
        assertTrue(fixture.observations.any { it.logicalPath == "/bucket/sequential.mp4" && it.method == "GET" && it.status == 200 && it.authenticated })
        assertFalse(fixture.observations.any { it.logicalPath == "/bucket/sequential.mp4" && it.range == "bytes=0-0" })
        capture("sequential-reopen")
    }

    @Test
    fun delayedHeadDoesNotStartPlaybackAfterBackgrounding() {
        login()
        fixture.delayHead = true
        openFile("range.mp4")
        assertTrue(fixture.headArrived.await(10, TimeUnit.SECONDS))
        compose.activityRule.scenario.moveToState(Lifecycle.State.CREATED)
        fixture.releaseHead.countDown()
        compose.activityRule.scenario.moveToState(Lifecycle.State.RESUMED)
        awaitText("重试")
        compose.onNodeWithTag("seekSlider").assertDoesNotExist()
        assertFalse("a stopped Activity must not create a media GET", fixture.observations.any { it.path == "/api/file" && it.method == "GET" })
        capture("foreground-requires-explicit-retry")
        fixture.delayHead = false
        compose.onNodeWithText("重试").performClick()
        awaitFirstFrame()
        capture("foreground-retry-first-frame")
    }

    @Test
    fun mediaRead401ClearsSessionAndOldNavigation() {
        login()
        // The HEAD/probe succeed; the first actual Media3 request receives 401.
        fixture.expireOnMediaRead = true
        openFile("range.mp4")
        awaitText("登录已失效，请重新登录")
        compose.onNodeWithTag("connectButton").assertIsDisplayed()
        compose.onNodeWithTag("videoSurface").assertDoesNotExist()
        capture("media-401-login")
        compose.onNode(hasSetTextAction() and hasText("密码")).performTextReplacement("test-pass")
        compose.onNodeWithTag("connectButton").performClick()
        awaitText("bucket")
        compose.onNodeWithTag("videoSurface").assertDoesNotExist()
        assertTrue(fixture.observations.any { it.path == "/api/file" && it.method == "GET" && it.range != "bytes=0-0" && it.status == 401 && it.authenticated })
    }

    @Test
    fun previewManagementRenamesMovesCancelsDeletesAndRefreshesConflict() {
        login()
        openFile("readme.txt")
        awaitText("hello fixture")
        capture("text-preview")
        compose.onNodeWithText("管理").performClick()
        awaitText("重命名")
        capture("file-metadata")
        compose.onNodeWithText("重命名").performClick()
        compose.onNode(hasSetTextAction() and hasText("名称")).performTextReplacement("renamed.txt")
        compose.onNodeWithText("保存").performClick()
        compose.waitUntil(15_000) { compose.onAllNodes(hasSetTextAction() and hasText("名称")).fetchSemanticsNodes().isEmpty() }
        compose.waitUntil(15_000) { compose.onAllNodesWithText("hello fixture").fetchSemanticsNodes().isEmpty() }
        awaitText("renamed.txt")
        compose.onNodeWithText("hello fixture").assertDoesNotExist()
        capture("rename-closes-old-preview")
        openFile("renamed.txt")
        awaitText("hello fixture")
        compose.onNodeWithText("管理").performClick()
        compose.onNodeWithText("移动", useUnmergedTree = true).performClick()
        awaitText("📁 destination")
        compose.onNodeWithText("📁 destination").performClick()
        awaitText("📁 nested")
        compose.onNodeWithText("📁 nested").performClick()
        awaitText("目标：/bucket/destination/nested")
        capture("nested-directory-picker")
        compose.onNodeWithText("移动到此处").performClick()
        compose.onNodeWithText("保存").performClick()
        compose.waitUntil(15_000) { compose.onAllNodes(hasSetTextAction() and hasText("名称")).fetchSemanticsNodes().isEmpty() }
        compose.waitUntil(15_000) { compose.onAllNodesWithText("hello fixture").fetchSemanticsNodes().isEmpty() }
        awaitText("destination")
        compose.onNodeWithText("hello fixture").assertDoesNotExist()
        compose.onNodeWithText("destination").performClick()
        awaitText("nested")
        compose.onNodeWithText("nested").performClick()
        awaitText("renamed.txt")
        openFile("renamed.txt")
        awaitText("hello fixture")
        compose.onNodeWithText("管理").performClick()
        compose.onNodeWithText("删除", useUnmergedTree = true).performClick()
        awaitText("确认删除")
        capture("delete-confirmation")
        compose.onNodeWithText("取消").performClick()
        compose.onNodeWithText("关闭").performClick()
        compose.onNodeWithText("hello fixture").assertIsDisplayed()
        fixture.conflictNextWrite = true
        compose.onNodeWithText("管理").performClick()
        compose.onNodeWithText("删除", useUnmergedTree = true).performClick()
        compose.onNodeWithText("删除").performClick()
        compose.waitUntil(15_000) { compose.onAllNodesWithText("条目已变化，列表已刷新", substring = true).fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithText("hello fixture").assertDoesNotExist()
        compose.onNodeWithText("确认删除").assertDoesNotExist()
        capture("conflict-requires-new-confirmation")
        openFile("renamed.txt")
        awaitText("hello fixture")
        compose.onNodeWithText("管理").performClick()
        compose.onNodeWithText("删除", useUnmergedTree = true).performClick()
        compose.onNodeWithText("删除").performClick()
        awaitText("此目录为空")
        compose.onNodeWithText("hello fixture").assertDoesNotExist()
        compose.onNodeWithText("renamed.txt").assertDoesNotExist()
        capture("delete-returns-to-current-directory")
        assertTrue(fixture.observations.any { it.path == "/api/move" && it.status == 200 && it.authenticated })
        assertTrue(fixture.observations.any { it.method == "DELETE" && it.status == 412 })
        assertTrue(fixture.observations.any { it.method == "DELETE" && it.status == 200 })
    }

    @Test
    fun imageUnknownTypeAndLogoutHaveUsableExits() {
        login()
        openFile("cover.png")
        compose.waitUntil(15_000) { compose.onAllNodesWithContentDescription("cover.png").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithContentDescription("cover.png").assertIsDisplayed()
        waitForImagePixels()
        capture("image-preview")
        compose.onNodeWithContentDescription("cover.png").performClick()
        compose.onNodeWithText("管理").assertDoesNotExist()
        compose.onNodeWithContentDescription("cover.png").performClick()
        compose.onNodeWithText("管理").assertIsDisplayed()
        back()
        openFile("unknown.bin")
        awaitText("application/x-guludrive-fixture · 4 B")
        compose.onNodeWithText("下载并用外部应用打开").assertIsDisplayed()
        capture("unknown-type-metadata-and-exit")
        back()
        compose.onNodeWithText("注销").performClick()
        awaitText("注销登录")
        compose.onNodeWithText("保存").performClick()
        awaitText("连接并登录")
        compose.onNodeWithTag("connectButton").assertIsDisplayed()
        assertTrue(fixture.observations.any { it.path == "/api/session" && it.method == "DELETE" && it.authenticated })
        capture("logged-out")
    }

    @Test
    fun malformedMedia206IsRejectedAndRetryRefetchesTheEntry() {
        login()
        openFile("range.mp4")
        awaitFirstFrame()
        fixture.invalidMediaRange = true
        compose.onNodeWithTag("seekSlider").performSemanticsAction(SemanticsActions.SetProgress) { setProgress ->
            assertTrue(setProgress(65_000f))
        }
        awaitText("媒体版本已变化，请刷新条目后重新打开")
        capture("invalid-content-range-rejected")
        fixture.invalidMediaRange = false
        compose.onNodeWithText("重试").performClick()
        awaitFirstFrame()
        capture("range-error-retry-first-frame")
    }

    @Test
    fun retryAfterEtagChangeDoesNotSaveTheOldPositionUnderTheNewVersion() {
        login()
        openFile("range.mp4")
        awaitFirstFrame()
        compose.onNodeWithTag("seekSlider").performSemanticsAction(SemanticsActions.SetProgress) { setProgress ->
            assertTrue(setProgress(65_000f))
        }
        awaitRenderedPlayback("old-version-before-retry", minimumSeconds = 64)
        fixture.mediaVersion = 2L
        fixture.invalidMediaRange = true
        compose.onNodeWithTag("seekSlider").performSemanticsAction(SemanticsActions.SetProgress) { setProgress ->
            assertTrue(setProgress(80_000f))
        }
        awaitText("媒体版本已变化，请刷新条目后重新打开")
        fixture.invalidMediaRange = false
        compose.onNodeWithText("重试").performClick()
        awaitFirstFrame()
        assertTrue("retry of a new ETag must start at zero", positionSeconds() < 15)
        awaitRenderedPlayback("retry-new-etag-from-zero", minimumSeconds = 0)
        capture("retry-new-etag-from-zero")
    }

    @Test
    fun loadedPreviewsKeepDownloadAndManagementErrorsVisible() {
        login()
        for (name in listOf("readme.txt", "cover.png")) {
            openFile(name)
            if (name.endsWith(".txt")) awaitText("hello fixture") else {
                compose.waitUntil(15_000) { compose.onAllNodesWithContentDescription(name).fetchSemanticsNodes().isNotEmpty() }
            }
            fixture.previewStatus = 503
            compose.onNodeWithText("打开/分享").performClick()
            compose.waitUntil(15_000) { compose.onAllNodesWithTag("previewError").fetchSemanticsNodes().isNotEmpty() }
            compose.onNodeWithTag("previewError").assertTextContains("503", substring = true).assertIsDisplayed()
            if (name.endsWith(".txt")) compose.onNodeWithText("hello fixture").assertIsDisplayed()
            else compose.onNodeWithContentDescription(name).assertIsDisplayed()
            capture("${name}-download-error-with-content")
            fixture.previewStatus = 200
            compose.onNodeWithText("管理").performClick()
            compose.onNodeWithText("重命名").performClick()
            fixture.writeStatus = 403
            compose.onNodeWithText("保存").performClick()
            compose.waitUntil(15_000) { compose.onAllNodesWithTag("managementError").fetchSemanticsNodes().isNotEmpty() }
            compose.onNodeWithTag("managementError").assertTextContains("服务拒绝此操作").assertIsDisplayed()
            compose.onNodeWithText("取消").assertIsDisplayed()
            capture("${name}-management-error-in-dialog")
            fixture.writeStatus = 200
            compose.onNodeWithText("取消").performClick()
            compose.onNodeWithText("关闭").performClick()
            back()
        }
    }

    @Test
    fun management401ClearsDialogsAndReenablesLogin() {
        login()
        openFile("readme.txt")
        awaitText("hello fixture")
        compose.onNodeWithText("管理").performClick()
        compose.onNodeWithText("删除", useUnmergedTree = true).performClick()
        fixture.expired = true
        compose.onNodeWithText("删除").performClick()
        awaitText("登录已失效，请重新登录")
        compose.onNodeWithTag("connectButton").assertIsEnabled()
        compose.onNodeWithText("确认删除").assertDoesNotExist()
        capture("management-401-login-enabled")
        compose.onNode(hasSetTextAction() and hasText("密码")).performTextReplacement("test-pass")
        compose.onNodeWithTag("connectButton").performClick()
        awaitText("bucket")
        compose.onNodeWithText("确认删除").assertDoesNotExist()
    }

    @Test
    fun mediaErrorsAreVisibleAndRetryUsesRefreshedEntry() {
        login()
        fixture.mediaReadStatus = 403
        openFile("range.mp4")
        awaitText("服务拒绝访问此媒体")
        capture("media-forbidden")
        fixture.mediaReadStatus = 503
        compose.onNodeWithText("重试").performClick()
        awaitText("服务暂不可用（503），可重试")
        capture("media-service-unavailable")
        fixture.mediaReadStatus = 200
        compose.onNodeWithText("重试").performClick()
        awaitFirstFrame()
        capture("media-error-recovered")
    }

    private fun login() {
        capture("connection-screen")
        compose.onNodeWithTag("serviceAddress").performTextReplacement(fixture.address)
        compose.onNodeWithTag("username").performTextReplacement("fixture")
        compose.onNode(hasSetTextAction() and hasText("密码")).performTextReplacement("test-pass")
        compose.onNodeWithTag("connectButton").performClick()
        awaitText("bucket")
        compose.onNodeWithText("bucket").performClick()
        awaitText("readme.txt")
    }

    private fun openFile(name: String) {
        compose.onNodeWithTag("fileList").performScrollToNode(hasText(name))
        compose.onNodeWithText(name).performClick()
    }

    private fun awaitFirstFrame() {
        compose.waitUntil(30_000) {
            val frameVisible = compose.onAllNodes(hasTestTag("videoSurface") and SemanticsMatcher.expectValue(
                SemanticsProperties.StateDescription, "首帧已显示"
            )).fetchSemanticsNodes().isNotEmpty()
            val playing = compose.onAllNodes(hasTestTag("playbackToggle") and hasText("暂停")).fetchSemanticsNodes().isNotEmpty()
            frameVisible && playing && compose.onAllNodesWithText("重试").fetchSemanticsNodes().isEmpty()
        }
    }

    private fun awaitText(text: String) {
        compose.waitUntil(15_000) { compose.onAllNodesWithText(text).fetchSemanticsNodes().isNotEmpty() }
    }

    private fun awaitRenderedPlayback(name: String, minimumSeconds: Int) {
        fun sample(): PlaybackEvidence = compose.runOnIdle { compose.activity.playbackEvidence() }
        var first = sample()
        compose.waitUntil(30_000) {
            first = sample()
            first.state == Player.STATE_READY && first.isPlaying &&
                first.positionMs >= minimumSeconds * 1_000L &&
                first.renderedPositionUs >= minimumSeconds * 1_000_000L
        }
        var advanced = first
        compose.waitUntil(15_000) {
            advanced = sample()
            advanced.state == Player.STATE_READY && advanced.isPlaying &&
                advanced.positionMs >= first.positionMs + 1_000L &&
                advanced.renderedPositionUs >= first.renderedPositionUs + 1_000_000L
        }
        fun PlaybackEvidence.json() = JSONObject().put("state", state).put("isPlaying", isPlaying)
            .put("positionMs", positionMs).put("renderedPositionUs", renderedPositionUs)
        File(evidenceDirectory, "$name.json").writeText(JSONObject()
            .put("first", first.json()).put("advanced", advanced.json()).toString(2))
    }

    private fun positionSeconds(): Int {
        val node = compose.onAllNodesWithTag("playbackTime").fetchSemanticsNodes().firstOrNull() ?: return -1
        val text = node.config[SemanticsProperties.Text].joinToString { it.text }
        val match = Regex("(\\d+):(\\d+) / ").find(text) ?: return -1
        return match.groupValues[1].toInt() * 60 + match.groupValues[2].toInt()
    }

    private fun rangeStart(range: String?): Long = range?.removePrefix("bytes=")?.substringBefore('-')?.toLongOrNull() ?: -1

    private fun back() {
        compose.runOnUiThread { compose.activity.onBackPressedDispatcher.onBackPressed() }
        compose.waitForIdle()
    }

    private fun waitForImagePixels() {
        val deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(15)
        val root = compose.activity.window.decorView.findViewById<android.view.View>(android.R.id.content)
        val location = IntArray(2).also(root::getLocationOnScreen)
        while (System.nanoTime() < deadline) {
            val screenshot = instrumentation.uiAutomation.takeScreenshot() ?: error("emulator screenshot unavailable")
            val marker = try {
                val node = compose.onAllNodesWithContentDescription("cover.png").fetchSemanticsNodes().firstOrNull()
                if (node == null) false else {
                    val x = (location[0] + node.boundsInRoot.center.x).toInt().coerceIn(0, screenshot.width - 1)
                    val y = (location[1] + node.boundsInRoot.center.y).toInt().coerceIn(0, screenshot.height - 1)
                    val pixel = screenshot.getPixel(x, y)
                    android.graphics.Color.red(pixel) > 180 && android.graphics.Color.green(pixel) < 100 && android.graphics.Color.blue(pixel) > 180
                }
            } finally { screenshot.recycle() }
            if (marker) {
                File(evidenceDirectory, "image-rendered.json").writeText(JSONObject().put("magentaFixtureMarkerVisible", true).toString(2))
                return
            }
            Thread.sleep(100)
        }
        error("image preview did not render its magenta fixture marker")
    }

    private fun waitForVideoPixels() {
        val deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(15)

        while (System.nanoTime() < deadline) {
            val node = compose.onAllNodesWithTag("videoSurface").fetchSemanticsNodes().firstOrNull()
            if (node != null) {
                val screenshot = instrumentation.uiAutomation.takeScreenshot() ?: error("emulator screenshot unavailable")
                val colors = try {
                    val bounds = node.boundsInRoot
                    val root = compose.activity.window.decorView.findViewById<android.view.View>(android.R.id.content)
                    val location = IntArray(2).also(root::getLocationOnScreen)
                    val left = (location[0] + bounds.left).toInt().coerceIn(0, screenshot.width - 1)
                    val top = (location[1] + bounds.top).toInt().coerceIn(0, screenshot.height - 1)
                    val right = (location[0] + bounds.right).toInt().coerceIn(left + 1, screenshot.width)
                    val bottom = (location[1] + bounds.bottom).toInt().coerceIn(top + 1, screenshot.height)
                    val colors = mutableSetOf<Int>()
                    for (row in 1..7) for (column in 1..7) {
                        val x = left + (right - left) * column / 8
                        val y = top + (bottom - top) * row / 8
                        val pixel = screenshot.getPixel(x.coerceIn(0, screenshot.width - 1), y.coerceIn(0, screenshot.height - 1))
                        colors += ((android.graphics.Color.red(pixel) shr 5) shl 6) or
                            ((android.graphics.Color.green(pixel) shr 5) shl 3) or (android.graphics.Color.blue(pixel) shr 5)
                    }
                    colors
                } finally { screenshot.recycle() }
                if (colors.size >= 8) {
                    File(evidenceDirectory, "video-rendered.json").writeText(JSONObject()
                        .put("distinctSampledColorBins", colors.size).put("surfaceTag", "videoSurface").toString(2))
                    return
                }
            }
            Thread.sleep(100)
        }
        error("video surface pixels did not show the decoded fixture")
    }
    private fun capture(name: String) {
        compose.waitForIdle()
        instrumentation.waitForIdleSync()
        // Semantics can settle before SurfaceFlinger presents the new screen.
        val frames = java.util.concurrent.CountDownLatch(1)
        compose.runOnUiThread {
            val decor = compose.activity.window.decorView
            decor.postOnAnimation { decor.postOnAnimation { frames.countDown() } }
        }
        check(frames.await(5, TimeUnit.SECONDS)) { "screen did not present before screenshot" }
        val screenshot = instrumentation.uiAutomation.takeScreenshot() ?: error("emulator screenshot unavailable")
        File(evidenceDirectory, "$name.png").outputStream().use { output ->
            check(screenshot.compress(Bitmap.CompressFormat.PNG, 100, output))
        }
        screenshot.recycle()
    }
}
