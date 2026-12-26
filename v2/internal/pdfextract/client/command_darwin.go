package client

import (
	"os/exec"

	"github.com/mt-hub8/MindWeaver/v2/internal/pdfextract/protocol"
)

// The helper reads PDFs by path. Reserve stdin for the lifetime of the parent
// so a killed workspace cannot leave an unbounded parser running on its own.
func runCommand(command *exec.Cmd) error {
	owner, err := command.StdinPipe()
	if err != nil {
		return err
	}
	defer owner.Close()
	command.Env = append(command.Environ(), protocol.ParentPipeEnv+"=1")
	return command.Run()
}
