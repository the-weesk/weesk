package backend

import (
	"fmt"
	"strings"

	"weesk/res/errors"
	"weesk/res/front"
	"weesk/res/utils"
)

// ============================================================================
// Ссылки в IR/C.
//
// Ссылка — это C-указатель на цель. Никакого deep-copy при связывании:
//
//	int &y = x        →  wsk_int* y = &x;
//	int &z = y        →  wsk_int* z = y;      (цепочка схлопнута)
//	y = 115           →  *y = wsk_int_new(115);
//	int v = *y        →  wsk_int v = *y;      (heap-типы — deep copy)
//	&this.field       →  &((WskObj_A*)__this->value)->field
//	int &f()          →  wsk_int* f(void)
//
// GC ссылки не освобождает (fn.RefVars), но продлевает жизнь цели.
// ============================================================================

type refTargetIR struct {
	Base   string
	Field  string
	Object string
	Type   string
}

// callRefFunc — функция/метод, стоящий за вызовом (для ReturnsRef/RefOrigin).
func (p *Pipeline) callRefFunc(call *front.CallExpr, irFn *IRFunction) *front.Function {
	if recv := call.Receiver; recv != "" && !strings.Contains(call.Name, ".") {
		objectName := ""
		switch recv {
		case "this", "self":
			if p.currentObject != nil {
				objectName = p.currentObject.Name
			}
		default:
			if p.objDecls[recv] != nil {
				objectName = recv
			} else if p.getVarType(recv, irFn) == "Object" {
				objectName = p.objectOriginOf(recv, irFn)
			}
		}
		if objectName != "" {
			className := ""
			if recv == "self" && p.currentClass != nil {
				className = p.currentClass.Name
			}
			if mf := p.findMethodFunc(objectName, call.Name, recv == "self", className); mf != nil {
				return mf
			}
		}
	}
	return p.resolveFunction(call.Name, call.Receiver)
}

// resolveRefTarget — цель ссылочного выражения в IR-именах.
func (p *Pipeline) resolveRefTarget(expr front.Node, irFn *IRFunction) (refTargetIR, bool) {
	switch e := expr.(type) {
	case *front.UnaryExpr:
		if e.Op == "&" {
			return p.resolveRefTarget(e.Expr, irFn)
		}
	case *front.Ident:
		if e.Name == "this" && irFn.ReceiverParam != "" {
			return refTargetIR{Base: irFn.ReceiverParam, Object: irFn.ReceiverObject, Type: "Object"}, true
		}
		t := p.getVarType(e.Name, irFn)
		if t == "" {
			t = "int"
		}
		return refTargetIR{Base: p.resolveLocal(e.Name), Type: t}, true
	case *front.FieldAccess:
		base, objName := "", ""
		if e.Object == "this" && p.currentObject != nil {
			base, objName = irFn.ReceiverParam, p.currentObject.Name
		} else if od := p.objDecls[e.Object]; od != nil {
			base, objName = od.Name, od.Name
		} else if p.getVarType(e.Object, irFn) == "Object" {
			base = p.resolveLocal(e.Object)
			objName = p.objectOriginOf(e.Object, irFn)
		}
		if base == "" || objName == "" {
			return refTargetIR{}, false
		}
		ft := p.objectFieldType(p.objDecls[objName], e.Field)
		if ft == "" {
			return refTargetIR{}, false
		}
		return refTargetIR{Base: base, Field: e.Field, Object: objName, Type: ft}, true
	}
	return refTargetIR{}, false
}

// emitRefTemp — материализует адрес цели во временную ссылку.
func (p *Pipeline) emitRefTemp(t refTargetIR, irFn *IRFunction) string {
	tmp := p.newTemp()
	irFn.Locals = append(irFn.Locals, IRLocal{Type: t.Type, Name: tmp, IsRef: true})
	irFn.VarTypes[tmp] = t.Type
	if irFn.RefVars == nil {
		irFn.RefVars = make(map[string]bool)
	}
	irFn.RefVars[tmp] = true
	if t.Type == "Object" && t.Object != "" {
		irFn.ObjectOrigins[tmp] = t.Object
	}
	irFn.Instructions = append(irFn.Instructions, IRInstruction{
		Op:         OpRef,
		Result:     tmp,
		Arg1:       t.Base,
		Arg2:       t.Field,
		Metadata:   t.Object,
		ReturnType: t.Type,
	})
	return tmp
}

// refPointer — IR-переменная-указатель на цель выражения (без копирования значения).
func (p *Pipeline) refPointer(expr front.Node, irFn *IRFunction) string {
	switch e := expr.(type) {
	case *front.UnaryExpr:
		if e.Op == "&" {
			return p.refPointer(e.Expr, irFn)
		}
	case *front.Ident:
		if e.Name == "this" && irFn.ReceiverParam != "" {
			return irFn.ReceiverParam
		}
		irName := p.resolveLocal(e.Name)
		if irFn.RefVars[irName] {
			return irName
		}
	case *front.CallExpr:
		if fn := p.callRefFunc(e, irFn); fn != nil && fn.ReturnsRef {
			if v, ok := p.tryProcessMethodCall(e, irFn); ok {
				return v.Var
			}
			return p.processCallExpr(e, irFn).Var
		}
	}
	t, ok := p.resolveRefTarget(expr, irFn)
	if !ok {
		return ""
	}
	return p.emitRefTemp(t, irFn)
}

// derefToTemp — '*ptr': значение цели (для heap-типов — deep copy).
func (p *Pipeline) derefToTemp(ptrVar, typ string, irFn *IRFunction) string {
	tmp := p.newTemp()
	irFn.Locals = append(irFn.Locals, IRLocal{Type: typ, Name: tmp})
	irFn.VarTypes[tmp] = typ
	if typ == "Object" {
		if o, ok := irFn.ObjectOrigins[ptrVar]; ok {
			irFn.ObjectOrigins[tmp] = o
		}
	}
	irFn.Instructions = append(irFn.Instructions, IRInstruction{
		Op:         OpDeref,
		Result:     tmp,
		Arg1:       ptrVar,
		ReturnType: typ,
	})
	return tmp
}

// isRefArgExpr — аргумент уже ссылка: '&x', &-локал/&-параметр, this,
// вызов функции с '&'-возвратом.
func (p *Pipeline) isRefArgExpr(expr front.Node, irFn *IRFunction) bool {
	switch e := expr.(type) {
	case *front.UnaryExpr:
		return e.Op == "&"
	case *front.Ident:
		if e.Name == "this" && irFn.ReceiverParam != "" {
			return true
		}
		return irFn.RefVars[p.resolveLocal(e.Name)]
	case *front.CallExpr:
		if fn := p.callRefFunc(e, irFn); fn != nil {
			return fn.ReturnsRef
		}
	}
	return false
}

// argForParam — аргумент вызова.
// &-параметр + ссылочный аргумент  → адрес цели (без копии);
// &-параметр + значение            → адрес КОПИИ (оригинал не меняется);
// обычный параметр                 → значение.
func (p *Pipeline) argForParam(argExpr front.Node, param *front.Param, irFn *IRFunction) string {
	if param.IsRef && p.isRefArgExpr(argExpr, irFn) {
		return p.refPointer(argExpr, irFn)
	}
	var val IRValue
	if argExpr == nil {
		val = IRValue{Type: param.Type, Var: p.zeroOf(param.Type, irFn)}
	} else {
		val = p.prepareArg(argExpr, param.Type, irFn)
	}
	if !param.IsRef {
		return val.Var
	}
	// Копия для &-параметра: callee получает адрес временного значения.
	// Heap-типы копируем глубоко (OpCopy) — безопасно даже для видов
	// на массив/словарь; скаляры — обычным присваиванием.
	tmp := p.newTemp()
	irFn.Locals = append(irFn.Locals, IRLocal{Type: param.Type, Name: tmp})
	irFn.VarTypes[tmp] = param.Type
	if utils.IsArrayType(param.Type) {
		if irFn.ArrayElemTypes == nil {
			irFn.ArrayElemTypes = make(map[string]string)
		}
		elem := utils.ParseArrayElemType(param.Type)
		if elem == "" {
			elem = "any"
		}
		irFn.ArrayElemTypes[tmp] = elem
	}
	if param.Type == "Object" && argExpr != nil {
		irFn.ObjectOrigins[tmp] = p.exprOrigin(argExpr, irFn)
	}
	if val.Var != "" {
		op := OpAssign
		if isSkHeapType(param.Type) {
			op = OpCopy
		}
		irFn.Instructions = append(irFn.Instructions, IRInstruction{
			Op: op, Result: tmp, Arg1: val.Var, ReturnType: param.Type,
		})
	}
	return "&" + tmp
}

// newCallResult — локал под результат вызова (для ref-функции — указатель).
func (p *Pipeline) newCallResult(target *front.Function, retType string, irFn *IRFunction) string {
	result := p.newTemp()
	loc := IRLocal{Type: retType, Name: result}
	if target != nil && target.ReturnsRef {
		loc.IsRef = true
		if irFn.RefVars == nil {
			irFn.RefVars = make(map[string]bool)
		}
		irFn.RefVars[result] = true
		if retType == "Object" && target.RefOrigin != "" {
			irFn.ObjectOrigins[result] = target.RefOrigin
		}
	}
	irFn.Locals = append(irFn.Locals, loc)
	irFn.VarTypes[result] = retType
	return result
}

// processRefVarDecl — 'T &name = target'.
func (p *Pipeline) processRefVarDecl(decl *front.VarDecl, irFn *IRFunction) {
	declType := decl.Type
	if decl.IsArray {
		elem := decl.ElemType
		if elem == "" {
			elem = "any"
		}
		declType = "arr[" + elem + "]"
	}
	irName := p.declareLocal(decl.Name)
	irFn.Locals = append(irFn.Locals, IRLocal{Type: declType, Name: irName, IsRef: true})
	irFn.VarTypes[irName] = declType
	if irFn.RefVars == nil {
		irFn.RefVars = make(map[string]bool)
	}
	irFn.RefVars[irName] = true
	if utils.IsArrayType(declType) {
		if irFn.ArrayElemTypes == nil {
			irFn.ArrayElemTypes = make(map[string]string)
		}
		irFn.ArrayElemTypes[irName] = utils.ParseArrayElemType(declType)
	}
	if declType == "Object" {
		irFn.ObjectOrigins[irName] = p.exprOrigin(decl.Expr, irFn)
	}
	if decl.Expr == nil {
		return
	}
	ptr := p.refPointer(decl.Expr, irFn)
	if ptr == "" {
		return
	}
	irFn.Instructions = append(irFn.Instructions, IRInstruction{
		Op:         OpRef,
		Result:     irName,
		Arg1:       ptr,
		ReturnType: declType,
	})
}

// resolveGlobalRefTarget — цель глобальной ссылки (цепочки схлопываются).
func (p *Pipeline) resolveGlobalRefTarget(expr front.Node) (refTargetIR, bool) {
	switch e := expr.(type) {
	case *front.UnaryExpr:
		if e.Op == "&" {
			return p.resolveGlobalRefTarget(e.Expr)
		}
	case *front.Ident:
		for _, g := range p.IR.Globals {
			if g.Name != e.Name {
				continue
			}
			if g.IsRef {
				return refTargetIR{Base: g.RefTarget, Field: g.RefField, Object: g.RefObject, Type: g.Type}, true
			}
			return refTargetIR{Base: g.Name, Object: g.ObjectName, Type: g.Type}, true
		}
		for _, od := range p.Program.Objects {
			if od != nil && od.Name == e.Name {
				return refTargetIR{Base: od.Name, Object: od.Name, Type: "Object"}, true
			}
		}
	case *front.FieldAccess:
		for _, od := range p.Program.Objects {
			if od == nil || od.Name != e.Object {
				continue
			}
			for _, f := range od.Fields {
				if f != nil && f.Name == e.Field {
					return refTargetIR{Base: od.Name, Field: e.Field, Object: od.Name, Type: f.Type}, true
				}
			}
		}
	}
	return refTargetIR{}, false
}

func (p *Pipeline) processGlobalRef(g *front.VarDecl) {
	varType := g.Type
	if g.IsArray {
		elem := g.ElemType
		if elem == "" {
			elem = "any"
		}
		varType = "arr[" + elem + "]"
	}
	target, ok := p.resolveGlobalRefTarget(g.Expr)
	if !ok {
		errors.NewError("1589",
			fmt.Sprintf("Global reference '%s' must target a global variable or an object", g.Name),
			g.GetLine(), g.GetColumn(), "")
		return
	}
	p.IR.Globals = append(p.IR.Globals, IRGlobal{
		Name:             g.Name,
		Type:             varType,
		IsConst:          g.IsConst,
		IsRef:            true,
		RefTarget:        target.Base,
		RefField:         target.Field,
		RefObject:        target.Object,
		NeedsRuntimeInit: true,
	})
}

// ============================================================================
// Codegen-хелперы ссылок.
// ============================================================================

// isRefVar — переменная является указателем (&-локал, &-параметр, this).
func (cg *CodeGenerator) isRefVar(name string, fn *IRFunction) bool {
	if fn == nil || name == "" {
		return false
	}
	if fn.RefVars[name] {
		return true
	}
	if fn.ReceiverParam != "" && name == fn.ReceiverParam {
		return true
	}
	for _, p := range fn.Params {
		if p.Name == name && (p.IsRef || p.IsThis) {
			return true
		}
	}
	return false
}

// valAccess — доступ к значению переменной сквозь ссылку.
func (cg *CodeGenerator) valAccess(name string, fn *IRFunction) string {
	if cg.isRefVar(name, fn) {
		return "(*" + name + ")"
	}
	return name
}

func (cg *CodeGenerator) funcReturnType(fn *IRFunction) string {
	t := cg.typeToC(fn.ReturnType)
	if fn.ReturnsRef {
		return t + "*"
	}
	return t
}

func (cg *CodeGenerator) hasRuntimeInit() bool {
	return cg.InitRuntime.Len() > 0 || cg.InitRuntimeRefs.Len() > 0
}

func (cg *CodeGenerator) globalIsRef(name string) bool {
	for _, g := range cg.IR.Globals {
		if g.Name == name {
			return g.IsRef
		}
	}
	return false
}
