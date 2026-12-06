package dev.uberdever.muhdisk

import android.content.SharedPreferences
import android.content.pm.PackageManager
import android.os.Bundle
import android.os.Environment
import android.provider.DocumentsContract
import androidx.activity.ComponentActivity
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.compose.setContent
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.horizontalScroll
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
        var reviewId by rememberSaveable(repo) { mutableStateOf<String?>(null) }
        var selectedRows by rememberSaveable(repo, reviewId) { mutableStateOf(intArrayOf()) }
        fun select(path: String) {
            repo = path
            prefs.edit().putString("selected", path).apply()
        }
        fun request(args: List<String>, purpose: String, local: Boolean = false): String? {
            if (purpose in setOf("sync", "create", "update", "delete", "peer", "pair", "work", "commit")) reviewId = null
            return if (checkSelfPermission(permission) != PackageManager.PERMISSION_GRANTED) {
                granted = false
                message("Grant Termux command access first.")
                null
            } else {
                execute(if (local) listOf("--repo", repo) + args else args, purpose, repo)
            }
        }
        val grant = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) {
            granted = it
            if (!it) message("Enable Run commands in Termux in Android app permissions.")
        }
        LaunchedEffect(granted, state["repos:mutation"]) {
            if (granted && (!prefs.contains("repos") || state["repos:mutation"] != null)) request(listOf("repo", "list", "--porcelain"), "repos")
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
            Row(Modifier.horizontalScroll(rememberScrollState())) { listOf("Repositories", "Peers", "Disk", "Jobs").forEach { TextButton(onClick = { tab = it }) { Text(it) } } }
            val result = state["message"] as? String
            if (!result.isNullOrEmpty()) {
                SelectionContainer { Text(result, Modifier.heightIn(max = 220.dp).verticalScroll(rememberScrollState())) }
            }
            Text(tab, style = MaterialTheme.typography.titleLarge)
            Field("Repository path in Termux", repo, ::select)
            when (tab) {
                "Repositories" -> {
                    Action("Who am I? · IP and peer command") { request(listOf("device", "show"), "whoami", valid) }
                    Action("Choose shared folder") { folder.launch(null) }
                    Action("List remembered repositories") { request(listOf("repo", "list", "--porcelain"), "repos") }
                    runCatching { records(state["repos"] as? String ?: "", "repos") }.getOrDefault(emptyList()).forEach { (_, path) ->
                        Action(path) { select(path) }
                    }
                    key(repo) {
                        var device by rememberSaveable { mutableStateOf("") }
                        var mime by rememberSaveable { mutableStateOf("") }
                        var history by rememberSaveable { mutableStateOf("") }
                        var stage by rememberSaveable { mutableStateOf("") }
                        var git by rememberSaveable { mutableStateOf("") }
                        Text("Repository settings", style = MaterialTheme.typography.titleMedium)
                        Action("Show repository", valid) { request(listOf("repo", "show", repo), "show") }
                        Text("Leave fields blank to use defaults or preserve current settings.")
                        Field("Device name", device) { device = it }
                        Field("MIME patterns, comma-separated", mime) { mime = it }
                        Field("History (full, none, or e.g. 30d)", history) { history = it }
                        Field("Stage files (true or false)", stage) { stage = it }
                        Field("Separate Git directory", git) { git = it }
                        fun save(action: String) {
                            val args = mutableListOf("repo", action)
                            for ((flag, value) in listOf("--device" to device, "--mime" to mime,
                                "--history" to history, "--git-dir" to git)) {
                                if (value.isNotEmpty()) args.addAll(listOf(flag, value))
                            }
                            if (stage.isNotEmpty()) args.add("--stage=$stage")
                            request(args + repo, action)
                        }
                        val canSave = valid && stage in listOf("", "true", "false")
                        Action("Create repository", canSave) { save("create") }
                        Action("Update repository", canSave) { save("update") }
                        var confirmDelete by rememberSaveable { mutableStateOf(false) }
                        Action("Forget repository", valid) { confirmDelete = true }
                        if (confirmDelete) AlertDialog(
                            onDismissRequest = { confirmDelete = false },
                            title = { Text("Forget this repository?") },
                            text = { Text("Remove $repo from this device’s list and future worker runs. Your files and Git history stay on disk.") },
                            confirmButton = { TextButton(onClick = {
                                confirmDelete = false
                                request(listOf("repo", "delete", repo), "delete")
                            }) { Text("Forget") } },
                            dismissButton = { TextButton(onClick = { confirmDelete = false }) { Text("Cancel") } }
                        )

                    }
                    Action("Inspect a file") { inspect.launch(arrayOf("*/*")) }
                }
                "Peers" -> key(repo) {
                    var peer by rememberSaveable { mutableStateOf("") }
                    var target by rememberSaveable { mutableStateOf("") }
                    fun listPeers() { request(listOf("peer", "list", "--porcelain"), "peers", true) }
                    LaunchedEffect(repo, granted, state["peers:mutation"]) {
                        if (valid && granted) listPeers()
                    }
                    var address by rememberSaveable { mutableStateOf("") }
                    var port by rememberSaveable { mutableStateOf("") }
                    Field("Remote IP or user@host", address) { address = it }
                    Field("SSH port (optional, Termux usually 8022)", port) { port = it }
                    Action("Pair via SSH", (repo.isBlank() || valid) && address.isNotBlank() &&
                        (port.isBlank() || port.toIntOrNull() in 1..65535)) {
                        val args = mutableListOf("peer", "pair")
                        if (port.isNotBlank()) args.addAll(listOf("--port", port))
                        request(args + listOf("--", address.trim()), "pair", valid)
                    }
                    Action("List configured peers", valid) { listPeers() }
                    if (state["peers:repo"] == repo) {
                        val peers = records(state["peers"] as? String ?: "", "peers")
                        if (peers.isEmpty()) Text("No configured peers.")
                        peers.forEach { (name, address) ->
                            Action(name) { peer = name; target = address }
                        }
                    }
                    Field("Peer name", peer) { peer = it }
                    Field("Local path or SSH host:/worktree", target) { target = it }
                    for (action in listOf("create", "update")) {
                        Action(action.replaceFirstChar { it.uppercase() } + " peer",
                            valid && peer.isNotBlank() && target.isNotBlank()) {
                            request(listOf("peer", action, peer, target), "peer", true)
                        }
                    }
                    Action("Delete peer", valid && peer.isNotBlank()) {
                        request(listOf("peer", "delete", peer), "peer", true)
                    }
                    Text("Existing delivery jobs keep their destination. Manage them in Jobs.")
                }
                "Disk" -> {
                    Action("Status", valid) { request(listOf("repo", "show", repo), "status") }
                    Action("Integrate changes", valid) { request(listOf("repo", "sync"), "sync", true) }
                    Text("Resolve conflicts with Git in Termux, then retry integration.")
                    Action("Conflicts resolved · retry", valid) { request(listOf("repo", "sync"), "sync", true) }
                    Action("Prepare commit and review changes", valid) {
                        reviewId = request(listOf("repo", "changes", "--sync", "--porcelain"), "changes", true)
                    }
                    val reviewed = reviewMatches(reviewId, repo, state)
                    val changes = if (reviewed) records(state["changes"] as String, "changes") else emptyList()
                    if (reviewed) Text(if (changes.isEmpty()) "No deletions or restorations need confirmation."
                        else "Select the deletions and restorations to include.")
                    changes.forEachIndexed { index, item ->
                        Row {
                            Checkbox(index in selectedRows, { checked ->
                                selectedRows = if (checked) selectedRows + index
                                    else selectedRows.filter { it != index }.toIntArray()
                            })
                            Text((if (item.first == "missing") "Delete " else "Restore ") + item.second)
                        }
                    }
                    Action("Commit reviewed changes", valid && reviewed) {
                        if (!reviewMatches(reviewId, repo, prefs.all)) return@Action
                        val args = mutableListOf("repo", "commit")
                        for (index in selectedRows) {
                            val (kind, path) = changes[index]
                            args.addAll(listOf(if (kind == "missing") "--delete" else "--restore", path))
                        }
                        request(args, "commit", true)
                    }
                    Action("Transfer repository blobs", valid) { request(listOf("job", "enqueue"), "transfer", true) }
                }
                else -> {
                    Action("List delivery jobs", valid) { request(listOf("job", "list"), "jobs", true) }
                    var job by rememberSaveable(repo) { mutableStateOf("") }
                    Field("Job ID", job) { job = it }
                    listOf("pause", "resume", "cancel", "retry").forEach { op ->
                        Action(op.replaceFirstChar { it.uppercase() }, valid && job.isNotBlank()) {
                            request(listOf("job", op, job), op, true)
                        }
                    }
                    Action("Start worker for all repositories") { request(listOf("worker", "run"), "daemon") }
                    Action("Process this repository once", valid) { request(listOf("worker", "once"), "work", true) }
                }
            }
        }
    }
}
