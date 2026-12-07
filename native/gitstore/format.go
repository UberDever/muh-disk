package gitstore

/*
#include <stdlib.h>
#include "gitstore.h"
*/
import "C"

import (
	"unsafe"

	"github.com/UberDever/muh-disk/native/internal/metadataformat"
)

//export muhGoCheckRecord
func muhGoCheckRecord(data unsafe.Pointer, n C.size_t) C.int {
	// validate_entry bounds registry blobs before calling into Go.
	if _, _, err := metadataformat.ParseRecord(unsafe.Slice((*byte)(data), int(n))); err != nil {
		message := C.CString(err.Error())
		defer C.free(unsafe.Pointer(message))
		C.git_error_set_str(C.GIT_ERROR_TREE, message)
		return -1
	}
	return 0
}
