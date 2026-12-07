#include "gitstore.h"
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <strings.h>

int muh_start(void) {
    int result = git_libgit2_init();
    if (result < 0) return result;
#ifdef __ANDROID__
    /* Android shared storage belongs to a synthetic uid. Go opens only an
       explicitly enrolled worktree, without searching enclosing directories. */
    if ((result = git_libgit2_opts(GIT_OPT_SET_OWNER_VALIDATION, 0)) < 0)
        return result;
#endif
    return git_libgit2_opts(GIT_OPT_ENABLE_FSYNC_GITDIR, 1);
}

int muh_editable(git_repository *repo) {
    git_reference *ref = NULL;
    if (git_repository_state(repo) != GIT_REPOSITORY_STATE_NONE) {
        git_error_set(GIT_ERROR_REPOSITORY, "finish the current Git operation before syncing");
        return GIT_EUNMERGED;
    }
    int ret = git_reference_lookup(&ref, repo, "HEAD");
    if (ret < 0) return ret;
    const char *target = git_reference_symbolic_target(ref);
    if (!target || strncmp(target, "refs/heads/", 11)) {
        git_error_set(GIT_ERROR_REPOSITORY, "switch to a local branch before syncing");
        ret = -1;
    }
    git_reference_free(ref);
    return ret;
}

int muh_init(const char *root) {
    git_repository_init_options opts = GIT_REPOSITORY_INIT_OPTIONS_INIT;
    git_repository *repo = NULL;
    opts.flags = GIT_REPOSITORY_INIT_NO_REINIT | GIT_REPOSITORY_INIT_MKPATH;
    opts.initial_head = "main";
    int ret = git_repository_init_ext(&repo, root, &opts);
    git_repository_free(repo);
    return ret;
}

/* Return NULL for an unborn branch. All other lookup failures propagate. */
int muh_head_commit(git_commit **commit, git_repository *repo) {
    git_oid id;
    int ret = git_reference_name_to_id(&id, repo, "HEAD");
    if (ret == GIT_ENOTFOUND || ret == GIT_EUNBORNBRANCH) {
        git_error_clear();
        *commit = NULL;
        return 0;
    }
    return ret < 0 ? ret : git_commit_lookup(commit, repo, &id);
}

static int validate_registry(git_repository *repo, git_tree *tree);

static int new_commit(git_oid *id, git_repository *repo, const char *ref,
        git_tree *tree, const char *message, size_t parent_count,
        const git_commit **parents) {
    git_signature *sig = NULL;
    int ret = validate_registry(repo, tree);
    if (ret == 0) ret = git_signature_now(&sig, "muh-disk", "sync@muh-disk.local");
    if (ret == 0)
        ret = git_commit_create(id, repo, ref, sig, sig, NULL, message, tree,
            parent_count, parents);
    git_signature_free(sig);
    return ret;
}

int muh_head_index(git_index **out, git_repository *repo) {
    git_commit *head = NULL;
    git_tree *tree = NULL;
    git_index *index = NULL;
    int ret = git_index_new(&index);
    if (ret < 0 || (ret = muh_head_commit(&head, repo)) < 0) goto done;
    if (head && ((ret = git_commit_tree(&tree, head)) < 0 ||
            (ret = git_index_read_tree(index, tree)) < 0)) goto done;
    *out = index;
    index = NULL;
done:
    git_index_free(index);
    git_tree_free(tree);
    git_commit_free(head);
    return ret;
}

int muh_commit_index(git_repository *repo, git_index *index, const char *message) {
    git_commit *parent = NULL;
    git_tree *tree = NULL;
    git_oid id;
    int ret = git_index_write_tree_to(&id, index, repo);
    if (ret < 0 || (ret = muh_head_commit(&parent, repo)) < 0) goto done;
    if (parent && git_oid_equal(&id, git_commit_tree_id(parent))) goto done;
    if ((ret = git_tree_lookup(&tree, repo, &id)) < 0) goto done;
    const git_commit *parents[] = { parent };
    ret = new_commit(&id, repo, "HEAD", tree, message, parent ? 1 : 0, parents);
done:
    git_tree_free(tree);
    git_commit_free(parent);
    return ret;
}

/* Keep HEAD's symbolic target and the branch tip stable through publication.
   The expected value belongs to the HEAD tree used to build the private index. */
int muh_commit_index_expected(git_repository *repo, git_index *index,
        const char *message, const char *expected_head) {
    git_transaction *head_lock = NULL, *txn = NULL;
    git_reference *head = NULL, *ref = NULL;
    git_commit *parent = NULL;
    git_tree *tree = NULL;
    git_oid expected, id;
    const git_oid *current = NULL;
    int ret;
    if (!expected_head || (*expected_head && (strlen(expected_head) != GIT_OID_SHA1_HEXSIZE ||
            git_oid_fromstr(&expected, expected_head) < 0))) {
        git_error_set(GIT_ERROR_REFERENCE, "invalid expected HEAD commit");
        return GIT_EINVALIDSPEC;
    }
    if ((ret = git_transaction_new(&head_lock, repo)) < 0 ||
            (ret = git_transaction_lock_ref(head_lock, "HEAD")) < 0 ||
            (ret = git_reference_lookup(&head, repo, "HEAD")) < 0) goto done;
    const char *branch = git_reference_symbolic_target(head);
    if (!branch || strncmp(branch, "refs/heads/", 11)) {
        git_error_set(GIT_ERROR_REFERENCE, "HEAD no longer points to a local branch");
        ret = GIT_EMODIFIED;
        goto done;
    }
    if ((ret = git_transaction_new(&txn, repo)) < 0 ||
            (ret = git_transaction_lock_ref(txn, branch)) < 0) goto done;
    ret = git_reference_lookup(&ref, repo, branch);
    if (ret == 0) current = git_reference_target(ref);
    else if (ret != GIT_ENOTFOUND) goto done;
    if ((ref && !current) || (current && (!*expected_head || !git_oid_equal(current, &expected))) ||
            (!current && *expected_head)) {
        git_error_set(GIT_ERROR_REFERENCE, "branch changed while preparing additions; retry sync");
        ret = GIT_EMODIFIED;
        goto done;
    }
    if (current && (ret = git_commit_lookup(&parent, repo, current)) < 0) goto done;
    if ((ret = git_index_write_tree_to(&id, index, repo)) < 0 ||
            (parent && git_oid_equal(&id, git_commit_tree_id(parent))) ||
            (ret = git_tree_lookup(&tree, repo, &id)) < 0) goto done;
    const git_commit *parents[] = { parent };
    if ((ret = new_commit(&id, repo, NULL, tree, message, parent ? 1 : 0, parents)) < 0 ||
            (ret = git_transaction_set_target(txn, branch, &id, NULL, message)) < 0) goto done;
    ret = git_transaction_commit(txn);
done:
    git_tree_free(tree);
    git_commit_free(parent);
    git_reference_free(ref);
    git_reference_free(head);
    git_transaction_free(txn);
    git_transaction_free(head_lock);
    return ret;
}

int muh_commit(git_repository *repo, const char *message) {
    git_index *index = NULL;
    int ret = git_repository_index(&index, repo);
    if (ret == 0) ret = muh_commit_index(repo, index, message);
    git_index_free(index);
    return ret;
}

extern int muhGoWrite(uintptr_t, void *, size_t);
static int write_chunk(void *buf, size_t n, void *writer) {
    return muhGoWrite((uintptr_t)writer, buf, n);
}

int muh_export(git_repository *repo, uintptr_t writer) {
    git_packbuilder *pack = NULL;
    git_revwalk *walk = NULL;
    int ret = muh_check_registry(repo);
    if (ret < 0) return ret;
    ret = git_packbuilder_new(&pack, repo);
    if (ret < 0 || (ret = git_revwalk_new(&walk, repo)) < 0 ||
            (ret = git_revwalk_push_head(walk)) < 0 ||
            (ret = git_packbuilder_insert_walk(pack, walk)) < 0) goto done;
    ret = git_packbuilder_foreach(pack, write_chunk, (void *)writer);
done:
    git_revwalk_free(walk);
    git_packbuilder_free(pack);
    return ret;
}

int muh_append(git_odb_writepack *pack, const void *buf, size_t n, git_indexer_progress *stats) {
    return pack->append(pack, buf, n, stats);
}
int muh_finish(git_odb_writepack *pack, git_indexer_progress *stats) {
    return pack->commit(pack, stats);
}
void muh_free_pack(git_odb_writepack *pack) {
    pack->free(pack);
}

/* The peers exchange regular files and directory trees. Never materialize
   symlinks, gitlinks, special paths, or unknown private state on receipt. */
extern int muhGoCheckRecord(void *, size_t);
static int validate_entry(const char *root, const git_tree_entry *entry, void *payload) {
    const char *name = git_tree_entry_name(entry);
    git_filemode_t mode = git_tree_entry_filemode_raw(entry);
    if (!name || !*name || !strcmp(name, ".") || !strcmp(name, "..") ||
            !strcasecmp(name, ".git") || strchr(name, '/') || strchr(name, '\\') ||
            (mode != GIT_FILEMODE_TREE && mode != GIT_FILEMODE_BLOB &&
             mode != GIT_FILEMODE_BLOB_EXECUTABLE))
        goto invalid;
    if (!*root && !strcasecmp(name, ".muh-disk") &&
            (strcmp(name, ".muh-disk") || mode != GIT_FILEMODE_TREE)) goto invalid;
    if (!strcmp(root, ".muh-disk/") &&
            (mode != GIT_FILEMODE_TREE || (strcmp(name, "blobs") &&
             strcmp(name, "receipts") && strcmp(name, "deleted")))) goto invalid;
    if (!strncmp(root, ".muh-disk/", 10) && strcmp(root, ".muh-disk/")) {
        git_object_t type;
        size_t size;
        if (mode != GIT_FILEMODE_BLOB) goto invalid;
        if (git_odb_read_header(&size, &type, (git_odb *)payload, git_tree_entry_id(entry)) < 0) return -1;
        if (size > 32*1024 || type != GIT_OBJECT_BLOB) goto invalid;
        git_odb_object *blob = NULL;
        int ret = git_odb_read(&blob, (git_odb *)payload, git_tree_entry_id(entry));
        if (ret == 0) ret = muhGoCheckRecord((void *)git_odb_object_data(blob), size);
        git_odb_object_free(blob);
        if (ret < 0) return ret;
    }
    return 0;
invalid:
    git_error_set(GIT_ERROR_TREE, "unsupported entry in peer tree: %s%s", root, name);
    return -1;
}

/* Local format checks skip user file trees. Peer checkout also validates the
   full tree layout, using the same metadata record check. */
static int registry_entry(const char *root, const git_tree_entry *entry, void *db) {
    if (!*root && strcasecmp(git_tree_entry_name(entry), ".muh-disk")) return 1;
    return validate_entry(root, entry, db);
}

static int validate_registry(git_repository *repo, git_tree *tree) {
    git_odb *db = NULL;
    int ret = git_repository_odb(&db, repo);
    if (ret == 0) ret = git_tree_walk(tree, GIT_TREEWALK_PRE, registry_entry, db);
    git_odb_free(db);
    return ret;
}

int muh_check_registry(git_repository *repo) {
    git_commit *head = NULL;
    git_tree *tree = NULL;
    int ret = muh_head_commit(&head, repo);
    if (ret == 0 && head && (ret = git_commit_tree(&tree, head)) == 0)
        ret = validate_registry(repo, tree);
    git_tree_free(tree);
    git_commit_free(head);
    return ret;
}

static int validate_commit(git_repository *repo, git_commit *commit) {
    git_odb *db = NULL;
    git_tree *tree = NULL;
    int ret = git_commit_tree(&tree, commit);
    if (ret == 0 && (ret = git_repository_odb(&db, repo)) == 0)
        ret = git_tree_walk(tree, GIT_TREEWALK_PRE, validate_entry, db);
    git_odb_free(db);
    git_tree_free(tree);
    return ret;
}

static int select_conflicts(git_index *index, int choice) {
    while (git_index_has_conflicts(index)) {
        git_index_conflict_iterator *iter = NULL;
        const git_index_entry *base, *ours, *theirs;
        int ret = git_index_conflict_iterator_new(&iter, index);
        if (ret == 0) ret = git_index_conflict_next(&base, &ours, &theirs, iter);
        git_index_conflict_iterator_free(iter);
        if (ret != 0) return ret;
        const char *path = ours ? ours->path : theirs ? theirs->path : base->path;
        if (!choice) {
            git_error_set(GIT_ERROR_MERGE, "both devices changed %s; select a conflict resolution", path);
            return GIT_ECONFLICT;
        }
        const git_index_entry *selected = choice == 1 ? ours : theirs;
        if (!selected) {
            if ((ret = git_index_conflict_remove(index, path)) < 0) return ret;
        } else {
            git_index_entry copy = *selected;
            GIT_INDEX_ENTRY_STAGE_SET(&copy, 0);
            /* git_index_add duplicates the entry before removing stale stages. */
            if ((ret = git_index_add(index, &copy)) < 0) return ret;
            ret = git_index_conflict_remove(index, copy.path);
            if (ret < 0 && ret != GIT_ENOTFOUND) return ret;
        }
    }
    return 0;
}

static int merged_tip(git_commit **out, git_repository *repo, git_commit *local,
        git_commit *remote, int choice) {
    git_index *merged = NULL;
    git_tree *tree = NULL;
    git_oid id;
    git_merge_options opts = GIT_MERGE_OPTIONS_INIT;
    /* Use path identity for the registry and its immutable receipts. */
    opts.flags &= ~GIT_MERGE_FIND_RENAMES;
    int ret = git_merge_commits(&merged, repo, local, remote, &opts);
    if (ret < 0 || (ret = select_conflicts(merged, choice)) < 0 ||
            (ret = git_index_write_tree_to(&id, merged, repo)) < 0 ||
            (ret = git_tree_lookup(&tree, repo, &id)) < 0) goto done;
    const git_commit *parents[] = { local, remote };
    if ((ret = new_commit(&id, repo, NULL, tree, "Integrate peer changes", 2, parents)) == 0)
        ret = git_commit_lookup(out, repo, &id);
done:
    git_tree_free(tree);
    git_index_free(merged);
    return ret;
}

/* A SAFE checkout tests worktree contents. A user may stage a change and
   then edit their worktree back to HEAD. Protect that staged version too. */
static int index_matches(const git_index_entry *entry, const git_diff_file *file) {
    if (!entry) return file->mode == 0;
    return entry->mode == file->mode && git_oid_equal(&entry->id, &file->id);
}

extern int muhGoCheckWorktree(git_repository *, git_tree *, git_diff *, git_diff *, git_index *, int);

static int protect_staged(git_index **baseline, git_repository *repo,
        const git_commit *local, git_commit *next, int resolving) {
    git_index *index = NULL;
    git_tree *before = NULL, *after = NULL;
    git_diff *diff = NULL, *pending = NULL;
    int ret = git_repository_index(&index, repo);
    if (ret < 0 || (local && (ret = git_commit_tree(&before, local)) < 0) ||
            (ret = git_commit_tree(&after, next)) < 0 ||
            (ret = git_diff_tree_to_tree(&diff, repo, before, after, NULL)) < 0 ||
            (ret = git_diff_tree_to_index(&pending, repo, before, index, NULL)) < 0 ||
            (ret = muhGoCheckWorktree(repo, after, diff, pending, index, resolving)) < 0)
        goto done;
    if (git_index_has_conflicts(index)) {
        git_error_set(GIT_ERROR_INDEX, "resolve the existing index conflict before syncing");
        ret = GIT_ECONFLICT;
        goto done;
    }
    for (size_t i = 0; i < git_diff_num_deltas(diff); i++) {
        const git_diff_delta *d = git_diff_get_delta(diff, i);
        const char *path = d->new_file.path;
        const git_index_entry *entry = git_index_get_bypath(index, path, 0);
        if (index_matches(entry, &d->old_file) || index_matches(entry, &d->new_file)) continue;
        if (!resolving) {
            git_error_set(GIT_ERROR_CHECKOUT, "incoming change overlaps staged file %s", path);
            ret = GIT_ECONFLICT;
            goto done;
        }
        /* Only the reviewed paths involved in this resolution enter its
           local parent. Independent stages remain queued in the real index. */
        if (!*baseline && (ret = muh_head_index(baseline, repo)) < 0) goto done;
        ret = entry ? git_index_add(*baseline, entry) : git_index_remove_bypath(*baseline, path);
        if (ret < 0) goto done;
    }
done:
    git_diff_free(pending);
    git_diff_free(diff);
    git_tree_free(after);
    git_tree_free(before);
    git_index_free(index);
    return ret;
}

static int merge_reviewed(git_commit **out, git_repository *repo, git_index *index,
        git_commit *local, git_commit *remote, int choice) {
    git_tree *tree = NULL;
    git_oid id;
    git_commit *reviewed = NULL;
    const git_commit *parents[] = {local};
    int ret = git_index_write_tree_to(&id, index, repo);
    if (ret < 0 || (ret = git_tree_lookup(&tree, repo, &id)) < 0 ||
            (ret = new_commit(&id, repo, NULL, tree, "Preserve reviewed conflict changes",
                local ? 1 : 0, parents)) < 0 ||
            (ret = git_commit_lookup(&reviewed, repo, &id)) < 0) goto done;
    ret = merged_tip(out, repo, reviewed, remote, choice);
done:
    git_commit_free(reviewed);
    git_tree_free(tree);
    return ret;
}

static int checkout_conflict(git_checkout_notify_t reason, const char *path,
        const git_diff_file *baseline, const git_diff_file *target,
        const git_diff_file *workdir, void *payload) {
    char **first = (char **)payload;
    if (!*first && path) *first = strdup(path);
    return 0;
}

/* An incoming ordinary Git file may already be present as a delivered
   payload. Treat an exact match as unchanged during checkout, then adopt
   its target entry in the same index write as the other checkout changes. */
extern int muhGoMatchingFile(git_repository *, const git_diff_file *, int);
extern int muhGoHasPointer(git_repository *, git_tree *, const char *);
static int checkout_index_changes(git_index *matches, git_index *untrack, git_repository *repo,
        git_commit *local, git_commit *next, git_index *index) {
    git_tree *before = NULL, *after = NULL;
    git_diff *diff = NULL;
    int ret = 0;
    if ((local && (ret = git_commit_tree(&before, local)) < 0) ||
            (ret = git_commit_tree(&after, next)) < 0 ||
            (ret = git_diff_tree_to_tree(&diff, repo, before, after, NULL)) < 0)
        goto done;
    for (size_t i = 0; i < git_diff_num_deltas(diff); i++) {
        const git_diff_delta *d = git_diff_get_delta(diff, i);
        const git_diff_file *f = &d->new_file;
        git_index *entries = matches;
        if (!strncmp(f->path, ".muh-disk/", 10)) continue;
        if (d->status == GIT_DELTA_DELETED) {
            ret = muhGoHasPointer(repo, after, f->path);
            if (ret < 0) break;
            if (!ret) continue;
            entries = untrack;
            f = &d->old_file;
        } else {
            if (d->status != GIT_DELTA_ADDED && d->status != GIT_DELTA_MODIFIED) continue;
            const git_index_entry *entry = git_index_get_bypath(index, f->path, 0);
            if ((!index_matches(entry, &d->old_file) && !index_matches(entry, f)) ||
                    !muhGoMatchingFile(repo, f, git_index_caps(index))) continue;
        }
        git_index_entry entry = {0};
        entry.path = f->path;
        entry.id = f->id;
        entry.mode = f->mode;
        if ((ret = git_index_add(entries, &entry)) < 0) break;
    }
done:
    git_diff_free(diff);
    git_tree_free(after);
    git_tree_free(before);
    return ret;
}

static int apply_index_changes(git_index *to, git_index *from, git_index *untrack) {
    for (size_t i = 0; i < git_index_entrycount(untrack); i++) {
        int ret = git_index_remove_bypath(to, git_index_get_byindex(untrack, i)->path);
        if (ret < 0 && ret != GIT_ENOTFOUND) return ret;
    }
    for (size_t i = 0; i < git_index_entrycount(from); i++) {
        int ret = git_index_add(to, git_index_get_byindex(from, i));
        if (ret < 0) return ret;
    }
    return 0;
}

/* Lock the checked-out branch across checkout and ref update. SAFE checkout
   protects unrelated staged/unstaged files, including ignored media. */
static int checkout_commit(git_repository *repo, git_commit *local, git_commit *next,
        git_commit *remote, int choice) {
    char *conflict_path = NULL;
    git_reference *head = NULL;
    git_transaction *txn = NULL;
    git_commit *current = NULL, *resolved = NULL;
    git_index *baseline = NULL, *matches = NULL, *untrack = NULL, *index = NULL;
    int adjust_index = 0;
    git_checkout_options opts = GIT_CHECKOUT_OPTIONS_INIT;
    opts.checkout_strategy = GIT_CHECKOUT_SAFE | GIT_CHECKOUT_DONT_OVERWRITE_IGNORED;
    opts.notify_flags = GIT_CHECKOUT_NOTIFY_CONFLICT;
    opts.notify_cb = checkout_conflict;
    opts.notify_payload = &conflict_path;
    int ret = git_reference_lookup(&head, repo, "HEAD");
    if (ret < 0) goto done;
    const char *branch = git_reference_symbolic_target(head);
    if (!branch || strncmp(branch, "refs/heads/", 11)) {
        git_error_set(GIT_ERROR_REPOSITORY, "switch to a local branch before synchronizing");
        ret = -1;
        goto done;
    }
    if ((ret = git_transaction_new(&txn, repo)) < 0 ||
            (ret = git_transaction_lock_ref(txn, branch)) < 0 ||
            (ret = muh_head_commit(&current, repo)) < 0) goto done;
    if (((local == NULL) != (current == NULL)) || (local && git_oid_cmp(git_commit_id(local), git_commit_id(current)))) {
        git_error_set(GIT_ERROR_REFERENCE, "local branch changed; retry sync");
        ret = GIT_EMODIFIED;
        goto done;
    }
    if ((ret = protect_staged(&baseline, repo, local, next, choice)) < 0) goto done;
    if (baseline) {
        if ((ret = merge_reviewed(&resolved, repo, baseline, local, remote, choice)) < 0) goto done;
        next = resolved;
    }
    if ((ret = validate_commit(repo, next)) < 0 ||
            (ret = git_repository_index(&index, repo)) < 0 ||
            (ret = git_index_new(&matches)) < 0 ||
            (ret = git_index_new(&untrack)) < 0 ||
            (ret = checkout_index_changes(matches, untrack, repo, local, next, index)) < 0) goto done;
    adjust_index = git_index_entrycount(matches) || git_index_entrycount(untrack);
    if (adjust_index) {
        if ((!baseline && (ret = muh_head_index(&baseline, repo)) < 0) ||
                (ret = apply_index_changes(baseline, matches, untrack)) < 0) goto done;
        opts.checkout_strategy |= GIT_CHECKOUT_DONT_WRITE_INDEX;
    }
    opts.baseline_index = baseline;
    if ((ret = git_transaction_set_target(txn, branch, git_commit_id(next), NULL, "muh-disk integrate")) < 0 ||
            (ret = git_checkout_tree(repo, (git_object *)next, &opts)) < 0) goto done;
    if (adjust_index &&
            ((ret = apply_index_changes(index, matches, untrack)) < 0 || (ret = git_index_write(index)) < 0)) goto done;
    ret = git_transaction_commit(txn);
done:
    git_index_free(index);
    git_index_free(matches);
    git_index_free(untrack);
    if (ret == GIT_ECONFLICT && conflict_path)
        git_error_set(GIT_ERROR_CHECKOUT, "incoming change overlaps worktree path %s", conflict_path);
    free(conflict_path);
    git_index_free(baseline);
    git_commit_free(resolved);
    git_commit_free(current);
    git_transaction_free(txn);
    git_reference_free(head);
    return ret;
}

int muh_fetch(git_repository *repo, const char *tracking, const char *hex) {
    git_reference *ref = NULL;
    git_commit *remote = NULL;
    git_oid id;
    int ret = git_oid_fromstr(&id, hex);
    if (ret == 0 && (ret = git_commit_lookup(&remote, repo, &id)) == 0 &&
            (ret = validate_commit(repo, remote)) == 0)
        ret = git_reference_create(&ref, repo, tracking, &id, 1, "muh-disk fetch");
    git_reference_free(ref);
    git_commit_free(remote);
    return ret;
}

/* Commit only the projected additions against the local branch. Later manual
   integration must still see the complete peer branch as unmerged. */
int muh_project(git_repository *repo, git_commit *local, git_commit *remote, git_index *index) {
    git_tree *tree = NULL;
    git_commit *projected = NULL;
    const git_commit *parents[] = {local};
    git_oid id;
    int ret = git_index_write_tree_to(&id, index, repo);
    if (ret == 0 && (ret = git_tree_lookup(&tree, repo, &id)) == 0 &&
            (ret = new_commit(&id, repo, NULL, tree, "Integrate peer additions",
                local ? 1 : 0, parents)) == 0 &&
            (ret = git_commit_lookup(&projected, repo, &id)) == 0)
        ret = checkout_commit(repo, local, projected, remote, 0);
    git_commit_free(projected);
    git_tree_free(tree);
    return ret;
}

int muh_integrate(git_repository *repo, const char *tracking, int choice) {
    git_commit *remote = NULL, *local = NULL, *merged = NULL;
    git_oid id;
    int ret = git_reference_name_to_id(&id, repo, tracking);
    if (ret < 0 || (ret = git_commit_lookup(&remote, repo, &id)) < 0 ||
            (ret = validate_commit(repo, remote)) < 0) goto done;
    if ((ret = muh_head_commit(&local, repo)) < 0) goto done;
    if (local) {
        if (git_oid_equal(git_commit_id(local), &id)) goto done;
        ret = git_graph_descendant_of(repo, git_commit_id(local), &id);
        if (ret != 0) { if (ret > 0) ret = 0; goto done; }
        ret = git_graph_descendant_of(repo, &id, git_commit_id(local));
        if (ret < 0) goto done;
        if (ret == 0 && (ret = merged_tip(&merged, repo, local, remote, choice)) < 0)
            goto done;
    }
    ret = checkout_commit(repo, local, merged ? merged : remote, remote, choice);
done:
    git_commit_free(merged);
    git_commit_free(local);
    git_commit_free(remote);
    return ret;
}

/* Untracked media are ordinary in this application. A safe checkout below
   still rejects a target that collides with any untracked or ignored file. */
static int clean_tracked(git_repository *repo) {
    git_status_options opts = GIT_STATUS_OPTIONS_INIT;
    git_status_list *status = NULL;
    opts.flags = 0;
    int ret = git_status_list_new(&status, repo, &opts);
    if (ret == 0 && git_status_list_entrycount(status) != 0) {
        git_error_set(GIT_ERROR_CHECKOUT, "commit or restore staged and tracked worktree changes first");
        ret = GIT_ECONFLICT;
    }
    git_status_list_free(status);
    return ret;
}

/* The prototype implements ordinary linear rebases. Preserve merges rather
   than silently flattening local merge topology or its conflict resolutions. */
static int linear_commits(git_repository *repo, const git_oid *local, const git_oid *peer) {
    git_revwalk *walk = NULL;
    git_oid next;
    int ret = git_revwalk_new(&walk, repo);
    if (ret < 0 || (ret = git_revwalk_hide(walk, peer)) < 0 ||
            (ret = git_revwalk_push(walk, local)) < 0) goto done;
    while ((ret = git_revwalk_next(&next, walk)) == 0) {
        git_commit *commit = NULL;
        if ((ret = git_commit_lookup(&commit, repo, &next)) < 0) goto done;
        size_t parents = git_commit_parentcount(commit);
        git_commit_free(commit);
        if (parents > 1) {
            git_error_set(GIT_ERROR_REBASE, "local history includes a merge; use ordinary sync to preserve it");
            ret = -1;
            goto done;
        }
    }
    if (ret == GIT_ITEROVER) ret = 0;
done:
    git_revwalk_free(walk);
    return ret;
}

static int replay(git_commit **out, git_repository *repo, git_commit *local, git_commit *peer) {
    git_annotated_commit *branch = NULL, *upstream = NULL;
    git_rebase_options opts = GIT_REBASE_OPTIONS_INIT;
    opts.inmemory = 1;
    git_rebase *rebase = NULL;
    git_rebase_operation *op;
    git_signature *sig = NULL;
    git_oid id = *git_commit_id(peer);
    int ret = linear_commits(repo, git_commit_id(local), &id);
    if (ret < 0 || (ret = git_annotated_commit_lookup(&branch, repo, git_commit_id(local))) < 0 ||
            (ret = git_annotated_commit_lookup(&upstream, repo, &id)) < 0 ||
            (ret = git_rebase_init(&rebase, repo, branch, upstream, NULL, &opts)) < 0 ||
            (ret = git_signature_now(&sig, "muh-disk", "sync@muh-disk.local")) < 0) goto done;
    while ((ret = git_rebase_next(&op, rebase)) == 0) {
        git_oid picked;
        ret = git_rebase_commit(&picked, rebase, NULL, sig, NULL, NULL);
        if (ret == GIT_EAPPLIED) continue;
        if (ret == GIT_EUNMERGED) {
            char hex[GIT_OID_SHA1_HEXSIZE + 1];
            git_oid_tostr(hex, sizeof(hex), &op->id);
            git_error_set(GIT_ERROR_REBASE, "could not replay %s due to a conflict; original branch preserved", hex);
            ret = GIT_ECONFLICT;
        }
        if (ret < 0) goto done;
        id = picked;
    }
    if (ret == GIT_ITEROVER && (ret = git_rebase_finish(rebase, sig)) == 0)
        ret = git_commit_lookup(out, repo, &id);
done:
    git_signature_free(sig);
    git_rebase_free(rebase);
    git_annotated_commit_free(upstream);
    git_annotated_commit_free(branch);
    return ret;
}

static int backup_tip(git_repository *repo, const git_oid *id) {
    char hex[GIT_OID_SHA1_HEXSIZE + 1];
    char refname[96];
    git_reference *ref = NULL;
    git_oid_tostr(hex, sizeof(hex), id);
    snprintf(refname, sizeof(refname), "refs/muh-disk/recovery/%s", hex);
    int ret = git_reference_create(&ref, repo, refname, id, 0, "muh-disk history recovery");
    if (ret == GIT_EEXISTS) {
        git_oid previous;
        ret = git_reference_name_to_id(&previous, repo, refname);
        if (ret == 0 && !git_oid_equal(&previous, id)) {
            git_error_set(GIT_ERROR_REFERENCE, "recovery ref %s has an unexpected target", refname);
            ret = -1;
        }
    }
    git_reference_free(ref);
    return ret;
}

int muh_history(git_repository *repo, const char *tracking, int rebase) {
    git_commit *local = NULL, *peer = NULL, *rebased = NULL;
    git_oid id;
    int ret = git_reference_name_to_id(&id, repo, tracking);
    if (ret < 0 || (ret = git_commit_lookup(&peer, repo, &id)) < 0 ||
            (ret = validate_commit(repo, peer)) < 0 ||
            (ret = muh_head_commit(&local, repo)) < 0 || (ret = clean_tracked(repo)) < 0) goto done;
    if (local) {
        if (git_oid_equal(git_commit_id(local), &id)) goto done;
        if (rebase) {
            ret = git_graph_descendant_of(repo, git_commit_id(local), &id);
            if (ret != 0) { if (ret > 0) ret = 0; goto done; }
            ret = git_graph_descendant_of(repo, &id, git_commit_id(local));
            if (ret < 0 || (ret == 0 && (ret = replay(&rebased, repo, local, peer)) < 0))
                goto done;
        }
        if ((ret = backup_tip(repo, git_commit_id(local))) < 0) goto done;
    }
    ret = checkout_commit(repo, local, rebased ? rebased : peer, peer, 0);
done:
    git_commit_free(rebased);
    git_commit_free(local);
    git_commit_free(peer);
    return ret;
}
