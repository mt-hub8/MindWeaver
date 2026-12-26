package supplychain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"sort"
	"strings"
)

func validateGeneratedDocuments(inventory releaseInventory, documents []generatedDocument) error {
	if len(documents) != 4 {
		return fmt.Errorf("generated document count = %d, want 4", len(documents))
	}
	byName := make(map[string][]byte, len(documents))
	for _, document := range documents {
		if _, exists := byName[document.Name]; exists || len(document.Data) == 0 {
			return fmt.Errorf("duplicate or empty generated document %s", document.Name)
		}
		byName[document.Name] = document.Data
	}
	var decodedInventory releaseInventory
	if err := strictJSON(byName["inventory.json"], &decodedInventory); err != nil {
		return fmt.Errorf("inventory schema: %w", err)
	}
	if err := validateReleaseInventory(decodedInventory); err != nil {
		return err
	}
	if !reflect.DeepEqual(inventory, decodedInventory) {
		return errors.New("encoded inventory does not round-trip exactly")
	}
	inventorySHA := rawSHA256(byName["inventory.json"])
	var spdx spdxDocument
	if err := strictJSON(byName["sbom.spdx.json"], &spdx); err != nil {
		return fmt.Errorf("SPDX schema: %w", err)
	}
	if err := validateSPDXDocument(inventory, inventorySHA, spdx); err != nil {
		return err
	}
	if !bytes.Equal(byName["NOTICE.txt"], renderNotice(inventory, inventorySHA)) {
		return errors.New("NOTICE is not derived from the canonical inventory")
	}
	var manifest documentManifest
	if err := strictJSON(byName["manifest.json"], &manifest); err != nil {
		return fmt.Errorf("document manifest schema: %w", err)
	}
	if manifest.Schema != outputManifestSchema || manifest.InventorySHA256 != inventorySHA || !slices.Equal(manifest.QualificationBlockers, inventory.QualificationBlockers) {
		return errors.New("document manifest header mismatch")
	}
	if len(manifest.Files) != 3 {
		return errors.New("document manifest file exact set mismatch")
	}
	wantManifestNames := []string{"NOTICE.txt", "inventory.json", "sbom.spdx.json"}
	gotManifestNames := make([]string, 0, len(manifest.Files))
	for _, file := range manifest.Files {
		gotManifestNames = append(gotManifestNames, file.Name)
		contents, ok := byName[file.Name]
		if !ok || int64(len(contents)) != file.Size || rawSHA256(contents) != file.SHA256 || !validRawSHA256(file.SHA256) {
			return fmt.Errorf("document manifest hash mismatch for %s", file.Name)
		}
	}
	sort.Strings(gotManifestNames)
	if !slices.Equal(gotManifestNames, wantManifestNames) {
		return errors.New("document manifest file exact set mismatch")
	}
	return nil
}

func validateSPDXDocument(inventory releaseInventory, inventorySHA string, document spdxDocument) error {
	wantNamespace, err := spdxDocumentNamespace(inventorySHA, spdxVersion, qualificationGeneratorName, qualificationGeneratorVersion)
	if err != nil {
		return err
	}
	if document.SPDXVersion != spdxVersion || document.DataLicense != "CC0-1.0" || document.SPDXID != "SPDXRef-DOCUMENT" ||
		document.Name != "MindWeaver macOS arm64 SBOM" ||
		document.DocumentNamespace != wantNamespace || document.CreationInfo.Created != inventory.Creation.Timestamp ||
		qualificationGeneratorName == "" || qualificationGeneratorVersion == "" || !slices.Equal(document.CreationInfo.Creators, []string{qualificationToolCreator()}) {
		return errors.New("SPDX document header mismatch")
	}
	if len(document.Packages) != 1+len(inventory.Artifacts)+len(inventory.Components) {
		return errors.New("SPDX package exact set mismatch")
	}
	ids := map[string]bool{"SPDXRef-DOCUMENT": true}
	packages := make(map[string]spdxPackage, len(document.Packages))
	for _, pkg := range document.Packages {
		if ids[pkg.SPDXID] {
			return fmt.Errorf("duplicate SPDX reference %s", pkg.SPDXID)
		}
		ids[pkg.SPDXID] = true
		packages[pkg.SPDXID] = pkg
		for _, checksum := range pkg.Checksums {
			if checksum.Algorithm != "SHA256" || !validRawSHA256(checksum.ChecksumValue) {
				return fmt.Errorf("SPDX package %s has invalid raw SHA-256", pkg.SPDXID)
			}
		}
	}
	product, ok := packages["SPDXRef-Product"]
	if !ok || product.Name != inventory.Product.Name || product.VersionInfo != inventory.Version.Value || product.SourceInfo != sourceBinding(inventory) ||
		product.DownloadLocation != "NOASSERTION" || product.FilesAnalyzed || product.LicenseConcluded != "NOASSERTION" ||
		product.LicenseDeclared != "NOASSERTION" || product.CopyrightText != "NOASSERTION" || len(product.Checksums) != 0 || len(product.ExternalRefs) != 0 ||
		product.Comment != "Pre-package supply-chain qualification blocked: "+strings.Join(inventory.QualificationBlockers, ",") {
		return errors.New("SPDX product is not bound to inventory source and version")
	}
	for _, artifact := range inventory.Artifacts {
		pkg, ok := packages[spdxID("artifact:"+artifact.Name)]
		if !ok || pkg.Name != artifact.Name || pkg.VersionInfo != inventory.Version.Value || pkg.DownloadLocation != "NOASSERTION" ||
			pkg.FilesAnalyzed || pkg.LicenseConcluded != "NOASSERTION" || pkg.LicenseDeclared != "NOASSERTION" ||
			pkg.CopyrightText != "NOASSERTION" || len(pkg.ExternalRefs) != 0 || pkg.Comment != "" ||
			pkg.SourceInfo != sourceBinding(inventory)+"; mainPackage="+artifact.MainPackage ||
			len(pkg.Checksums) != 1 || pkg.Checksums[0] != (spdxChecksum{Algorithm: "SHA256", ChecksumValue: artifact.SHA256}) {
			return fmt.Errorf("SPDX artifact %s is not exactly derived from inventory", artifact.Name)
		}
	}
	for _, component := range inventory.Components {
		pkg, ok := packages[spdxID(component.Ref)]
		wantExternalRefs := []spdxExternalRef{{ReferenceCategory: "PACKAGE-MANAGER", ReferenceType: "purl", ReferenceLocator: component.Ref}}
		if !ok || pkg.Name != component.Name || pkg.VersionInfo != component.Version || pkg.DownloadLocation != "NOASSERTION" ||
			pkg.FilesAnalyzed || pkg.LicenseConcluded != "NOASSERTION" || pkg.LicenseDeclared != component.LicenseExpression ||
			pkg.CopyrightText != "NOASSERTION" || len(pkg.Checksums) != 0 || !slices.Equal(pkg.ExternalRefs, wantExternalRefs) ||
			pkg.Comment != spdxComponentComment(component, inventory.Evidence) || pkg.SourceInfo != "" {
			return fmt.Errorf("SPDX component %s is not exactly derived from inventory", component.Ref)
		}
	}
	relationshipKeys := make(map[string]bool, len(document.Relationships))
	for _, relationship := range document.Relationships {
		if !ids[relationship.SPDXElementID] || !ids[relationship.RelatedSPDXElement] {
			return fmt.Errorf("SPDX relationship contains an unknown reference")
		}
		key := spdxRelationshipKey(relationship)
		if relationshipKeys[key] {
			return fmt.Errorf("duplicate SPDX relationship %s", key)
		}
		relationshipKeys[key] = true
	}
	actualRelationships := append([]spdxRelationship(nil), document.Relationships...)
	sortSPDXRelationships(actualRelationships)
	if !slices.Equal(actualRelationships, expectedSPDXRelationships(inventory)) {
		return errors.New("SPDX relationship graph is not exactly derived from inventory")
	}
	wantExtractedText := ""
	for _, evidence := range inventory.Evidence {
		if evidence.SPDXCandidate == "LicenseRef-SQLite-Public-Domain" {
			wantExtractedText = evidence.Text
		}
	}
	if len(document.ExtractedLicensingInfo) != 1 || document.ExtractedLicensingInfo[0] != (spdxExtractedLicenseInfo{
		LicenseID: "LicenseRef-SQLite-Public-Domain", ExtractedText: wantExtractedText,
		Name: "SQLite public-domain dedication and blessing",
	}) {
		return errors.New("SPDX SQLite extracted license is missing")
	}
	return nil
}

func strictJSON(contents []byte, destination any) error {
	if err := rejectDuplicateJSONNames(contents); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(contents))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("JSON contains trailing data")
	}
	canonical, err := canonicalJSON(destination)
	if err != nil {
		return err
	}
	if !bytes.Equal(contents, canonical) {
		return errors.New("JSON is not in the canonical exact schema encoding")
	}
	return nil
}

func rejectDuplicateJSONNames(contents []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(contents))
	var walk func() error
	walk = func() error {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		delimiter, ok := token.(json.Delim)
		if !ok {
			return nil
		}
		switch delimiter {
		case '{':
			seen := make(map[string]bool)
			for decoder.More() {
				nameToken, err := decoder.Token()
				if err != nil {
					return err
				}
				name, ok := nameToken.(string)
				if !ok || seen[name] {
					return fmt.Errorf("duplicate or invalid JSON object name")
				}
				seen[name] = true
				if err := walk(); err != nil {
					return err
				}
			}
		case '[':
			for decoder.More() {
				if err := walk(); err != nil {
					return err
				}
			}
		default:
			return errors.New("invalid JSON delimiter")
		}
		closing, err := decoder.Token()
		if err != nil || closing != matchingDelimiter(delimiter) {
			return errors.New("invalid JSON container")
		}
		return nil
	}
	if err := walk(); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("JSON contains trailing data")
	}
	return nil
}

func matchingDelimiter(open json.Delim) json.Delim {
	if open == '{' {
		return '}'
	}
	return ']'
}
