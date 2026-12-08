package dev.uberdever.muhdisk

import android.app.Activity
import java.util.Base64

internal fun commandSucceeded(exitCode: Int, bridgeCode: Int?): Boolean =
    exitCode == 0 && bridgeCode == Activity.RESULT_OK

internal fun truncatedOutput(originalLength: String?, value: String): Boolean =
    originalLength != null && originalLength.toLongOrNull() != value.length.toLong()

private val peerName = Regex("[A-Za-z0-9][A-Za-z0-9._-]*")

internal fun records(raw: String, purpose: String): List<Pair<String, String>> {
    if (raw.isEmpty()) return emptyList()
    require(raw.endsWith("\n"))
    val kinds = if (purpose == "repos") setOf("repo") else setOf("missing", "restore")
    val encoder = Base64.getUrlEncoder().withoutPadding()
    return raw.dropLast(1).split('\n').map { line ->
        val fields = line.split('\t')
        require(fields.size == 2 && (if (purpose == "peers") fields[0].matches(peerName) else fields[0] in kinds) && fields[1].isNotEmpty())
        val bytes = Base64.getUrlDecoder().decode(fields[1])
        require(encoder.encodeToString(bytes) == fields[1])
        fields[0] to bytes.decodeToString(throwOnInvalidSequence = true)
    }
}

internal fun reviewMatches(id: String?, repo: String, state: Map<String, *>): Boolean =
    id != null && id == state["latest:changes"] && id == state["changes:result"] && repo == state["changes:repo"]
