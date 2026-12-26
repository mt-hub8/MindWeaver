package app

import (
	"encoding/base64"
	"errors"
	"mime"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mt-hub8/MindWeaver/v2/internal/ingest"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
	"github.com/mt-hub8/MindWeaver/v2/internal/transport"
)

func (api *API) idempotencyKey(response http.ResponseWriter, request *http.Request) (string, bool) {
	key, ok := singleHeader(request.Header, "Idempotency-Key")
	if !ok || !validOpaque(key, maxIdempotencyBytes) {
		api.problem(response, request, transport.CodeInvalidArgument, "请求无法安全提交，请重新操作。")
		return "", false
	}
	return key, true
}

func singleHeader(header http.Header, name string) (string, bool) {
	values := header.Values(name)
	returnValue := ""
	if len(values) == 1 {
		returnValue = values[0]
	}
	return returnValue, len(values) == 1
}

func decodedTextHeader(header http.Header, name string, maxBytes int) (string, bool) {
	encoded, ok := singleHeader(header, name)
	if !ok || encoded == "" || len(encoded) > base64.RawURLEncoding.EncodedLen(maxBytes) {
		return "", false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(decoded) > maxBytes || !utf8.Valid(decoded) {
		return "", false
	}
	return string(decoded), true
}

func exactMediaType(header http.Header, want string) bool {
	values := header.Values("Content-Type")
	if len(values) != 1 {
		return false
	}
	mediaType, parameters, err := mime.ParseMediaType(values[0])
	return err == nil && mediaType == want && len(parameters) == 0
}

func oneQuery(request *http.Request, name string) (string, bool) {
	values, exists := request.URL.Query()[name]
	returnValue := ""
	if exists && len(values) == 1 {
		returnValue = values[0]
	}
	return returnValue, exists && len(values) == 1
}

func optionalQuery(request *http.Request, name string) (string, bool) {
	values, exists := request.URL.Query()[name]
	if !exists {
		return "", false
	}
	if len(values) != 1 || values[0] == "" {
		return "", true
	}
	return values[0], true
}

func noUnexpectedQuery(request *http.Request, allowed ...string) bool {
	set := make(map[string]struct{}, len(allowed))
	for _, name := range allowed {
		set[name] = struct{}{}
	}
	for name := range request.URL.Query() {
		if _, ok := set[name]; !ok {
			return false
		}
	}
	return true
}

func queryLimit(request *http.Request, defaultValue int) (int, error) {
	values, exists := request.URL.Query()["limit"]
	if !exists {
		return defaultValue, nil
	}
	if len(values) != 1 {
		return 0, errors.New("duplicate limit")
	}
	value, err := strconv.Atoi(values[0])
	if err != nil || value < 1 || value > 100 {
		return 0, errors.New("invalid limit")
	}
	return value, nil
}

func queryOffset(request *http.Request) (int, error) {
	values, exists := request.URL.Query()["offset"]
	if !exists {
		return 0, nil
	}
	if len(values) != 1 {
		return 0, errors.New("duplicate offset")
	}
	value, err := strconv.Atoi(values[0])
	if err != nil || value < 0 || value >= maxSearchWindow {
		return 0, errors.New("invalid offset")
	}
	return value, nil
}

func validIdentifier(value string) bool {
	return validOpaque(value, maxIdentifierText)
}

func validOpaque(value string, maxBytes int) bool {
	if value == "" || len(value) > maxBytes || !utf8.ValidString(value) || strings.TrimSpace(value) != value {
		return false
	}
	for _, character := range value {
		if unicode.IsControl(character) {
			return false
		}
	}
	return true
}

func validDisplay(value string, maxBytes int) bool {
	if value == "" || len(value) > maxBytes || !utf8.ValidString(value) || strings.TrimSpace(value) != value {
		return false
	}
	for _, character := range value {
		if character == 0 || (unicode.IsControl(character) && character != '\t' && character != '\n') {
			return false
		}
	}
	return true
}

func validFilename(value string) bool {
	if !validOpaque(value, maxHeaderText) || filepath.IsAbs(value) || filepath.Base(value) != value || strings.ContainsAny(value, `/\`) {
		return false
	}
	_, err := ingest.DetectTextFormat(value)
	return err == nil
}

func validSearch(value string) bool {
	_, err := store.NormalizeSearchQuery(value)
	return err == nil
}
