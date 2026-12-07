package gitstore

/*
#include <git2.h>
*/
import "C"

// ChangedTracked classifies tracked files that differ from HEAD or the index.
// The caller already walks the worktree and knows which files are untracked.
func ChangedTracked(root string) (map[string]string, error) {
	out := map[string]string{}
	err := open(root, false, func(repo *C.git_repository) error {
		return readStatus(repo, C.GIT_STATUS_SHOW_INDEX_AND_WORKDIR, out)
	})
	return out, err
}

func readStatus(repo *C.git_repository, show C.git_status_show_t, out map[string]string) error {
	var options C.git_status_options
	if err := result("initialize status options", C.git_status_options_init(&options, C.GIT_STATUS_OPTIONS_VERSION)); err != nil {
		return err
	}
	options.show = show
	options.flags = C.GIT_STATUS_OPT_EXCLUDE_SUBMODULES
	var list *C.git_status_list
	if err := result("read worktree changes", C.git_status_list_new(&list, repo, &options)); err != nil {
		return err
	}
	defer C.git_status_list_free(list)
	for i, n := C.size_t(0), C.git_status_list_entrycount(list); i < n; i++ {
		entry := C.git_status_byindex(list, i)
		delta := entry.index_to_workdir
		if delta == nil {
			delta = entry.head_to_index
		}
		if delta == nil || delta.new_file.path == nil {
			continue
		}
		status := "modified"
		if entry.status&C.GIT_STATUS_INDEX_NEW != 0 {
			status = "added"
		}
		out[C.GoString(delta.new_file.path)] = status
	}
	return nil
}
