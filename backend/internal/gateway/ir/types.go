package ir

import "encoding/json"

type Dialect string

const (
	DialectOpenAIChat      Dialect = "openai_chat"
	DialectOpenAIResponses Dialect = "openai_responses"
	DialectAnthropic       Dialect = "anthropic_messages"
	DialectGemini          Dialect = "gemini_generate"
)

type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type ContentBlock struct {
	Type      string          `json:"type"` // text | thinking | tool_use | tool_result
	Text      string          `json:"text,omitempty"`
	Signature string          `json:"signature,omitempty"`
	ToolID    string          `json:"tool_id,omitempty"`
	ToolName  string          `json:"tool_name,omitempty"`
	ArgsJSON  json.RawMessage `json:"args_json,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
	CacheCtrl json.RawMessage `json:"cache_control,omitempty"`
}

type Message struct {
	Role    string         `json:"role"` // system | user | assistant | tool
	Content []ContentBlock `json:"content"`
}

type ToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	SchemaJSON  json.RawMessage `json:"schema_json,omitempty"`
	Strict      bool            `json:"strict,omitempty"`
}

type GenerationParams struct {
	Temperature      *float64 `json:"temperature,omitempty"`
	TopP             *float64 `json:"top_p,omitempty"`
	TopK             *int     `json:"top_k,omitempty"`
	MinP             *float64 `json:"min_p,omitempty"`
	RepeatPenalty    *float64 `json:"repeat_penalty,omitempty"`
	PresencePenalty  *float64 `json:"presence_penalty,omitempty"`
	FrequencyPenalty *float64 `json:"frequency_penalty,omitempty"`
	MaxTokens        *int     `json:"max_tokens,omitempty"`
	Seed             *int     `json:"seed,omitempty"`
	Stop             []string `json:"stop,omitempty"`
}

type Request struct {
	TraceID          string                     `json:"trace_id"`
	CallerTag        string                     `json:"caller_tag"`
	SessionID        string                     `json:"session_id,omitempty"`
	Model            string                     `json:"model"`
	Stream           bool                       `json:"stream"`
	System           []ContentBlock             `json:"system,omitempty"`
	Tools            []ToolDef                  `json:"tools,omitempty"`
	Messages         []Message                  `json:"messages"`
	Params           GenerationParams           `json:"params"`
	PrefixHash       string                     `json:"prefix_hash"`
	SystemToolsHash  string                     `json:"system_tools_hash"`
	SlotAffinityID   *int                       `json:"slot_affinity_id,omitempty"`
	VendorExtensions map[string]json.RawMessage `json:"vendor_extensions,omitempty"`
}

type UsageMetrics struct {
	InputTokens       int64   `json:"input_tokens"`
	OutputTokens      int64   `json:"output_tokens"`
	CachedInputTokens int64   `json:"cached_input_tokens"`
	ReasoningTokens   int64   `json:"reasoning_tokens"`
	TTFTMS            float64 `json:"ttft_ms"`
	TokensPerSec      float64 `json:"tokens_per_sec"`
	EstimatedCostUSD  float64 `json:"estimated_cost_usd"`
	KVPrefixStatus    string  `json:"kv_prefix_status"` // hit | miss | partial | unknown
}

type StreamEventType string

const (
	EventTextDelta     StreamEventType = "text_delta"
	EventThinkingDelta StreamEventType = "thinking_delta"
	EventToolCall      StreamEventType = "tool_call"
	EventUsage         StreamEventType = "usage"
	EventDone          StreamEventType = "done"
)

type StreamEvent struct {
	Type         StreamEventType `json:"type"`
	Text         string          `json:"text,omitempty"`
	Signature    string          `json:"signature,omitempty"`
	ToolCall     *ToolCall       `json:"tool_call,omitempty"`
	Usage        *UsageMetrics   `json:"usage,omitempty"`
	FinishReason string          `json:"finish_reason,omitempty"`
}
