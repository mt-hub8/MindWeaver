package v1_test

import (
	"bytes"
	"sort"
	"strings"
	"testing"

	contract "github.com/mt-hub8/MindWeaver/v2/openapi/v1"
)

func TestContractFailsClosed(t *testing.T) {
	t.Parallel()
	openAPI, surface := contract.Documents()
	tests := []struct {
		name   string
		mutate func([]byte) []byte
	}{
		{
			name: "unknown root field",
			mutate: func(raw []byte) []byte {
				return mutateObject(t, raw, func(document map[string]any) { document["unknown"] = true })
			},
		},
		{
			name: "unknown schema vocabulary",
			mutate: func(raw []byte) []byte {
				return mutateObject(t, raw, func(document map[string]any) {
					problem := document["components"].(map[string]any)["schemas"].(map[string]any)["Problem"].(map[string]any)
					problem["nullable"] = true
				})
			},
		},
		{
			name: "duplicate operation id",
			mutate: func(raw []byte) []byte {
				return mutateObject(t, raw, func(document map[string]any) {
					paths := document["paths"].(map[string]any)
					paths["/api/v1/runtime"].(map[string]any)["get"].(map[string]any)["operationId"] = "getDiagnostics"
				})
			},
		},
		{
			name: "unimplemented route",
			mutate: func(raw []byte) []byte {
				return mutateObject(t, raw, func(document map[string]any) {
					operation := cloneJSONValue(t, document["paths"].(map[string]any)["/api/v1/runtime"].(map[string]any)["get"])
					operation.(map[string]any)["operationId"] = "unimplemented"
					document["paths"].(map[string]any)["/api/v1/unimplemented"] = map[string]any{"get": operation}
				})
			},
		},
		{
			name: "unsupported method",
			mutate: func(raw []byte) []byte {
				return mutateObject(t, raw, func(document map[string]any) {
					item := document["paths"].(map[string]any)["/api/v1/runtime"].(map[string]any)
					item["trace"] = cloneJSONValue(t, item["get"])
				})
			},
		},
		{
			name: "unbounded path",
			mutate: func(raw []byte) []byte {
				return mutateObject(t, raw, func(document map[string]any) {
					operation := cloneJSONValue(t, document["paths"].(map[string]any)["/api/v1/runtime"].(map[string]any)["get"])
					operation.(map[string]any)["operationId"] = "tooLong"
					document["paths"].(map[string]any)["/api/v1/"+strings.Repeat("x", 200)] = map[string]any{"get": operation}
				})
			},
		},
		{
			name: "unresolved reference",
			mutate: func(raw []byte) []byte {
				return mutateObject(t, raw, func(document map[string]any) {
					response := document["paths"].(map[string]any)["/api/v1/runtime"].(map[string]any)["get"].(map[string]any)["responses"].(map[string]any)["200"].(map[string]any)
					response["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"] = "#/components/schemas/Missing"
				})
			},
		},
		{
			name: "invented etag",
			mutate: func(raw []byte) []byte {
				return mutateObject(t, raw, func(document map[string]any) {
					operation := document["paths"].(map[string]any)["/api/v1/runtime"].(map[string]any)["get"].(map[string]any)
					operation["parameters"] = []any{map[string]any{
						"in": "header", "name": "If-Match", "schema": map[string]any{"type": "string"},
					}}
				})
			},
		},
		{
			name: "missing idempotency header",
			mutate: func(raw []byte) []byte {
				return mutateObject(t, raw, func(document map[string]any) {
					operation := document["paths"].(map[string]any)["/api/v1/ask"].(map[string]any)["post"].(map[string]any)
					parameters := operation["parameters"].([]any)
					operation["parameters"] = parameters[:1]
				})
			},
		},
		{
			name: "wrong problem response",
			mutate: func(raw []byte) []byte {
				return mutateObject(t, raw, func(document map[string]any) {
					responses := document["paths"].(map[string]any)["/api/v1/answers"].(map[string]any)["get"].(map[string]any)["responses"].(map[string]any)
					responses["503"].(map[string]any)["$ref"] = "#/components/responses/Problem500"
				})
			},
		},
		{
			name: "problem required field drift",
			mutate: func(raw []byte) []byte {
				return mutateObject(t, raw, func(document map[string]any) {
					problem := document["components"].(map[string]any)["schemas"].(map[string]any)["Problem"].(map[string]any)
					problem["required"] = []any{"code", "status", "title", "type"}
				})
			},
		},
		{
			name: "closed success response",
			mutate: func(raw []byte) []byte {
				return mutateObject(t, raw, func(document map[string]any) {
					schema := document["components"].(map[string]any)["schemas"].(map[string]any)["AnswerEnvelope"].(map[string]any)
					schema["additionalProperties"] = false
				})
			},
		},
		{
			name: "Problem recovery decision drift",
			mutate: func(raw []byte) []byte {
				return mutateObject(t, raw, func(document map[string]any) {
					problem := document["components"].(map[string]any)["schemas"].(map[string]any)["Problem"].(map[string]any)
					recovery := problem["x-mindweaver-recovery-by-code"].(map[string]any)
					recovery["CONFLICT"].(map[string]any)["userAction"] = "retry_later"
				})
			},
		},
		{
			name: "Problem false retryability missing",
			mutate: func(raw []byte) []byte {
				return mutateObject(t, raw, func(document map[string]any) {
					problem := document["components"].(map[string]any)["schemas"].(map[string]any)["Problem"].(map[string]any)
					recovery := problem["x-mindweaver-recovery-by-code"].(map[string]any)
					delete(recovery["CONFLICT"].(map[string]any), "retryable")
				})
			},
		},
		{
			name: "open strict request",
			mutate: func(raw []byte) []byte {
				return mutateObject(t, raw, func(document map[string]any) {
					schema := document["components"].(map[string]any)["schemas"].(map[string]any)["AskRequest"].(map[string]any)
					schema["additionalProperties"] = true
				})
			},
		},
		{
			name: "closed inline success response",
			mutate: func(raw []byte) []byte {
				return mutateObject(t, raw, func(document map[string]any) {
					page := document["components"].(map[string]any)["schemas"].(map[string]any)["CollectionMembersPage"].(map[string]any)
					members := page["properties"].(map[string]any)["members"].(map[string]any)
					members["items"].(map[string]any)["additionalProperties"] = false
				})
			},
		},
		{
			name: "pending Answer completedAt drift",
			mutate: func(raw []byte) []byte {
				return mutateObject(t, raw, func(document map[string]any) {
					answer := document["components"].(map[string]any)["schemas"].(map[string]any)["Answer"].(map[string]any)
					pending := answer["oneOf"].([]any)[0].(map[string]any)["properties"].(map[string]any)
					pending["completedAt"] = map[string]any{"format": "date-time", "type": "string"}
				})
			},
		},
		{
			name: "Answer parent completedAt drift",
			mutate: func(raw []byte) []byte {
				return mutateObject(t, raw, func(document map[string]any) {
					answer := document["components"].(map[string]any)["schemas"].(map[string]any)["Answer"].(map[string]any)
					answer["properties"].(map[string]any)["completedAt"] = map[string]any{"format": "date-time", "type": "string"}
				})
			},
		},
		{
			name: "Message citation reference drift",
			mutate: func(raw []byte) []byte {
				return mutateObject(t, raw, func(document map[string]any) {
					message := document["components"].(map[string]any)["schemas"].(map[string]any)["Message"].(map[string]any)
					citations := message["properties"].(map[string]any)["citations"].(map[string]any)
					citations["items"].(map[string]any)["$ref"] = "#/components/schemas/Identifier"
				})
			},
		},
		{
			name: "user Message recovery drift",
			mutate: func(raw []byte) []byte {
				return mutateObject(t, raw, func(document map[string]any) {
					message := document["components"].(map[string]any)["schemas"].(map[string]any)["Message"].(map[string]any)
					user := message["oneOf"].([]any)[0].(map[string]any)["properties"].(map[string]any)
					user["reconcileAfter"] = map[string]any{"format": "date-time", "type": "string"}
				})
			},
		},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if _, err := contract.Validate(test.mutate(openAPI), surface); err == nil {
				t.Fatal("mutated OpenAPI unexpectedly validated")
			}
		})
	}
	t.Run("duplicate json key", func(t *testing.T) {
		needle := []byte("\"openapi\": \"3.1.0\"")
		duplicate := []byte("\"openapi\": \"3.1.0\",\n  \"openapi\": \"3.1.0\"")
		mutated := bytes.Replace(openAPI, needle, duplicate, 1)
		if bytes.Equal(mutated, openAPI) {
			t.Fatal("duplicate-key mutation did not apply")
		}
		if _, err := contract.Validate(mutated, surface); err == nil {
			t.Fatal("duplicate JSON key unexpectedly validated")
		}
	})
	t.Run("unknown surface field", func(t *testing.T) {
		mutated := mutateObject(t, surface, func(document map[string]any) { document["unknown"] = true })
		if _, err := contract.Validate(openAPI, mutated); err == nil {
			t.Fatal("unknown surface field unexpectedly validated")
		}
	})
	for _, packagePath := range []string{
		"internal/agent", "internal/batchrunner", "internal/cachestore", "internal/hybridsearch",
		"internal/kbhealth", "internal/qdrantclient", "internal/queryunderstandingservice", "internal/storagesummary",
	} {
		t.Run("forbidden production package "+packagePath, func(t *testing.T) {
			mutated := mutateObject(t, surface, func(document map[string]any) {
				packages := append(document["packages"].([]any), packagePath)
				sort.Slice(packages, func(left, right int) bool { return packages[left].(string) < packages[right].(string) })
				document["packages"] = packages
				command := document["commands"].([]any)[0].(map[string]any)
				commandPackages := append(command["packages"].([]any), packagePath)
				sort.Slice(commandPackages, func(left, right int) bool {
					return commandPackages[left].(string) < commandPackages[right].(string)
				})
				command["packages"] = commandPackages
			})
			if _, err := contract.Validate(openAPI, mutated); err == nil {
				t.Fatalf("forbidden production package %q unexpectedly validated", packagePath)
			} else if !strings.Contains(err.Error(), "forbidden segment") {
				t.Fatalf("forbidden production package %q failed for the wrong reason: %v", packagePath, err)
			}
		})
	}
	t.Run("all zero command source digest", func(t *testing.T) {
		mutated := mutateObject(t, surface, func(document map[string]any) {
			document["commands"].([]any)[0].(map[string]any)["sourceManifestSHA256"] = strings.Repeat("0", 64)
		})
		if _, err := contract.Validate(openAPI, mutated); err == nil {
			t.Fatal("all-zero command source digest unexpectedly validated")
		}
	})
	t.Run("invalid external module identity", func(t *testing.T) {
		mutated := mutateObject(t, surface, func(document map[string]any) {
			discovery := document["productionDiscovery"].(map[string]any)
			discovery["externalModules"] = []any{"github.com/example/mysql@v1.0.0#h1:not-a-sha256"}
		})
		if _, err := contract.Validate(openAPI, mutated); err == nil {
			t.Fatal("invalid external module identity unexpectedly validated")
		}
	})
	t.Run("non-semver external module version", func(t *testing.T) {
		mutated := mutateObject(t, surface, func(document map[string]any) {
			discovery := document["productionDiscovery"].(map[string]any)
			modules := discovery["externalModules"].([]any)
			original := modules[0].(string)
			at := strings.LastIndex(original, "@")
			hash := strings.LastIndex(original, "#h1:")
			invalid := original[:at] + "@vgarbage" + original[hash:]
			modules[0] = invalid
			sort.Slice(modules, func(left, right int) bool { return modules[left].(string) < modules[right].(string) })
			for _, rawCommand := range document["commands"].([]any) {
				command := rawCommand.(map[string]any)
				owned := command["externalModules"].([]any)
				for index := range owned {
					if owned[index] == original {
						owned[index] = invalid
					}
				}
				sort.Slice(owned, func(left, right int) bool { return owned[left].(string) < owned[right].(string) })
			}
		})
		if _, err := contract.Validate(openAPI, mutated); err == nil {
			t.Fatal("non-semver external module version unexpectedly validated")
		}
	})
	t.Run("forbidden external module terminal segment", func(t *testing.T) {
		mutated := mutateObject(t, surface, func(document map[string]any) {
			discovery := document["productionDiscovery"].(map[string]any)
			discovery["externalModules"] = []any{"github.com/acme/agent@v1.0.0#h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}
		})
		if _, err := contract.Validate(openAPI, mutated); err == nil {
			t.Fatal("forbidden external module terminal segment unexpectedly validated")
		}
	})
	t.Run("forbidden legacy backend external module", func(t *testing.T) {
		const mysqlModule = "github.com/go-sql-driver/mysql@v1.9.3#h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
		mutated := mutateObject(t, surface, func(document map[string]any) {
			discovery := document["productionDiscovery"].(map[string]any)
			modules := append(discovery["externalModules"].([]any), mysqlModule)
			sort.Slice(modules, func(left, right int) bool { return modules[left].(string) < modules[right].(string) })
			discovery["externalModules"] = modules
			command := document["commands"].([]any)[0].(map[string]any)
			commandModules := append(command["externalModules"].([]any), mysqlModule)
			sort.Slice(commandModules, func(left, right int) bool { return commandModules[left].(string) < commandModules[right].(string) })
			command["externalModules"] = commandModules
		})
		if _, err := contract.Validate(openAPI, mutated); err == nil {
			t.Fatal("forbidden legacy backend external module unexpectedly validated")
		}
	})
	t.Run("evidence main outside excluded roots", func(t *testing.T) {
		mutated := mutateObject(t, surface, func(document map[string]any) {
			discovery := document["productionDiscovery"].(map[string]any)
			discovery["evidenceOnlyMainPackages"] = []any{"tools/hidden"}
		})
		if _, err := contract.Validate(openAPI, mutated); err == nil {
			t.Fatal("evidence-only main outside excluded roots unexpectedly validated")
		}
	})
	t.Run("missing command package ownership", func(t *testing.T) {
		mutated := mutateObject(t, surface, func(document map[string]any) {
			command := document["commands"].([]any)[0].(map[string]any)
			packages := command["packages"].([]any)
			command["packages"] = append([]any(nil), packages[1:]...)
		})
		if _, err := contract.Validate(openAPI, mutated); err == nil {
			t.Fatal("missing command package ownership unexpectedly validated")
		}
	})
	t.Run("missing command module ownership", func(t *testing.T) {
		mutated := mutateObject(t, surface, func(document map[string]any) {
			command := document["commands"].([]any)[0].(map[string]any)
			modules := command["externalModules"].([]any)
			command["externalModules"] = append([]any(nil), modules[1:]...)
		})
		if _, err := contract.Validate(openAPI, mutated); err == nil {
			t.Fatal("missing command module ownership unexpectedly validated")
		}
	})
	t.Run("global package without command owner", func(t *testing.T) {
		mutated := mutateObject(t, surface, func(document map[string]any) {
			packages := append(document["packages"].([]any), "internal/unused")
			sort.Slice(packages, func(left, right int) bool { return packages[left].(string) < packages[right].(string) })
			document["packages"] = packages
		})
		if _, err := contract.Validate(openAPI, mutated); err == nil {
			t.Fatal("global package without command owner unexpectedly validated")
		}
	})
	t.Run("command package outside library roots", func(t *testing.T) {
		mutated := mutateObject(t, surface, func(document map[string]any) {
			command := document["commands"].([]any)[0].(map[string]any)
			commandPackages := command["packages"].([]any)
			commandPackages[0] = "cmd/mindweaver"
			sort.Slice(commandPackages, func(left, right int) bool { return commandPackages[left].(string) < commandPackages[right].(string) })
			packages := document["packages"].([]any)
			for index := range packages {
				if packages[index] == "internal/app" {
					packages[index] = "cmd/mindweaver"
				}
			}
			sort.Slice(packages, func(left, right int) bool { return packages[left].(string) < packages[right].(string) })
		})
		if _, err := contract.Validate(openAPI, mutated); err == nil {
			t.Fatal("command package outside library roots unexpectedly validated")
		}
	})
}
