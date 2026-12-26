package v1_test

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	contract "github.com/mt-hub8/MindWeaver/v2/openapi/v1"
)

// This check is independent of release source digests, so the wire contract can
// be reviewed while unrelated production changes are still being completed.
func TestPlannedAnswerContractMatchesRegisteredViews(t *testing.T) {
	t.Parallel()
	snapshot, err := contract.ValidateEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	root := moduleRoot(t)
	assertRouteSurface(t, root, snapshot.Routes)
	openAPI, _ := contract.Documents()
	var document map[string]any
	if err := json.Unmarshal(openAPI, &document); err != nil {
		t.Fatal(err)
	}
	schemas := document["components"].(map[string]any)["schemas"].(map[string]any)
	for _, view := range []struct{ schema, file, name string }{
		{"AnswerPlanPreviewResponse", "api_answer_plans.go", "answerPlanView"},
		{"AnswerRetrieval", "api_rag.go", "answerRetrievalView"},
		{"Answer", "api_rag.go", "answerView"},
		{"Message", "api_rag.go", "messageView"},
	} {
		schema := schemas[view.schema].(map[string]any)
		properties := schema["properties"].(map[string]any)
		keys := make([]string, 0, len(properties))
		for key := range properties {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		actual := jsonViewFieldNames(t, filepath.Join(root, "internal", "app", view.file), view.name)
		if !reflect.DeepEqual(keys, actual) {
			t.Fatalf("%s schema fields = %v, Go view fields = %v", view.schema, keys, actual)
		}
	}
	for _, name := range []string{"AnswerPlanPreviewRequest", "AnswerFromPlanRequest"} {
		schema := schemas[name].(map[string]any)
		question := schema["properties"].(map[string]any)["question"].(map[string]any)
		if question["minLength"] != float64(3) || question["maxLength"] != nil || schema["additionalProperties"] != false {
			t.Fatalf("%s confuses the normalized byte limit with raw string length: %#v", name, question)
		}
		for _, phrase := range []string{"1024 UTF-8 bytes", "after trimming", "Tabs and newlines"} {
			if !strings.Contains(question["description"].(string), phrase) {
				t.Fatalf("%s omits normalization rule %q", name, phrase)
			}
		}
	}
	paths := document["paths"].(map[string]any)
	preview := paths["/api/v1/assistant/answer-plans"].(map[string]any)["post"].(map[string]any)
	confirmed := paths["/api/v1/assistant/answers"].(map[string]any)["post"].(map[string]any)
	for _, phrase := range []string{"private process-local cache", "No question hash is exposed", "never searches sources"} {
		if !strings.Contains(preview["description"].(string), phrase) {
			t.Fatalf("preview contract omits %q", phrase)
		}
	}
	for _, phrase := range []string{"durable replay before", "NO_CONTEXT", "original question", "at most eight", "current confirmed collection"} {
		if !strings.Contains(confirmed["description"].(string), phrase) {
			t.Fatalf("confirmed answer contract omits %q", phrase)
		}
	}
}

func TestPlannedAnswerProvenanceContractFailsClosed(t *testing.T) {
	t.Parallel()
	openAPI, surface := contract.Documents()
	if _, err := contract.Validate(openAPI, surface); err != nil {
		t.Fatalf("unmodified contract must validate before mutation tests: %v", err)
	}
	for _, mutation := range []struct {
		name   string
		schema string
		change func(map[string]any)
	}{
		{"preview leaks private question digest", "AnswerPlanPreviewResponse", func(s map[string]any) {
			s["properties"].(map[string]any)["questionSha256"] = map[string]any{"type": "string"}
		}},
		{"confirmation permits replaced search phrase", "AnswerFromPlanRequest", func(s map[string]any) {
			s["properties"].(map[string]any)["searchQuery"] = map[string]any{"type": "string"}
		}},
		{"confirmation limits raw padded length", "AnswerFromPlanRequest", func(s map[string]any) {
			s["properties"].(map[string]any)["question"].(map[string]any)["maxLength"] = 1024
		}},
		{"answer drops retrieval", "Answer", func(s map[string]any) {
			delete(s["properties"].(map[string]any), "retrieval")
		}},
		{"message makes retrieval optional", "Message", func(s map[string]any) {
			s["required"] = slices.DeleteFunc(s["required"].([]any), func(field any) bool { return field == "retrieval" })
		}},
		{"legacy answer cannot retain null retrieval", "Answer", func(s map[string]any) {
			s["properties"].(map[string]any)["retrieval"] = map[string]any{"$ref": "#/components/schemas/AnswerRetrieval"}
		}},
		{"user message allows invented retrieval", "Message", func(s map[string]any) {
			delete(s["oneOf"].([]any)[0].(map[string]any)["properties"].(map[string]any), "retrieval")
		}},
		{"provenance loses model config version", "AnswerRetrieval", func(s map[string]any) {
			delete(s["properties"].(map[string]any), "plannerConfigVersion")
		}},
		{"provenance loses prompt hash bounds", "AnswerRetrieval", func(s map[string]any) {
			delete(s["properties"].(map[string]any)["plannerPromptSha256"].(map[string]any), "pattern")
		}},
	} {
		t.Run(mutation.name, func(t *testing.T) {
			t.Parallel()
			mutated := mutateObject(t, openAPI, func(document map[string]any) {
				mutation.change(document["components"].(map[string]any)["schemas"].(map[string]any)[mutation.schema].(map[string]any))
			})
			if _, err := contract.Validate(mutated, surface); err == nil {
				t.Fatal("planned-answer contract drift unexpectedly validated")
			}
		})
	}
}

func jsonViewFieldNames(t *testing.T, filename, name string) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), filename, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, declaration := range file.Decls {
		general, ok := declaration.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, specification := range general.Specs {
			typ, ok := specification.(*ast.TypeSpec)
			if !ok || typ.Name.Name != name {
				continue
			}
			structure, ok := typ.Type.(*ast.StructType)
			if !ok {
				t.Fatalf("%s is not a struct", name)
			}
			var result []string
			for _, field := range structure.Fields.List {
				if field.Tag == nil {
					t.Fatalf("%s contains an untagged field", name)
				}
				tag, err := strconv.Unquote(field.Tag.Value)
				if err != nil {
					t.Fatal(err)
				}
				key := strings.Split(reflect.StructTag(tag).Get("json"), ",")[0]
				if key == "" || key == "-" {
					t.Fatalf("%s contains a non-wire field", name)
				}
				result = append(result, key)
			}
			sort.Strings(result)
			return result
		}
	}
	t.Fatalf("view %s is absent from %s", name, filename)
	return nil
}
