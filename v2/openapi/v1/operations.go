package v1

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

func validateOpenAPI(document openAPIDocumentWire, surface Surface) (map[string]int, error) {
	if document.OpenAPI != "3.1.0" || document.JSONSchemaDialect != "https://json-schema.org/draft/2020-12/schema" {
		return nil, errors.New("version or JSON Schema dialect is not frozen")
	}
	if document.Info.Title != "MindWeaver CORE local API" || document.Info.Version != "1.0.0" || strings.TrimSpace(document.Info.Description) == "" {
		return nil, errors.New("info is incomplete")
	}
	if len(document.Servers) != 1 || document.Servers[0].URL != "http://127.0.0.1:{port}" || document.Servers[0].Variables["port"].Default != "0" {
		return nil, errors.New("server must be the process-selected IPv4 loopback port")
	}
	if document.ETag != "unsupported; use expectedRevision or expectedVersion in strict JSON bodies" {
		return nil, errors.New("ETag policy is not the implemented policy")
	}
	if document.Auth.BootstrapHeader != "X-MindWeaver-Bootstrap" || document.Auth.BootstrapPath != "/bootstrap/exchange" ||
		document.Auth.CSRFHeader != "X-MindWeaver-CSRF" || document.Auth.CSRFRefreshPath != "/session/csrf" ||
		document.Auth.SessionCookie != "mindweaver_session_<32 lowercase hex>; HttpOnly; SameSite=Strict; Path=/" ||
		document.Auth.SessionPersistence != "single process-memory session; invalidated on shutdown" ||
		document.Auth.SameOriginEnforcement != "exact Host/Origin/127.0.0.1 peer plus browser Fetch Metadata" {
		return nil, errors.New("browser session contract drift")
	}
	if err := validateBoundaryParameters(document.Components); err != nil {
		return nil, err
	}
	if err := rejectUnsupportedETag(document); err != nil {
		return nil, err
	}
	problem, err := validateProblemSchemas(document.Components)
	if err != nil {
		return nil, err
	}
	if err := validateProblemComponents(document.Components, problem.StatusByCode); err != nil {
		return nil, err
	}
	if err := validateReferences(document); err != nil {
		return nil, err
	}
	if err := validateCompatibilityShapes(document.Components); err != nil {
		return nil, err
	}
	if err := validateRAGResponseSchemas(document.Components); err != nil {
		return nil, err
	}
	if err := validateAssistantSchemas(document.Components); err != nil {
		return nil, err
	}
	if err := validateWorkbenchDisplayFields(document.Components); err != nil {
		return nil, err
	}

	expected := make(map[string]SurfaceRoute, len(surface.Routes))
	for _, route := range surface.Routes {
		expected[route.Method+" "+route.Path] = route
	}
	seenOperations := make(map[string]string)
	seenRoutes := make(map[string]struct{})
	for routePath, item := range document.Paths {
		if err := validPath(routePath); err != nil {
			return nil, err
		}
		operations := []struct {
			method    string
			operation *operationWire
		}{
			{http.MethodGet, item.Get}, {http.MethodHead, item.Head}, {http.MethodPost, item.Post},
			{http.MethodPut, item.Put}, {http.MethodDelete, item.Delete},
		}
		for _, candidate := range operations {
			if candidate.operation == nil {
				continue
			}
			key := candidate.method + " " + routePath
			want, exists := expected[key]
			if !exists {
				return nil, fmt.Errorf("unimplemented operation %s", key)
			}
			if previous, duplicate := seenOperations[candidate.operation.OperationID]; duplicate {
				return nil, fmt.Errorf("duplicate operationId %q at %s and %s", candidate.operation.OperationID, previous, key)
			}
			seenOperations[candidate.operation.OperationID] = key
			seenRoutes[key] = struct{}{}
			if err := validateOperation(*candidate.operation, want, document.Components); err != nil {
				return nil, fmt.Errorf("%s: %w", key, err)
			}
		}
	}
	if len(seenRoutes) != len(expected) {
		missing := make([]string, 0)
		for key := range expected {
			if _, ok := seenRoutes[key]; !ok {
				missing = append(missing, key)
			}
		}
		sort.Strings(missing)
		return nil, fmt.Errorf("missing implemented operations: %s", strings.Join(missing, ", "))
	}
	if len(implementationShapes) != len(seenOperations) {
		return nil, errors.New("implementation request/response shape count drift")
	}
	return cloneStatusMap(problem.StatusByCode), nil
}

func validateOperation(operation operationWire, want SurfaceRoute, components componentsWire) error {
	if operation.OperationID != want.OperationID || len(operation.OperationID) == 0 || len(operation.OperationID) > 64 || !validOperationID(operation.OperationID) {
		return errors.New("operationId drift or invalid operationId")
	}
	if strings.TrimSpace(operation.Summary) == "" || operation.Session != want.Session || operation.CSRF != want.CSRF {
		return errors.New("summary/session/CSRF contract drift")
	}
	wantIdempotency := want.IdempotencyKey == "required"
	hasIdempotency, hasCSRF := false, false
	for _, parameter := range operation.Parameters {
		switch parameter.Ref {
		case "#/components/parameters/IdempotencyKey":
			hasIdempotency = true
		case "#/components/parameters/CSRFToken":
			hasCSRF = true
		}
	}
	if hasIdempotency != wantIdempotency || hasCSRF != (want.CSRF == "required") {
		return errors.New("idempotency or CSRF header contract drift")
	}
	shape, ok := implementationShapes[operation.OperationID]
	if !ok {
		return errors.New("request/response shape is not implementation-bound")
	}
	if err := validateParameters(operation.Parameters, want, shape, components); err != nil {
		return err
	}
	if err := validateRequestBody(operation.RequestBody, shape); err != nil {
		return err
	}
	actualSuccess, actualProblem, actualTransport := []int{}, []int{}, []int{}
	for rawStatus, response := range operation.Responses {
		status, err := strconv.Atoi(rawStatus)
		if err != nil || status < 100 || status > 599 {
			return fmt.Errorf("invalid response status %q", rawStatus)
		}
		switch {
		case status >= 200 && status < 300:
			actualSuccess = append(actualSuccess, status)
		case strings.HasPrefix(response.Ref, "#/components/responses/Problem"):
			if response.Ref != "#/components/responses/Problem"+strconv.Itoa(status) {
				return fmt.Errorf("status %d references the wrong Problem response", status)
			}
			actualProblem = append(actualProblem, status)
		case strings.HasPrefix(response.Ref, "#/components/responses/Rejected"):
			if response.Ref != "#/components/responses/Rejected"+strconv.Itoa(status) {
				return fmt.Errorf("status %d references the wrong rejected transport response", status)
			}
			actualTransport = append(actualTransport, status)
		default:
			return fmt.Errorf("error status %d is not bound to Problem or rejected transport response", status)
		}
		_, hasRetryAfter := response.Headers["Retry-After"]
		allowedRetryAfter := status == http.StatusAccepted &&
			((want.Method == http.MethodGet && want.Path == "/api/v1/answers") ||
				(want.Method == http.MethodPost && (want.Path == "/api/v1/ask" || want.Path == "/api/v1/assistant/answers")))
		if hasRetryAfter != allowedRetryAfter {
			return errors.New("Retry-After header contract drift")
		}
	}
	if !sameInts(actualSuccess, want.SuccessStatuses) || !sameInts(actualProblem, want.ProblemStatuses) || !sameInts(actualTransport, want.TransportStatuses) {
		return errors.New("response status contract drift")
	}
	if err := validateSuccessBodies(operation.Responses, shape); err != nil {
		return err
	}
	return nil
}

func validateParameters(parameters []parameterWire, route SurfaceRoute, shape operationShape, components componentsWire) error {
	query, requiredQuery, headers := []string{}, []string{}, []string{}
	seen := map[string]struct{}{}
	for _, parameter := range parameters {
		resolved := parameter
		if parameter.Ref != "" {
			const prefix = "#/components/parameters/"
			if !strings.HasPrefix(parameter.Ref, prefix) {
				return errors.New("operation parameter uses an external or non-parameter reference")
			}
			name := strings.TrimPrefix(parameter.Ref, prefix)
			var exists bool
			resolved, exists = components.Parameters[name]
			if !exists {
				return errors.New("operation parameter reference is unresolved")
			}
		}
		if resolved.Name == "" || resolved.Schema == nil || (resolved.In != "query" && resolved.In != "header") {
			return errors.New("operation parameter shape is invalid")
		}
		key := resolved.In + "\x00" + strings.ToLower(resolved.Name)
		if _, duplicate := seen[key]; duplicate {
			return fmt.Errorf("duplicate parameter %s %s", resolved.In, resolved.Name)
		}
		seen[key] = struct{}{}
		switch resolved.In {
		case "query":
			query = append(query, resolved.Name)
			if resolved.Required {
				requiredQuery = append(requiredQuery, resolved.Name)
			}
		case "header":
			if !resolved.Required {
				return errors.New("all implemented request header parameters are required")
			}
			headers = append(headers, resolved.Name)
		}
	}
	wantHeaders := append([]string(nil), shape.ExtraHeaders...)
	if route.CSRF == "required" {
		wantHeaders = append(wantHeaders, "X-MindWeaver-CSRF")
	}
	if route.IdempotencyKey == "required" {
		wantHeaders = append(wantHeaders, "Idempotency-Key")
	}
	sort.Strings(query)
	sort.Strings(requiredQuery)
	sort.Strings(headers)
	sort.Strings(wantHeaders)
	if !equalStrings(query, shape.Query) || !equalStrings(requiredQuery, shape.RequiredQuery) || !equalStrings(headers, wantHeaders) {
		return errors.New("query or request header parameter contract drift")
	}
	return nil
}

func validateRequestBody(body *requestBodyWire, shape operationShape) error {
	switch {
	case shape.RequestSchema == "" && !shape.RequestBinary:
		if body != nil {
			return errors.New("operation invents an unimplemented request body")
		}
		return nil
	case body == nil || !body.Required || len(body.Content) != 1:
		return errors.New("implemented request body is missing or not required")
	case shape.RequestBinary:
		media, ok := body.Content["application/octet-stream"]
		if !ok || media.Schema.Type != "string" || media.Schema.Format != "binary" {
			return errors.New("binary request body contract drift")
		}
		return nil
	default:
		media, ok := body.Content["application/json"]
		if !ok || media.Schema.Ref != "#/components/schemas/"+shape.RequestSchema {
			return errors.New("strict JSON request schema contract drift")
		}
		return nil
	}
}

func validateSuccessBodies(responses map[string]responseWire, shape operationShape) error {
	if len(shape.SuccessSchema) == 0 {
		return errors.New("implementation success response shape is empty")
	}
	for status, schemaName := range shape.SuccessSchema {
		response, ok := responses[strconv.Itoa(status)]
		if !ok {
			return fmt.Errorf("missing success response %d", status)
		}
		if schemaName == "" {
			if len(response.Content) != 0 {
				return fmt.Errorf("status %d must not have a response body", status)
			}
			continue
		}
		if len(response.Content) != 1 {
			return fmt.Errorf("status %d must have one JSON response media type", status)
		}
		media, ok := response.Content["application/json"]
		if !ok || media.Schema.Ref != "#/components/schemas/"+schemaName {
			return fmt.Errorf("status %d response schema drift", status)
		}
	}
	return nil
}

func validateProblemComponents(components componentsWire, mapping map[string]int) error {
	for code, status := range mapping {
		if code == "" || status < 400 || status > 599 {
			return errors.New("invalid Problem status mapping")
		}
		name := "Problem" + strconv.Itoa(status)
		response, ok := components.Responses[name]
		if !ok || response.Ref != "" || response.Description != code {
			return fmt.Errorf("missing response component %s", name)
		}
		media, ok := response.Content["application/problem+json"]
		if !ok || media.Schema.Ref != "#/components/schemas/Problem" {
			return fmt.Errorf("%s does not use Problem", name)
		}
	}
	return nil
}

func validateBoundaryParameters(components componentsWire) error {
	idempotency := components.Parameters["IdempotencyKey"]
	csrf := components.Parameters["CSRFToken"]
	bootstrap := components.Parameters["BootstrapToken"]
	if idempotency.Name != "Idempotency-Key" || idempotency.In != "header" || !idempotency.Required || idempotency.Schema == nil {
		return errors.New("Idempotency-Key parameter drift")
	}
	if csrf.Name != "X-MindWeaver-CSRF" || csrf.In != "header" || !csrf.Required || csrf.Schema == nil ||
		bootstrap.Name != "X-MindWeaver-Bootstrap" || bootstrap.In != "header" || !bootstrap.Required || bootstrap.Schema == nil {
		return errors.New("bootstrap or CSRF parameter drift")
	}
	return nil
}

func rejectUnsupportedETag(document openAPIDocumentWire) error {
	checkParameters := func(parameters []parameterWire) error {
		for _, parameter := range parameters {
			if strings.EqualFold(parameter.Name, "If-Match") || strings.EqualFold(parameter.Name, "ETag") {
				return errors.New("ETag and If-Match are not implemented")
			}
		}
		return nil
	}
	componentParameters := make([]parameterWire, 0, len(document.Components.Parameters))
	for _, parameter := range document.Components.Parameters {
		componentParameters = append(componentParameters, parameter)
	}
	if err := checkParameters(componentParameters); err != nil {
		return err
	}
	for _, response := range document.Components.Responses {
		for name := range response.Headers {
			if strings.EqualFold(name, "ETag") {
				return errors.New("ETag response header is not implemented")
			}
		}
	}
	for _, item := range document.Paths {
		operations := []*operationWire{item.Get, item.Head, item.Post, item.Put, item.Delete}
		for _, operation := range operations {
			if operation == nil {
				continue
			}
			if err := checkParameters(operation.Parameters); err != nil {
				return err
			}
			for _, response := range operation.Responses {
				for name := range response.Headers {
					if strings.EqualFold(name, "ETag") {
						return errors.New("ETag response header is not implemented")
					}
				}
			}
		}
	}
	return nil
}

func validateReferences(document openAPIDocumentWire) error {
	encoded, err := json.Marshal(document)
	if err != nil {
		return err
	}
	var value any
	if err := json.Unmarshal(encoded, &value); err != nil {
		return err
	}
	return walkReferences(value, document.Components)
}

func walkReferences(value any, components componentsWire) error {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			if key == "$ref" {
				ref, ok := child.(string)
				if !ok || !referenceExists(ref, components) {
					return fmt.Errorf("unresolved or external reference %v", child)
				}
			}
			if err := walkReferences(child, components); err != nil {
				return err
			}
		}
	case []any:
		for _, child := range typed {
			if err := walkReferences(child, components); err != nil {
				return err
			}
		}
	}
	return nil
}

func referenceExists(ref string, components componentsWire) bool {
	const prefix = "#/components/"
	if !strings.HasPrefix(ref, prefix) {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(ref, prefix), "/")
	if len(parts) != 2 || parts[1] == "" {
		return false
	}
	switch parts[0] {
	case "schemas":
		_, ok := components.Schemas[parts[1]]
		return ok
	case "responses":
		_, ok := components.Responses[parts[1]]
		return ok
	case "parameters":
		_, ok := components.Parameters[parts[1]]
		return ok
	default:
		return false
	}
}
