package audit

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
)

// Finding 表示静态红线扫描器在 AI 生成的 Go 代码中抓出的一条高危架构缺陷。
type Finding struct {
	RuleID  string
	Line    int
	Message string
	FixHint string
}

func (f Finding) String() string {
	return fmt.Sprintf("[%s] line %d: %s | 建议修复: %s", f.RuleID, f.Line, f.Message, f.FixHint)
}

// ScanSource 使用 Go 标准库 go/parser + go/ast 实现零依赖“AI 生成代码架构红线扫描器”。
// 展示架构师如何把口头 Review 经验沉淀为自动化 CI 门禁，拦截 AI 高频犯错模式：
// 1. NO_CTX_IN_STRUCT       : 严禁把 context.Context 存进结构体字段
// 2. NO_TIME_AFTER_IN_LOOP  : 严禁在 for 循环内调用 time.After（Timer 泄漏）
// 3. NO_BARE_LISTEN_SERVE   : 严禁裸调 http.ListenAndServe / gin.Default（无超时无优雅停机）
// 4. NO_BARE_HTTP_HELPER    : 严禁直接调 http.Get/http.Post（使用无超时的 DefaultClient）
// 5. NO_UNBOUNDED_GO_LOOP   : 警惕在 for 循环里直接无上限起 go func()（无背压打爆内存与连接池）
func ScanSource(filename, src string) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, src, 0)
	if err != nil {
		return nil, err
	}

	findings := make([]Finding, 0)

	// 1. 检查结构体字段是否私藏 context.Context
	ast.Inspect(file, func(n ast.Node) bool {
		st, ok := n.(*ast.StructType)
		if !ok {
			return true
		}
		for _, field := range st.Fields.List {
			if isSelector(field.Type, "context", "Context") {
				findings = append(findings, Finding{
					RuleID:  "NO_CTX_IN_STRUCT",
					Line:    fset.Position(field.Pos()).Line,
					Message: "检测到在 struct 字段中存储了 context.Context",
					FixHint: "删除结构体中的 ctx 字段，改为作为每个方法的第一个参数显式传入",
				})
			}
		}
		return true
	})

	// 2. 检查危险的标准库/框架无保护调用（http.ListenAndServe / gin.Default / http.Get / http.Post）
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		line := fset.Position(call.Pos()).Line
		switch {
		case isSelector(call.Fun, "http", "ListenAndServe") || isSelector(call.Fun, "gin", "Default"):
			findings = append(findings, Finding{
				RuleID:  "NO_BARE_LISTEN_SERVE",
				Line:    line,
				Message: "检测到裸调用 http.ListenAndServe 或 gin.Default()",
				FixHint: "改用 gin.New() + 显式配置四大超时的 *http.Server + signal.NotifyContext 优雅停机",
			})
		case isSelector(call.Fun, "http", "Get") || isSelector(call.Fun, "http", "Post"):
			findings = append(findings, Finding{
				RuleID:  "NO_BARE_HTTP_HELPER",
				Line:    line,
				Message: "检测到直接调用 http.Get / http.Post（底层 DefaultClient 无超时保护）",
				FixHint: "全局复用带显式 Transport 与 Timeout 的 *http.Client，并使用 http.NewRequestWithContext",
			})
		}
		return true
	})

	// 3. 检查 for/range 循环内的两大高频并发泄漏/无背压坑：time.After(...) 与无限制 go ...
	var walkLoop func(node ast.Node, inLoop bool)
	walkLoop = func(node ast.Node, inLoop bool) {
		if node == nil {
			return
		}
		switch x := node.(type) {
		case *ast.ForStmt:
			walkLoop(x.Init, inLoop)
			walkLoop(x.Cond, inLoop)
			walkLoop(x.Post, inLoop)
			walkLoop(x.Body, true)
			return
		case *ast.RangeStmt:
			walkLoop(x.X, inLoop)
			walkLoop(x.Body, true)
			return
		case *ast.CallExpr:
			if inLoop && isSelector(x.Fun, "time", "After") {
				findings = append(findings, Finding{
					RuleID:  "NO_TIME_AFTER_IN_LOOP",
					Line:    fset.Position(x.Pos()).Line,
					Message: "检测到在循环内调用 time.After(...)，高频循环会累积大量未释放 Timer",
					FixHint: "在循环外创建 time.NewTimer + defer timer.Stop()，每轮复用 Reset",
				})
			}
		case *ast.GoStmt:
			if inLoop {
				findings = append(findings, Finding{
					RuleID:  "NO_UNBOUNDED_GO_LOOP",
					Line:    fset.Position(x.Pos()).Line,
					Message: "检测到在循环内直接启动 go 协程（疑似缺乏并发度背压控制）",
					FixHint: "改用固定 Worker Pool 或 errgroup.SetLimit(N) 限制最大并发度，并确保监听 ctx.Done()",
				})
			}
		}
		ast.Inspect(node, func(child ast.Node) bool {
			if child == nil || child == node {
				return true
			}
			switch child.(type) {
			case *ast.ForStmt, *ast.RangeStmt, *ast.CallExpr, *ast.GoStmt:
				walkLoop(child, inLoop)
				return false
			}
			return true
		})
	}
	walkLoop(file, false)

	return findings, nil
}

func isSelector(expr ast.Expr, pkgName, selName string) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	ident, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	return ident.Name == pkgName && sel.Sel.Name == selName
}
