package v1_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/mt-hub8/MindWeaver/v2/internal/localhttp"
	contract "github.com/mt-hub8/MindWeaver/v2/openapi/v1"
)

type routeIdentity struct {
	Method      string
	Path        string
	OperationID string
}

func assertRouteSurface(t *testing.T, root string, routes []contract.SurfaceRoute) {
	t.Helper()
	actual := extractAPIRoutes(t, filepath.Join(root, "internal", "app", "api.go"))
	actual = append(actual,
		routeIdentity{Method: http.MethodPost, Path: localhttp.BootstrapExchangePath, OperationID: "exchangeBootstrap"},
		routeIdentity{Method: http.MethodGet, Path: localhttp.HealthPath, OperationID: "getHealth"},
		routeIdentity{Method: http.MethodHead, Path: localhttp.HealthPath, OperationID: "headHealth"},
		routeIdentity{Method: http.MethodGet, Path: localhttp.CSRFRefreshPath, OperationID: "refreshCSRF"},
	)
	want := make([]routeIdentity, 0, len(routes))
	for _, route := range routes {
		want = append(want, routeIdentity{Method: route.Method, Path: route.Path, OperationID: route.OperationID})
	}
	sortRoutes(actual)
	sortRoutes(want)
	if !reflect.DeepEqual(actual, want) {
		t.Fatalf("production routes = %#v, contract = %#v", actual, want)
	}

	idempotent := map[string]bool{
		"answerFromPlan":     true,
		"createBackup":       true,
		"uploadDocument":     true,
		"createCollection":   true,
		"createConversation": true,
		"ask":                true,
	}
	for _, route := range routes {
		if (route.IdempotencyKey == "required") != idempotent[route.OperationID] {
			t.Fatalf("%s idempotency metadata drift", route.OperationID)
		}
		business := strings.HasPrefix(route.Path, "/api/v1/")
		wantSession := business || route.Path == localhttp.CSRFRefreshPath
		if wantSession != (route.Session == "required") {
			t.Fatalf("%s session metadata drift", route.OperationID)
		}
		wantCSRF := business && route.Method != http.MethodGet && route.Method != http.MethodHead
		if wantCSRF != (route.CSRF == "required") {
			t.Fatalf("%s CSRF metadata drift", route.OperationID)
		}
	}
}

func extractAPIRoutes(t *testing.T, filename string) []routeIdentity {
	t.Helper()
	contents, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), filename, contents, 0)
	if err != nil {
		t.Fatal(err)
	}
	handlerOperations := map[string]string{
		"listContexts":        "listContexts",
		"saveContext":         "saveContext",
		"forgetContext":       "forgetContext",
		"recallContext":       "recallContext",
		"listContextSessions": "listContextSessions",
		"clearContextSession": "clearContextSession",
		"contextHistory":      "contextHistory",
		"appendContextTurn":   "appendContextTurn",
		"contextChat":         "contextChat",
		"runtime":             "getRuntime", "diagnostics": "getDiagnostics", "upload": "uploadDocument",
		"createBackup": "createBackup", "backupStatus": "getBackupStatus", "cancelBackup": "cancelBackup",
		"documents": "listDocuments", "retryDocumentIngestion": "retryDocumentIngestion",
		"trashDocument": "trashDocument", "restoreDocument": "restoreDocument", "purgeDocument": "purgeDocument",
		"purgeStatus": "getPurgeStatus", "purges": "listPurges", "job": "getJob", "cancelJob": "cancelJob",
		"search": "search", "createCollection": "createCollection", "collections": "listCollections",
		"renameCollection": "renameCollection", "deleteCollection": "deleteCollection",
		"addCollectionMember": "addCollectionMember", "collectionMembers": "listCollectionMembers",
		"removeCollectionMember": "removeCollectionMember", "ollamaConfiguration": "getOllamaConfiguration",
		"configureOllama": "configureOllama", "probeOllama": "probeOllama",
		"createConversation": "createConversation", "conversations": "listConversations",
		"deleteConversation": "deleteConversation", "conversationMessages": "listConversationMessages",
		"ask": "ask", "answer": "getAnswer",
		"previewAnswerPlan": "previewAnswerPlan", "answerFromPlan": "answerFromPlan",
		"previewAssistant": "previewAssistant", "executeAssistant": "executeAssistant",
		"assistantConfiguration": "getAssistantConfiguration",
	}
	var result []routeIdentity
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Name.Name != "Register" || function.Recv == nil {
			continue
		}
		ast.Inspect(function.Body, func(node ast.Node) bool {
			assignment, ok := node.(*ast.AssignStmt)
			if !ok || len(assignment.Lhs) != 1 || len(assignment.Rhs) != 1 {
				return true
			}
			identifier, ok := assignment.Lhs[0].(*ast.Ident)
			literal, literalOK := assignment.Rhs[0].(*ast.CompositeLit)
			if !ok || !literalOK || identifier.Name != "routes" {
				return true
			}
			for _, element := range literal.Elts {
				routeLiteral, ok := element.(*ast.CompositeLit)
				if !ok || len(routeLiteral.Elts) != 3 {
					t.Fatalf("route registration is not a fixed three-field literal")
				}
				method := methodExpression(t, routeLiteral.Elts[0])
				path := pathExpression(t, routeLiteral.Elts[1])
				handler, ok := routeLiteral.Elts[2].(*ast.SelectorExpr)
				if !ok {
					t.Fatalf("route %s %s does not use an API method selector", method, path)
				}
				operationID, exists := handlerOperations[handler.Sel.Name]
				if !exists {
					t.Fatalf("handler %s is absent from the reviewed CORE operation map", handler.Sel.Name)
				}
				result = append(result, routeIdentity{Method: method, Path: path, OperationID: operationID})
			}
			return false
		})
	}
	if len(result) != 46 {
		t.Fatalf("extracted %d API routes, want 46", len(result))
	}
	return result
}

func methodExpression(t *testing.T, expression ast.Expr) string {
	t.Helper()
	selector, ok := expression.(*ast.SelectorExpr)
	if !ok {
		t.Fatalf("route method is not an http.Method selector")
	}
	methods := map[string]string{
		"MethodGet": http.MethodGet, "MethodPost": http.MethodPost, "MethodPut": http.MethodPut,
		"MethodDelete": http.MethodDelete, "MethodHead": http.MethodHead,
	}
	method, ok := methods[selector.Sel.Name]
	if !ok {
		t.Fatalf("unsupported production method selector %s", selector.Sel.Name)
	}
	return method
}

func pathExpression(t *testing.T, expression ast.Expr) string {
	t.Helper()
	binary, ok := expression.(*ast.BinaryExpr)
	if !ok || binary.Op != token.ADD {
		t.Fatalf("route path is not apiPrefix plus a fixed string")
	}
	prefix, ok := binary.X.(*ast.Ident)
	suffix, suffixOK := binary.Y.(*ast.BasicLit)
	if !ok || prefix.Name != "apiPrefix" || !suffixOK || suffix.Kind != token.STRING {
		t.Fatalf("route path is not apiPrefix plus a fixed string")
	}
	decoded, err := strconv.Unquote(suffix.Value)
	if err != nil {
		t.Fatal(err)
	}
	return "/api/v1" + decoded
}
