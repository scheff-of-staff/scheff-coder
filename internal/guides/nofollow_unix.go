//go:build unix

package guides

import "syscall"

// oNoFollow refuses a file swapped for a link between the check and the
// open.
const oNoFollow = syscall.O_NOFOLLOW
