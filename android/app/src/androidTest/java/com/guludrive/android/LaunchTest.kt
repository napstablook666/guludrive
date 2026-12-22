package com.guludrive.android

import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertTextContains
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTextReplacement
import java.util.concurrent.TimeUnit
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import org.junit.After
import org.junit.Before
import org.junit.Rule
import org.junit.Test

class LaunchTest {
    @get:Rule
    val composeRule = createAndroidComposeRule<MainActivity>()

    private lateinit var server: MockWebServer

    @Before
    fun startFixture() {
        server = MockWebServer()
        composeRule.activity.getSharedPreferences("guludrive", 0).edit().clear().commit()
        server.start()
    }

    @After
    fun stopFixture() {
        server.shutdown()
    }

    @Test
    fun connectionScreenUsesComposeSemantics() {
        composeRule.onNodeWithText("GulUDrive").assertIsDisplayed()
        composeRule.onNodeWithTag("connectButton").assertIsDisplayed()
        composeRule.onNodeWithTag("serviceAddress").assertIsDisplayed()
    }

    @Test
    fun realActivityLogsInBrowsesDirectoryAndPreviewsTextFixture() {
        server.enqueue(MockResponse().setResponseCode(200).setBody("{\"initialized\":true}"))
        server.enqueue(MockResponse().setResponseCode(200).addHeader("Set-Cookie", "session=fixture; Path=/; HttpOnly").setBody("{}"))
        server.enqueue(MockResponse().setResponseCode(200).setBody("{\"buckets\":[{\"id\":1,\"name\":\"bucket\"}]}"))
        server.enqueue(MockResponse().setResponseCode(200).setBody(directoryJson()))
        server.enqueue(MockResponse().setResponseCode(200).setBody(directoryJson()))
        server.enqueue(MockResponse().setResponseCode(200).setBody("hello fixture"))

        composeRule.onNodeWithTag("serviceAddress").performTextReplacement(server.url("/").toString())
        composeRule.onNodeWithTag("username").performTextReplacement("fixture")
        composeRule.onNodeWithTag("password").performTextReplacement("test-pass")
        composeRule.onNodeWithTag("connectButton").performClick()

        composeRule.waitUntil(5_000) {
            composeRule.onAllNodesWithText("bucket").fetchSemanticsNodes().isNotEmpty()
        }
        composeRule.onNodeWithText("bucket").performClick()
        composeRule.waitUntil(5_000) {
            composeRule.onAllNodesWithText("readme.txt").fetchSemanticsNodes().isNotEmpty()
        }
        composeRule.onNodeWithText("readme.txt").performClick()
        composeRule.waitUntil(5_000) {
            composeRule.onAllNodesWithText("hello fixture").fetchSemanticsNodes().isNotEmpty()
        }
        composeRule.onNodeWithText("hello fixture").assertTextContains("hello fixture")

        val login = server.takeRequest()
        check(login.path?.startsWith("/api/setup") == true)
        val session = server.takeRequest()
        check(session.path?.startsWith("/api/session") == true)
        check(session.method == "POST")
        val bucketRequest = server.takeRequest()
        check(bucketRequest.path?.startsWith("/api/buckets") == true)
        val rootEntryRequest = server.takeRequest()
        check(rootEntryRequest.path?.startsWith("/api/files") == true)
        val directoryRequest = server.takeRequest()
        check(directoryRequest.getHeader("Cookie").orEmpty().contains("fixture"))
        val contentRequest = server.takeRequest()
        check(contentRequest.path?.startsWith("/api/file") == true)
        check(contentRequest.getHeader("Cookie").orEmpty().contains("fixture"))
    }

    @Test
    fun realPlayerUsesAuthenticatedRangeProbeFixture() {
        server.enqueue(MockResponse().setResponseCode(200).setBody("{\"initialized\":true}"))
        server.enqueue(MockResponse().setResponseCode(200).addHeader("Set-Cookie", "session=fixture; Path=/; HttpOnly").setBody("{}"))
        server.enqueue(MockResponse().setResponseCode(200).setBody("{\"buckets\":[{\"id\":1,\"name\":\"bucket\"}]}"))
        server.enqueue(MockResponse().setResponseCode(200).setBody(directoryJson()))
        server.enqueue(MockResponse().setResponseCode(200).setBody(directoryJson()))
        server.enqueue(MockResponse().setResponseCode(200).addHeader("Content-Length", "128").addHeader("Accept-Ranges", "bytes").addHeader("ETag", "\"12-4\""))
        server.enqueue(MockResponse().setResponseCode(206).addHeader("Content-Range", "bytes 0-0/128").addHeader("ETag", "\"12-4\"").setBody("x"))
        server.enqueue(MockResponse().setResponseCode(206).addHeader("Content-Range", "bytes 0-127/128").addHeader("ETag", "\"12-4\"").setBody("x".repeat(128)))

        composeRule.onNodeWithTag("serviceAddress").performTextReplacement(server.url("/").toString())
        composeRule.onNodeWithTag("username").performTextReplacement("fixture")
        composeRule.onNodeWithTag("password").performTextReplacement("test-pass")
        composeRule.onNodeWithTag("connectButton").performClick()
        composeRule.waitUntil(5_000) { composeRule.onAllNodesWithText("bucket").fetchSemanticsNodes().isNotEmpty() }
        composeRule.onNodeWithText("bucket").performClick()
        composeRule.waitUntil(5_000) { composeRule.onAllNodesWithText("clip.mp4").fetchSemanticsNodes().isNotEmpty() }
        composeRule.onNodeWithText("clip.mp4").performClick()
        composeRule.waitUntil(5_000) {
            composeRule.onAllNodesWithText("已验证 Range/206 · 可拖动进度").fetchSemanticsNodes().isNotEmpty()
        }

        repeat(5) { server.takeRequest(5, TimeUnit.SECONDS) }
        val head = server.takeRequest(5, TimeUnit.SECONDS) ?: error("missing HEAD request")
        check(head.method == "HEAD")
        check(head.getHeader("Cookie").orEmpty().contains("fixture"))
        val probe = server.takeRequest(5, TimeUnit.SECONDS) ?: error("missing range probe")
        check(probe.getHeader("Range") == "bytes=0-0")
        check(probe.getHeader("If-Range") == "\"12-4\"")
        val media = server.takeRequest(5, TimeUnit.SECONDS) ?: error("missing media request")
        check(media.getHeader("Cookie").orEmpty().contains("fixture"))
    }

    private fun directoryJson(): String = """
        {
          "entry":{"id":"10","path":"/bucket","name":"bucket","isDir":true,"size":0,"modTime":"2026-01-01T00:00:00Z","version":2,"contentType":""},
          "entries":[
            {"id":"11","path":"/bucket/readme.txt","name":"readme.txt","isDir":false,"size":13,"modTime":"2026-01-01T00:00:00Z","version":3,"contentType":"text/plain"},
            {"id":"12","path":"/bucket/clip.mp4","name":"clip.mp4","isDir":false,"size":128,"modTime":"2026-01-01T00:00:00Z","version":4,"contentType":"video/mp4"}
          ]
        }
    """.trimIndent()
}
