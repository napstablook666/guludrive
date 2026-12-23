package com.guludrive.android

import android.graphics.Bitmap

import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.*
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.test.platform.app.InstrumentationRegistry
import org.junit.After
import org.junit.Assume.assumeTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import java.io.File

/** Production-handler UI smoke test. The runner supplies all values through instrumentation arguments. */
class LiveServicePlaybackTest {
    @get:Rule val compose = createAndroidComposeRule<MainActivity>()
    private val instrumentation get() = InstrumentationRegistry.getInstrumentation()
    private val evidenceDirectory get() = File(
        instrumentation.targetContext.getExternalFilesDir(null), "live-evidence"
    ).apply { mkdirs() }
    private var enabled = false
    private lateinit var serviceUrl: String
    private lateinit var username: String
    private lateinit var livePassword: String
    private lateinit var bmpPath: String
    private lateinit var mp4Path: String

    @Before
    fun setUp() {
        val args = InstrumentationRegistry.getArguments()
        val values = listOf("liveServiceUrl", "liveUsername", "livePassword", "liveBmpPath", "liveMp4Path")
            .map { it to args.getString(it).orEmpty() }
        enabled = values.all { it.second.isNotBlank() }
        assumeTrue("Live-service arguments are supplied only by the opt-in workflow job", enabled)
        serviceUrl = values.first { it.first == "liveServiceUrl" }.second
        username = values.first { it.first == "liveUsername" }.second
        livePassword = values.first { it.first == "livePassword" }.second
        bmpPath = values.first { it.first == "liveBmpPath" }.second
        mp4Path = values.first { it.first == "liveMp4Path" }.second
        instrumentation.targetContext.getSharedPreferences("guludrive", 0).edit().clear().commit()
    }

    @After
    fun tearDown() {
        if (enabled) capture("final")
        compose.activityRule.scenario.close()
    }

    @Test
    fun liveBmpSeekAndMp4SequentialPlayback() {
        login()
        openPath(bmpPath)
        awaitFirstFrame()
        capture("bmp-first-frame")

        compose.onNodeWithTag("seekSlider").assertIsDisplayed()
        compose.onNodeWithTag("seekSlider").performSemanticsAction(SemanticsActions.SetProgress) { setProgress ->
            setProgress(65_000f)
        }
        awaitRenderedPlayback(minimumSeconds = 64, evidenceName = "bmp-seek-rendered-ready.json")
        capture("bmp-after-seek")
        backFromPlayer()

        openPath(mp4Path)
        awaitFirstFrame()
        compose.onNodeWithTag("seekSlider").assertDoesNotExist()
        compose.onNodeWithText("顺序播放 · seek 与恢复已禁用").assertIsDisplayed()
        awaitRenderedPlayback(minimumSeconds = 1, evidenceName = "mp4-sequential-rendered-ready.json")
        capture("mp4-sequential-playback")
    }

    private fun login() {
        compose.onNodeWithTag("serviceAddress").performTextReplacement(serviceUrl)
        compose.onNodeWithTag("username").performTextReplacement(username)
        compose.onNode(hasSetTextAction() and hasText("密码")).performTextReplacement(livePassword)
        compose.onNodeWithTag("connectButton").performClick()
        waitForTag("fileList")
    }

    private fun openPath(path: String) {
        val parts = path.trim('/').split('/').filter { it.isNotEmpty() }
        check(parts.size >= 2) { "Live media path must include a bucket and file" }
        parts.forEach { part ->
            compose.waitUntil(30_000) {
                compose.onAllNodesWithText(part, substring = false, useUnmergedTree = true)
                    .fetchSemanticsNodes().isNotEmpty()
            }
            compose.onNodeWithText(part, substring = false, useUnmergedTree = true).performClick()
        }
        waitForTag("videoSurface")
    }

    private fun backFromPlayer() {
        compose.runOnUiThread { compose.activity.onBackPressedDispatcher.onBackPressed() }
        compose.waitForIdle()
        waitForTag("fileList")
    }

    private fun awaitFirstFrame() {
        compose.waitUntil(45_000) {
            compose.onAllNodes(
                hasTestTag("videoSurface") and SemanticsMatcher.expectValue(
                    SemanticsProperties.StateDescription, "首帧已显示"
                )
            ).fetchSemanticsNodes().isNotEmpty() &&
                compose.onAllNodesWithTag("playbackTime").fetchSemanticsNodes().isNotEmpty()
        }
    }

    private fun awaitRenderedPlayback(minimumSeconds: Int, evidenceName: String) {
        fun sample(): PlaybackEvidence = compose.runOnIdle { compose.activity.playbackEvidence() }
        var first = sample()
        compose.waitUntil(30_000) {
            first = sample()
            first.state == androidx.media3.common.Player.STATE_READY && first.isPlaying &&
                first.positionMs >= minimumSeconds * 1_000L &&
                first.renderedPositionUs >= minimumSeconds * 1_000_000L
        }
        var advanced = first
        compose.waitUntil(15_000) {
            advanced = sample()
            advanced.state == androidx.media3.common.Player.STATE_READY && advanced.isPlaying &&
                advanced.positionMs >= first.positionMs + 1_000L &&
                advanced.renderedPositionUs >= first.renderedPositionUs + 1_000_000L
        }
        File(evidenceDirectory, evidenceName).writeText(
            org.json.JSONObject().put("firstPositionMs", first.positionMs)
                .put("firstRenderedPositionUs", first.renderedPositionUs)
                .put("advancedPositionMs", advanced.positionMs)
                .put("advancedRenderedPositionUs", advanced.renderedPositionUs).toString(2)
        )
    }

    private fun playbackSeconds(): Int {
        val node = compose.onAllNodesWithTag("playbackTime").fetchSemanticsNodes().firstOrNull() ?: return -1
        val text = node.config[SemanticsProperties.Text].joinToString { it.text }
        val match = Regex("(\\d+):(\\d+) / ").find(text) ?: return -1
        return match.groupValues[1].toInt() * 60 + match.groupValues[2].toInt()
    }

    private fun waitForTag(tag: String) {
        compose.waitUntil(45_000) { compose.onAllNodesWithTag(tag).fetchSemanticsNodes().isNotEmpty() }
    }

    private fun capture(name: String) {
        runCatching {
            compose.waitForIdle()
            instrumentation.waitForIdleSync()
            val screenshot = instrumentation.uiAutomation.takeScreenshot() ?: return
            File(evidenceDirectory, "$name.png").outputStream().use {
                check(screenshot.compress(Bitmap.CompressFormat.PNG, 100, it))
            }
            screenshot.recycle()
        }
    }
}
