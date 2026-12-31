package midlevel

import (
	"fmt"

	"weesk/res/front"
	"weesk/res/utils"
)

// ============================================================================
// Ссылки.
//
// Ссылка — не значение, а второе имя цели:
//
//	int x = 10
//	int &y = x     // y — имя x
//	y = 115        // x == 115
//	int z = *y     // копия значения
//	int &z = y     // z указывает на x: цепочка ссылок схлопывается
//
// Значение из ссылки достаётся только явно, через '*'. Ссылка на ссылку
// невозможна: &y и 'int &z = y' дают адрес конечной цели.
//
// this/self — не ссылки: this — указатель на объект-приёмник, self — область
// видимости класса. Поэтому &this.field разрешён, а &self.method() — нет:
// результат вызова не лежит в переменной.
//
// Функция может возвращать ссылку, но только на то, что переживает вызов:
// глобальная переменная, объект-прототип, поле this.
// ============================================================================

// RefTarget — конечная цель ссылки после схлопывания цепочки.
type RefTarget struct {
	Type   string // Weesk-тип цели
	Root   string // имя корневой переменной/объекта ("" — результат ref-функции)
	Field  string // поле объекта, если ссылка на поле
	Object string // имя объекта для статического резолва поля/метода
	Global bool   // цель переживает текущий вызов: глобал, прототип, this или &-параметр
}

// isGlobalName — имя объявлено на верхнем уровне и не перекрыто локальным.
func (sa *SemanticAnalyzer) isGlobalName(name string) bool {
	if sa.GlobalScope == nil || sa.GlobalScope.ResolveLocal(name) == nil {
		return false
	}
	for s := sa.CurrentScope; s != nil; s = s.Parent {
		if s == sa.GlobalScope {
			return true
		}
		if s.ResolveLocal(name) != nil {
			return false
		}
	}
	return true
}

func (sa *SemanticAnalyzer) refTargetByName(name string) *RefTarget {
	if t := sa.RefTargets[name]; t != nil {
		return t
	}
	if sa.isGlobalName(name) {
		return sa.GlobalRefTargets[name]
	}
	return nil
}

func (sa *SemanticAnalyzer) isRefVarName(name string) bool {
	return sa.refTargetByName(name) != nil
}

// refTypeAccepts — ссылка обязана совпадать с типом цели по представлению в C.
func (sa *SemanticAnalyzer) refTypeAccepts(want, got string) bool {
	if got == "" || want == got {
		return true
	}
	if utils.IsArrayType(want) && utils.IsArrayType(got) {
		return sa.arrayArgCompatible(want, got)
	}
	return false
}

func (sa *SemanticAnalyzer) refCallTarget(call *front.CallExpr) *front.Function {
	if m, _ := sa.methodTarget(call); m != nil {
		return m
	}
	return sa.resolveFunction(sa.callLookupName(call))
}

// isRefExpr — выражение Produces ссылку, а не значение.
func (sa *SemanticAnalyzer) isRefExpr(node front.Node) bool {
	switch n := node.(type) {
	case *front.UnaryExpr:
		return n.Op == "&"
	case *front.Ident:
		return sa.isRefVarName(n.Name)
	case *front.CallExpr:
		if fn := sa.refCallTarget(n); fn != nil {
			return fn.ReturnsRef
		}
	}
	return false
}

// analyzeRefOperand — разбирает операнд ссылки, не ругаясь на саму ссылку.
func (sa *SemanticAnalyzer) analyzeRefOperand(expr front.Node) {
	if expr == nil {
		return
	}
	switch e := expr.(type) {
	case *front.Ident:
		// this — указатель на приёмник, self — квалификатор класса.
		// Значениями они не являются, но целью ссылки быть могут:
		// пригодность уже проверена в refTargetOf.
		if e.Name == "this" || e.Name == "self" {
			return
		}
	case *front.UnaryExpr:
		// '&x' — разбираем саму цель, а не узел '&'.
		if e.Op == "&" {
			sa.analyzeRefOperand(e.Expr)
			return
		}
	}
	sa.skipRefGuard = true
	sa.analyzeNode(expr)
}

// refTargetOf — куда указывает ссылочное выражение.
func (sa *SemanticAnalyzer) refTargetOf(expr front.Node, report bool) (*RefTarget, bool) {
	if expr == nil {
		return nil, false
	}
	switch e := expr.(type) {
	case *front.UnaryExpr:
		if e.Op == "&" {
			return sa.refTargetOf(e.Expr, report)
		}
		if report {
			sa.addError("1590",
				"'&' requires a named target — a variable, an object field or a function returning a reference",
				e.GetLine(), e.GetColumn(), sa.CurrentFile)
		}
		return nil, false

	case *front.Ident:
		if e.Name == "this" {
			if sa.CurrentObject == nil {
				if report {
					sa.addError("1584", "'this' is only available inside a class method",
						e.GetLine(), e.GetColumn(), sa.CurrentFile)
				}
				return nil, false
			}
			return &RefTarget{Type: "Object", Root: "this", Object: sa.CurrentObject.Name, Global: true}, true
		}
		if e.Name == "self" {
			if report {
				sa.addError("1590", "'self' is a class-scope qualifier — it has no address",
					e.GetLine(), e.GetColumn(), sa.CurrentFile)
			}
			return nil, false
		}
		if t := sa.refTargetByName(e.Name); t != nil {
			return t, true
		}
		if od := sa.objectByName(e.Name); od != nil {
			return &RefTarget{Type: "Object", Root: od.Name, Object: od.Name, Global: true}, true
		}
		sym := sa.CurrentScope.Resolve(e.Name)
		if sym == nil {
			if report {
				sa.addError("1514", fmt.Sprintf("Undefined identifier '%s'", e.Name),
					e.GetLine(), e.GetColumn(), sa.CurrentFile)
			}
			return nil, false
		}
		if sym.Kind == SYM_FUNCTION {
			if report {
				sa.addError("1590", fmt.Sprintf("Cannot take a reference to function '%s'", e.Name),
					e.GetLine(), e.GetColumn(), sa.CurrentFile)
			}
			return nil, false
		}
		if sym.IsConst {
			if report {
				sa.addError("1590",
					fmt.Sprintf("Cannot bind a reference to constant '%s' — a reference allows writing", e.Name),
					e.GetLine(), e.GetColumn(), sa.CurrentFile)
			}
			return nil, false
		}
		return &RefTarget{Type: sym.Type, Root: e.Name, Global: sa.isGlobalName(e.Name)}, true

	case *front.FieldAccess:
		return sa.refFieldTarget(e, report)

	case *front.CallExpr:
		fn := sa.refCallTarget(e)
		if fn == nil || !fn.ReturnsRef {
			if report {
				sa.addError("1590",
					"Cannot take a reference to a temporary value — the result is not stored in a variable",
					e.GetLine(), e.GetColumn(), sa.CurrentFile)
			}
			return nil, false
		}
		return &RefTarget{Type: fn.ReturnType, Object: fn.RefOrigin, Global: sa.refCallOutlives(e, fn)}, true
	}

	if report {
		sa.addError("1590",
			"'&' requires a named target — a variable, an object field or a function returning a reference",
			expr.GetLine(), expr.GetColumn(), sa.CurrentFile)
	}
	return nil, false
}

// refFieldTarget — &obj.field / &this.field.
func (sa *SemanticAnalyzer) refFieldTarget(fa *front.FieldAccess, report bool) (*RefTarget, bool) {
	base, odName := "", ""
	global := false

	switch {
	case fa.Object == "this":
		if sa.CurrentObject == nil {
			if report {
				sa.addError("1584", "'this' is only available inside a class method",
					fa.GetLine(), fa.GetColumn(), sa.CurrentFile)
			}
			return nil, false
		}
		base, odName, global = "this", sa.CurrentObject.Name, true

	case sa.objectByName(fa.Object) != nil:
		od := sa.objectByName(fa.Object)
		base, odName, global = od.Name, od.Name, true

	default:
		sym := sa.CurrentScope.Resolve(fa.Object)
		if sym == nil {
			if report {
				sa.addError("1514", fmt.Sprintf("Undefined identifier '%s'", fa.Object),
					fa.GetLine(), fa.GetColumn(), sa.CurrentFile)
			}
			return nil, false
		}
		if sym.Type != "Object" {
			if report {
				sa.addError("1590",
					fmt.Sprintf("Cannot take a reference to field '%s' of '%s' (type '%s') — only object fields have a stable address",
						fa.Field, fa.Object, sym.Type),
					fa.GetLine(), fa.GetColumn(), sa.CurrentFile)
			}
			return nil, false
		}
		base = fa.Object
		global = sa.isGlobalName(fa.Object)
		odName = sa.ObjectOrigin[fa.Object]
		if t := sa.refTargetByName(fa.Object); t != nil {
			odName = t.Object
			global = t.Global
		}
		if odName == "" {
			if report {
				sa.addError("1585",
					fmt.Sprintf("Cannot determine which object is inside '%s' — field '%s' cannot be resolved statically",
						fa.Object, fa.Field),
					fa.GetLine(), fa.GetColumn(), sa.CurrentFile)
			}
			return nil, false
		}
	}

	od := sa.objectByName(odName)
	f := sa.objectField(od, fa.Field)
	if f == nil {
		if report {
			sa.addError("1582", fmt.Sprintf("Object '%s' has no field '%s'", odName, fa.Field),
				fa.GetLine(), fa.GetColumn(), sa.CurrentFile)
		}
		return nil, false
	}
	if f.IsConst {
		if report {
			sa.addError("1590",
				fmt.Sprintf("Cannot bind a reference to constant field '%s' of object '%s'", fa.Field, odName),
				fa.GetLine(), fa.GetColumn(), sa.CurrentFile)
		}
		return nil, false
	}
	return &RefTarget{Type: f.Type, Root: base, Field: fa.Field, Object: odName, Global: global}, true
}

// analyzeRef — '&expr'.
func (sa *SemanticAnalyzer) analyzeRef(unary *front.UnaryExpr) front.Node {
	sa.refReadOK++
	_, ok := sa.refTargetOf(unary.Expr, true)
	sa.refReadOK--
	if ok {
		if call, isCall := unary.Expr.(*front.CallExpr); isCall {
			sa.analyzeRefOperand(call)
		}
	}
	return unary
}

// analyzeDeref — '*expr': копия значения цели.
func (sa *SemanticAnalyzer) analyzeDeref(unary *front.UnaryExpr) front.Node {
	sa.refReadOK++
	_, ok := sa.refTargetOf(unary.Expr, false)
	sa.refReadOK--
	if !ok {
		sa.addError("1591",
			"'*' requires a reference: a '&'-variable, a '&'-parameter or a call returning a reference",
			unary.GetLine(), unary.GetColumn(), sa.CurrentFile)
		sa.analyzeRefOperand(unary.Expr)
		return unary
	}
	if call, isCall := unary.Expr.(*front.CallExpr); isCall {
		sa.analyzeRefOperand(call)
	}
	return unary
}

func (sa *SemanticAnalyzer) refDeclType(decl *front.VarDecl) string {
	if decl.IsArray {
		elem := decl.ElemType
		if elem == "" {
			elem = "any"
		}
		return "arr[" + elem + "]"
	}
	return decl.Type
}

// analyzeRefVarDecl — 'T &name = target'.
func (sa *SemanticAnalyzer) analyzeRefVarDecl(decl *front.VarDecl) front.Node {
	if existing := sa.CurrentScope.ResolveLocal(decl.Name); existing != nil {
		sa.addError("1505", fmt.Sprintf("Variable '%s' already declared in this scope", decl.Name),
			decl.GetLine(), decl.GetColumn(), sa.CurrentFile)
		return decl
	}
	declType := sa.refDeclType(decl)
	if declType == "void" || declType == "any" || utils.IsUnionType(declType) {
		sa.addError("1599",
			fmt.Sprintf("Cannot declare a reference of type '%s' — the layout of the target must be known exactly", declType),
			decl.GetLine(), decl.GetColumn(), sa.CurrentFile)
		return decl
	}
	if !sa.isValidType(declType) && !utils.IsArrayType(declType) {
		sa.addError("1506", fmt.Sprintf("Unknown type '%s'", declType),
			decl.GetLine(), decl.GetColumn(), sa.CurrentFile)
		return decl
	}
	if decl.Expr == nil {
		sa.addError("1573", fmt.Sprintf("Reference '%s' requires a target", decl.Name),
			decl.GetLine(), decl.GetColumn(), sa.CurrentFile)
		return decl
	}

	sa.refReadOK++
	target, ok := sa.refTargetOf(decl.Expr, true)
	sa.refReadOK--
	if !ok {
		return decl
	}
	sa.analyzeRefOperand(decl.Expr)

	if !sa.refTypeAccepts(declType, target.Type) {
		sa.addError("1507",
			fmt.Sprintf("Type mismatch: cannot bind '%s&' to a target of type '%s'", declType, target.Type),
			decl.Expr.GetLine(), decl.Expr.GetColumn(), sa.CurrentFile)
		return decl
	}

	sym := sa.CurrentScope.Define(decl.Name, SYM_VARIABLE, declType, false)
	sym.IsConst = decl.IsConst
	sa.RefVars[decl.Name] = true
	sa.RefTargets[decl.Name] = target
	if declType == "Object" {
		sa.ObjectOrigin[decl.Name] = target.Object
		decl.CurrentObject = target.Object
	}
	return decl
}

// analyzeRefReturn — return из функции с '&'-возвратом.
func (sa *SemanticAnalyzer) analyzeRefReturn(ret *front.ReturnStmt) front.Node {
	fn := sa.CurrentFunction
	if ret.Expr == nil {
		sa.addError("1517", fmt.Sprintf("Expected a reference to '%s'", fn.ReturnType),
			ret.GetLine(), ret.GetColumn(), sa.CurrentFile)
		return ret
	}
	sa.refReadOK++
	target, ok := sa.refTargetOf(ret.Expr, true)
	sa.refReadOK--
	if !ok {
		return ret
	}
	sa.analyzeRefOperand(ret.Expr)

	if !target.Global {
		if target.Root == "" {
			sa.addError("1589",
				"Cannot return a reference to a temporary copy — it dies when this call ends",
				ret.GetLine(), ret.GetColumn(), sa.CurrentFile)
			return ret
		}
		sa.addError("1589",
			fmt.Sprintf("Cannot return a reference to local '%s' — only global variables, objects and 'this' outlive the call", target.Root),
			ret.GetLine(), ret.GetColumn(), sa.CurrentFile)
		return ret
	}
	if !sa.refTypeAccepts(fn.ReturnType, target.Type) {
		sa.addError("1516",
			fmt.Sprintf("Return type mismatch: expected '%s&', got '%s&'", fn.ReturnType, target.Type),
			ret.GetLine(), ret.GetColumn(), sa.CurrentFile)
	}
	return ret
}

// registerGlobalRef — глобальная ссылка: цель обязана быть глобальной.
func (sa *SemanticAnalyzer) registerGlobalRef(g *front.VarDecl) {
	if existing := sa.GlobalScope.ResolveLocal(g.Name); existing != nil {
		sa.addError("1500", fmt.Sprintf("Global constant '%s' already declared", g.Name),
			g.GetLine(), g.GetColumn(), sa.CurrentFile)
		return
	}
	declType := sa.refDeclType(g)
	if declType == "void" || declType == "any" || utils.IsUnionType(declType) {
		sa.addError("1599",
			fmt.Sprintf("Cannot declare a global reference of type '%s'", declType),
			g.GetLine(), g.GetColumn(), sa.CurrentFile)
		return
	}
	if !sa.isValidType(declType) && !utils.IsArrayType(declType) {
		sa.addError("1506", fmt.Sprintf("Unknown type '%s' for global reference '%s'", declType, g.Name),
			g.GetLine(), g.GetColumn(), sa.CurrentFile)
		return
	}
	if g.Expr == nil {
		sa.addError("1573", fmt.Sprintf("Global reference '%s' requires a target", g.Name),
			g.GetLine(), g.GetColumn(), sa.CurrentFile)
		return
	}

	sa.refReadOK++
	target, ok := sa.refTargetOf(g.Expr, true)
	sa.refReadOK--
	if !ok {
		return
	}
	if !target.Global || target.Root == "this" {
		sa.addError("1589",
			fmt.Sprintf("Global reference '%s' must target a global variable or an object", g.Name),
			g.Expr.GetLine(), g.Expr.GetColumn(), sa.CurrentFile)
		return
	}
	if !sa.refTypeAccepts(declType, target.Type) {
		sa.addError("1507",
			fmt.Sprintf("Type mismatch: cannot bind '%s&' to a target of type '%s'", declType, target.Type),
			g.Expr.GetLine(), g.Expr.GetColumn(), sa.CurrentFile)
		return
	}

	sym := sa.GlobalScope.Define(g.Name, SYM_VARIABLE, declType, g.IsExport)
	sym.IsConst = g.IsConst
	sa.GlobalRefTargets[g.Name] = target
	if declType == "Object" {
		sa.ObjectOrigin[g.Name] = target.Object
	}
}

// ============================================================================
// Статическое происхождение Object&-возвратов.
//
// True-OOP резолвит поля и методы статически, поэтому 'Object &f()' обязан
// сообщать, какой объект внутри. Вывод чисто синтаксический: считаем, что
// все return указывают на один и тот же прототип (или на this класса,
// подключённого ровно к одному объекту).
// ============================================================================

const (
	refOriginKnown = iota
	refOriginPending
	refOriginUnknown
)

func (sa *SemanticAnalyzer) inferRefOrigins() {
	var fns []*front.Function
	for _, fn := range sa.Program.Functions {
		if fn != nil && fn.ReturnsRef && fn.ReturnType == "Object" {
			fns = append(fns, fn)
		}
	}
	for _, cd := range sa.Program.Classes {
		if cd == nil {
			continue
		}
		for _, m := range cd.Methods {
			if m != nil && m.ReturnsRef && m.ReturnType == "Object" {
				fns = append(fns, m)
			}
		}
	}
	known := make(map[*front.Function]string)
	for changed := true; changed; {
		changed = false
		for _, fn := range fns {
			if _, done := known[fn]; done {
				continue
			}
			origin, state := sa.fnRefOrigin(fn, known)
			if state == refOriginPending {
				continue
			}
			if state == refOriginUnknown {
				origin = ""
			}
			known[fn] = origin
			changed = true
		}
	}
	for fn, origin := range known {
		fn.RefOrigin = origin
	}
}

func (sa *SemanticAnalyzer) fnRefOrigin(fn *front.Function, known map[*front.Function]string) (string, int) {
	var returns []*front.ReturnStmt
	collectRefReturns(fn.Body, &returns)
	if len(returns) == 0 {
		return "", refOriginUnknown
	}
	result := ""
	pending := false
	for _, ret := range returns {
		origin, state := sa.refExprOriginState(ret.Expr, fn, known)
		switch state {
		case refOriginUnknown:
			return "", refOriginUnknown
		case refOriginPending:
			pending = true
		default:
			if result == "" {
				result = origin
			} else if result != origin {
				return "", refOriginUnknown
			}
		}
	}
	if pending {
		return "", refOriginPending
	}
	if result == "" {
		return "", refOriginUnknown
	}
	return result, refOriginKnown
}

func (sa *SemanticAnalyzer) refExprOriginState(expr front.Node, fn *front.Function, known map[*front.Function]string) (string, int) {
	switch e := expr.(type) {
	case *front.UnaryExpr:
		if e.Op == "&" {
			return sa.refExprOriginState(e.Expr, fn, known)
		}
	case *front.Ident:
		if e.Name == "this" {
			if o, ok := sa.methodObjectOrigin(fn); ok {
				return o, refOriginKnown
			}
			return "", refOriginUnknown
		}
		if od := sa.objectByName(e.Name); od != nil {
			return od.Name, refOriginKnown
		}
	case *front.CallExpr:
		callee := sa.refCallTarget(e)
		if callee == nil || callee == fn || !callee.ReturnsRef || callee.ReturnType != "Object" {
			return "", refOriginUnknown
		}
		if o, ok := known[callee]; ok {
			if o == "" {
				return "", refOriginUnknown
			}
			return o, refOriginKnown
		}
		return "", refOriginPending
	}
	return "", refOriginUnknown
}

func (sa *SemanticAnalyzer) methodObjectOrigin(fn *front.Function) (string, bool) {
	if fn.ClassName == "" {
		return "", false
	}
	found := ""
	for _, od := range sa.Program.Objects {
		if od == nil {
			continue
		}
		for _, cn := range od.Classes {
			if cn != fn.ClassName {
				continue
			}
			if found != "" && found != od.Name {
				return "", false
			}
			found = od.Name
		}
	}
	return found, found != ""
}

func collectRefReturns(node front.Node, out *[]*front.ReturnStmt) {
	if node == nil {
		return
	}
	switch n := node.(type) {
	case *front.Block:
		for _, s := range n.Statements {
			collectRefReturns(s, out)
		}
	case *front.ReturnStmt:
		*out = append(*out, n)
	case *front.IfStmt:
		collectRefReturns(n.Then, out)
		for _, e := range n.Elsifs {
			collectRefReturns(e.Then, out)
		}
		collectRefReturns(n.Else, out)
	case *front.WhileStmt:
		collectRefReturns(n.Body, out)
	case *front.DoWhileStmt:
		collectRefReturns(n.Body, out)
	case *front.ForInStmt:
		collectRefReturns(n.Body, out)
	case *front.CaseStmt:
		for _, b := range n.Branches {
			collectRefReturns(b.Body, out)
		}
		collectRefReturns(n.Default, out)
	case *front.TryStmt:
		collectRefReturns(n.Body, out)
		for _, c := range n.Catches {
			collectRefReturns(c.Body, out)
		}
	case *front.IknowIdoBlock:
		collectRefReturns(n.Body, out)
	}
}

// isRefPassArg — аргумент уже является ссылкой (передача без копии):
// '&x', &-переменная, вызов с '&'-возвратом или this внутри метода.
func (sa *SemanticAnalyzer) isRefPassArg(arg front.Node) bool {
	if sa.isRefExpr(arg) {
		return true
	}
	if id, ok := arg.(*front.Ident); ok && id.Name == "this" && sa.CurrentObject != nil {
		return true
	}
	return false
}

// refCallOutlives — переживает ли текущую функцию ссылка, возвращаемая fn.
// Глобал/прототип/поле this — да. Ссылка на &-параметр — жизнь аргумента:
// копия умирает вместе с текущей функцией, &global — нет.
func (sa *SemanticAnalyzer) refCallOutlives(call *front.CallExpr, fn *front.Function) bool {
	if fn == nil || fn.Body == nil {
		return true
	}
	if sa.refCallCheck == nil {
		sa.refCallCheck = make(map[*front.Function]bool)
	}
	if sa.refCallCheck[fn] {
		return true // рекурсия: цель проверяется на верхнем уровне
	}
	sa.refCallCheck[fn] = true
	defer delete(sa.refCallCheck, fn)

	var rets []*front.ReturnStmt
	collectRefReturns(fn.Body, &rets)
	for _, ret := range rets {
		expr := ret.Expr
		for {
			u, ok := expr.(*front.UnaryExpr)
			if !ok || u.Op != "&" {
				break
			}
			expr = u.Expr
		}
		switch e := expr.(type) {
		case *front.Ident:
			if e.Name == "this" {
				if !sa.refReceiverOutlives(call) {
					return false
				}
				continue
			}
			idx := -1
			for i, p := range fn.Params {
				if p.Name == e.Name {
					idx = i
					break
				}
			}
			if idx < 0 || !fn.Params[idx].IsRef {
				continue // глобал/прототип — переживает вызов
			}
			var arg front.Node
			if idx < len(call.Args) {
				arg = call.Args[idx]
			}
			if arg == nil || isUnderscorePlaceholder(arg) || !sa.isRefPassArg(arg) {
				return false // копия (или default) — умрёт с текущей функцией
			}
			sa.refReadOK++
			t, ok := sa.refTargetOf(arg, false)
			sa.refReadOK--
			if !ok || !t.Global {
				return false
			}
		case *front.FieldAccess:
			if e.Object == "this" && !sa.refReceiverOutlives(call) {
				return false
			}
		case *front.CallExpr:
			if g := sa.refCallTarget(e); g != nil && g.ReturnsRef {
				if !sa.refCallOutlives(e, g) {
					return false
				}
			}
		}
	}
	return true
}

// refReceiverOutlives — приёмник вызова метода живёт дольше текущей функции?
func (sa *SemanticAnalyzer) refReceiverOutlives(call *front.CallExpr) bool {
	recv := call.Receiver
	if recv == "" || recv == "this" || recv == "self" {
		return true // текущий this переживает вызов метода
	}
	if sa.objectByName(recv) != nil {
		return true // прототип — глобал
	}
	sa.refReadOK++
	t, ok := sa.refTargetOf(&front.Ident{Position: call.Position, Name: recv}, false)
	sa.refReadOK--
	return ok && t.Global
}
