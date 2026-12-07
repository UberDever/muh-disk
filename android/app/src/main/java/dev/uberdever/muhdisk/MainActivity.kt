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
import androidx.activity.compose.BackHandler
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
import mobile.HelperDownload
import mobile.PairSession
import mobile.Mobile

@Composable
private fun rememberedRecords(raw: String, purpose: String) = remember(raw, purpose) { records(raw, purpose) }

@Composable
internal fun Field(label: String, value: String, change: (String) -> Unit) {
    OutlinedTextField(value, change, label = { Text(label) }, modifier = Modifier.fillMaxWidth(), singleLine = true)
}

@Composable
internal fun Action(label: String, enabled: Boolean = true, run: () -> Unit) {
    OutlinedButton(onClick = run, enabled = enabled) { Text(label) }
}

private enum class Screen(val title: String) {
    Repositories("Repositories"), Create("New repository"), Setup("Device setup"),
    Overview(""), Peers("Peers"), Pair("Add peer"), Manual("Add a peer manually"),
    EditPeer("Edit peer"), Review("Review changes"), Jobs("Delivery jobs"), Settings("Repository settings")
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
        var screen by rememberSaveable { mutableStateOf(Screen.Repositories) }
        var repo by rememberSaveable { mutableStateOf("") }
        var pairParent by rememberSaveable { mutableStateOf(Screen.Overview) }
        var submittedPath by rememberSaveable { mutableStateOf("") }
        var draft by rememberSaveable { mutableStateOf("") }
        var editingPeer by rememberSaveable { mutableStateOf("") }
        var editingTarget by rememberSaveable { mutableStateOf("") }
        var pendingId by rememberSaveable { mutableStateOf<String?>(null) }
        var reviewId by rememberSaveable(repo) { mutableStateOf<String?>(null) }
        var selectedRows by rememberSaveable(repo, reviewId) { mutableStateOf(intArrayOf()) }
        val contextRepo = when (screen) {
            Screen.Repositories, Screen.Setup, Screen.Create -> ""
            else -> repo
        }
        fun message(text: String) {
            prefs.edit().putString("message:repo", contextRepo).putString("message", text).apply()
        }
        fun go(next: Screen) {
            pendingId = null
            if (next == Screen.Pair && screen != Screen.Manual) pairParent = screen
            screen = next
            prefs.edit().remove("message").apply()
        }
        fun back() {
            go(when (screen) {
                Screen.Pair -> pairParent
                Screen.EditPeer -> Screen.Peers
                Screen.Manual -> Screen.Pair
                Screen.Peers, Screen.Jobs, Screen.Settings, Screen.Review -> Screen.Overview
                else -> Screen.Repositories
            })
        }
        BackHandler(screen != Screen.Repositories) { back() }
        val mutation = when (screen) {
            Screen.Create -> "create"
            Screen.Settings -> "delete"
            Screen.Pair -> "pair"
            else -> "peer"
        }
        LaunchedEffect(pendingId, state["$mutation:finished"]) {
            if (pendingId != null && pendingId == state["$mutation:finished"]) {
                pendingId = null
                if (state["$mutation:success"] == true) {
                    when (screen) {
                        Screen.Create -> {
                            repo = submittedPath
                            go(Screen.Overview)
                        }
                        Screen.Settings -> go(Screen.Repositories)
                        Screen.Pair, Screen.Manual, Screen.EditPeer -> go(Screen.Peers)
                        else -> Unit
                    }
                }
            }
        }
        fun request(args: List<String>, purpose: String, local: Boolean = false, quiet: Boolean = false): String? {
            if (purpose in setOf("sync", "create", "update", "delete", "peer", "pair", "work", "commit")) reviewId = null
            return if (checkSelfPermission(permission) != PackageManager.PERMISSION_GRANTED) {
                granted = false
                message("Grant Termux command access first.")
                null
            } else {
                execute(if (local) listOf("--repo", repo) + args else args, purpose, if (purpose == "repos") "" else contextRepo, quiet = quiet)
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
            if (granted && (state["helperVersion"] == helperVersion || prefs.contains("repos") || state["repos:mutation"] != null))
                request(listOf("repo", "list", "--porcelain"), "repos", quiet = true)
        }
        val folder = rememberLauncherForActivityResult(ActivityResultContracts.OpenDocumentTree()) { uri ->
            if (uri != null) {
                val id = runCatching { DocumentsContract.getTreeDocumentId(uri) }.getOrNull().orEmpty()
                if (uri.authority == "com.android.externalstorage.documents" && id.startsWith("primary:")) {
                    draft = Environment.getExternalStorageDirectory().path + "/" + id.removePrefix("primary:")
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
        val ready = granted && (state["helperVersion"] == helperVersion || state.containsKey("repos"))
        val updateAvailable = state["helperVersion"] != null && state["helperVersion"] != helperVersion
        val scroll = key(screen, repo) { rememberScrollState() }
        Column(Modifier.fillMaxSize().safeDrawingPadding().verticalScroll(scroll).padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(8.dp)) {
            if (screen != Screen.Repositories) TextButton(onClick = { back() }) { Text("‹ Back") }
            Text(if (screen == Screen.Overview) repo.trimEnd('/').substringAfterLast('/').ifEmpty { repo } else screen.title,
                style = MaterialTheme.typography.headlineMedium)
            if (screen !in listOf(Screen.Repositories, Screen.Setup, Screen.Create)) Text(repo)
            val result = state["message"] as? String
            if (!result.isNullOrEmpty() && (state["message:repo"] as? String).orEmpty() == contextRepo) {
                SelectionContainer { Text(result, Modifier.heightIn(max = 220.dp).verticalScroll(rememberScrollState())) }
            }
            when (screen) {
                Screen.Setup -> {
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
                    if (launcher != null && supportsCommands) {
                        Text("Open Termux once to finish its setup. To allow apps with Termux command permission to run commands, select its .termux/termux.properties file below.")
                        Action("Enable Termux commands") { settings.launch(termuxSettingsPicker()) }
                        Action(if (updateAvailable) "Update Termux tools" else if (ready) "Reinstall Termux tools" else "Install Termux tools", granted && download == null) {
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
                    if (granted && !ready) Action("Use already installed tools") { request(listOf("repo", "list", "--porcelain"), "repos") }
                    if (ready) Action("Start worker for all repositories") { request(listOf("worker", "run"), "daemon") }
                    if (launcher != null) Action("Grant shared folder access") { permissionSettings = "com.termux" }
                    Action("Who am I? · IP and peer command", granted) { request(listOf("device", "show"), "whoami") }
                }
                Screen.Repositories -> {
                    if (updateAvailable) Action("Update Termux tools") { go(Screen.Setup) }
                    else if (!ready) Action("Set up Termux") { go(Screen.Setup) }
                    Button(onClick = {
                        draft = Environment.getExternalStorageDirectory()
                            .resolve(Environment.DIRECTORY_DOCUMENTS).resolve("muh-disk").path
                        go(Screen.Create)
                    }, enabled = ready) { Text("New repository") }
                    val repos = rememberedRecords(state["repos"] as? String ?: "", "repos")
                    if (repos.isEmpty() && state.containsKey("repos")) Text("No repositories on this device yet.")
                    repos.forEach { (_, path) ->
                        Action(path, ready) { repo = path; go(Screen.Overview) }
                    }
                    if (ready) Action("Refresh repositories") { request(listOf("repo", "list", "--porcelain"), "repos") }
                    if (ready && !updateAvailable) Action("Device setup") { go(Screen.Setup) }
                }
                Screen.Create -> RepositoryForm(true, draft, { draft = it }, { folder.launch(null) }, pendingId != null) {
                    submittedPath = it.last()
                    pendingId = request(it, "create")
                }
                Screen.Overview -> {
                    Button(onClick = { go(Screen.Pair) }) { Text("Add peer") }
                    Action("Sync now") { request(listOf("sync-now"), "sync", true) }
                    Action("Review and commit changes") {
                        go(Screen.Review)
                        reviewId = request(listOf("repo", "changes", "--sync", "--porcelain"), "changes", true)
                    }
                    Action("Peers") { go(Screen.Peers) }
                    Action("Delivery jobs") {
                        go(Screen.Jobs)
                        request(listOf("job", "list"), "jobs", true)
                    }
                    Action("Status") { request(listOf("repo", "show", repo), "status") }
                    Action("Repository settings") { go(Screen.Settings) }
                }
                Screen.Settings -> {
                    Text("Repository state is stored in the Git directory under muh-disk/.")
                    if (repo.startsWith("/storage/emulated/")) {
                        Text("For incoming SSH or standalone Git, you can trust this folder in Termux’s global Git settings.")
                        Action("Trust this folder in Termux Git") {
                            request(listOf("shared-git-trust", "enable"), "trust", true)
                        }
                        Action("Remove Git trust for this folder") {
                            request(listOf("shared-git-trust", "remove"), "trust", true)
                        }
                    }
                    RepositoryForm(false, repo, {}, {}, false) { request(it, "update") }
                    Action("Who am I? · IP and peer command") { request(listOf("device", "show"), "whoami", true) }
                    Text("Resolve Git conflicts in Termux before retrying integration.")
                    Action("Retry integration") { request(listOf("repo", "sync"), "sync", true) }
                    Action("Inspect a file") { inspect.launch(arrayOf("*/*")) }
                    var confirmDelete by rememberSaveable { mutableStateOf(false) }
                    Action("Forget repository", pendingId == null) { confirmDelete = true }
                    if (confirmDelete) AlertDialog(
                        onDismissRequest = { confirmDelete = false },
                        title = { Text("Forget this repository?") },
                        text = { Text("Remove $repo from this device’s list and future worker runs. Your files and Git history stay on disk.") },
                        confirmButton = { TextButton(onClick = {
                            confirmDelete = false
                            pendingId = request(listOf("repo", "delete", repo), "delete")
                        }) { Text("Forget") } },
                        dismissButton = { TextButton(onClick = { confirmDelete = false }) { Text("Cancel") } }
                    )

                }
                Screen.Peers -> {
                    fun listPeers() { request(listOf("peer", "list", "--porcelain"), "peers", true) }
                    LaunchedEffect(repo, granted, state["peers:mutation"]) { if (granted) listPeers() }
                    Button(onClick = { go(Screen.Pair) }) { Text("Add peer") }
                    if (state["peers:repo"] == repo) {
                        val peers = rememberedRecords(state["peers"] as? String ?: "", "peers")
                        if (peers.isEmpty()) Text("No peers for this repository yet.")
                        peers.forEach { (name, target) ->
                            Action(name) { editingPeer = name; editingTarget = target; go(Screen.EditPeer) }
                            Text(target)
                        }
                    }
                }
                Screen.Pair -> {
                    Text("Connect over SSH and choose a repository on the other device.")
                    var address by rememberSaveable { mutableStateOf("") }
                    var port by rememberSaveable { mutableStateOf("") }
                    Field("Remote IP or user@host", address) { address = it }
                    Field("SSH port (optional, Termux usually 8022)", port) { port = it }
                    Action("Pair via SSH", pairSession == null && address.isNotBlank() &&
                        (port.isBlank() || port.toIntOrNull() in 1..65535)) {
                        val args = mutableListOf("peer", "pair")
                        if (port.isNotBlank()) args.addAll(listOf("--port", port))
                        if (!granted) { message("Grant Termux command access first."); return@Action }
                        try {
                            val session = Mobile.newPairSession()
                            pairId = execute(listOf("pair-dialog", "--repo", repo) + args + listOf("--", address.trim()),
                                "pair", repo, session.ticket())
                            if (pairId != null) {
                                pendingId = pairId
                                reviewId = null
                                pairHost = address.trim()
                                pairSession = session
                            } else session.close()
                        } catch (e: Exception) { message(e.message ?: "Could not open pairing.") }
                    }
                    Action("Enter a known path manually") { go(Screen.Manual) }
                }
                Screen.Manual, Screen.EditPeer -> {
                    val editing = screen == Screen.EditPeer
                    var name by rememberSaveable { mutableStateOf(if (editing) editingPeer else "") }
                    var target by rememberSaveable { mutableStateOf(if (editing) editingTarget else "") }
                    Text("Save a local folder or SSH destination. For SSH, set up access first.")
                    if (editing) Text(name) else Field("Peer name", name) { name = it }
                    Field("Local path or user@host:/path", target) { target = it }
                    Action("Save peer", pendingId == null && name.isNotBlank() && target.isNotBlank()) {
                        pendingId = request(listOf("peer", if (editing) "update" else "create", name, target), "peer", true)
                    }
                    if (editing) {
                        Text("Existing delivery jobs keep their destination.")
                        Action("Remove peer", pendingId == null) {
                            pendingId = request(listOf("peer", "delete", name), "peer", true)
                        }
                    }
                }
                Screen.Review -> {
                    Action("Check changes") {
                        reviewId = request(listOf("repo", "changes", "--sync", "--porcelain"), "changes", true)
                    }
                    val reviewed = reviewMatches(reviewId, repo, state)
                    val changes = if (reviewed) rememberedRecords(state["changes"] as String, "changes") else emptyList()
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
                    Action("Commit reviewed changes", reviewed) {
                        if (!reviewMatches(reviewId, repo, prefs.all)) return@Action
                        val args = mutableListOf("repo", "commit")
                        for (index in selectedRows) {
                            val (kind, path) = changes[index]
                            args.addAll(listOf(if (kind == "missing") "--delete" else "--restore", path))
                        }
                        request(args, "commit", true)
                    }
                }
                Screen.Jobs -> {
                    Action("Refresh delivery jobs") { request(listOf("job", "list"), "jobs", true) }
                    var job by rememberSaveable(repo) { mutableStateOf("") }
                    Field("Job ID", job) { job = it }
                    listOf("pause", "resume", "cancel", "retry").forEach { op ->
                        Action(op.replaceFirstChar { it.uppercase() }, job.isNotBlank()) {
                            request(listOf("job", op, job), op, true)
                        }
                    }
                    Action("Process this repository once") { request(listOf("worker", "once"), "work", true) }
                }
            }
        }
    }
}
