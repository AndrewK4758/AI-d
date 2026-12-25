package repair

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ak/aid/backend/internal/gateway/ir"
)

type State int

const (
	StateText State = iota
	StateMaybeTag
	StateThinking
	StateToolXML
	StateToolFencedJSON
	StateToolBareJSON
	StateToolGemma4
)

type Options struct {
	MaxRepairBufferBytes        int
	TagLookaheadBytes           int
	DeclaredTools               []ir.ToolDef
	CaptureMalformedOnZeroFlush bool
}

type ToolPreview struct {
	Raw      string `json:"raw"`
	Repaired string `json:"repaired"`
}

// FSM parses streamed model text incrementally with bounded lookahead and
// buffer caps (INV-3), extracting reasoning blocks and repairing malformed
// local-model tool calls without delaying normal prose.
type FSM struct {
	maxBuf           int
	lookahead        int
	tools            map[string]toolSchemaInfo
	captureMalformed bool
	state            State
	buf              []byte
	closeTag         string
	thinkTail        []byte

	// Bare JSON brace tracking
	braceDepth int
	inString   bool
	stringQ    byte
	escaped    bool

	flushedUserBytes int
	repairs          []string
	repairSet        map[string]bool
	toolCounter      int
	previews         []ToolPreview
	overflowed       bool
	outputEmitted    bool
	malformedTool    *MalformedToolAttempt
}

type toolSchemaInfo struct {
	required []string
}

func NewFSM(opts Options) *FSM {
	maxBuf := opts.MaxRepairBufferBytes
	if maxBuf <= 0 {
		maxBuf = 262144
	}
	lookahead := opts.TagLookaheadBytes
	if lookahead <= 0 {
		lookahead = 32
	}
	tools := make(map[string]toolSchemaInfo, len(opts.DeclaredTools))
	for _, td := range opts.DeclaredTools {
		tools[td.Name] = parseRequiredFields(td.SchemaJSON)
	}
	return &FSM{
		maxBuf:           maxBuf,
		lookahead:        lookahead,
		tools:            tools,
		captureMalformed: opts.CaptureMalformedOnZeroFlush,
		state:            StateText,
		repairSet:        make(map[string]bool),
	}
}

func (f *FSM) State() State          { return f.state }
func (f *FSM) FlushedUserBytes() int { return f.flushedUserBytes }
func (f *FSM) Overflowed() bool      { return f.overflowed }
func (f *FSM) MarkOutputEmitted()    { f.outputEmitted = true }
func (f *FSM) MalformedTool() (MalformedToolAttempt, bool) {
	if f.malformedTool == nil {
		return MalformedToolAttempt{}, false
	}
	return *f.malformedTool, true
}
func (f *FSM) Previews() []ToolPreview {
	out := make([]ToolPreview, len(f.previews))
	copy(out, f.previews)
	return out
}

func (f *FSM) Repairs() []string {
	out := make([]string, len(f.repairs))
	copy(out, f.repairs)
	return out
}

func (f *FSM) addRepair(tag string) {
	if !f.repairSet[tag] {
		f.repairSet[tag] = true
		f.repairs = append(f.repairs, tag)
	}
}

func (f *FSM) Feed(chunk string) []ir.StreamEvent {
	if f.malformedTool != nil {
		return nil
	}
	var events []ir.StreamEvent
	data := []byte(chunk)
	i := 0
	for i < len(data) {
		switch f.state {
		case StateText:
			next := indexAnyTrigger(data[i:])
			if next < 0 {
				s := string(data[i:])
				events = append(events, f.emitText(s))
				i = len(data)
				continue
			}
			if next > 0 {
				events = append(events, f.emitText(string(data[i:i+next])))
				i += next
			}
			f.state = StateMaybeTag
			f.buf = f.buf[:0]
			f.buf = append(f.buf, data[i])
			i++
			events = append(events, f.evalMaybeTag()...)

		case StateMaybeTag:
			f.buf = append(f.buf, data[i])
			i++
			events = append(events, f.evalMaybeTag()...)

		case StateThinking:
			next := f.evalThinkingChunk(data[i:])
			events = append(events, next.events...)
			i += next.consumed

		case StateToolXML:
			f.buf = append(f.buf, data[i])
			i++
			if len(f.buf) > f.maxBuf {
				events = append(events, f.handleOverflow()...)
				continue
			}
			if bytes.HasSuffix(f.buf, []byte("</tool_call>")) {
				raw := string(f.buf)
				inner := strings.TrimSpace(strings.TrimSuffix(raw, "</tool_call>"))
				f.buf = f.buf[:0]
				f.state = StateText
				events = append(events, f.resolveToolBlock("<tool_call>"+raw, inner, "xml_tool_call")...)
				if f.malformedTool != nil {
					return events
				}
			}

		case StateToolFencedJSON:
			f.buf = append(f.buf, data[i])
			i++
			if len(f.buf) > f.maxBuf {
				events = append(events, f.handleOverflow()...)
				continue
			}
			if bytes.HasSuffix(f.buf, []byte("```")) {
				raw := string(f.buf)
				inner := strings.TrimSpace(strings.TrimSuffix(raw, "```"))
				f.buf = f.buf[:0]
				f.state = StateText
				events = append(events, f.resolveToolBlock("```json"+raw, inner, "fenced_json_tool")...)
				if f.malformedTool != nil {
					return events
				}
			}

		case StateToolBareJSON:
			ch := data[i]
			f.buf = append(f.buf, ch)
			i++
			if len(f.buf) > f.maxBuf {
				events = append(events, f.handleOverflow()...)
				continue
			}
			f.trackBraces(ch)
			if f.braceDepth == 0 && !f.inString {
				raw := string(f.buf)
				f.buf = f.buf[:0]
				f.state = StateText
				events = append(events, f.resolveToolBlock(raw, raw, "bare_json_tool")...)
				if f.malformedTool != nil {
					return events
				}
			}

		case StateToolGemma4:
			f.buf = append(f.buf, data[i])
			i++
			if len(f.buf) > f.maxBuf {
				events = append(events, f.handleOverflow()...)
				continue
			}
			if bytes.HasSuffix(f.buf, []byte("<tool_call|>")) {
				raw := string(f.buf)
				inner := strings.TrimSpace(strings.TrimSuffix(raw, "<tool_call|>"))
				f.buf = f.buf[:0]
				f.state = StateText
				events = append(events, f.resolveGemma4ToolBlock("<|tool_call>"+raw, inner)...)
				if f.malformedTool != nil {
					return events
				}
			}
		}
	}
	return events
}

// Flush finalizes buffered data at end-of-stream.
func (f *FSM) Flush() []ir.StreamEvent {
	var events []ir.StreamEvent
	switch f.state {
	case StateText:
		return nil
	case StateMaybeTag:
		if len(f.buf) > 0 {
			events = append(events, f.emitText(string(f.buf)))
		}
	case StateThinking:
		if len(f.thinkTail) > 0 {
			events = append(events, ir.StreamEvent{Type: ir.EventThinkingDelta, Text: string(f.thinkTail)})
		}
	case StateToolXML:
		if len(f.buf) > 0 {
			raw := string(f.buf)
			events = append(events, f.resolveToolBlock("<tool_call>"+raw, strings.TrimSpace(raw), "xml_tool_call")...)
		}
	case StateToolFencedJSON:
		if len(f.buf) > 0 {
			raw := string(f.buf)
			events = append(events, f.resolveToolBlock("```json"+raw, strings.TrimSpace(raw), "fenced_json_tool")...)
		}
	case StateToolBareJSON:
		if len(f.buf) > 0 {
			raw := string(f.buf)
			events = append(events, f.resolveToolBlock(raw, strings.TrimSpace(raw), "bare_json_tool")...)
		}
	case StateToolGemma4:
		if len(f.buf) > 0 {
			raw := string(f.buf)
			events = append(events, f.resolveGemma4ToolBlock("<|tool_call>"+raw, strings.TrimSpace(raw))...)
		}
	}
	f.buf = f.buf[:0]
	f.thinkTail = f.thinkTail[:0]
	f.state = StateText
	return events
}

func (f *FSM) emitText(s string) ir.StreamEvent {
	f.flushedUserBytes += len(s)
	return ir.StreamEvent{Type: ir.EventTextDelta, Text: s}
}

func (f *FSM) handleOverflow() []ir.StreamEvent {
	f.overflowed = true
	f.addRepair("repair_overflow")
	prefix := ""
	switch f.state {
	case StateToolXML:
		prefix = "<tool_call>"
	case StateToolFencedJSON:
		prefix = "```json"
	case StateToolGemma4:
		prefix = "<|tool_call>"
	case StateText, StateMaybeTag, StateThinking, StateToolBareJSON:
	}
	raw := prefix + string(f.buf)
	f.buf = f.buf[:0]
	f.state = StateText
	return []ir.StreamEvent{f.emitText(raw)}
}

func indexAnyTrigger(b []byte) int {
	for i, c := range b {
		if c == '<' || c == '`' || c == '{' {
			return i
		}
	}
	return -1
}

type tagCandidate struct {
	opener string
	state  State
	closer string
	tools  bool
}

var tagCandidates = []tagCandidate{
	{opener: "<think>", state: StateThinking, closer: "</think>"},
	{opener: "<reasoning>", state: StateThinking, closer: "</reasoning>"},
	{opener: "<|channel>thought\n", state: StateThinking, closer: "<channel|>"},
	{opener: "<|channel>thought\r\n", state: StateThinking, closer: "<channel|>"},
	{opener: "<tool_call>", state: StateToolXML, closer: "</tool_call>", tools: true},
	{opener: "<|tool_call>", state: StateToolGemma4, closer: "<tool_call|>", tools: true},
	{opener: "```json\n", state: StateToolFencedJSON, closer: "```", tools: true},
	{opener: "```json\r\n", state: StateToolFencedJSON, closer: "```", tools: true},
	{opener: "```\n{", state: StateToolFencedJSON, closer: "```", tools: true},
}

func (f *FSM) evalMaybeTag() []ir.StreamEvent {
	s := string(f.buf)

	// Check bare JSON tool candidate early only when tools are declared.
	if len(f.tools) > 0 && len(s) > 0 && s[0] == '{' {
		trimmed := strings.TrimSpace(s[1:])
		if trimmed == "" && len(s) <= f.lookahead {
			return nil
		}
		if strings.HasPrefix(`"name"`, trimmed) || strings.HasPrefix(`'name'`, trimmed) {
			if len(s) <= f.lookahead {
				return nil
			}
		}
		if strings.HasPrefix(trimmed, `"name"`) || strings.HasPrefix(trimmed, `'name'`) {
			f.state = StateToolBareJSON
			f.braceDepth = 0
			f.inString = false
			f.escaped = false
			for _, c := range f.buf {
				f.trackBraces(c)
			}
			return nil
		}
		return f.rejectMaybeTag()
	}

	stillPrefix := false
	for _, cand := range tagCandidates {
		if cand.tools && len(f.tools) == 0 {
			continue
		}
		if s == cand.opener {
			f.buf = f.buf[:0]
			f.state = cand.state
			f.closeTag = cand.closer
			if cand.state == StateThinking {
				f.addRepair("reasoning_tag_split")
				if cand.closer == "<channel|>" {
					f.addRepair("gemma4_channel_thought")
				}
				f.thinkTail = f.thinkTail[:0]
			} else if cand.opener == "```\n{" {
				f.buf = append(f.buf, '{')
			}
			return nil
		}
		if strings.HasPrefix(cand.opener, s) {
			stillPrefix = true
		}
	}

	if stillPrefix && len(f.buf) <= f.lookahead {
		return nil
	}
	return f.rejectMaybeTag()
}

func (f *FSM) rejectMaybeTag() []ir.StreamEvent {
	// Emit first byte as literal text and re-feed the remainder so back-to-back triggers work.
	saved := make([]byte, len(f.buf))
	copy(saved, f.buf)
	f.buf = f.buf[:0]
	f.state = StateText
	ev := f.emitText(string(saved[:1]))
	out := []ir.StreamEvent{ev}
	if len(saved) > 1 {
		out = append(out, f.Feed(string(saved[1:]))...)
	}
	return out
}

type thinkChunkResult struct {
	consumed int
	events   []ir.StreamEvent
}

func (f *FSM) evalThinkingChunk(chunk []byte) thinkChunkResult {
	closeB := []byte(f.closeTag)
	combined := append(f.thinkTail, chunk...)
	if idx := bytes.Index(combined, closeB); idx >= 0 {
		body := combined[:idx]
		consumed := idx + len(closeB) - len(f.thinkTail)
		f.thinkTail = f.thinkTail[:0]
		f.state = StateText
		var evs []ir.StreamEvent
		if len(body) > 0 {
			evs = append(evs, ir.StreamEvent{Type: ir.EventThinkingDelta, Text: string(body)})
		}
		return thinkChunkResult{consumed: consumed, events: evs}
	}
	keep := len(closeB) - 1
	var evs []ir.StreamEvent
	if len(combined) > keep {
		emitLen := len(combined) - keep
		evs = append(evs, ir.StreamEvent{Type: ir.EventThinkingDelta, Text: string(combined[:emitLen])})
		f.thinkTail = append(f.thinkTail[:0], combined[emitLen:]...)
	} else {
		f.thinkTail = append(f.thinkTail[:0], combined...)
	}
	return thinkChunkResult{consumed: len(chunk), events: evs}
}

func (f *FSM) trackBraces(ch byte) {
	if f.inString {
		if f.escaped {
			f.escaped = false
			return
		}
		if ch == '\\' {
			f.escaped = true
			return
		}
		if ch == f.stringQ {
			f.inString = false
		}
		return
	}
	switch ch {
	case '"', '\'':
		f.inString = true
		f.stringQ = ch
	case '{':
		f.braceDepth++
	case '}':
		if f.braceDepth > 0 {
			f.braceDepth--
		}
	}
}

func (f *FSM) handleMalformedToolBlock(rawDisplay, sourceKind, reason string) []ir.StreamEvent {
	if f.captureMalformed {
		if f.flushedUserBytes == 0 && f.toolCounter == 0 && !f.outputEmitted && !f.overflowed {
			if f.malformedTool == nil {
				f.malformedTool = &MalformedToolAttempt{
					Raw:        truncateMalformedPreview(rawDisplay, 4096),
					SourceKind: sourceKind,
					Reason:     reason,
				}
			}
			return nil
		}
		f.addRepair("malformed_tool_unretryable")
	}
	return []ir.StreamEvent{f.emitText(rawDisplay)}
}

func (f *FSM) resolveToolBlock(rawDisplay, inner, sourceKind string) []ir.StreamEvent {
	tc, applied, reason, ok := repairAndValidateTool(inner, f.tools)
	if !ok {
		return f.handleMalformedToolBlock(rawDisplay, sourceKind, reason)
	}
	f.addRepair(sourceKind)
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

func repairAndValidateTool(raw string, declared map[string]toolSchemaInfo) (ir.ToolCall, []string, string, bool) {
	var applied []string
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return ir.ToolCall{}, nil, "empty tool call block", false
	}

	var parsed map[string]any
	if err := json.Unmarshal([]byte(cleaned), &parsed); err != nil {
		fixed, lexApplied := lexerFixJSON(cleaned)
		applied = append(applied, lexApplied...)
		if err2 := json.Unmarshal([]byte(fixed), &parsed); err2 != nil {
			closed, didClose := closeTruncatedJSON(fixed)
			if !didClose {
				return ir.ToolCall{}, nil, fmt.Sprintf("invalid tool call json: %v", err), false
			}
			if err3 := json.Unmarshal([]byte(closed), &parsed); err3 != nil {
				return ir.ToolCall{}, nil, fmt.Sprintf("invalid tool call json after repair: %v", err3), false
			}
			applied = append(applied, "missing_close_brace")
		}
	}

	nameRaw, ok := parsed["name"]
	if !ok {
		return ir.ToolCall{}, nil, "missing tool name", false
	}
	name, ok := nameRaw.(string)
	if !ok || name == "" {
		return ir.ToolCall{}, nil, "invalid tool name", false
	}
	schema, exists := declared[name]
	if !exists {
		return ir.ToolCall{}, nil, fmt.Sprintf("undeclared tool %q", name), false
	}

	argsVal, hasArgs := parsed["arguments"]
	if !hasArgs {
		argsVal = parsed["args"]
	}
	if argsVal == nil {
		argsVal = map[string]any{}
	}
	if strArgs, isStr := argsVal.(string); isStr {
		var nested map[string]any
		if err := json.Unmarshal([]byte(strArgs), &nested); err == nil {
			argsVal = nested
			applied = append(applied, "stringified_args")
		} else {
			fixed, lexApplied := lexerFixJSON(strArgs)
			if err2 := json.Unmarshal([]byte(fixed), &nested); err2 == nil {
				argsVal = nested
				applied = append(applied, lexApplied...)
				applied = append(applied, "stringified_args")
			} else {
				return ir.ToolCall{}, nil, fmt.Sprintf("tool %q invalid stringified arguments: %v", name, err), false
			}
		}
	}

	argsMap, ok := argsVal.(map[string]any)
	if !ok {
		return ir.ToolCall{}, nil, fmt.Sprintf("tool %q arguments must be a JSON object", name), false
	}
	for _, reqKey := range schema.required {
		if _, present := argsMap[reqKey]; !present {
			return ir.ToolCall{}, nil, fmt.Sprintf("tool %q missing required argument %q", name, reqKey), false
		}
	}
	argsBytes, err := json.Marshal(argsMap)
	if err != nil {
		return ir.ToolCall{}, nil, fmt.Sprintf("marshal tool arguments: %v", err), false
	}
	return ir.ToolCall{Name: name, Arguments: argsBytes}, applied, "", true
}

// lexerFixJSON fixes single-quoted strings/keys, literal newlines/tabs inside
// strings, and trailing commas before '}' or ']' without mutating string contents.
func lexerFixJSON(in string) (string, []string) {
	var out strings.Builder
	out.Grow(len(in) + 16)
	var applied []string
	seen := map[string]bool{}
	mark := func(s string) {
		if !seen[s] {
			seen[s] = true
			applied = append(applied, s)
		}
	}

	inStr := false
	var quote byte
	escaped := false

	for i := 0; i < len(in); i++ {
		c := in[i]
		if inStr {
			if escaped {
				out.WriteByte(c)
				escaped = false
				continue
			}
			if c == '\\' {
				out.WriteByte(c)
				escaped = true
				continue
			}
			if c == quote {
				out.WriteByte('"')
				inStr = false
				continue
			}
			switch c {
			case '\n':
				out.WriteString(`\n`)
				mark("unescaped_newlines")
			case '\r':
				out.WriteString(`\r`)
				mark("unescaped_newlines")
			case '\t':
				out.WriteString(`\t`)
				mark("unescaped_newlines")
			case '"':
				if quote == '\'' {
					out.WriteString(`\"`)
				} else {
					out.WriteByte(c)
				}
			default:
				out.WriteByte(c)
			}
			continue
		}

		switch c {
		case '\'':
			inStr = true
			quote = '\''
			out.WriteByte('"')
			mark("trailing_comma_quotes")
		case '"':
			inStr = true
			quote = '"'
			out.WriteByte('"')
		case ',':
			j := i + 1
			for j < len(in) && (in[j] == ' ' || in[j] == '\t' || in[j] == '\n' || in[j] == '\r') {
				j++
			}
			if j < len(in) && (in[j] == '}' || in[j] == ']') {
				mark("trailing_comma_quotes")
				continue
			}
			out.WriteByte(c)
		default:
			out.WriteByte(c)
		}
	}
	return out.String(), applied
}

func closeTruncatedJSON(in string) (string, bool) {
	var stack []byte
	inStr := false
	escaped := false
	for i := 0; i < len(in); i++ {
		c := in[i]
		if inStr {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '{':
			stack = append(stack, '}')
		case '[':
			stack = append(stack, ']')
		case '}', ']':
			if len(stack) > 0 && stack[len(stack)-1] == c {
				stack = stack[:len(stack)-1]
			}
		}
	}
	if inStr || len(stack) == 0 {
		return in, false
	}
	var out strings.Builder
	out.WriteString(strings.TrimRight(in, " \t\r\n,"))
	for i := len(stack) - 1; i >= 0; i-- {
		out.WriteByte(stack[i])
	}
	return out.String(), true
}

func parseRequiredFields(schemaJSON json.RawMessage) toolSchemaInfo {
	if len(bytes.TrimSpace(schemaJSON)) == 0 {
		return toolSchemaInfo{}
	}
	var parsed struct {
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(schemaJSON, &parsed); err != nil {
		return toolSchemaInfo{}
	}
	return toolSchemaInfo{required: parsed.Required}
}
