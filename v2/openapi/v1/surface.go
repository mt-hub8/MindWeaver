package v1

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
)

func validateSurface(surface Surface) error {
	if surface.SchemaVersion != "mindweaver.core-surface.v1" || surface.Module != "github.com/mt-hub8/MindWeaver/v2" {
		return errors.New("identity is not frozen")
	}
	if len(surface.Routes) == 0 || len(surface.Routes) > maxContractRoutes {
		return errors.New("route count is outside the bounded CORE surface")
	}
	if !sortedUniqueStrings(surface.Packages) || !sortedUniqueStrings(surface.Migrations) ||
		!sortedUniqueStrings(surface.Tables) || !sortedUniqueStrings(surface.ForbiddenSegments) ||
		!sortedUniqueStrings(surface.ProductionDiscovery.EvidenceOnlyMainPackages) ||
		!sortedUniqueStrings(surface.ProductionDiscovery.ExternalModules) ||
		!sortedUniqueStrings(surface.ProductionDiscovery.LibraryRoots) ||
		!sortedUniqueStrings(surface.ProductionDiscovery.ExcludedRootPrefixes) ||
		!sortedUniqueStrings(surface.ProductionDiscovery.ExcludedFileSuffixes) {
		return errors.New("allowlists must be sorted and unique")
	}
	if !equalStrings(surface.ForbiddenSegments, requiredForbiddenSegments) {
		return errors.New("forbidden LATER segment policy drift")
	}
	for _, packagePath := range surface.ProductionDiscovery.EvidenceOnlyMainPackages {
		if !validSurfaceRelativePath(packagePath) || !hasSurfacePathPrefix(packagePath, surface.ProductionDiscovery.ExcludedRootPrefixes) {
			return fmt.Errorf("evidence-only main package %q is outside an excluded root", packagePath)
		}
		if segment, banned := forbiddenSegment(packagePath); banned {
			return fmt.Errorf("evidence-only main package contains forbidden segment %q", segment)
		}
	}
	for _, module := range surface.ProductionDiscovery.ExternalModules {
		modulePath, valid := parseExternalModuleIdentity(module)
		if !valid {
			return fmt.Errorf("invalid external module identity %q", module)
		}
		if segment, banned := forbiddenExternalModuleSegment(modulePath); banned {
			return fmt.Errorf("external module contains forbidden segment %q", segment)
		}
	}
	for _, packagePath := range surface.Packages {
		if segment, banned := forbiddenSegment(packagePath); banned {
			return fmt.Errorf("production package contains forbidden segment %q", segment)
		}
	}
	for _, migration := range surface.Migrations {
		if segment, banned := forbiddenSegment(migration); banned {
			return fmt.Errorf("migration contains forbidden segment %q", segment)
		}
	}
	for _, table := range surface.Tables {
		if segment, banned := forbiddenSegment(table); banned {
			return fmt.Errorf("table contains forbidden segment %q", segment)
		}
	}
	seen := make(map[string]struct{}, len(surface.Routes))
	previous := ""
	for _, route := range surface.Routes {
		if err := validPath(route.Path); err != nil {
			return err
		}
		if route.Method != http.MethodGet && route.Method != http.MethodHead && route.Method != http.MethodPost && route.Method != http.MethodPut && route.Method != http.MethodDelete {
			return fmt.Errorf("unsupported method %q", route.Method)
		}
		key := route.Path + "\x00" + route.Method
		if key <= previous {
			return errors.New("routes must be sorted by path then method and unique")
		}
		previous = key
		if _, duplicate := seen[route.OperationID]; duplicate || !validOperationID(route.OperationID) {
			return fmt.Errorf("duplicate or invalid operationId %q", route.OperationID)
		}
		seen[route.OperationID] = struct{}{}
		if route.Session != "none" && route.Session != "required" {
			return errors.New("invalid session policy")
		}
		if route.CSRF != "none" && route.CSRF != "required" {
			return errors.New("invalid CSRF policy")
		}
		if route.IdempotencyKey != "none" && route.IdempotencyKey != "required" {
			return errors.New("invalid idempotency policy")
		}
		if !sortedUniqueInts(route.SuccessStatuses) || !sortedUniqueInts(route.ProblemStatuses) || !sortedUniqueInts(route.TransportStatuses) {
			return errors.New("status allowlists must be sorted and unique")
		}
		if segment, banned := forbiddenSegment(route.Path); banned {
			return fmt.Errorf("route contains forbidden segment %q", segment)
		}
	}
	seenCommands := make(map[string]struct{})
	commandPackages := make(map[string]struct{})
	commandModules := make(map[string]struct{})
	previous = ""
	for _, command := range surface.Commands {
		if command.Name <= previous || command.Name == "" || strings.ContainsAny(command.Name, " /\\") {
			return errors.New("commands must be sorted, unique, and single path segments")
		}
		if !lowerHexSHA256(command.SourceManifestSHA256) {
			return fmt.Errorf("command %q must bind one lowercase SHA-256 source digest", command.Name)
		}
		previous = command.Name
		if _, exists := seenCommands[command.Name]; exists || !sortedUniqueStrings(command.Verbs) || !sortedUniqueStrings(command.Aliases) ||
			!sortedUniqueStrings(command.Packages) || !sortedUniqueStrings(command.ExternalModules) {
			return errors.New("invalid command allowlist")
		}
		seenCommands[command.Name] = struct{}{}
		for _, packagePath := range command.Packages {
			if !validSurfaceRelativePath(packagePath) || !hasSurfacePathPrefix(packagePath, surface.ProductionDiscovery.LibraryRoots) ||
				hasSurfacePathPrefix(packagePath, surface.ProductionDiscovery.ExcludedRootPrefixes) {
				return fmt.Errorf("command %q contains an invalid package path", command.Name)
			}
			if segment, banned := forbiddenSegment(packagePath); banned {
				return fmt.Errorf("command %q package contains forbidden segment %q", command.Name, segment)
			}
			commandPackages[packagePath] = struct{}{}
		}
		for _, module := range command.ExternalModules {
			modulePath, valid := parseExternalModuleIdentity(module)
			if !valid {
				return fmt.Errorf("command %q contains an invalid external module identity", command.Name)
			}
			if segment, banned := forbiddenExternalModuleSegment(modulePath); banned {
				return fmt.Errorf("command %q external module contains forbidden segment %q", command.Name, segment)
			}
			commandModules[module] = struct{}{}
		}
		for verb, nested := range command.NestedVerbs {
			if verb == "" || !sortedUniqueStrings(nested) {
				return errors.New("invalid nested command allowlist")
			}
		}
		if segment, banned := forbiddenSegment(command.Name); banned {
			return fmt.Errorf("command contains forbidden segment %q", segment)
		}
		for _, verb := range command.Verbs {
			if segment, banned := forbiddenSegment(verb); banned {
				return fmt.Errorf("command verb contains forbidden segment %q", segment)
			}
		}
		for _, nested := range command.NestedVerbs {
			for _, verb := range nested {
				if segment, banned := forbiddenSegment(verb); banned {
					return fmt.Errorf("nested command verb contains forbidden segment %q", segment)
				}
			}
		}
	}
	if !equalStrings(sortedStringKeys(commandPackages), surface.Packages) {
		return errors.New("command package ownership does not match the global production package set")
	}
	if !equalStrings(sortedStringKeys(commandModules), surface.ProductionDiscovery.ExternalModules) {
		return errors.New("command external-module ownership does not match the global production module set")
	}
	return nil
}

func sortedStringKeys(values map[string]struct{}) []string {
	result := make([]string, 0, len(values))
	for value := range values {
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

func lowerHexSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	nonZero := false
	for _, character := range value {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
		nonZero = nonZero || character != '0'
	}
	return nonZero
}

func validSurfaceRelativePath(value string) bool {
	if value == "" || len(value) > 512 || strings.HasPrefix(value, "/") || strings.HasSuffix(value, "/") ||
		strings.Contains(value, "\\") || strings.Contains(value, "//") || strings.ContainsAny(value, "\x00\r\n\t:@#") {
		return false
	}
	for _, character := range []byte(value) {
		if character <= 0x20 || character >= 0x7f {
			return false
		}
	}
	for _, segment := range strings.Split(value, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

func hasSurfacePathPrefix(value string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if value == prefix || strings.HasPrefix(value, prefix+"/") {
			return true
		}
	}
	return false
}

func parseExternalModuleIdentity(value string) (string, bool) {
	hashSeparator := strings.LastIndex(value, "#h1:")
	versionSeparator := strings.LastIndex(value, "@")
	if versionSeparator <= 0 || hashSeparator <= versionSeparator+2 || hashSeparator+4 >= len(value) {
		return "", false
	}
	modulePath := value[:versionSeparator]
	version := value[versionSeparator+1 : hashSeparator]
	if !validSurfaceRelativePath(modulePath) || !validCanonicalModuleVersion(version) {
		return "", false
	}
	encoded := value[hashSeparator+4:]
	digest, err := base64.StdEncoding.Strict().DecodeString(encoded)
	return modulePath, err == nil && len(digest) == 32 && base64.StdEncoding.EncodeToString(digest) == encoded
}

func validCanonicalModuleVersion(version string) bool {
	if len(version) < len("v0.0.0") || len(version) > 128 || version[0] != 'v' {
		return false
	}
	withoutBuild, build, hasBuild := strings.Cut(version[1:], "+")
	if hasBuild && build != "incompatible" {
		return false
	}
	core, prerelease, hasPrerelease := strings.Cut(withoutBuild, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if !canonicalNumericIdentifier(part) {
			return false
		}
	}
	if hasPrerelease && !validSemverIdentifiers(prerelease, true) {
		return false
	}
	return true
}

func canonicalNumericIdentifier(value string) bool {
	if value == "" || len(value) > 1 && value[0] == '0' {
		return false
	}
	for _, character := range []byte(value) {
		if character < '0' || character > '9' {
			return false
		}
	}
	return true
}

func validSemverIdentifiers(value string, rejectNumericLeadingZero bool) bool {
	if value == "" {
		return false
	}
	for _, identifier := range strings.Split(value, ".") {
		if identifier == "" || rejectNumericLeadingZero && len(identifier) > 1 && identifier[0] == '0' && allASCIIDigits(identifier) {
			return false
		}
		for _, character := range []byte(identifier) {
			if (character < '0' || character > '9') && (character < 'A' || character > 'Z') &&
				(character < 'a' || character > 'z') && character != '-' {
				return false
			}
		}
	}
	return true
}

func allASCIIDigits(value string) bool {
	for _, character := range []byte(value) {
		if character < '0' || character > '9' {
			return false
		}
	}
	return true
}
