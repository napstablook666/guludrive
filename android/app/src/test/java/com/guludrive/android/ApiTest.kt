package com.guludrive.android

import org.junit.Assert.assertEquals
import org.junit.Assert.assertThrows
import org.junit.Test

class ApiTest {
    @Test fun normalizesRootAndPreservesSubpath() {
        assertEquals("https://drive.example/", ApiClient.normalizeAddress(" https://drive.example ").toString())
        assertEquals("http://drive.example/gulu/", ApiClient.normalizeAddress("http://drive.example/gulu").toString())
    }

    @Test fun rejectsCredentialsQueryAndFragment() {
        listOf("https://u:p@drive.example", "https://drive.example/?token=x", "https://drive.example/#frag").forEach {
            assertThrows(IllegalArgumentException::class.java) { ApiClient.normalizeAddress(it) }
        }
    }

    @Test fun etagAndParentUseCanonicalPath() {
        val entry = Entry("abc", "/bucket/folder/file.mp4", "file.mp4", false, 10, "", 4, "video/mp4")
        assertEquals("\"abc-4\"", entry.etag)
        assertEquals("/bucket/folder/", ApiClient.parent(entry.path))
        assertEquals("/", ApiClient.parent("/bucket"))
    }
}
