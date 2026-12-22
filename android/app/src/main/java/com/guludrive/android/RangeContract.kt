package com.guludrive.android

/** Check a single byte-range response against the request and the current HEAD length. */
internal fun isValidPartialResponse(requestRange: String?, contentRange: String?, length: Long): Boolean {
    if (length <= 0) return false
    val request = Regex("bytes=(\\d+)-(\\d*)").matchEntire(requestRange ?: return false) ?: return false
    val response = Regex("bytes (\\d+)-(\\d+)/(\\d+)").matchEntire(contentRange ?: return false) ?: return false
    val requestedStart = request.groupValues[1].toLongOrNull() ?: return false
    val requestedEnd = if (request.groupValues[2].isEmpty()) length - 1
        else request.groupValues[2].toLongOrNull() ?: return false
    val start = response.groupValues[1].toLongOrNull() ?: return false
    val end = response.groupValues[2].toLongOrNull() ?: return false
    val total = response.groupValues[3].toLongOrNull() ?: return false
    return start == requestedStart && total == length && start <= end &&
        end < length && end <= requestedEnd
}
