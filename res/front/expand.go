package front

import (
	"fmt"
	"weesk/res/errors"
)

// ExpandInserts — раскрывает все insert-стейтменты в программе.
// Вызывается ПОСЛЕ парсинга, ДО семантического анализа.
// insert $:{ ... } → вставляет тело блока.
// insert x → ищет Raw-переменную x и вставляет её тело.
func ExpandInserts(prog *Program) *Program {
	if prog == nil {
		return prog
	}
	// Собираем глобальные Raw-константы
	rawGlobals := make(map[string]*Block)
	for _, g := range prog.GlobalVars {
		if g.Type == "Raw" {
			if rl, ok := g.Expr.(*RawLiteral); ok && rl.Body != nil {
				rawGlobals[g.Name] = rl.Body
			}
		}
	}
	for _, fn := range prog.Functions {
		if fn.Body != nil {
			fn.Body = expandBlock(fn.Body, rawGlobals, fn.File)
		}
	}
	// Методы классов
	for _, cd := range prog.Classes {
		if cd == nil {
			continue
		}
		for _, m := range cd.Methods {
			if m != nil && m.Body != nil {
				m.Body = expandBlock(m.Body, rawGlobals, m.File)
			}
		}
	}
	return prog
}

// expandBlock — рекурсивно раскрывает insert в блоке.
func expandBlock(block *Block, globals map[string]*Block, file string) *Block {
	if block == nil {
		return nil
	}
	// Локальные Raw-переменные этого блока
	locals := make(map[string]*Block)

	result := &Block{Position: block.Position, Statements: []Node{}}

	for _, stmt := range block.Statements {
		switch s := stmt.(type) {
		case *VarDecl:
			if s.Type == "Raw" {
				if rl, ok := s.Expr.(*RawLiteral); ok && rl.Body != nil {
					locals[s.Name] = rl.Body
				}
			}
			// Рекурсивно раскрываем в инициализаторе (на всякий случай)
			result.Statements = append(result.Statements, s)

		case *InsertStmt:
			inserted := resolveInsert(s, locals, globals, file)
			if inserted != nil {
				// Рекурсивно раскрываем вставленный блок (вложенные insert)
				expanded := expandBlock(inserted, globals, file)
				result.Statements = append(result.Statements, expanded.Statements...)
			}

		case *Block:
			result.Statements = append(result.Statements, expandBlock(s, globals, file))

		case *IfStmt:
			s.Then = expandBlockOrNil(s.Then, globals, file)
			for i := range s.Elsifs {
				s.Elsifs[i].Then = expandBlockOrNil(s.Elsifs[i].Then, globals, file)
			}
			s.Else = expandBlockOrNil(s.Else, globals, file)
			result.Statements = append(result.Statements, s)

		case *WhileStmt:
			s.Body = expandBlockOrNil(s.Body, globals, file)
			result.Statements = append(result.Statements, s)

		case *DoWhileStmt:
			s.Body = expandBlockOrNil(s.Body, globals, file)
			result.Statements = append(result.Statements, s)

		case *ForInStmt:
			s.Body = expandBlockOrNil(s.Body, globals, file)
			result.Statements = append(result.Statements, s)

		case *CaseStmt:
			for i := range s.Branches {
				s.Branches[i].Body = expandBlockOrNil(s.Branches[i].Body, globals, file)
			}
			s.Default = expandBlockOrNil(s.Default, globals, file)
			result.Statements = append(result.Statements, s)

		case *TryStmt:
			s.Body = expandBlockOrNil(s.Body, globals, file)
			for i := range s.Catches {
				s.Catches[i].Body = expandBlockOrNil(s.Catches[i].Body, globals, file)
			}
			result.Statements = append(result.Statements, s)

		default:
			result.Statements = append(result.Statements, stmt)
		}
	}
	return result
}

func expandBlockOrNil(block *Block, globals map[string]*Block, file string) *Block {
	if block == nil {
		return nil
	}
	return expandBlock(block, globals, file)
}

// resolveInsert — возвращает блок для вставки или nil при ошибке.
func resolveInsert(ins *InsertStmt, locals, globals map[string]*Block, file string) *Block {
	switch e := ins.Expr.(type) {
	case *RawLiteral:
		return e.Body
	case *Ident:
		if b, ok := locals[e.Name]; ok {
			return b
		}
		if b, ok := globals[e.Name]; ok {
			return b
		}
		errors.NewFatalError("0751",
			fmt.Sprintf("Undefined Raw variable '%s' in insert", e.Name),
			ins.GetLine(), ins.GetColumn(), file)
		return nil
	default:
		errors.NewFatalError("0752",
			"insert requires a Raw literal ($:{...}) or a Raw variable",
			ins.GetLine(), ins.GetColumn(), file)
		return nil
	}
}
