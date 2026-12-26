package v1

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
)

func validateProblemSchemas(components componentsWire) (schemaWire, error) {
	problem, ok := components.Schemas["Problem"]
	if !ok || problem.Type != "object" || problem.AdditionalProperties == nil || !*problem.AdditionalProperties ||
		len(problem.StatusByCode) != 8 || len(problem.RecoveryByCode) != 8 {
		return schemaWire{}, errors.New("Problem schema or status mapping is missing")
	}
	propertyNames := sortedMapKeys(problem.Properties)
	if !equalStrings(propertyNames, []string{"code", "detail", "instance", "requestId", "retryable", "status", "title", "type", "userAction"}) ||
		!equalStrings(problem.Required, []string{"code", "requestId", "retryable", "status", "title", "type", "userAction"}) {
		return schemaWire{}, errors.New("Problem property or required-field contract drift")
	}
	codeNames := sortedMapKeys(problem.StatusByCode)
	if !equalStrings(codeNames, sortedMapKeys(problem.RecoveryByCode)) ||
		!matchesProblemRecovery(problem.RecoveryByCode) ||
		!equalStrings(problem.Properties["code"].Enum, codeNames) || problem.Properties["code"].Type != "string" ||
		problem.Properties["detail"].Type != "string" || problem.Properties["instance"].Type != "string" ||
		problem.Properties["requestId"].Type != "string" || problem.Properties["requestId"].MinLength == nil || *problem.Properties["requestId"].MinLength != 1 ||
		problem.Properties["retryable"].Type != "boolean" ||
		problem.Properties["status"].Type != "integer" || problem.Properties["status"].Minimum == nil || *problem.Properties["status"].Minimum != 400 ||
		problem.Properties["status"].Maximum == nil || *problem.Properties["status"].Maximum != 599 ||
		problem.Properties["title"].Type != "string" || problem.Properties["title"].MinLength == nil || *problem.Properties["title"].MinLength != 1 ||
		problem.Properties["type"].Type != "string" || problem.Properties["type"].Format != "uri" ||
		problem.Properties["userAction"].Type != "string" || !equalStrings(problem.Properties["userAction"].Enum,
		[]string{"correct_request", "inspect_diagnostics", "refresh_state", "restart_session", "retry_later", "review_limits"}) {
		return schemaWire{}, errors.New("Problem field shape drift")
	}
	for _, recovery := range problem.RecoveryByCode {
		if !containsString(problem.Properties["userAction"].Enum, recovery.UserAction) {
			return schemaWire{}, errors.New("Problem recovery mapping uses an unknown user action")
		}
	}

	rejected, ok := components.Schemas["RejectedRequest"]
	if !ok || rejected.Type != "object" || rejected.AdditionalProperties == nil || *rejected.AdditionalProperties ||
		!equalStrings(sortedMapKeys(rejected.Properties), []string{"error"}) || !equalStrings(rejected.Required, []string{"error"}) ||
		rejected.Properties["error"].Type != "string" || !equalStrings(rejected.Properties["error"].Enum, []string{"request rejected"}) {
		return schemaWire{}, errors.New("content-free rejected request schema drift")
	}
	return problem, nil
}

func validateCompatibilityShapes(components componentsWire) error {
	requests := make(map[string]struct{})
	for _, shape := range implementationShapes {
		if shape.RequestSchema != "" {
			requests[shape.RequestSchema] = struct{}{}
		}
	}
	for name := range requests {
		schema, ok := components.Schemas[name]
		if !ok || schema.Type != "object" || schema.AdditionalProperties == nil || *schema.AdditionalProperties {
			return fmt.Errorf("request schema %s is not closed", name)
		}
	}
	seen := make(map[string]struct{})
	for _, shape := range implementationShapes {
		for _, name := range shape.SuccessSchema {
			if name != "" {
				if err := validateOpenResponseSchema(name, components, seen); err != nil {
					return err
				}
			}
		}
	}
	return validateOpenResponseSchema("Problem", components, seen)
}

func validateOpenResponseSchema(name string, components componentsWire, seen map[string]struct{}) error {
	if _, exists := seen[name]; exists {
		return nil
	}
	seen[name] = struct{}{}
	schema, ok := components.Schemas[name]
	if !ok {
		return fmt.Errorf("response schema %s is missing", name)
	}
	if schema.Type == "object" && (schema.AdditionalProperties == nil || !*schema.AdditionalProperties) {
		return fmt.Errorf("response schema %s is not additive-compatible", name)
	}
	return walkResponseSchema(schema, components, seen)
}

func walkResponseSchema(schema schemaWire, components componentsWire, seen map[string]struct{}) error {
	if schema.Type == "object" && schema.AdditionalProperties != nil && !*schema.AdditionalProperties {
		return errors.New("inline response object is not additive-compatible")
	}
	if schema.Ref != "" {
		const prefix = "#/components/schemas/"
		if strings.HasPrefix(schema.Ref, prefix) {
			return validateOpenResponseSchema(strings.TrimPrefix(schema.Ref, prefix), components, seen)
		}
	}
	for _, property := range schema.Properties {
		if err := walkResponseSchema(property, components, seen); err != nil {
			return err
		}
	}
	if schema.Items != nil {
		if err := walkResponseSchema(*schema.Items, components, seen); err != nil {
			return err
		}
	}
	for _, alternative := range schema.OneOf {
		if err := walkResponseSchema(alternative, components, seen); err != nil {
			return err
		}
	}
	return nil
}

func validateRAGResponseSchemas(components componentsWire) error {
	answer, answerOK := components.Schemas["Answer"]
	message, messageOK := components.Schemas["Message"]
	if !answerOK || !messageOK {
		return errors.New("Answer or Message schema is missing")
	}
	dateTime := schemaWire{Type: "string", Format: "date-time"}
	nullValue := schemaWire{Type: "null"}
	empty := schemaWire{Type: "string", Enum: []string{""}}
	nonEmpty := schemaWire{Type: "string", MinLength: intPointer(1)}
	code := schemaWire{Type: "string", MinLength: intPointer(1), MaxLength: intPointer(64), Pattern: "^[A-Z0-9_]+$"}
	emptyList := schemaWire{Type: "array", MaxItems: intPointer(0)}
	nonEmptyList := schemaWire{Type: "array", MinItems: intPointer(1)}
	status := func(value string) schemaWire { return schemaWire{Type: "string", Enum: []string{value}} }
	role := func(value string) schemaWire { return schemaWire{Type: "string", Enum: []string{value}} }
	version := func(minimum, maximum *int64) schemaWire {
		return schemaWire{Type: "integer", Minimum: minimum, Maximum: maximum}
	}
	object := func(properties map[string]schemaWire) schemaWire {
		return schemaWire{Type: "object", Properties: properties}
	}
	zero, one := int64(0), int64(1)
	identifier := schemaWire{Ref: "#/components/schemas/Identifier"}
	nullableIdentifier := schemaWire{OneOf: []schemaWire{identifier, nullValue}}
	nullableDateTime := schemaWire{OneOf: []schemaWire{dateTime, nullValue}}
	nullableRetrieval := schemaWire{OneOf: []schemaWire{{Ref: "#/components/schemas/AnswerRetrieval"}, nullValue}}
	citationRef := schemaWire{Ref: "#/components/schemas/Citation"}
	sourceRef := schemaWire{Ref: "#/components/schemas/AnswerSource"}
	citations := schemaWire{Type: "array", Items: &citationRef, MaxItems: intPointer(100)}
	sources := schemaWire{Type: "array", Items: &sourceRef, MaxItems: intPointer(8)}
	wantAnswerProperties := map[string]schemaWire{
		"citations": citations, "completedAt": nullableDateTime, "content": {Type: "string"},
		"conversationId": identifier, "conversationRevision": {Type: "integer", Minimum: &one},
		"createdAt": dateTime, "errorCode": {Type: "string"}, "id": identifier,
		"limitationCode": {Type: "string"}, "providerConfigVersion": {Type: "integer", Minimum: &one},
		"question":       {Type: "string", Description: "Original question persisted for display and answer generation. Legacy keyword Ask searches the complete value unchanged as one literal continuous source phrase. Planned natural-question answers search retrieval.searchQuery in the confirmed collection instead; question remains the normalized original question. Neither path performs semantic retrieval.", MinLength: intPointer(1)},
		"reconcileAfter": dateTime, "retrieval": nullableRetrieval, "scopeCollectionId": nullableIdentifier,
		"sources": sources, "status": {Type: "string", Enum: []string{"completed", "failed", "pending", "refused"}},
	}

	wantAnswerStates := []schemaWire{
		object(map[string]schemaWire{"citations": emptyList, "completedAt": nullValue, "content": empty, "errorCode": empty, "limitationCode": empty, "status": status("pending")}),
		object(map[string]schemaWire{"citations": nonEmptyList, "completedAt": dateTime, "content": nonEmpty, "errorCode": empty, "limitationCode": empty, "sources": nonEmptyList, "status": status("completed")}),
		object(map[string]schemaWire{"citations": emptyList, "completedAt": dateTime, "content": nonEmpty, "errorCode": empty, "limitationCode": code, "status": status("refused")}),
		object(map[string]schemaWire{"citations": emptyList, "completedAt": dateTime, "content": nonEmpty, "errorCode": code, "limitationCode": code, "status": status("failed")}),
	}
	if answer.Type != "object" || !reflect.DeepEqual(answer.Properties, wantAnswerProperties) ||
		!reflect.DeepEqual(answer.OneOf, wantAnswerStates) ||
		!equalStrings(answer.Required, []string{"citations", "completedAt", "content", "conversationId", "conversationRevision", "createdAt", "errorCode", "id", "limitationCode", "providerConfigVersion", "question", "reconcileAfter", "retrieval", "scopeCollectionId", "sources", "status"}) ||
		answer.AdditionalProperties == nil || !*answer.AdditionalProperties {
		return errors.New("Answer state or recovery schema drift")
	}

	wantMessageProperties := map[string]schemaWire{
		"citations": citations, "completedAt": nullableDateTime, "content": {Type: "string"},
		"conversationId": identifier, "createdAt": dateTime, "errorCode": {Type: "string"},
		"id": identifier, "limitationCode": {Type: "string"}, "ordinal": {Type: "integer", Minimum: &one},
		"providerConfigVersion": {Type: "integer", Minimum: &zero}, "reconcileAfter": nullableDateTime, "retrieval": nullableRetrieval,
		"role": {Type: "string", Enum: []string{"assistant", "user"}}, "scopeCollectionId": nullableIdentifier,
		"sources": sources, "status": {Type: "string", Enum: []string{"completed", "failed", "pending", "refused"}},
	}
	wantMessageStates := []schemaWire{
		object(map[string]schemaWire{"citations": emptyList, "completedAt": dateTime, "content": nonEmpty, "errorCode": empty, "limitationCode": empty, "providerConfigVersion": version(&zero, &zero), "reconcileAfter": nullValue, "retrieval": nullValue, "role": role("user"), "sources": emptyList, "status": status("completed")}),
		object(map[string]schemaWire{"citations": emptyList, "completedAt": nullValue, "content": empty, "errorCode": empty, "limitationCode": empty, "providerConfigVersion": version(&one, nil), "reconcileAfter": dateTime, "role": role("assistant"), "status": status("pending")}),
		object(map[string]schemaWire{"citations": nonEmptyList, "completedAt": dateTime, "content": nonEmpty, "errorCode": empty, "limitationCode": empty, "providerConfigVersion": version(&one, nil), "reconcileAfter": dateTime, "role": role("assistant"), "sources": nonEmptyList, "status": status("completed")}),
		object(map[string]schemaWire{"citations": emptyList, "completedAt": dateTime, "content": nonEmpty, "errorCode": empty, "limitationCode": code, "providerConfigVersion": version(&one, nil), "reconcileAfter": dateTime, "role": role("assistant"), "status": status("refused")}),
		object(map[string]schemaWire{"citations": emptyList, "completedAt": dateTime, "content": nonEmpty, "errorCode": code, "limitationCode": code, "providerConfigVersion": version(&one, nil), "reconcileAfter": dateTime, "role": role("assistant"), "status": status("failed")}),
	}
	if message.Type != "object" || !reflect.DeepEqual(message.Properties, wantMessageProperties) ||
		!reflect.DeepEqual(message.OneOf, wantMessageStates) ||
		!equalStrings(message.Required, []string{"citations", "completedAt", "content", "conversationId", "createdAt", "errorCode", "id", "limitationCode", "ordinal", "providerConfigVersion", "reconcileAfter", "retrieval", "role", "scopeCollectionId", "sources", "status"}) ||
		message.AdditionalProperties == nil || !*message.AdditionalProperties {
		return errors.New("Message state or recovery schema drift")
	}
	return nil
}

// validateAssistantSchemas freezes the bounded, collection-scoped plan wire
// contract. These are fixed read-only operations, not a general tool or
// autonomous workflow protocol. Descriptions remain editorial; field names,
// conditional states and bounds must agree with the implementation.
func validateAssistantSchemas(components componentsWire) error {
	identifier := schemaWire{Ref: "#/components/schemas/Identifier"}
	planID := schemaWire{Ref: "#/components/schemas/AssistantPlanIdentifier"}
	zero, one, eight := int64(0), int64(1), int64(8)
	empty := schemaWire{Type: "string", Enum: []string{""}}
	query := schemaWire{Type: "string", MaxLength: intPointer(1024)}
	message := schemaWire{Type: "string", MaxLength: intPointer(1024)}
	searchQuery := schemaWire{Type: "string", MinLength: intPointer(3), MaxLength: intPointer(1024)}
	nonEmptyMessage := schemaWire{Type: "string", MinLength: intPointer(1), MaxLength: intPointer(1024)}
	hit := schemaWire{Ref: "#/components/schemas/SearchHit"}
	provider := schemaWire{Type: "string", Enum: []string{"ollama", "openai-compatible"}}
	promptVersion := schemaWire{Type: "string", MinLength: intPointer(1), MaxLength: intPointer(128)}
	promptSHA := schemaWire{Type: "string", MinLength: intPointer(64), MaxLength: intPointer(64), Pattern: "^[a-f0-9]{64}$"}
	expected := map[string]schemaWire{
		"AnswerFromPlanRequest": {Type: "object", Properties: map[string]schemaWire{
			"conversationId": identifier, "expectedRevision": {Type: "integer", Minimum: &zero},
			"planId": planID, "question": {Type: "string", MinLength: intPointer(3)},
		}, Required: []string{"conversationId", "expectedRevision", "planId", "question"}},
		"AnswerPlanPreviewRequest": {Type: "object", Properties: map[string]schemaWire{
			"question": {Type: "string", MinLength: intPointer(3)}, "scopeCollectionId": identifier,
		}, Required: []string{"question", "scopeCollectionId"}},
		"AnswerPlanPreviewResponse": {Type: "object", Properties: map[string]schemaWire{
			"action":                {Type: "string", Enum: []string{"search_collection", "clarify", "unsupported"}},
			"expiresAt":             {Type: "string", Format: "date-time"},
			"message":               message,
			"model":                 {Type: "string", MinLength: intPointer(1), MaxLength: intPointer(255)},
			"planId":                planID,
			"promptVersion":         promptVersion,
			"promptSha256":          promptSHA,
			"provider":              provider,
			"providerConfigVersion": {Type: "integer", Minimum: &one},
			"scopeCollectionId":     identifier,
			"searchQuery":           query,
		}, Required: []string{"action", "expiresAt", "message", "model", "planId", "promptSha256", "promptVersion", "provider", "providerConfigVersion", "scopeCollectionId", "searchQuery"}, OneOf: []schemaWire{
			{Type: "object", Properties: map[string]schemaWire{
				"action": {Type: "string", Enum: []string{"search_collection"}}, "message": empty, "searchQuery": searchQuery,
			}},
			{Type: "object", Properties: map[string]schemaWire{
				"action": {Type: "string", Enum: []string{"clarify", "unsupported"}}, "message": nonEmptyMessage, "searchQuery": empty,
			}},
		}},
		"AssistantConfigResponse": {Type: "object", Properties: map[string]schemaWire{
			"configured": {Type: "boolean"}, "model": {Type: "string", MaxLength: intPointer(255)},
			"provider": provider, "providerConfigVersion": {Type: "integer", Minimum: &zero},
			"promptVersion": promptVersion, "promptSha256": promptSHA,
		}, Required: []string{"configured", "model", "promptSha256", "promptVersion", "provider", "providerConfigVersion"}},
		"AssistantPlanIdentifier": {Type: "string", MinLength: intPointer(32), MaxLength: intPointer(32), Pattern: "^[a-f0-9]{32}$"},
		"AssistantPreviewRequest": {Type: "object", Properties: map[string]schemaWire{
			"collectionId": identifier,
			"requestText":  {Type: "string", MinLength: intPointer(1), MaxLength: intPointer(4096)},
		}, Required: []string{"collectionId", "requestText"}},
		"AssistantExecuteRequest": {Type: "object", Properties: map[string]schemaWire{
			"planId": planID,
		}, Required: []string{"planId"}},
		"AssistantPreviewResponse": {Type: "object", Properties: map[string]schemaWire{
			"action":                {Type: "string", Enum: []string{"search_collection", "clarify", "unsupported"}},
			"collectionId":          identifier,
			"expiresAt":             {Type: "string", Format: "date-time"},
			"message":               message,
			"model":                 {Type: "string", MinLength: intPointer(1), MaxLength: intPointer(255)},
			"planId":                planID,
			"promptVersion":         promptVersion,
			"promptSha256":          promptSHA,
			"provider":              provider,
			"providerConfigVersion": {Type: "integer", Minimum: &one},
			"resultLimit":           {Type: "integer", Minimum: &eight, Maximum: &eight},
			"searchQuery":           query,
		}, Required: []string{"action", "collectionId", "expiresAt", "message", "model", "planId", "promptSha256", "promptVersion", "provider", "providerConfigVersion", "resultLimit", "searchQuery"}, OneOf: []schemaWire{
			{Type: "object", Properties: map[string]schemaWire{
				"action": {Type: "string", Enum: []string{"search_collection"}}, "message": empty, "searchQuery": searchQuery,
			}},
			{Type: "object", Properties: map[string]schemaWire{
				"action": {Type: "string", Enum: []string{"clarify", "unsupported"}}, "message": nonEmptyMessage, "searchQuery": empty,
			}},
		}},
		"AssistantExecuteResponse": {Type: "object", Properties: map[string]schemaWire{
			"collectionId": identifier,
			"hits":         {Type: "array", Items: &hit, MaxItems: intPointer(8)},
			"planId":       planID,
			"searchQuery":  searchQuery,
		}, Required: []string{"collectionId", "hits", "planId", "searchQuery"}},
	}
	expected["AnswerRetrieval"] = schemaWire{Type: "object", Properties: map[string]schemaWire{
		"planId": planID, "searchQuery": searchQuery, "plannerProvider": provider,
		"plannerModel":         {Type: "string", MinLength: intPointer(1), MaxLength: intPointer(255)},
		"plannerConfigVersion": {Type: "integer", Minimum: &one}, "plannerPromptSha256": promptSHA,
	}, Required: []string{"planId", "plannerConfigVersion", "plannerModel", "plannerPromptSha256", "plannerProvider", "searchQuery"}}
	for name, want := range expected {
		actual, ok := components.Schemas[name]
		if !ok {
			return fmt.Errorf("assistant schema %s is missing", name)
		}
		// Compatibility policy is checked separately for every request/response.
		// Compare the remaining shape without coupling prose to validation.
		actual.AdditionalProperties = nil
		actual.Description = ""
		properties := make(map[string]schemaWire, len(actual.Properties))
		for key, property := range actual.Properties {
			property.Description = ""
			properties[key] = property
		}
		if actual.Properties != nil {
			actual.Properties = properties
		}
		if !reflect.DeepEqual(actual, want) {
			return fmt.Errorf("assistant schema %s field, state or bound drift", name)
		}
	}
	return nil
}

// Display labels and server capability flags must remain actual required wire
// fields; clients must not substitute model prose or a browser OS guess.
func validateWorkbenchDisplayFields(components componentsWire) error {
	minimumZero := int64(0)
	for _, expected := range []struct {
		schema   string
		field    string
		property schemaWire
	}{
		{"Collection", "memberCount", schemaWire{Type: "integer", Minimum: &minimumZero}},
		{"SearchHit", "documentTitle", schemaWire{Type: "string"}},
		{"Runtime", "backupAvailable", schemaWire{Type: "boolean"}},
	} {
		schema, exists := components.Schemas[expected.schema]
		property, present := schema.Properties[expected.field]
		property.Description = ""
		if !exists || schema.Type != "object" || !present || !containsString(schema.Required, expected.field) ||
			!reflect.DeepEqual(property, expected.property) {
			return fmt.Errorf("%s.%s required display field drift", expected.schema, expected.field)
		}
	}
	return nil
}

func intPointer(value int) *int { return &value }

func cloneRecoveryMap(source map[string]problemRecoveryWire) map[string]ProblemRecovery {
	result := make(map[string]ProblemRecovery, len(source))
	for code, recovery := range source {
		result[code] = ProblemRecovery{Retryable: *recovery.Retryable, UserAction: recovery.UserAction}
	}
	return result
}

func matchesProblemRecovery(actual map[string]problemRecoveryWire) bool {
	if len(actual) != len(requiredProblemRecovery) {
		return false
	}
	for code, expected := range requiredProblemRecovery {
		got, ok := actual[code]
		if !ok || got.Retryable == nil || *got.Retryable != expected.Retryable || got.UserAction != expected.UserAction {
			return false
		}
	}
	return true
}

func containsString(values []string, candidate string) bool {
	for _, value := range values {
		if value == candidate {
			return true
		}
	}
	return false
}
