package supplychain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

func renderSupplyChainDocuments(inventory releaseInventory) ([]generatedDocument, error) {
	if err := validateReleaseInventory(inventory); err != nil {
		return nil, err
	}
	inventoryBytes, err := canonicalJSON(inventory)
	if err != nil {
		return nil, err
	}
	inventorySHA := rawSHA256(inventoryBytes)
	spdxBytes, err := renderSPDX(inventory, inventorySHA)
	if err != nil {
		return nil, err
	}
	noticeBytes := renderNotice(inventory, inventorySHA)
	documents := []generatedDocument{
		{Name: "inventory.json", Data: inventoryBytes},
		{Name: "sbom.spdx.json", Data: spdxBytes},
		{Name: "NOTICE.txt", Data: noticeBytes},
	}
	manifest := documentManifest{Schema: outputManifestSchema, InventorySHA256: inventorySHA, QualificationBlockers: append([]string(nil), inventory.QualificationBlockers...)}
	for _, document := range documents {
		manifest.Files = append(manifest.Files, manifestFile{Name: document.Name, Size: int64(len(document.Data)), SHA256: rawSHA256(document.Data)})
	}
	manifestBytes, err := canonicalJSON(manifest)
	if err != nil {
		return nil, err
	}
	documents = append(documents, generatedDocument{Name: "manifest.json", Data: manifestBytes})
	return documents, nil
}

func canonicalJSON(value any) ([]byte, error) {
	contents, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(contents, '\n'), nil
}

func rawSHA256(contents []byte) string {
	digest := sha256.Sum256(contents)
	return hex.EncodeToString(digest[:])
}

type spdxDocument struct {
	SPDXVersion            string                     `json:"spdxVersion"`
	DataLicense            string                     `json:"dataLicense"`
	SPDXID                 string                     `json:"SPDXID"`
	Name                   string                     `json:"name"`
	DocumentNamespace      string                     `json:"documentNamespace"`
	CreationInfo           spdxCreationInfo           `json:"creationInfo"`
	Packages               []spdxPackage              `json:"packages"`
	Relationships          []spdxRelationship         `json:"relationships"`
	ExtractedLicensingInfo []spdxExtractedLicenseInfo `json:"hasExtractedLicensingInfos"`
}

type spdxCreationInfo struct {
	Created  string   `json:"created"`
	Creators []string `json:"creators"`
}

type spdxPackage struct {
	Name             string            `json:"name"`
	SPDXID           string            `json:"SPDXID"`
	VersionInfo      string            `json:"versionInfo"`
	DownloadLocation string            `json:"downloadLocation"`
	FilesAnalyzed    bool              `json:"filesAnalyzed"`
	LicenseConcluded string            `json:"licenseConcluded"`
	LicenseDeclared  string            `json:"licenseDeclared"`
	CopyrightText    string            `json:"copyrightText"`
	Checksums        []spdxChecksum    `json:"checksums,omitempty"`
	ExternalRefs     []spdxExternalRef `json:"externalRefs,omitempty"`
	Comment          string            `json:"comment,omitempty"`
	SourceInfo       string            `json:"sourceInfo,omitempty"`
}

type spdxChecksum struct {
	Algorithm     string `json:"algorithm"`
	ChecksumValue string `json:"checksumValue"`
}

type spdxExternalRef struct {
	ReferenceCategory string `json:"referenceCategory"`
	ReferenceType     string `json:"referenceType"`
	ReferenceLocator  string `json:"referenceLocator"`
}

type spdxRelationship struct {
	SPDXElementID      string `json:"spdxElementId"`
	RelationshipType   string `json:"relationshipType"`
	RelatedSPDXElement string `json:"relatedSpdxElement"`
}

type spdxExtractedLicenseInfo struct {
	LicenseID     string `json:"licenseId"`
	ExtractedText string `json:"extractedText"`
	Name          string `json:"name"`
}

func renderSPDX(inventory releaseInventory, inventorySHA string) ([]byte, error) {
	namespace, err := spdxDocumentNamespace(inventorySHA, spdxVersion, qualificationGeneratorName, qualificationGeneratorVersion)
	if err != nil {
		return nil, err
	}
	document := spdxDocument{
		SPDXVersion: spdxVersion, DataLicense: "CC0-1.0", SPDXID: "SPDXRef-DOCUMENT",
		Name: "MindWeaver macOS arm64 SBOM", DocumentNamespace: namespace,
		CreationInfo: spdxCreationInfo{Created: inventory.Creation.Timestamp, Creators: []string{qualificationToolCreator()}},
	}
	productID := "SPDXRef-Product"
	document.Packages = append(document.Packages, spdxPackage{
		Name: inventory.Product.Name, SPDXID: productID, VersionInfo: inventory.Version.Value, DownloadLocation: "NOASSERTION",
		FilesAnalyzed: false, LicenseConcluded: "NOASSERTION", LicenseDeclared: "NOASSERTION", CopyrightText: "NOASSERTION",
		Comment: "Pre-package supply-chain qualification blocked: " + strings.Join(inventory.QualificationBlockers, ","), SourceInfo: sourceBinding(inventory),
	})

	for _, artifact := range inventory.Artifacts {
		id := spdxID("artifact:" + artifact.Name)
		document.Packages = append(document.Packages, spdxPackage{
			Name: artifact.Name, SPDXID: id, VersionInfo: inventory.Version.Value, DownloadLocation: "NOASSERTION",
			FilesAnalyzed: false, LicenseConcluded: "NOASSERTION", LicenseDeclared: "NOASSERTION", CopyrightText: "NOASSERTION",
			Checksums:  []spdxChecksum{{Algorithm: "SHA256", ChecksumValue: artifact.SHA256}},
			SourceInfo: sourceBinding(inventory) + "; mainPackage=" + artifact.MainPackage,
		})
	}
	for _, component := range inventory.Components {
		document.Packages = append(document.Packages, spdxPackage{
			Name: component.Name, SPDXID: spdxID(component.Ref), VersionInfo: component.Version,
			DownloadLocation: "NOASSERTION", FilesAnalyzed: false, LicenseConcluded: "NOASSERTION",
			LicenseDeclared: component.LicenseExpression, CopyrightText: "NOASSERTION", Comment: spdxComponentComment(component, inventory.Evidence),
			ExternalRefs: []spdxExternalRef{{ReferenceCategory: "PACKAGE-MANAGER", ReferenceType: "purl", ReferenceLocator: component.Ref}},
		})
	}
	for _, evidence := range inventory.Evidence {
		if evidence.SPDXCandidate == "LicenseRef-SQLite-Public-Domain" {
			document.ExtractedLicensingInfo = []spdxExtractedLicenseInfo{{
				LicenseID: evidence.SPDXCandidate, ExtractedText: evidence.Text,
				Name: "SQLite public-domain dedication and blessing",
			}}
			break
		}
	}
	document.Relationships = expectedSPDXRelationships(inventory)
	sort.Slice(document.Packages, func(i, j int) bool { return document.Packages[i].SPDXID < document.Packages[j].SPDXID })
	return canonicalJSON(document)
}

func qualificationToolCreator() string {
	return "Tool: " + qualificationGeneratorName + "-" + qualificationGeneratorVersion
}

func spdxDocumentNamespace(inventorySHA, version, generatorName, generatorVersion string) (string, error) {
	if !validRawSHA256(inventorySHA) || version == "" || generatorName == "" || generatorVersion == "" ||
		strings.ContainsAny(version, "\r\n") || strings.ContainsAny(generatorName, "\r\n") || strings.ContainsAny(generatorVersion, "\r\n") {
		return "", errors.New("SPDX namespace inputs are invalid")
	}
	seed := "inventory-sha256:" + inventorySHA + "\n" +
		"spdx-version:" + version + "\n" +
		"generator-name:" + generatorName + "\n" +
		"generator-version:" + generatorVersion + "\n"
	digest := sha256.Sum256([]byte(seed))
	return "https://spdx.org/spdxdocs/mindweaver-" + hex.EncodeToString(digest[:]), nil
}

func spdxComponentComment(component inventoryComponent, evidence []inventoryEvidence) string {
	comment := "License expression is a reviewed candidate from hash-bound upstream evidence, not a legal conclusion."
	if component.GoModuleH1 != "" {
		comment += " Go module h1 (not a raw SHA-256): " + component.GoModuleH1
	}
	byRef := make(map[string]inventoryEvidence, len(evidence))
	for _, item := range evidence {
		byRef[item.Ref] = item
	}
	bindings := make([]string, 0, len(component.Evidence))
	for _, ref := range component.Evidence {
		item := byRef[ref]
		bindings = append(bindings, item.Path+"@sha256:"+item.SHA256)
	}
	sort.Strings(bindings)
	comment += " Evidence inventory bindings (not analyzed package files): " + strings.Join(bindings, ",")
	return comment
}

func sourceBinding(inventory releaseInventory) string {
	return "repository=" + inventory.Source.Repository +
		"; revision=" + inventory.Source.Revision +
		"; moduleTree=" + inventory.Source.ModuleTree +
		"; productionSourceUnionSHA256=" + inventory.Source.ProductionSourceUnionSHA256 +
		"; attestation=" + inventory.Source.Attestation
}

func expectedSPDXRelationships(inventory releaseInventory) []spdxRelationship {
	relationships := []spdxRelationship{{"SPDXRef-DOCUMENT", "DESCRIBES", "SPDXRef-Product"}}
	for _, artifact := range inventory.Artifacts {
		artifactID := spdxID("artifact:" + artifact.Name)
		relationships = append(relationships, spdxRelationship{"SPDXRef-Product", "CONTAINS", artifactID})
		for _, dependency := range artifact.Dependencies {
			relationships = append(relationships, spdxRelationship{artifactID, "DEPENDS_ON", spdxID(dependency)})
		}
	}
	for _, component := range inventory.Components {
		componentID := spdxID(component.Ref)
		for _, dependency := range component.Dependencies {
			relationships = append(relationships, spdxRelationship{componentID, "DEPENDS_ON", spdxID(dependency)})
		}
	}
	sortSPDXRelationships(relationships)
	return relationships
}

func sortSPDXRelationships(relationships []spdxRelationship) {
	sort.Slice(relationships, func(i, j int) bool {
		return spdxRelationshipKey(relationships[i]) < spdxRelationshipKey(relationships[j])
	})
}

func spdxRelationshipKey(relationship spdxRelationship) string {
	return relationship.SPDXElementID + "\x00" + relationship.RelationshipType + "\x00" + relationship.RelatedSPDXElement
}

func spdxID(value string) string {
	digest := sha256.Sum256([]byte(value))
	return "SPDXRef-" + hex.EncodeToString(digest[:12])
}

func renderNotice(inventory releaseInventory, inventorySHA string) []byte {
	var output strings.Builder
	fmt.Fprintln(&output, "MindWeaver third-party notice candidate")
	fmt.Fprintln(&output, "Inventory-SHA256:", inventorySHA)
	fmt.Fprintln(&output, "Qualification-Version:", inventory.Version.Value)
	fmt.Fprintln(&output, "Source-Revision:", inventory.Source.Revision)
	fmt.Fprintln(&output, "Source-Module-Tree:", inventory.Source.ModuleTree)
	fmt.Fprintln(&output, "Production-Source-Union-SHA256:", inventory.Source.ProductionSourceUnionSHA256)
	fmt.Fprintln(&output, "Creation-Input:", inventory.Creation.Timestamp)
	fmt.Fprintln(&output, "Supply-Chain-Qualification-Blockers:", strings.Join(inventory.QualificationBlockers, ","))
	fmt.Fprintln(&output, "This deterministic file is not a release authorization or legal conclusion.")
	fmt.Fprintln(&output)
	fmt.Fprintln(&output, "Artifacts")
	for _, artifact := range inventory.Artifacts {
		fmt.Fprintf(&output, "- %s %d bytes SHA256:%s\n", artifact.Name, artifact.Size, artifact.SHA256)
	}
	fmt.Fprintln(&output)
	fmt.Fprintln(&output, "Components")
	for _, component := range inventory.Components {
		fmt.Fprintf(&output, "- %s %s license:%s", component.Name, component.Version, component.LicenseExpression)
		if component.GoModuleH1 != "" {
			fmt.Fprintf(&output, " go-module-h1:%s", component.GoModuleH1)
		}
		fmt.Fprintln(&output)
	}
	fmt.Fprintln(&output)
	fmt.Fprintln(&output, "Bound legal and upstream evidence")
	for _, evidence := range inventory.Evidence {
		fmt.Fprintf(&output, "\n----- BEGIN %s -----\n", evidence.Path)
		fmt.Fprintf(&output, "Kind: %s\nRaw-SHA256: %s\n", evidence.Kind, evidence.SHA256)
		if evidence.SPDXCandidate != "" {
			fmt.Fprintf(&output, "SPDX-Candidate: %s\n", evidence.SPDXCandidate)
		}
		fmt.Fprintln(&output)
		noticeText := normalizeNoticeText(evidence.Text)
		output.WriteString(noticeText)
		if !strings.HasSuffix(noticeText, "\n") {
			fmt.Fprintln(&output)
		}
		fmt.Fprintf(&output, "----- END %s -----\n", evidence.Path)
	}
	return []byte(output.String())
}

func normalizeNoticeText(text string) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for index := range lines {
		lines[index] = strings.TrimRight(lines[index], " \t")
	}
	return strings.Join(lines, "\n")
}
