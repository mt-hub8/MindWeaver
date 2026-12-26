package sqlite

import (
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

func validateCatalogLimit(kind string, limit int) error {
	if limit < 1 || limit > 100 {
		return fmt.Errorf("sqlite: %s list limit must be between 1 and 100", kind)
	}
	return nil
}

func validateCatalogCursor(kind string, stamp time.Time, id string) (int64, error) {
	if err := validateIdentifier(kind+" cursor id", id); err != nil {
		return 0, err
	}
	micros := stamp.UTC().UnixMicro()
	if micros < 0 || !stamp.Equal(time.UnixMicro(micros).UTC()) {
		return 0, fmt.Errorf("sqlite: %s cursor time must be a non-negative exact microsecond", kind)
	}
	return micros, nil
}

func validDisplayText(value string, maxBytes int) bool {
	if !utf8.ValidString(value) || len(value) == 0 || len(value) > maxBytes {
		return false
	}
	if strings.TrimSpace(value) == "" || strings.TrimSpace(value) != value {
		return false
	}
	for _, character := range value {
		if character == 0 || (unicode.IsControl(character) && character != '\t' && character != '\n') {
			return false
		}
	}
	return true
}

func validOpaqueText(value string, maxBytes int) bool {
	if !utf8.ValidString(value) || len(value) == 0 || len(value) > maxBytes || strings.TrimSpace(value) != value {
		return false
	}
	for _, character := range value {
		if unicode.IsControl(character) {
			return false
		}
	}
	return true
}

func validSourceFilename(value string) bool {
	return validOpaqueText(value, maxSourceFilenameBytes) && !filepath.IsAbs(value) &&
		filepath.Base(value) == value && !strings.ContainsAny(value, `/\`) && value != "." && value != ".."
}

func validLowerHex(value string, length int) bool {
	if len(value) != length || strings.ToLower(value) != value {
		return false
	}
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded)*2 == length
}
