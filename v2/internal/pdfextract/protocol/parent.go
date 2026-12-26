package protocol

import (
	"os"
	"runtime"
)

const ParentPipeEnv = "MW_PDF_PARENT_PIPE"

// WatchParent is called only by a helper process. Standalone invocations
// keep their ordinary stdin. The macOS client holds the other end of a pipe
// open without writing. EOF means its process has exited, even on SIGKILL.
func WatchParent() {
	if runtime.GOOS != "darwin" || os.Getenv(ParentPipeEnv) != "1" {
		return
	}
	go func() {
		var b [1]byte
		_, _ = os.Stdin.Read(b[:])
		os.Exit(1)
	}()
}
