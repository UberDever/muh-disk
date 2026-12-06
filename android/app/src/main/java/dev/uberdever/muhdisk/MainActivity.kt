package dev.uberdever.muhdisk

import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.compose.setContent
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.material3.Button
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import mobile.Mobile

class MainActivity : ComponentActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContent {
            var result by rememberSaveable { mutableStateOf("") }
            var reading by remember { mutableStateOf(false) }
            val scope = rememberCoroutineScope()
            val picker = rememberLauncherForActivityResult(ActivityResultContracts.OpenDocument()) { uri ->
                if (uri != null) {
                    reading = true
                    scope.launch {
                        try {
                            result = withContext(Dispatchers.IO) {
                                val file = contentResolver.openFileDescriptor(uri, "r")
                                    ?: error("The selected document could not be opened")
                                file.use { Mobile.pointerForFD(it.detachFd().toLong()) }
                            }
                        } catch (e: CancellationException) {
                            throw e
                        } catch (e: Exception) {
                            result = e.message ?: "Could not read the file"
                        } finally {
                            reading = false
                        }
                    }
                }
            }
            MaterialTheme {
                Column(Modifier.padding(28.dp), verticalArrangement = Arrangement.spacedBy(16.dp)) {
                    Text("Blob pointer", style = MaterialTheme.typography.headlineMedium)
                    Button(onClick = { picker.launch(arrayOf("*/*")) }, enabled = !reading) {
                        Text(if (reading) "Reading…" else "Inspect a file")
                    }
                    if (result.isNotEmpty() && !reading) {
                        SelectionContainer { Text(result) }
                    }
                }
            }
        }
    }
}
