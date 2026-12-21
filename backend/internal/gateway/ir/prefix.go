package ir

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"hash/fnv"
	"sort"
	"sync"
)

// ComputePrefixHashes computes:
//   - fullHash: SHA-256 over [system, name-sorted canonical tools, history[0..N-2]]
//     (i.e. everything except the newest tail message, matching INV-2).
//   - sysToolsHash: SHA-256 over [system, name-sorted canonical tools] only.
func ComputePrefixHashes(system []ContentBlock, tools []ToolDef, messages []Message) (fullHash string, sysToolsHash string) {
	sortedTools := make([]ToolDef, len(tools))
	copy(sortedTools, tools)
	sort.Slice(sortedTools, func(i, j int) bool {
		return sortedTools[i].Name < sortedTools[j].Name
	})

	sysToolsPayload := struct {
		System []ContentBlock `json:"system"`
		Tools  []canonicalTool `json:"tools"`
	}{
		System: system,
		Tools:  make([]canonicalTool, len(sortedTools)),
	}
	for i, td := range sortedTools {
		sysToolsPayload.Tools[i] = canonicalTool{
			Name:        td.Name,
			Description: td.Description,
			Schema:      canonicalizeJSON(td.SchemaJSON),
			Strict:      td.Strict,
		}
	}
	stBytes, _ := json.Marshal(sysToolsPayload)
	stSum := sha256.Sum256(stBytes)
	sysToolsHash = hex.EncodeToString(stSum[:])

	var history []Message
	if len(messages) > 1 {
		history = messages[:len(messages)-1]
	}
	fullPayload := struct {
		SysToolsHash string    `json:"sys_tools_hash"`
		History      []Message `json:"history"`
	}{
		SysToolsHash: sysToolsHash,
		History:      history,
	}
	fBytes, _ := json.Marshal(fullPayload)
	fSum := sha256.Sum256(fBytes)
	fullHash = hex.EncodeToString(fSum[:])
	return fullHash, sysToolsHash
}

type canonicalTool struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Schema      any    `json:"schema,omitempty"`
	Strict      bool   `json:"strict,omitempty"`
}

// canonicalizeJSON normalizes object key ordering so semantically identical
// tool schemas produce identical prefix hashes.
func canonicalizeJSON(raw json.RawMessage) any {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(trimmed, &v); err != nil {
		return string(trimmed)
	}
	return v
}

// PrefixTracker tracks recent session prefix hashes to classify KV-cache hits.
type PrefixTracker struct {
	mu       sync.Mutex
	sessions map[string]sessionPrefixState
}

type sessionPrefixState struct {
	fullHashes   map[string]struct{}
	lastSysTools string
	lastFull     string
}

func NewPrefixTracker() *PrefixTracker {
	return &PrefixTracker{
		sessions: make(map[string]sessionPrefixState),
	}
}

// Classify returns hit | partial | miss | unknown and records the new prefix.
func (pt *PrefixTracker) Classify(sessionKey, fullHash, sysToolsHash string) string {
	if sessionKey == "" {
		return "unknown"
	}
	pt.mu.Lock()
	defer pt.mu.Unlock()

	st, ok := pt.sessions[sessionKey]
	if !ok {
		pt.sessions[sessionKey] = sessionPrefixState{
			fullHashes:   map[string]struct{}{fullHash: {}},
			lastSysTools: sysToolsHash,
			lastFull:     fullHash,
		}
		return "unknown"
	}

	status := "miss"
	if _, seen := st.fullHashes[fullHash]; seen {
		status = "hit"
	} else if st.lastSysTools == sysToolsHash {
		status = "partial"
	}
	st.fullHashes[fullHash] = struct{}{}
	st.lastSysTools = sysToolsHash
	st.lastFull = fullHash
	pt.sessions[sessionKey] = st
	return status
}

// SlotAffinityID maps a session key deterministically onto [0, slotCount).
func SlotAffinityID(sessionKey string, slotCount int) int {
	if slotCount <= 1 || sessionKey == "" {
		return 0
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(sessionKey))
	return int(h.Sum32() % uint32(slotCount))
}
