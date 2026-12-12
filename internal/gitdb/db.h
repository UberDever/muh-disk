#include <git2.h>
#include <git2/odb_backend.h>
#include <stdlib.h>
int md_index(git_index **out, git_repository *r, git_commit *head);
int md_put(git_index *idx, git_repository *r, const char *path,
           const void *data, size_t size);
int md_commit(git_oid *id, git_repository *r, git_index *idx, const char *name,
              const char *msg, git_commit *a, git_commit *b);
int md_pack(git_buf *buf, git_repository *r, git_commit *c, git_commit *base);
int md_unpack(git_repository *r, const void *data, size_t n);
int md_conflicts(git_index *idx, int side);
