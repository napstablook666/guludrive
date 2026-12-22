package com.guludrive.android

import kotlinx.coroutines.runBlocking
import okhttp3.mockwebserver.MockResponse
import okhttp3.Request
import okhttp3.mockwebserver.MockWebServer
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit

class ApiContractInstrumentedTest {
    @Test
    fun authenticatedListingRangeAndUnauthorizedSessionInvalidation() = runBlocking {
        val server = MockWebServer()
        server.start()
        try {
            server.enqueue(MockResponse().setResponseCode(200).addHeader("Set-Cookie", "session=test-session; Path=/; HttpOnly").setBody("{}"))
            server.enqueue(MockResponse().setResponseCode(200).setBody("{\"entry\":{\"id\":\"9\",\"path\":\"/bucket\",\"name\":\"bucket\",\"isDir\":true,\"size\":0,\"modTime\":\"2026-01-01T00:00:00Z\",\"version\":4,\"contentType\":\"\"},\"entries\":[]}"))
            server.enqueue(MockResponse().setResponseCode(200).addHeader("Content-Length", "128").addHeader("Accept-Ranges", "bytes").addHeader("ETag", "\"9-4\""))
            server.enqueue(MockResponse().setResponseCode(206).addHeader("Content-Range", "bytes 0-0/128").addHeader("ETag", "\"9-4\"").setBody("x"))
            server.enqueue(MockResponse().setResponseCode(206).addHeader("Content-Range", "bytes 64-127/128").addHeader("ETag", "\"9-4\"").setBody("x".repeat(64)))
            val invalidated = CountDownLatch(1)
            val client = ApiClient(server.url("/subpath/").toString()) { invalidated.countDown() }
            client.login("fixture", "test-pass")
            val listing = client.listing("/bucket")
            assertEquals("\"9-4\"", listing.entry?.etag)
            val info = client.head(listing.entry!!)
            assertTrue(client.probeRange(listing.entry, info).supportsRange)
            val seekRequest = Request.Builder().url(client.mediaUrl(listing.entry)).header("Range", "bytes=64-127").header("If-Range", info.etag).build()
            client.http.newCall(seekRequest).execute().use { assertEquals(206, it.code) }
            val loginRequest = server.takeRequest()
            assertEquals("POST", loginRequest.method)
            assertTrue(loginRequest.body.readUtf8().contains("fixture"))
            val listingRequest = server.takeRequest()
            assertTrue(listingRequest.getHeader("Cookie").orEmpty().contains("test-session"))
            server.takeRequest()
            assertTrue(server.takeRequest().getHeader("If-Range").orEmpty() == "\"9-4\"")
            val seekObserved = server.takeRequest()
            assertEquals("bytes=64-127", seekObserved.getHeader("Range"))
            assertTrue(seekObserved.getHeader("Cookie").orEmpty().contains("test-session"))
            server.enqueue(MockResponse().setResponseCode(401).setBody("{}"))
            try { client.content(listing.entry, 1024); throw AssertionError("expected 401") } catch (e: ApiFailure) { assertEquals(401, e.status) }
            assertTrue(invalidated.await(2, TimeUnit.SECONDS))
            assertFalse(client.cookies.loadForRequest(server.url("/subpath/api/files")).isNotEmpty())
        } finally {
            server.shutdown()
        }
    }

    @Test
    fun rootBucketsUseActualDirectoryEtagForConditionalWrite() = runBlocking {
        val server = MockWebServer(); server.start()
        try {
            server.enqueue(MockResponse().setResponseCode(200).setBody("{\"buckets\":[{\"id\":5,\"name\":\"bucket\"}]}"))
            server.enqueue(MockResponse().setResponseCode(200).setBody("{\"entry\":{\"id\":\"51\",\"path\":\"/bucket\",\"name\":\"bucket\",\"isDir\":true,\"size\":0,\"modTime\":\"2026-01-01T00:00:00Z\",\"version\":7,\"contentType\":\"\"},\"entries\":[]}"))
            server.enqueue(MockResponse().setResponseCode(412).setBody("{}"))
            val client = ApiClient(server.url("/").toString())
            val bucket = client.listing("/").entries.single()
            assertEquals("\"51-7\"", bucket.etag)
            try { client.delete(bucket); throw AssertionError("expected conditional conflict") } catch (e: ApiFailure) { assertEquals(412, e.status) }
            server.takeRequest(); server.takeRequest()
            assertEquals("\"51-7\"", server.takeRequest().getHeader("If-Match"))
        } finally { server.shutdown() }
    }
    @Test
    fun sequentialMediaDoesNotOfferRangeControls() = runBlocking {
        val server = MockWebServer(); server.start()
        try {
            server.enqueue(MockResponse().setResponseCode(200).addHeader("Content-Length", "4096").addHeader("Accept-Ranges", "none").addHeader("ETag", "\"mp4-1\""))
            val client = ApiClient(server.url("/").toString())
            val entry = Entry("mp4", "/bucket/clip.mp4", "clip.mp4", false, 4096, "", 1, "video/mp4")
            val head = client.head(entry)
            assertFalse(client.probeRange(entry, head).supportsRange)
            assertEquals("HEAD", server.takeRequest().method)
        } finally { server.shutdown() }
    }
    @Test
    fun normalEntryDeleteUsesItsCurrentEtagAndWriteMarker() = runBlocking {
        val server = MockWebServer(); server.start()
        try {
            server.enqueue(MockResponse().setResponseCode(204))
            val client = ApiClient(server.url("/").toString())
            val entry = Entry("23", "/bucket/readme.txt", "readme.txt", false, 5, "", 8, "text/plain")
            client.delete(entry)
            val request = server.takeRequest()
            assertEquals("DELETE", request.method)
            assertEquals("\"23-8\"", request.getHeader("If-Match"))
            assertEquals("1", request.getHeader("X-GuluDrive-Request"))
        } finally { server.shutdown() }
    }
    @Test
    fun rangeProbeRejectsChangedVersionAndPreservesForbiddenStatus() = runBlocking {
        val server = MockWebServer(); server.start()
        try {
            val client = ApiClient(server.url("/").toString())
            val entry = Entry("etag", "/bucket/clip.mp4", "clip.mp4", false, 128, "", 1, "video/mp4")
            server.enqueue(MockResponse().setResponseCode(200).addHeader("Content-Length", "128").addHeader("Accept-Ranges", "bytes").addHeader("ETag", entry.etag))
            server.enqueue(MockResponse().setResponseCode(206).addHeader("Content-Range", "bytes 0-0/128").addHeader("ETag", "\"etag-2\"").setBody("x"))
            val head = client.head(entry)
            try { client.probeRange(entry, head); throw AssertionError("expected stale media version") }
            catch (e: ApiFailure) { assertEquals(412, e.status) }

            server.enqueue(MockResponse().setResponseCode(403).setBody("{}"))
            try { client.probeRange(entry, head); throw AssertionError("expected forbidden response") }
            catch (e: ApiFailure) { assertEquals(403, e.status) }
        } finally { server.shutdown() }
    }

}
