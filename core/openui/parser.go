package openui

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/core/openuilang"
)

type StmtKind = openuilang.StmtKind

const (
	StmtValue    = openuilang.StmtValue
	StmtState    = openuilang.StmtState
	StmtQuery    = openuilang.StmtQuery
	StmtMutation = openuilang.StmtMutation
)

type (
	Expr           = openuilang.Expr
	LiteralExpr    = openuilang.LiteralExpr
	RefExpr        = openuilang.RefExpr
	ArrayExpr      = openuilang.ArrayExpr
	ObjectEntry    = openuilang.ObjectEntry
	ObjectExpr     = openuilang.ObjectExpr
	CallExpr       = openuilang.CallExpr
	UnaryExpr      = openuilang.UnaryExpr
	BinaryExpr     = openuilang.BinaryExpr
	TernaryExpr    = openuilang.TernaryExpr
	MemberExpr     = openuilang.MemberExpr
	IndexExpr      = openuilang.IndexExpr
	BindAssignExpr = openuilang.BindAssignExpr
	Statement      = openuilang.Statement
)

const MaxParseDepth = openuilang.MaxParseDepth

const maxParseDepth = MaxParseDepth

func PrepareSource(raw string) string { return openuilang.PrepareSource(raw) }
func SplitStatements(prepared string, eof bool) ([]string, string) {
	return openuilang.SplitStatements(prepared, eof)
}
func ImplicitClose(src string) (string, bool)      { return openuilang.ImplicitClose(src) }
func ParseStatement(raw string) (*Statement, bool) { return openuilang.ParseStatement(raw) }
func MergePatch(baseSource, patchSource string) (string, []string) {
	return openuilang.MergePatch(baseSource, patchSource)
}

func splitStatementsFrom(prepared string, startOffset int, eof bool) ([]string, string, int) {
	return openuilang.SplitStatementsFrom(prepared, startOffset, eof)
}
func walkExpr(e Expr, depth int, pre func(Expr, int) bool) { openuilang.WalkExpr(e, depth, pre) }
func isStatementStartLine(line string) bool                { return openuilang.IsStatementStartLine(line) }
func isFenceLine(line string) (string, string, bool)       { return openuilang.IsFenceLine(line) }
func matchingClose(open byte) byte                         { return openuilang.MatchingClose(open) }
func isIdentStart(b byte) bool                             { return openuilang.IsIdentStart(b) }
func scanIdentEnd(src string, start int) int               { return openuilang.ScanIdentEnd(src, start) }

const (
	maxSerializeNodes = 5000
	maxSerializeBytes = 512 * 1024
	serializeHeadroom = 1024
)

type treeSerializer struct {
	lib      *LibrarySpec
	buf      strings.Builder
	nodes    int
	exceeded bool
}

// SerializeTree serializes an evaluated component tree back to OpenUI Lang source (spec 9.2).
func SerializeTree(root *ComponentNode, lib *LibrarySpec, stateDefaults map[string]any) string {
	if root == nil {
		return ""
	}
	s := &treeSerializer{lib: lib}
	s.buf.WriteString("root = ")
	s.writeValue(root, 0)
	if len(stateDefaults) > 0 && !s.exceeded {
		for _, k := range slices.Sorted(maps.Keys(stateDefaults)) {
			if s.exceeded || s.buf.Len()+len(k)+4 >= maxSerializeBytes-serializeHeadroom {
				s.exceeded = true
				break
			}
			s.buf.WriteByte('\n')
			s.buf.WriteString(k)
			s.buf.WriteString(" = ")
			s.writeValue(stateDefaults[k], 0)
		}
	}
	return s.buf.String()
}

func SerializeValue(v any, lib *LibrarySpec) string {
	return serializeValue(v, lib)
}

func serializeValue(v any, lib *LibrarySpec) string {
	s := &treeSerializer{lib: lib}
	s.writeValue(v, 0)
	return s.buf.String()
}

func (s *treeSerializer) writeValue(v any, depth int) {
	if v == nil || depth >= maxParseDepth || s.exceeded {
		s.buf.WriteString("null")
		return
	}
	s.nodes++
	if s.nodes > maxSerializeNodes || s.buf.Len() >= maxSerializeBytes-serializeHeadroom {
		s.exceeded = true
		s.buf.WriteString("null")
		return
	}
	depth++
	switch x := v.(type) {
	case *ComponentNode:
		s.buf.WriteString(x.Type)
		s.buf.WriteByte('(')
		if spec, ok := s.lib.LookupComponent(x.Type); ok {
			lastNonNull := -1
			vals := make([]any, len(spec.Props))
			for i, p := range spec.Props {
				if val, exists := x.Props[p.Name]; exists && val != nil {
					vals[i] = val
					lastNonNull = i
				} else if p.Required {
					lastNonNull = i
				}
			}
			for i := 0; i <= lastNonNull; i++ {
				if s.exceeded {
					break
				}
				if i > 0 {
					s.buf.WriteString(", ")
				}
				s.writeValue(vals[i], depth)
			}
		}
		s.buf.WriteByte(')')
	case BindingRef:
		s.buf.WriteString(x.Var)
	case *ActionPlan:
		if len(x.Actions) == 1 {
			s.writeActionStep(x.Actions[0], depth)
			return
		}
		s.buf.WriteString("Action([")
		for i, st := range x.Actions {
			if s.exceeded {
				break
			}
			if i > 0 {
				s.buf.WriteString(", ")
			}
			s.writeActionStep(st, depth)
		}
		s.buf.WriteString("])")
	case string:
		q := strconv.Quote(x)
		if s.buf.Len()+len(q) > maxSerializeBytes-serializeHeadroom {
			s.exceeded = true
			s.buf.WriteString(`""`)
			return
		}
		s.buf.WriteString(q)
	case bool:
		s.buf.WriteString(strconv.FormatBool(x))
	case float64:
		s.buf.WriteString(formatNumberJS(sanitizeFiniteFloat(x)))
	case []any:
		s.buf.WriteByte('[')
		for i, el := range x {
			if s.exceeded {
				break
			}
			if i > 0 {
				s.buf.WriteString(", ")
			}
			s.writeValue(el, depth)
		}
		s.buf.WriteByte(']')
	case map[string]any:
		s.buf.WriteByte('{')
		for i, k := range slices.Sorted(maps.Keys(x)) {
			if s.exceeded {
				break
			}
			if i > 0 {
				s.buf.WriteString(", ")
			}
			keyText := k
			if !isValidIdentString(k) {
				keyText = strconv.Quote(k)
			}
			if s.buf.Len()+len(keyText)+2 > maxSerializeBytes-serializeHeadroom {
				s.exceeded = true
				break
			}
			s.buf.WriteString(keyText)
			s.buf.WriteString(": ")
			s.writeValue(x[k], depth)
		}
		s.buf.WriteByte('}')
	default:
		s.buf.WriteString("null")
	}
}

func (s *treeSerializer) writeActionStep(st ActionStep, depth int) {
	s.buf.WriteByte('@')
	s.buf.WriteString(st.Action)
	s.buf.WriteByte('(')
	for i, a := range st.Args {
		if s.exceeded {
			break
		}
		if i > 0 {
			s.buf.WriteString(", ")
		}
		if i == 0 && (st.Action == "Set" || st.Action == "Reset" || st.Action == "Run") {
			if name, ok := a.(string); ok {
				s.buf.WriteString(name)
				continue
			}
		}
		s.writeValue(a, depth)
	}
	s.buf.WriteByte(')')
}

func isValidIdentString(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if i == 0 {
			if !(unicode.IsLetter(r) || r == '_') {
				return false
			}
		} else if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_') {
			return false
		}
	}
	return utf8.ValidString(s)
}
