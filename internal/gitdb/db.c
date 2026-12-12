#include "db.h"
#include <string.h>

int md_index(git_index **out, git_repository *r, git_commit *head) {
  git_tree *tree = NULL;
  int rc = git_index_new(out);
  if (!rc && head)
    rc = git_commit_tree(&tree, head);
  if (!rc && tree)
    rc = git_index_read_tree(*out, tree);
  git_tree_free(tree);
  return rc;
}
int md_put(git_index *idx, git_repository *r, const char *path,
           const void *data, size_t size) {
  git_index_entry entry = {0};
  entry.path = path;
  entry.mode = GIT_FILEMODE_BLOB;
  int rc = git_blob_create_from_buffer(&entry.id, r, data, size);
  return rc ? rc : git_index_add(idx, &entry);
}
int md_commit(git_oid *id, git_repository *r, git_index *idx, const char *name,
              const char *msg, git_commit *a, git_commit *b) {
  git_oid tid;
  git_tree *tree = NULL;
  git_signature *sig = NULL;
  const git_commit *parents[] = {a, b};
  int rc = git_index_write_tree_to(&tid, idx, r);
  if (!rc)
    rc = git_tree_lookup(&tree, r, &tid);
  if (!rc)
    rc = git_signature_now(&sig, name, "replica@muh-disk.local");
  if (!rc)
    rc = git_commit_create(id, r, "HEAD", sig, sig, NULL, msg, tree,
                           (a != NULL) + (b != NULL), parents);
  git_signature_free(sig);
  git_tree_free(tree);
  return rc;
}
int md_pack(git_buf *buf, git_repository *r, git_commit *c, git_commit *base) {
  git_packbuilder *pb = NULL;
  git_revwalk *walk = NULL;
  int rc = git_packbuilder_new(&pb, r);
  if (!rc)
    rc = git_revwalk_new(&walk, r);
  if (!rc)
    rc = git_revwalk_push(walk, git_commit_id(c));
  if (!rc && base)
    rc = git_revwalk_hide(walk, git_commit_id(base));
  if (!rc)
    rc = git_packbuilder_insert_walk(pb, walk);
  if (!rc)
    rc = git_packbuilder_write_buf(buf, pb);
  git_packbuilder_free(pb);
  git_revwalk_free(walk);
  return rc;
}
int md_unpack(git_repository *r, const void *data, size_t n) {
  git_odb *db = NULL;
  git_odb_writepack *wp = NULL;
  git_indexer_progress progress = {0};
  int rc = git_repository_odb(&db, r);
  if (!rc)
    rc = git_odb_write_pack(&wp, db, NULL, NULL);
  if (!rc)
    rc = wp->append(wp, data, n, &progress);
  if (!rc)
    rc = wp->commit(wp, &progress);
  if (wp)
    wp->free(wp);
  git_odb_free(db);
  return rc;
}
// Restart the iterator after each removal because the index has changed.
int md_conflicts(git_index *idx, int side) {
  while (git_index_has_conflicts(idx)) {
    const git_index_entry *base = NULL, *ours = NULL, *theirs = NULL;
    git_index_conflict_iterator *it = NULL;
    int rc = git_index_conflict_iterator_new(&it, idx);
    if (!rc)
      rc = git_index_conflict_next(&base, &ours, &theirs, it);
    git_index_conflict_iterator_free(it);
    if (rc)
      return rc;
    const git_index_entry *chosen = side == 1 ? ours : theirs;
    const char *path = ours ? ours->path : theirs ? theirs->path : base->path;
    char *copy = strdup(path);
    if (!copy)
      return -1;
    git_index_entry entry = {0};
    if (chosen) {
      entry = *chosen;
      entry.path = copy;
      GIT_INDEX_ENTRY_STAGE_SET(&entry, 0);
    }
    rc = git_index_conflict_remove(idx, copy);
    if (!rc && chosen)
      rc = git_index_add(idx, &entry);
    free(copy);
    if (rc)
      return rc;
  }
  return 0;
}
