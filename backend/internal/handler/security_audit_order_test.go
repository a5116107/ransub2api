package handler

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type promptAuditOrderCase struct {
	file       string
	function   string
	auditToken string
}

func TestPromptAuditGatePrecedesAccountBillingAndUpstreamSideEffects(t *testing.T) {
	tests := []promptAuditOrderCase{
		{file: "gateway_handler.go", function: "Messages", auditToken: "checkSecurityAudit"},
		{file: "gateway_handler_chat_completions.go", function: "ChatCompletions", auditToken: "checkSecurityAudit"},
		{file: "gateway_handler_responses.go", function: "Responses", auditToken: "checkSecurityAudit"},
		{file: "gemini_v1beta_handler.go", function: "GeminiV1BetaModels", auditToken: "checkSecurityAudit"},
		{file: "gemini_cached_contents_handler.go", function: "GeminiCachedContentsCreate", auditToken: "checkSecurityAudit"},
		{file: "openai_gateway_handler.go", function: "Responses", auditToken: "checkSecurityAudit"},
		{file: "openai_gateway_handler.go", function: "Messages", auditToken: "checkSecurityAudit"},
		{file: "openai_chat_completions.go", function: "ChatCompletions", auditToken: "checkSecurityAudit"},
		{file: "openai_images.go", function: "Images", auditToken: "checkSecurityAudit"},
		{file: "grok_media.go", function: "handleGrokMedia", auditToken: "checkSecurityAudit"},
		{file: "openai_embeddings.go", function: "Embeddings", auditToken: "checkSecurityAudit"},
		{file: "openai_alpha_search.go", function: "AlphaSearch", auditToken: "checkSecurityAudit"},
		{file: "image_task_handler.go", function: "Submit", auditToken: "checkSecurityAuditBeforeSubmit"},
		{file: "batch_image_handler.go", function: "Submit", auditToken: "checkSecurityAuditBeforeSubmit"},
	}
	for _, tt := range tests {
		t.Run(tt.file+"/"+tt.function, func(t *testing.T) {
			violations, err := promptAuditOrderViolations(goFunctionSource(t, tt.file, tt.function), tt.auditToken)
			require.NoError(t, err)
			require.Empty(t, violations)
		})
	}
}

// This is a source-order regression, not proof of control-flow dominance.
// Actual blocking media requests are covered by the handler flow tests.
func promptAuditOrderViolations(source, auditToken string) ([]string, error) {
	parsed, err := parser.ParseFile(token.NewFileSet(), "audit.go", "package handler\n"+source, 0)
	if err != nil {
		return nil, err
	}
	audit := token.NoPos
	var effects []*ast.CallExpr
	var names []string
	ast.Inspect(parsed, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		var name string
		switch fun := call.Fun.(type) {
		case *ast.SelectorExpr:
			name = fun.Sel.Name
		case *ast.Ident:
			name = fun.Name
		}
		if name == auditToken && (audit == token.NoPos || call.Pos() < audit) {
			audit = call.Pos()
		}
		// This helper only queries an existing task after authentication and
		// independently rejects generation endpoints. It does not generate.
		forward := strings.HasPrefix(name, "Forward") && name != "ForwardRegionalVideoQuery"
		switch name {
		case "CheckBillingEligibility", "acquireResponsesUserSlot", "AcquireUserSlot", "TryAcquireUserSlot", "acquireImageGenerationSlot", "Create", "Submit":
			forward = true
		}
		if forward || strings.HasPrefix(name, "SelectAccount") {
			effects, names = append(effects, call), append(names, name)
		}
		return true
	})
	var violations []string
	if audit == token.NoPos {
		violations = append(violations, "missing Prompt Audit gate")
	}
	if len(effects) == 0 {
		violations = append(violations, "coverage case has no generation or admission side effect")
	}
	for i, effect := range effects {
		if audit == token.NoPos || audit >= effect.Pos() {
			violations = append(violations, fmt.Sprintf("%s must run before %s", auditToken, names[i]))
		}
	}
	return violations, nil
}

func TestPromptAuditOrderCheckerUsesCallsNotNamesInCommentsOrStrings(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"normal", `h.checkSecurityAudit(); h.ForwardResponses()`, true},
		{"query then guarded generation", `h.ForwardRegionalVideoQuery(); h.checkSecurityAudit(); h.ForwardGrokMedia()`, true},
		{"unguarded generation", `h.ForwardResponses(); h.checkSecurityAudit()`, false},
		{"other forward", `h.ForwardCustom(); h.checkSecurityAudit()`, false},
		{"query only", `h.ForwardRegionalVideoQuery(); h.checkSecurityAudit()`, false},
		{"comment gate", "/* h.checkSecurityAudit() */ h.Forward()", false},
		{"string gate", `s := "h.checkSecurityAudit()"; h.Forward()`, false},
		{"string forward", `s := "h.Forward()"; h.checkSecurityAudit(); h.Forward()`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			violations, err := promptAuditOrderViolations("func fixture() {"+tc.body+"}", "checkSecurityAudit")
			require.NoError(t, err)
			require.Equal(t, tc.valid, len(violations) == 0, "%v", violations)
		})
	}
}

func goFunctionSource(t *testing.T, filename, functionName string) string {
	t.Helper()
	raw, err := os.ReadFile(filename)
	require.NoError(t, err)
	files := token.NewFileSet()
	parsed, err := parser.ParseFile(files, filename, raw, 0)
	require.NoError(t, err)
	for _, declaration := range parsed.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Name.Name != functionName || function.Body == nil {
			continue
		}
		start := files.Position(function.Pos()).Offset
		end := files.Position(function.End()).Offset
		require.Greater(t, end, start)
		return string(raw[start:end])
	}
	t.Fatalf("function %s not found in %s", functionName, filename)
	return ""
}
