package v1_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/mt-hub8/MindWeaver/v2/internal/transport"
	contract "github.com/mt-hub8/MindWeaver/v2/openapi/v1"
	_ "github.com/ncruces/go-sqlite3/driver"
)

func TestEmbeddedContractMatchesProduction(t *testing.T) {
	t.Parallel()
	snapshot, err := contract.ValidateEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	root := moduleRoot(t)
	assertProblemMapping(t, snapshot.ProblemStatusByCode, snapshot.ProblemRecoveryByCode)
	assertRouteSurface(t, root, snapshot.Routes)
	inventories := assertProductionPackages(t, root, snapshot.Surface)
	assertNoLegacyMigrationSurface(t, root, inventories)
	assertMigrationsAndTables(t, root, snapshot.Surface)
	assertCommandSurface(t, root, snapshot.Surface, inventories)
	assertNoLaterSurface(t, snapshot.Surface)
}

func TestBackupCreateContractDoesNotClaimExistingTargetAsFresh(t *testing.T) {
	t.Parallel()
	openAPI, _ := contract.Documents()
	var document map[string]any
	if err := json.Unmarshal(openAPI, &document); err != nil {
		t.Fatal(err)
	}
	operation := document["paths"].(map[string]any)["/api/v1/backups"].(map[string]any)["post"].(map[string]any)
	description := operation["description"].(string)
	summary := operation["summary"].(string)
	retry := operation["x-mindweaver-retry-safety"].(string)
	responses := operation["responses"].(map[string]any)
	if !strings.Contains(description, "never claimed as a fresh snapshot") ||
		!strings.Contains(description, "plaintext SQLite and blob files") ||
		!strings.Contains(summary, "no-replace, integrity-verifiable") || strings.Contains(summary, "immutable") ||
		!strings.Contains(retry, "bounded process-memory") ||
		!strings.Contains(retry, "history exhaustion fails closed") || responses["413"] == nil {
		t.Fatalf("backup retry contract is not fail-closed: description=%q retry=%q", description, retry)
	}
	failureCode := document["components"].(map[string]any)["schemas"].(map[string]any)["BackupOperationStatus"].(map[string]any)["properties"].(map[string]any)["failureCode"].(map[string]any)["enum"].([]any)
	if !slices.Contains(failureCode, any("BACKUP_EXISTING_VERIFIED")) {
		t.Fatal("backup status contract omits BACKUP_EXISTING_VERIFIED")
	}
	status := document["paths"].(map[string]any)["/api/v1/backups/status"].(map[string]any)["get"].(map[string]any)
	cancel := document["paths"].(map[string]any)["/api/v1/backups/cancel"].(map[string]any)["post"].(map[string]any)
	cancelDescription := cancel["responses"].(map[string]any)["202"].(map[string]any)["description"].(string)
	if !strings.Contains(status["summary"].(string), "retained process-local") ||
		!strings.Contains(status["responses"].(map[string]any)["200"].(map[string]any)["description"].(string), "retained process-local") ||
		strings.Contains(cancel["summary"].(string), "active backup") ||
		!strings.Contains(cancelDescription, "active operation") ||
		!strings.Contains(cancelDescription, "retained terminal operation") {
		t.Fatal("backup status/cancel contract overstates a single current operation")
	}
}

func TestSQLiteBackedReadOperationsDeclareRetryableContention(t *testing.T) {
	t.Parallel()
	openAPI, _ := contract.Documents()
	var document map[string]any
	if err := json.Unmarshal(openAPI, &document); err != nil {
		t.Fatal(err)
	}
	paths := document["paths"].(map[string]any)
	for operationID, path := range map[string]string{
		"listCollections": "/api/v1/collections",
		"listDocuments":   "/api/v1/documents",
		"getPurgeStatus":  "/api/v1/documents/purge-status",
		"listPurges":      "/api/v1/documents/purges",
	} {
		operation := paths[path].(map[string]any)["get"].(map[string]any)
		responses := operation["responses"].(map[string]any)
		serviceUnavailable, ok := responses["503"].(map[string]any)
		if operation["operationId"] != operationID || operation["x-mindweaver-retry-safety"] != "read-only" ||
			!ok || serviceUnavailable["$ref"] != "#/components/responses/Problem503" {
			t.Fatalf("%s contention contract = %#v", operationID, operation)
		}
	}
}

func TestOpenAPIDisclosesLiteralPhraseRetrievalBoundary(t *testing.T) {
	t.Parallel()
	openAPI, _ := contract.Documents()
	var document map[string]any
	if err := json.Unmarshal(openAPI, &document); err != nil {
		t.Fatal(err)
	}
	schemas := document["components"].(map[string]any)["schemas"].(map[string]any)
	askQuestion := schemas["AskRequest"].(map[string]any)["properties"].(map[string]any)["question"].(map[string]any)
	answerQuestion := schemas["Answer"].(map[string]any)["properties"].(map[string]any)["question"].(map[string]any)
	if askQuestion["minLength"] != float64(3) || answerQuestion["minLength"] != float64(1) {
		t.Fatalf("question minimums = AskRequest %v, Answer %v", askQuestion["minLength"], answerQuestion["minLength"])
	}
	for name, description := range map[string]string{
		"Ask request question": askQuestion["description"].(string),
		"Answer question":      answerQuestion["description"].(string),
	} {
		description = strings.ToLower(description)
		for _, required := range []string{"complete value unchanged", "literal continuous source phrase", "natural-question"} {
			if !strings.Contains(description, required) {
				t.Fatalf("%s description %q omits %q", name, description, required)
			}
		}
	}

	paths := document["paths"].(map[string]any)
	ask := paths["/api/v1/ask"].(map[string]any)["post"].(map[string]any)
	search := paths["/api/v1/search"].(map[string]any)["get"].(map[string]any)
	q := search["parameters"].([]any)[0].(map[string]any)
	for name, value := range map[string]string{
		"Ask operation":    ask["description"].(string),
		"Search operation": search["description"].(string),
		"Search q":         q["description"].(string),
	} {
		lower := strings.ToLower(value)
		if !strings.Contains(lower, "literal continuous") || !strings.Contains(lower, "complete") {
			t.Fatalf("%s does not disclose complete literal-continuous input: %q", name, value)
		}
	}
	if !strings.Contains(ask["description"].(string), "NO_CONTEXT") ||
		!strings.Contains(ask["description"].(string), "does not claim natural-language retrieval") ||
		!strings.Contains(search["description"].(string), "semantic retrieval are unsupported") ||
		!strings.Contains(q["description"].(string), "two-code-point queries are unsupported") {
		t.Fatal("OpenAPI overstates natural-question or two-code-point retrieval")
	}
}

func TestAssistantWireBoundaryFailsClosed(t *testing.T) {
	t.Parallel()
	openAPI, surface := contract.Documents()
	tests := []struct {
		name   string
		schema string
		mutate func(map[string]any)
	}{
		{"answer plan accepts a two character question", "AnswerPlanPreviewRequest", func(schema map[string]any) {
			schema["properties"].(map[string]any)["question"].(map[string]any)["minLength"] = 2
		}},
		{"answer plan omits scope", "AnswerPlanPreviewRequest", func(schema map[string]any) {
			schema["required"] = []any{"question"}
		}},
		{"answer confirmation accepts a client scope", "AnswerFromPlanRequest", func(schema map[string]any) {
			schema["properties"].(map[string]any)["scopeCollectionId"] = map[string]any{"$ref": "#/components/schemas/Identifier"}
		}},
		{"answer confirmation omits original question", "AnswerFromPlanRequest", func(schema map[string]any) {
			schema["required"] = []any{"conversationId", "expectedRevision", "planId"}
		}},
		{"answer plan response invents result limit", "AnswerPlanPreviewResponse", func(schema map[string]any) {
			schema["properties"].(map[string]any)["resultLimit"] = map[string]any{"type": "integer"}
		}},
		{"answer plan response omits action invariants", "AnswerPlanPreviewResponse", func(schema map[string]any) {
			delete(schema, "oneOf")
		}},
		{"renamed request scope", "AssistantPreviewRequest", func(schema map[string]any) {
			properties := schema["properties"].(map[string]any)
			properties["scopeCollectionId"] = properties["collectionId"]
			delete(properties, "collectionId")
			schema["required"] = []any{"requestText", "scopeCollectionId"}
		}},
		{"client supplied execution query", "AssistantExecuteRequest", func(schema map[string]any) {
			schema["properties"].(map[string]any)["searchQuery"] = map[string]any{"type": "string"}
		}},
		{"optional preview scope", "AssistantPreviewRequest", func(schema map[string]any) {
			schema["required"] = []any{"requestText"}
		}},
		{"unbounded user request", "AssistantPreviewRequest", func(schema map[string]any) {
			delete(schema["properties"].(map[string]any)["requestText"].(map[string]any), "maxLength")
		}},
		{"missing action invariants", "AssistantPreviewResponse", func(schema map[string]any) {
			delete(schema, "oneOf")
		}},
		{"missing assistant prompt hash", "AssistantPreviewResponse", func(schema map[string]any) {
			delete(schema["properties"].(map[string]any), "promptSha256")
		}},
		{"assistant still pins built-in prompt", "AssistantPreviewResponse", func(schema map[string]any) {
			schema["properties"].(map[string]any)["promptVersion"] = map[string]any{"type": "string", "enum": []any{"collection-search-v1"}}
		}},
		{"missing assistant configuration provider", "AssistantConfigResponse", func(schema map[string]any) {
			delete(schema["properties"].(map[string]any), "provider")
		}},
		{"leaked deployment path", "AssistantConfigResponse", func(schema map[string]any) {
			schema["properties"].(map[string]any)["promptFile"] = map[string]any{"type": "string"}
		}},
		{"unbounded assistant prompt hash", "AssistantConfigResponse", func(schema map[string]any) {
			delete(schema["properties"].(map[string]any)["promptSha256"].(map[string]any), "pattern")
		}},
		{"two character execution query", "AssistantExecuteResponse", func(schema map[string]any) {
			schema["properties"].(map[string]any)["searchQuery"].(map[string]any)["minLength"] = 2
		}},
		{"increased result budget", "AssistantPreviewResponse", func(schema map[string]any) {
			schema["properties"].(map[string]any)["resultLimit"].(map[string]any)["maximum"] = 100
		}},
		{"unbounded source results", "AssistantExecuteResponse", func(schema map[string]any) {
			delete(schema["properties"].(map[string]any)["hits"].(map[string]any), "maxItems")
		}},
		{"invented pagination", "AssistantExecuteResponse", func(schema map[string]any) {
			schema["properties"].(map[string]any)["nextOffset"] = map[string]any{"type": "integer"}
		}},
		{"durable identifier substituted", "AssistantExecuteRequest", func(schema map[string]any) {
			schema["properties"].(map[string]any)["planId"].(map[string]any)["$ref"] = "#/components/schemas/Identifier"
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			mutated := mutateObject(t, openAPI, func(document map[string]any) {
				schema := document["components"].(map[string]any)["schemas"].(map[string]any)[test.schema].(map[string]any)
				test.mutate(schema)
			})
			if _, err := contract.Validate(mutated, surface); err == nil {
				t.Fatal("assistant wire boundary drift unexpectedly validated")
			}
		})
	}
}

func TestWorkbenchDisplayFieldsRemainRequiredAndTyped(t *testing.T) {
	t.Parallel()
	openAPI, surface := contract.Documents()
	for _, field := range []struct{ schema, name, wrongType string }{
		{"Collection", "memberCount", "string"},
		{"SearchHit", "documentTitle", "integer"},
		{"Runtime", "backupAvailable", "integer"},
	} {
		for _, mutation := range []string{"missing", "optional", "wrong type"} {
			t.Run(field.schema+"/"+mutation, func(t *testing.T) {
				t.Parallel()
				mutated := mutateObject(t, openAPI, func(document map[string]any) {
					schema := document["components"].(map[string]any)["schemas"].(map[string]any)[field.schema].(map[string]any)
					properties := schema["properties"].(map[string]any)
					switch mutation {
					case "missing":
						delete(properties, field.name)
					case "optional":
						required := schema["required"].([]any)
						schema["required"] = slices.DeleteFunc(required, func(value any) bool { return value == field.name })
					case "wrong type":
						properties[field.name] = map[string]any{"type": field.wrongType}
					}
				})
				if _, err := contract.Validate(mutated, surface); err == nil {
					t.Fatal("required workbench display field drift unexpectedly validated")
				}
			})
		}
	}
}

func assertProblemMapping(t *testing.T, actual map[string]int, actualRecovery map[string]contract.ProblemRecovery) {
	t.Helper()
	codes := []transport.ErrorCode{
		transport.CodeInvalidArgument,
		transport.CodeUnauthenticated,
		transport.CodeForbidden,
		transport.CodeNotFound,
		transport.CodeConflict,
		transport.CodeResourceLimit,
		transport.CodeServiceUnavailable,
		transport.CodeInternal,
	}
	want := make(map[string]int, len(codes))
	wantRecovery := make(map[string]contract.ProblemRecovery, len(codes))
	for _, code := range codes {
		problem := transport.NewProblem(code, "safe", "request")
		if err := problem.Validate(); err != nil {
			t.Fatalf("production Problem %q: %v", code, err)
		}
		want[string(code)] = problem.Status
		wantRecovery[string(code)] = contract.ProblemRecovery{
			Retryable: problem.Retryable, UserAction: string(problem.UserAction),
		}
	}
	if !reflect.DeepEqual(actual, want) {
		t.Fatalf("Problem status mapping = %#v, want %#v", actual, want)
	}
	if !reflect.DeepEqual(actualRecovery, wantRecovery) {
		t.Fatalf("Problem recovery mapping = %#v, want %#v", actualRecovery, wantRecovery)
	}
}

func mutateObject(t *testing.T, raw []byte, mutate func(map[string]any)) []byte {
	t.Helper()
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	mutate(document)
	encoded, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(encoded, '\n')
}

func cloneJSONValue(t *testing.T, value any) any {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var clone any
	if err := json.Unmarshal(encoded, &clone); err != nil {
		t.Fatal(err)
	}
	return clone
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	current, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for depth := 0; depth < 8; depth++ {
		module, readErr := os.ReadFile(filepath.Join(current, "go.mod"))
		if readErr == nil && bytes.Contains(module, []byte("module github.com/mt-hub8/MindWeaver/v2")) {
			return current
		}
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		current = parent
	}
	t.Fatal("locate v2 module root")
	return ""
}

func sortRoutes(routes []routeIdentity) {
	sort.Slice(routes, func(left, right int) bool {
		if routes[left].Path != routes[right].Path {
			return routes[left].Path < routes[right].Path
		}
		return routes[left].Method < routes[right].Method
	})
}

func sortedKeys[T any](values map[string]T) []string {
	result := make([]string, 0, len(values))
	for key := range values {
		result = append(result, key)
	}
	sort.Strings(result)
	return result
}

func mustRead(t *testing.T, filename string) []byte {
	t.Helper()
	contents, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}
	return contents
}

func ExampleValidateEmbedded() {
	snapshot, err := contract.ValidateEmbedded()
	if err != nil {
		panic(err)
	}
	fmt.Println(len(snapshot.Routes))
	// Output: 50
}
