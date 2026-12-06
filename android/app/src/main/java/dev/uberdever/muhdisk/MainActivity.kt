package dev.uberdever.muhdisk

import android.content.ActivityNotFoundException
import android.content.SharedPreferences
import android.content.Intent
import android.net.Uri
import android.content.pm.PackageManager
import android.os.Bundle
import android.os.Environment
import android.provider.DocumentsContract
import android.provider.Settings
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
import mobile.HelperDownload
import mobile.PairSession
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
    private var termuxLauncher by mutableStateOf<Intent?>(null)
    private var supportsCommands by mutableStateOf(false)
    private var granted by mutableStateOf(false)

    override fun onResume() {
        super.onResume()
        termuxLauncher = packageManager.getLaunchIntentForPackage("com.termux")
        supportsCommands = try {
            packageManager.getPermissionInfo(permission, 0).packageName == "com.termux"
        } catch (_: PackageManager.NameNotFoundException) {
            false
        }
        granted = checkSelfPermission(permission) == PackageManager.PERMISSION_GRANTED
    }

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
        var permissionSettings by rememberSaveable { mutableStateOf<String?>(null) }
        permissionSettings?.let { target ->
            val command = target == packageName
            AlertDialog(
                onDismissRequest = { permissionSettings = null },
                title = { Text(if (command) "Allow Termux commands" else "Share a folder with Termux") },
                text = { Text(if (command)
                    "In muh-disk app info, open Permissions → Additional permissions → Run commands in Termux environment and choose Allow. Then return here."
                    else "In Termux app info, open Permissions and select the storage or files permission. On GrapheneOS you can enable Storage Scopes and add your repository folder. Then return here.") },
                confirmButton = { TextButton(onClick = {
                    permissionSettings = null
                    try {
                        startActivity(Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS, Uri.fromParts("package", target, null)))
                    } catch (_: ActivityNotFoundException) {
                        message("Open Android Settings → Apps → " + (if (command) "muh-disk" else "Termux") + " → Permissions.")
                    }
                }) { Text(if (command) "Open muh-disk settings" else "Open Termux settings") } },
                dismissButton = { TextButton(onClick = { permissionSettings = null }) { Text("Cancel") } }
            )
        }
        val grant = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) {
            granted = it
            if (!it) permissionSettings = packageName
        }
        LaunchedEffect(granted, state["repos:mutation"], state["helperVersion"]) {
            if (granted && state["helperVersion"] == "0.2.7" && (!prefs.contains("repos") || state["repos:mutation"] != null)) request(listOf("repo", "list", "--porcelain"), "repos")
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
        var pairSession by remember { mutableStateOf<PairSession?>(null) }
        var pairHost by remember { mutableStateOf("") }
        var pairId by remember { mutableStateOf<String?>(null) }
        var download by remember { mutableStateOf<HelperDownload?>(null) }
        var installId by remember { mutableStateOf<String?>(null) }
        DisposableEffect(download) {
            val current = download
            onDispose { current?.close() }
        }
        LaunchedEffect(state["install:finished"], installId) {
            if (installId != null && state["install:finished"] == installId) download = null
        }
        LaunchedEffect(state["pair:finished"], pairId) {
            if (pairId != null && state["pair:finished"] == pairId) pairSession = null
        }
        pairSession?.let { PairDialog(it, pairHost) { it.close(); pairSession = null } }
        val settings = rememberLauncherForActivityResult(ActivityResultContracts.StartActivityForResult()) { result ->
            val uri = result.data?.data
            if (result.resultCode == RESULT_OK && uri != null) scope.launch {
                try {
                    withContext(Dispatchers.IO) { enableTermuxCommands(uri) }
                    message("Termux commands enabled. Tap Install Termux tools.")
                } catch (e: CancellationException) { throw e }
                catch (e: Exception) { message(e.message ?: "Could not read the selected settings file.") }
            }
        }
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
            val result = state["message"] as? String
            if (!result.isNullOrEmpty()) {
                SelectionContainer { Text(result, Modifier.heightIn(max = 220.dp).verticalScroll(rememberScrollState())) }
            }
            val launcher = termuxLauncher
            if (launcher == null || !supportsCommands) {
                Text(if (launcher == null) "Install Termux in the same Android profile as muh-disk. Open it once, then return here."
                    else "This Termux installation does not provide command access. Use a Termux build with RUN_COMMAND support.")
                Action("Get Termux") {
                    startActivity(Intent(Intent.ACTION_VIEW, Uri.parse("https://f-droid.org/packages/com.termux/")))
                }
            } else {
                Action("Open Termux") { startActivity(launcher) }
                if (granted) Text("Termux command access allowed.")
                else Action("Grant Termux command access") { grant.launch(permission) }
            }
            if (launcher != null && supportsCommands && state["helperVersion"] != "0.2.7") {
                Text("Open Termux once to finish its setup. To allow apps with Termux command permission to run commands, select its .termux/termux.properties file below.")
                Action("Enable Termux commands") { settings.launch(termuxSettingsPicker()) }
                Action("Install Termux tools", granted && download == null) {
                    scope.launch {
                        try {
                            val files = withContext(Dispatchers.IO) { helperDownload() }
                            download = files
                            installId = execute(listOf("-c", installTools, "install", files.url(), files.digest()),
                                "install", executable = "sh")
                            if (installId == null) download = null
                        } catch (e: CancellationException) { throw e }
                        catch (e: Exception) { download = null; message(e.message ?: "Installation failed.") }
                    }
                }
            }
            if (tab == "Repositories" && launcher != null) Action("Grant shared folder access") {
                permissionSettings = "com.termux"
            }
            Row(Modifier.horizontalScroll(rememberScrollState())) { listOf("Repositories", "Peers", "Disk", "Jobs").forEach { TextButton(onClick = { tab = it }) { Text(it) } } }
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
                        if (!granted) { message("Grant Termux command access first."); return@Action }
                        try {
                            val session = Mobile.newPairSession()
                            val selection = if (valid) listOf("--repo", repo) else emptyList()
                            pairId = execute(listOf("pair-dialog") + selection + args + listOf("--", address.trim()),
                                "pair", repo, session.ticket())
                            if (pairId != null) {
                                reviewId = null
                                pairHost = address.trim()
                                pairSession = session
                            } else session.close()
                        } catch (e: Exception) { message(e.message ?: "Could not open pairing.") }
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
                    Action("Sync now", valid) { request(listOf("sync-now"), "sync", true) }
                    Text("Sync exchanges committed changes and sends available media. Commit new files first.")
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
