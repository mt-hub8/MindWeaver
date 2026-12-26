package buildpins

import (
	"debug/macho"
	"fmt"
	"io"
	"os"
)

// CheckExecutable inspects the linker output before its digest can be recorded.
func CheckExecutable(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	return CheckMachO(file)
}

// CheckMachO also accepts a bounded in-memory copy from the packaging tests.
func CheckMachO(r io.ReaderAt) error {
	file, err := macho.NewFile(r)
	if err != nil {
		return err
	}
	defer file.Close()
	if file.Type != macho.TypeExec || file.Cpu != macho.CpuArm64 || file.Magic != macho.Magic64 {
		return fmt.Errorf("expected a 64-bit Apple silicon executable, got %s %s", file.Type, file.Cpu)
	}
	return nil
}
