//go:build refreshfixtures

package supplychain

import (
	"os"
	"path/filepath"
	"testing"
)

// Refresh only the build identities in the reviewed test inventory. Evidence,
// release blockers, licensing decisions and distribution metadata stay frozen.
func TestRefreshSupplyChainFixtures(t *testing.T) {
	root := moduleRoot(t)
	inventory := reviewedInventory(t, root)
	inventory.Source.ProductionSourceUnionSHA256 = qualificationSourceUnion
	for i := range inventory.Artifacts {
		artifact := &inventory.Artifacts[i]
		for _, contract := range artifactContracts {
			if contract.name == artifact.Name {
				artifact.Size, artifact.SHA256 = contract.size, contract.sha256
				break
			}
		}
	}
	documents, err := renderSupplyChainDocuments(inventory)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateGeneratedDocuments(inventory, documents); err != nil {
		t.Fatal(err)
	}
	for _, document := range documents {
		path := filepath.Join(root, "qualification", "supplychain", "testdata", "release-documents", document.Name)
		if err := os.WriteFile(path, document.Data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	assertCommittedDocuments(t, root, documents)
}
