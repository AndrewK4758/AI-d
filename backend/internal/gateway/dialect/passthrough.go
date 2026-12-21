package dialect

import (
	"encoding/json"
	"fmt"
)

// PatchPassthroughJSON mutates only top-level routing keys (model, and optional
// llama.cpp hints cache_prompt / slot_id) so vendor-native fields such as
// cache_control breakpoints, thinking signatures, and reasoning_effort survive
// verbatim without round-tripping through Canonical IR (INV-1).
func PatchPassthroughJSON(raw []byte, modelOverride string, cachePrompt *bool, slotID *int) ([]byte, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, fmt.Errorf("parse passthrough json: %w", err)
	}
	if modelOverride != "" {
		b, err := json.Marshal(modelOverride)
		if err != nil {
			return nil, err
		}
		top["model"] = b
	}
	if cachePrompt != nil {
		b, _ := json.Marshal(*cachePrompt)
		top["cache_prompt"] = b
	}
	if slotID != nil {
		b, _ := json.Marshal(*slotID)
		top["slot_id"] = b
	}
	return json.Marshal(top)
}
