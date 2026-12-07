#ifndef MUH_GITSTORE_H
#define MUH_GITSTORE_H
#include <git2.h>
#include <git2/sys/errors.h>
#include <git2/odb_backend.h>
#include <stdint.h>

int muh_start(void);
int muh_check_registry(git_repository *repo);
int muh_editable(git_repository *repo);
int muh_init(const char *root);
int muh_head_index(git_index **out, git_repository *repo);
int muh_commit_index(git_repository *repo, git_index *index, const char *message);
int muh_commit_index_expected(git_repository *repo, git_index *index, const char *message, const char *expected_head);
int muh_commit(git_repository *repo, const char *message);
int muh_export(git_repository *repo, uintptr_t writer);
int muh_append(git_odb_writepack *pack, const void *buf, size_t n, git_indexer_progress *stats);
int muh_finish(git_odb_writepack *pack, git_indexer_progress *stats);
void muh_free_pack(git_odb_writepack *pack);
int muh_head_commit(git_commit **commit, git_repository *repo);
int muh_fetch(git_repository *repo, const char *tracking, const char *hex);
int muh_integrate(git_repository *repo, const char *tracking, int choice);
int muh_project(git_repository *repo, git_commit *local, git_commit *remote, git_index *index);
int muh_history(git_repository *repo, const char *tracking, int rebase);
#endif
