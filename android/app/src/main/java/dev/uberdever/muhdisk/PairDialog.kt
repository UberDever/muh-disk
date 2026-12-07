package dev.uberdever.muhdisk

import androidx.compose.foundation.layout.*
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.window.DialogProperties
import androidx.compose.ui.window.SecureFlagPolicy
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import mobile.PairSession
import org.json.JSONObject

@Composable
internal fun PairDialog(session: PairSession, host: String, dismiss: () -> Unit) {
    var prompt by remember(session) { mutableStateOf<JSONObject?>(null) }
    var sequence by remember(session) { mutableIntStateOf(0) }
    var answer by remember(session, sequence) { mutableStateOf("") }
    var failure by remember(session) { mutableStateOf("") }
    DisposableEffect(session) { onDispose { session.close() } }
    LaunchedEffect(session, sequence) {
        try {
            prompt = JSONObject(withContext(Dispatchers.IO) { session.nextPrompt() })
        } catch (e: CancellationException) { throw e }
        catch (e: Exception) { failure = "Pairing session closed. Try pairing again." }
    }
    fun reply(value: String) {
        try { session.answer(value); prompt = null; sequence++ }
        catch (e: Exception) { failure = "The prompt expired. Try pairing again." }
    }
    val kind = prompt?.optString("kind")
    AlertDialog(
        properties = DialogProperties(securePolicy = SecureFlagPolicy.SecureOn, dismissOnClickOutside = false),
        onDismissRequest = dismiss,
        title = { Text("Pair with $host") },
        text = {
            Column(Modifier.verticalScroll(rememberScrollState())) {
                Text(failure.ifEmpty { prompt?.getString("text") ?: "Connecting over SSH…" })
                if (failure.isEmpty() && kind == "secret") {
                    OutlinedTextField(answer, { answer = it }, singleLine = true,
                        label = { Text("Response") }, visualTransformation = PasswordVisualTransformation())
                }
                if (failure.isEmpty() && kind == "choice") {
                    val options = prompt!!.getJSONArray("choices")
                    for (i in 0 until options.length()) {
                        TextButton(onClick = { reply((i + 1).toString()) }) { Text(options.getString(i)) }
                    }
                }
            }
        },
        confirmButton = {
            if (failure.isEmpty() && kind in listOf("confirm", "secret")) {
                TextButton(onClick = { reply(if (kind == "confirm") "yes" else answer) }) {
                    Text(if (kind == "confirm") "Trust host" else "Continue")
                }
            }
        },
        dismissButton = { TextButton(onClick = dismiss) { Text("Cancel") } }
    )
}
