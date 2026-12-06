package dev.uberdever.muhdisk

import android.content.SharedPreferences
import android.content.pm.PackageManager
import android.os.Bundle
import android.os.Environment
import android.provider.DocumentsContract
import android.util.Base64
import androidx.activity.ComponentActivity
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.compose.setContent
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import mobile.Mobile

private fun records(raw: String): List<Pair<String, String>> = raw.lineSequence().filter { it.isNotEmpty() }.mapNotNull {
    val fields = it.split('\t', limit = 2)
    if (fields.size != 2) null else runCatching {
        fields[0] to Base64.decode(fields[1], Base64.URL_SAFE or Base64.NO_WRAP).toString(Charsets.UTF_8)
    }.getOrNull()
}.toList()

@Composable
private fun Field(label: String, value: String, change: (String) -> Unit) {
    OutlinedTextField(value, change, label = { Text(label) }, modifier = Modifier.fillMaxWidth(), singleLine = true)
}

@Composable
private fun Action(label: String, enabled: Boolean = true, run: () -> Unit) {
    OutlinedButton(onClick = run, enabled = enabled) { Text(label) }
}

class MainActivity : ComponentActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContent { MaterialTheme { Dashboard() } }
    }

    @Composable
    private fun Dashboard() {
        val prefs = remember { bridgeState() }
        var revision by remember { mutableIntStateOf(0) }
        DisposableEffect(prefs) {
            val listener = SharedPreferences.OnSharedPreferenceChangeListener { _, _ -> revision++ }
            prefs.registerOnSharedPreferenceChangeListener(listener)
            onDispose { prefs.unregisterOnSharedPreferenceChangeListener(listener) }
        }
        val state = remember(revision) { prefs.all }
        var tab by rememberSaveable { mutableStateOf("Repositories") }
        var repo by rememberSaveable { mutableStateOf(prefs.getString("selected", "").orEmpty()) }
        var granted by remember { mutableStateOf(checkSelfPermission(permission) == PackageManager.PERMISSION_GRANTED) }
        fun message(text: String) { prefs.edit().putString("message", text).apply() }
        fun select(path: String) {
            repo = path
            prefs.edit().putString("selected", path).apply()
        }
        fun request(args: List<String>, purpose: String, local: Boolean = false) {
            if (checkSelfPermission(permission) != PackageManager.PERMISSION_GRANTED) {
                granted = false
                message("Grant Termux command access first.")
            } else {
                execute(if (local) listOf("--repo", repo) + args else args, purpose, repo)
            }
        }
        val grant = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) {
            granted = it
            if (it) request(listOf("repos", "--porcelain"), "repos")
            else message("Enable Run commands in Termux in Android app permissions.")
        }
        LaunchedEffect(Unit) {
            if (granted && !prefs.contains("repos")) request(listOf("repos", "--porcelain"), "repos")
        }
        val folder = rememberLauncherForActivityResult(ActivityResultContracts.OpenDocumentTree()) { uri ->
            if (uri != null) {
                val id = runCatching { DocumentsContract.getTreeDocumentId(uri) }.getOrNull().orEmpty()
                if (uri.authority == "com.android.externalstorage.documents" && id.startsWith("primary:")) {
                    select(Environment.getExternalStorageDirectory().path + "/" + id.removePrefix("primary:"))
                } else message("Enter the absolute path visible in Termux for this storage provider.")
            }
        }
        val scope = rememberCoroutineScope()
        val inspect = rememberLauncherForActivityResult(ActivityResultContracts.OpenDocument()) { uri ->
            if (uri != null) scope.launch {
                try {
                    message(withContext(Dispatchers.IO) {
                        val fd = contentResolver.openFileDescriptor(uri, "r") ?: error("Cannot open file")
                        fd.use { Mobile.pointerForFD(it.detachFd().toLong()) }
                    })
                } catch (e: CancellationException) { throw e }
                catch (e: Exception) { message(e.message ?: "Cannot inspect file") }
            }
        }
        val valid = repo.startsWith("/")
        Column(Modifier.fillMaxSize().safeDrawingPadding().verticalScroll(rememberScrollState()).padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(8.dp)) {
            Text("muh-disk", style = MaterialTheme.typography.headlineMedium)
            val termuxLauncher = remember { packageManager.getLaunchIntentForPackage("com.termux") }
            if (termuxLauncher != null) Action("Open Termux") { startActivity(termuxLauncher) }
            else Text("Termux is unavailable. Install it to run disk commands.")
            if (!granted) Action("Grant Termux command access") { grant.launch(permission) }
            Text("Install muh-disk in Termux and set allow-external-apps=true in ~/.termux/termux.properties. For shared folders, run termux-setup-storage.")
            Row { listOf("Repositories", "Disk", "Jobs").forEach { TextButton(onClick = { tab = it }) { Text(it) } } }
            val result = state["message"] as? String
            if (!result.isNullOrEmpty()) {
                SelectionContainer { Text(result, Modifier.heightIn(max = 220.dp).verticalScroll(rememberScrollState())) }
            }
            Text(tab, style = MaterialTheme.typography.titleLarge)
            Field("Repository path in Termux", repo, ::select)
            when (tab) {
                "Repositories" -> {
                    Action("Choose shared folder") { folder.launch(null) }
                    Action("List remembered repositories") { request(listOf("repos", "--porcelain"), "repos") }
                    records(state["repos"] as? String ?: "").filter { it.first == "repo" }.forEach { (_, path) ->
                        Action(path) { select(path) }
                    }
                    key(repo) {
                        var device by rememberSaveable { mutableStateOf("") }
                        var mime by rememberSaveable { mutableStateOf("") }
                        var history by rememberSaveable { mutableStateOf("") }
                        var stage by rememberSaveable { mutableStateOf("") }
                        var git by rememberSaveable { mutableStateOf("") }
                        Text("Repository settings", style = MaterialTheme.typography.titleMedium)
                        Action("Show current settings", valid) { request(listOf("status"), "status", true) }
                        Text("Leave fields blank to use defaults or preserve current settings.")
                        Field("Device name", device) { device = it }
                        Field("MIME patterns, comma-separated", mime) { mime = it }
                        Field("History (full, none, or e.g. 30d)", history) { history = it }
                        Field("Stage files (true or false)", stage) { stage = it }
                        Field("Separate Git directory", git) { git = it }
                        Action("Save repository", valid && stage in listOf("", "true", "false")) {
                            val args = mutableListOf("setup")
                            for ((flag, value) in listOf("--device" to device, "--mime" to mime,
                                "--history" to history, "--git-dir" to git)) {
                                if (value.isNotEmpty()) args.addAll(listOf(flag, value))
                            }
                            if (stage.isNotEmpty()) args.add("--stage=$stage")
                            request(args + repo, "setup")
                        }
                        var peer by rememberSaveable { mutableStateOf("") }
                        var target by rememberSaveable { mutableStateOf("") }
                        Field("Peer name", peer) { peer = it }
                        Field("Peer directory or SSH alias:/path", target) { target = it }
                        Action("Save peer", valid && peer.isNotBlank() && target.isNotBlank()) {
                            request(listOf("peer", peer, target), "peer", true)
                        }
                    }
                    Action("Inspect a file") { inspect.launch(arrayOf("*/*")) }
                }
                "Disk" -> {
                    Action("Status", valid) { request(listOf("status"), "status", true) }
                    Action("Integrate changes", valid) { request(listOf("sync"), "sync", true) }
                    Text("Resolve conflicts with Git in Termux, then retry integration.")
                    Action("Conflicts resolved · retry", valid) { request(listOf("sync"), "sync", true) }
                    Action("Review deletions and restorations", valid) {
                        prefs.edit().remove("changes").apply()
                        request(listOf("changes", "--porcelain"), "changes", true)
                    }
                    val changes = if (repo == state["changes:repo"]) state["changes"] as? String else null
                    val choices = remember(repo, changes) { mutableStateListOf<Pair<String, String>>() }
                    records(changes.orEmpty()).filter { it.first in listOf("missing", "restore") }.forEach { item ->
                        Row {
                            Checkbox(item in choices, { if (it) choices.add(item) else choices.remove(item) })
                            Text((if (item.first == "missing") "Delete " else "Restore ") + item.second)
                        }
                    }
                    Action("Commit", valid) {
                        val args = mutableListOf("commit")
                        for ((kind, path) in choices) args.addAll(listOf(if (kind == "missing") "--delete" else "--restore", path))
                        request(args, "commit", true)
                    }
                    Action("Transfer repository blobs", valid) { request(listOf("transfer"), "transfer", true) }
                }
                else -> {
                    Action("Show jobs and worker status", valid) { request(listOf("status"), "status", true) }
                    var job by rememberSaveable(repo) { mutableStateOf("") }
                    Field("Job ID from status", job) { job = it }
                    listOf("pause", "resume", "cancel", "retry").forEach { op ->
                        Action(op.replaceFirstChar { it.uppercase() }, valid && job.isNotBlank()) {
                            request(listOf(op, job), op, true)
                        }
                    }
                    Action("Start worker for all repositories") { request(listOf("daemon"), "daemon") }
                    Action("Process this repository once", valid) { request(listOf("work"), "work", true) }
                }
            }
        }
    }
}
