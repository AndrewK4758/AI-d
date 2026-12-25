package repair

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/ak/aid/backend/internal/gateway/ir"
)

const gemma4StrDelim = `<|"|>`

func (f *FSM) resolveGemma4ToolBlock(rawDisplay, inner string) []ir.StreamEvent {
	tc, applied, reason, ok := parseGemma4ToolCall(inner, f.tools)
	if !ok {
		return f.handleMalformedToolBlock(rawDisplay, "gemma4_tool_call", reason)
	}
	f.addRepair("gemma4_tool_call")
	for _, r := range applied {
		f.addRepair(r)
	}
	f.toolCounter++
	tc.ID = fmt.Sprintf("call_%d", f.toolCounter-1)
	repairedJSON, _ := json.Marshal(tc)
	f.previews = append(f.previews, ToolPreview{
		Raw:      rawDisplay,
		Repaired: string(repairedJSON),
	})
	return []ir.StreamEvent{{Type: ir.EventToolCall, ToolCall: &tc}}
}

func parseGemma4ToolCall(raw string, declared map[string]toolSchemaInfo) (ir.ToolCall, []string, string, bool) {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return ir.ToolCall{}, nil, "empty gemma4 tool call block", false
	}
	if strings.HasPrefix(cleaned, "{") {
		return repairAndValidateTool(cleaned, declared)
	}

	rest, hasCall := strings.CutPrefix(cleaned, "call:")
	if !hasCall {
		return ir.ToolCall{}, nil, "missing call: prefix in gemma4 tool call", false
	}
	braceIdx := strings.IndexByte(rest, '{')
	if braceIdx <= 0 {
		return ir.ToolCall{}, nil, "missing arguments brace in gemma4 tool call", false
	}
	toolName := strings.TrimSpace(rest[:braceIdx])
	schema, exists := declared[toolName]
	if !exists {
		return ir.ToolCall{}, nil, fmt.Sprintf("undeclared tool %q", toolName), false
	}

	var applied []string
	body := strings.TrimSpace(rest[braceIdx:])
	if strings.HasPrefix(body, "{{") && strings.HasSuffix(body, "}}") {
		body = strings.TrimSpace(body[1 : len(body)-1])
		applied = append(applied, "gemma4_double_brace")
	}

	p := &gemma4Parser{s: body}
	argsMap, missingClose, ok := p.parseObject()
	if !ok {
		// Fallback for mixed OpenAI-JSON history calls (e.g. call:fs.read{"path":"a.go"}).
		var fallback map[string]any
		fixed, lexApplied := lexerFixJSON(body)
		if err := json.Unmarshal([]byte(fixed), &fallback); err != nil {
			closed, didClose := closeTruncatedJSON(fixed)
			if !didClose {
				return ir.ToolCall{}, nil, fmt.Sprintf("invalid gemma4 tool arguments: %v", err), false
			}
			if err2 := json.Unmarshal([]byte(closed), &fallback); err2 != nil {
				return ir.ToolCall{}, nil, fmt.Sprintf("invalid gemma4 tool arguments after repair: %v", err2), false
			}
			applied = append(applied, "missing_close_brace")
		}
		applied = append(applied, lexApplied...)
		argsMap = fallback
	} else if missingClose {
		applied = append(applied, "missing_close_brace")
	}

	if argsMap == nil {
		argsMap = map[string]any{}
	}
	for _, reqKey := range schema.required {
		if _, present := argsMap[reqKey]; !present {
			return ir.ToolCall{}, nil, fmt.Sprintf("tool %q missing required argument %q", toolName, reqKey), false
		}
	}
	argsBytes, err := json.Marshal(argsMap)
	if err != nil {
		return ir.ToolCall{}, nil, fmt.Sprintf("marshal gemma4 tool arguments: %v", err), false
	}
	return ir.ToolCall{Name: toolName, Arguments: argsBytes}, applied, "", true
}

type gemma4Parser struct {
	s string
	i int
}

func (p *gemma4Parser) skipWS() {
	for p.i < len(p.s) {
		switch p.s[p.i] {
		case ' ', '\t', '\r', '\n':
			p.i++
		default:
			return
		}
	}
}

func (p *gemma4Parser) parseObject() (map[string]any, bool, bool) {
	p.skipWS()
	if p.i >= len(p.s) || p.s[p.i] != '{' {
		return nil, false, false
	}
	p.i++
	out := make(map[string]any)
	for {
		p.skipWS()
		if p.i >= len(p.s) {
			return out, true, true
		}
		if p.s[p.i] == '}' {
			p.i++
			return out, false, true
		}
		key, ok := p.parseKey()
		if !ok {
			return nil, false, false
		}
		p.skipWS()
		if p.i >= len(p.s) || p.s[p.i] != ':' {
			return nil, false, false
		}
		p.i++
		val, ok := p.parseValue()
		if !ok {
			return nil, false, false
		}
		out[key] = val
		p.skipWS()
		if p.i >= len(p.s) {
			return out, true, true
		}
		if p.s[p.i] == ',' {
			p.i++
			continue
		}
		if p.s[p.i] == '}' {
			p.i++
			return out, false, true
		}
		return nil, false, false
	}
}

func (p *gemma4Parser) parseKey() (string, bool) {
	p.skipWS()
	if p.i >= len(p.s) {
		return "", false
	}
	if strings.HasPrefix(p.s[p.i:], gemma4StrDelim) {
		return p.parseRawString()
	}
	if p.s[p.i] == '"' || p.s[p.i] == '\'' {
		return p.parseQuotedString()
	}
	start := p.i
	for p.i < len(p.s) {
		c := p.s[p.i]
		if c == ':' || c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '}' || c == ',' {
			break
		}
		p.i++
	}
	if p.i == start {
		return "", false
	}
	return p.s[start:p.i], true
}

func (p *gemma4Parser) parseValue() (any, bool) {
	p.skipWS()
	if p.i >= len(p.s) {
		return nil, false
	}
	if strings.HasPrefix(p.s[p.i:], gemma4StrDelim) {
		return p.parseRawString()
	}
	switch p.s[p.i] {
	case '{':
		m, _, ok := p.parseObject()
		return m, ok
	case '[':
		return p.parseArray()
	case '"', '\'':
		return p.parseQuotedString()
	}
	for _, kw := range []struct {
		lit string
		val any
	}{
		{"true", true},
		{"false", false},
		{"null", nil},
	} {
		if strings.HasPrefix(p.s[p.i:], kw.lit) {
			end := p.i + len(kw.lit)
			if end == len(p.s) || isDelim(p.s[end]) {
				p.i = end
				return kw.val, true
			}
		}
	}
	return p.parseNumber()
}

func (p *gemma4Parser) parseRawString() (string, bool) {
	p.i += len(gemma4StrDelim)
	idx := strings.Index(p.s[p.i:], gemma4StrDelim)
	if idx < 0 {
		// Unterminated raw string delimiter: fail closed rather than swallowing trailing tokens.
		return "", false
	}
	val := p.s[p.i : p.i+idx]
	p.i += idx + len(gemma4StrDelim)
	return val, true
}

func (p *gemma4Parser) parseQuotedString() (string, bool) {
	q := p.s[p.i]
	p.i++
	var sb strings.Builder
	for p.i < len(p.s) {
		c := p.s[p.i]
		p.i++
		if c == '\\' && p.i < len(p.s) {
			esc := p.s[p.i]
			p.i++
			switch esc {
			case 'n':
				sb.WriteByte('\n')
			case 'r':
				sb.WriteByte('\r')
			case 't':
				sb.WriteByte('\t')
			case '"', '\'', '\\', '/':
				sb.WriteByte(esc)
			default:
				sb.WriteByte('\\')
				sb.WriteByte(esc)
			}
			continue
		}
		if c == q {
			return sb.String(), true
		}
		sb.WriteByte(c)
	}
	return "", false
}

func (p *gemma4Parser) parseArray() ([]any, bool) {
	p.i++ // skip '['
	out := make([]any, 0)
	for {
		p.skipWS()
		if p.i >= len(p.s) {
			return nil, false
		}
		if p.s[p.i] == ']' {
			p.i++
			return out, true
		}
		val, ok := p.parseValue()
		if !ok {
			return nil, false
		}
		out = append(out, val)
		p.skipWS()
		if p.i >= len(p.s) {
			return nil, false
		}
		if p.s[p.i] == ',' {
			p.i++
			continue
		}
		if p.s[p.i] == ']' {
			p.i++
			return out, true
		}
		return nil, false
	}
}

func (p *gemma4Parser) parseNumber() (any, bool) {
	start := p.i
	if p.i < len(p.s) && p.s[p.i] == '-' {
		p.i++
	}
	digits := 0
	for p.i < len(p.s) && unicode.IsDigit(rune(p.s[p.i])) {
		p.i++
		digits++
	}
	isFloat := false
	if p.i < len(p.s) && p.s[p.i] == '.' {
		isFloat = true
		p.i++
		for p.i < len(p.s) && unicode.IsDigit(rune(p.s[p.i])) {
			p.i++
			digits++
		}
	}
	if p.i < len(p.s) && (p.s[p.i] == 'e' || p.s[p.i] == 'E') {
		isFloat = true
		p.i++
		if p.i < len(p.s) && (p.s[p.i] == '+' || p.s[p.i] == '-') {
			p.i++
		}
		for p.i < len(p.s) && unicode.IsDigit(rune(p.s[p.i])) {
			p.i++
		}
	}
	if digits == 0 || (p.i < len(p.s) && !isDelim(p.s[p.i])) {
		return nil, false
	}
	tok := p.s[start:p.i]
	if !isFloat {
		if iv, err := strconv.ParseInt(tok, 10, 64); err == nil {
			return iv, true
		}
	}
	fv, err := strconv.ParseFloat(tok, 64)
	if err != nil {
		return nil, false
	}
	return fv, true
}

func isDelim(c byte) bool {
	return c == ',' || c == '}' || c == ']' || c == ' ' || c == '\t' || c == '\r' || c == '\n'
}
