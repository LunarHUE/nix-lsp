package eval

// #include <libproc.h>
import "C"

import "unsafe"

// residentBytes asks the kernel, since a build sandbox and a small PATH have no ps.
func residentBytes(pid int) int64 {
	var info C.struct_proc_taskinfo
	size := C.int(unsafe.Sizeof(info))
	if C.proc_pidinfo(C.int(pid), C.PROC_PIDTASKINFO, 0, unsafe.Pointer(&info), size) != size {
		return 0
	}
	return int64(info.pti_resident_size)
}
