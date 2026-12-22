package com.guludrive.android

import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class RangeContractTest {
    @Test fun acceptsProbeAndOpenEndedSeek() {
        assertTrue(isValidPartialResponse("bytes=0-0", "bytes 0-0/100", 100))
        assertTrue(isValidPartialResponse("bytes=65-", "bytes 65-99/100", 100))
    }

    @Test fun rejectsWrongStartTotalBoundsAndMalformedNumbers() {
        listOf(
            "bytes 64-99/100", "bytes 65-99/101", "bytes 65-100/100",
            "bytes 65-64/100", "bytes */100", "bytes 65-99/*",
            "bytes 9999999999999999999999999-99/100"
        ).forEach { response -> assertFalse(response, isValidPartialResponse("bytes=65-", response, 100)) }
        assertFalse(isValidPartialResponse("bytes=0-0", "bytes 0-1/100", 100))
        assertFalse(isValidPartialResponse("bytes=9999999999999999999999999-", "bytes 65-99/100", 100))
        assertFalse(isValidPartialResponse(null, "bytes 0-0/100", 100))
        assertFalse(isValidPartialResponse("bytes=0-0", null, 100))
    }
}
