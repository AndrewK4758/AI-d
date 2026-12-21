package adkstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/ak/aid/backend/internal/gateway/guard"
	"github.com/ak/aid/backend/internal/store"
	"google.golang.org/adk/v2/memory"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"
)

// Embedder computes dense vector embeddings via Plane 1 /v1/embeddings (or a test double).
type Embedder interface {
	Embed(ctx context.Context, inputs []string) (vectors [][]float32, model string, err error)
}

// MemoryService implements google.golang.org/adk/v2/memory.Service and
// memory.EventAdder using hybrid SQLite FTS5 + embedding cosine similarity
// fused via Reciprocal Rank Fusion (RRF), with fail-closed secret scrubbing.
type MemoryService struct {
	store    store.Store
	scanner  *guard.Scanner
	embedder Embedder
}

var (
	_ memory.Service    = (*MemoryService)(nil)
	_ memory.EventAdder = (*MemoryService)(nil)
)

func NewMemoryService(st store.Store, scanner *guard.Scanner, embedder Embedder) *MemoryService {
	return &MemoryService{
		store:    st,
		scanner:  scanner,
		embedder: embedder,
	}
}

func memoryScope(appName, userID string) string {
	a := strings.TrimSpace(appName)
	if a == "" {
		a = "aid"
	}
	u := strings.TrimSpace(userID)
	if u == "" {
		u = "local"
	}
	return a + ":" + u
}

func (m *MemoryService) AddSessionToMemory(ctx context.Context, s session.Session) error {
	if s == nil {
		return errors.New("session is nil")
	}
	var evs []*session.Event
	for ev := range s.Events().All() {
		evs = append(evs, ev)
	}
	return m.AddEventsToMemory(ctx, &memory.AddEventsRequest{
		AppName:   s.AppName(),
		UserID:    s.UserID(),
		SessionID: s.ID(),
		Events:    evs,
	})
}

func (m *MemoryService) AddEventsToMemory(ctx context.Context, req *memory.AddEventsRequest) error {
	if req == nil || len(req.Events) == 0 {
		return nil
	}
	scope := memoryScope(req.AppName, req.UserID)

	type candidate struct {
		text string
		ts   int64
	}
	var items []candidate
	for _, ev := range req.Events {
		if ev == nil || ev.Content == nil {
			continue
		}
		var parts []string
		for _, p := range ev.Content.Parts {
			if p != nil && !p.Thought && strings.TrimSpace(p.Text) != "" {
				parts = append(parts, strings.TrimSpace(p.Text))
			}
		}
		if len(parts) == 0 {
			continue
		}
		joined := strings.Join(parts, "\n")
		if m.scanner != nil {
			scrubbed, _, err := m.scanner.ScrubBytes([]byte(joined))
			if err != nil {
				return fmt.Errorf("scrub memory entry (fail closed): %w", err)
			}
			joined = string(scrubbed)
		}
		if len(joined) > 4000 {
			joined = joined[:4000]
		}
		ts := ev.Timestamp.UnixNano()
		if ts <= 0 {
			ts = time.Now().UnixNano()
		}
		items = append(items, candidate{text: joined, ts: ts})
	}
	if len(items) == 0 {
		return nil
	}

	var vectors [][]float32
	var embModel string
	if m.embedder != nil {
		texts := make([]string, len(items))
		for i, it := range items {
			texts[i] = it.text
		}
		if vs, mdl, err := m.embedder.Embed(ctx, texts); err == nil && len(vs) == len(items) {
			vectors = vs
			embModel = mdl
		}
	}

	for i, it := range items {
		var vec []float32
		if i < len(vectors) {
			vec = vectors[i]
		}
		var b [8]byte
		_, _ = rand.Read(b[:])
		if err := m.store.PutMemory(ctx, store.MemoryEntryRecord{
			MemoryID:       "mem_" + hex.EncodeToString(b[:]),
			SessionID:      req.SessionID,
			Scope:          scope,
			Content:        it.text,
			Embedding:      vec,
			EmbeddingModel: embModel,
			CreatedAtNS:    it.ts,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (m *MemoryService) SearchMemory(ctx context.Context, req *memory.SearchRequest) (*memory.SearchResponse, error) {
	if req == nil || strings.TrimSpace(req.Query) == "" {
		return &memory.SearchResponse{}, nil
	}
	query := strings.TrimSpace(req.Query)
	if m.scanner != nil {
		scrubbed, _, err := m.scanner.ScrubBytes([]byte(query))
		if err != nil {
			return nil, fmt.Errorf("scrub memory query (fail closed): %w", err)
		}
		query = string(scrubbed)
	}
	scope := memoryScope(req.AppName, req.UserID)

	const topK = 10
	const rrfK = 60.0

	scores := make(map[string]float64)
	byID := make(map[string]store.MemoryEntryRecord)

	ftsHits, err := m.store.SearchMemoryFTS(ctx, scope, query, 20)
	if err == nil {
		for rank, rec := range ftsHits {
			byID[rec.MemoryID] = rec
			scores[rec.MemoryID] += 1.0 / (rrfK + float64(rank+1))
		}
	}

	if m.embedder != nil {
		if qVecs, _, embErr := m.embedder.Embed(ctx, []string{query}); embErr == nil && len(qVecs) == 1 && len(qVecs[0]) > 0 {
			rows, listErr := m.store.ListMemoryWithEmbeddings(ctx, scope, 200)
			if listErr == nil && len(rows) > 0 {
				type vecScored struct {
					rec store.MemoryEntryRecord
					sim float64
				}
				ranked := make([]vecScored, 0, len(rows))
				for _, r := range rows {
					sim := cosineSimilarity(qVecs[0], r.Embedding)
					if sim > 0 {
						ranked = append(ranked, vecScored{rec: r, sim: sim})
					}
				}
				sort.Slice(ranked, func(i, j int) bool { return ranked[i].sim > ranked[j].sim })
				for rank, vr := range ranked {
					if rank >= 20 {
						break
					}
					byID[vr.rec.MemoryID] = vr.rec
					scores[vr.rec.MemoryID] += 1.0 / (rrfK + float64(rank+1))
				}
			}
		}
	}

	type fused struct {
		rec   store.MemoryEntryRecord
		score float64
	}
	all := make([]fused, 0, len(byID))
	for id, rec := range byID {
		all = append(all, fused{rec: rec, score: scores[id]})
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].score != all[j].score {
			return all[i].score > all[j].score
		}
		return all[i].rec.CreatedAtNS > all[j].rec.CreatedAtNS
	})
	if len(all) > topK {
		all = all[:topK]
	}

	entries := make([]memory.Entry, 0, len(all))
	for _, f := range all {
		entries = append(entries, memory.Entry{
			ID:        f.rec.MemoryID,
			Content:   &genai.Content{Role: genai.RoleUser, Parts: []*genai.Part{{Text: f.rec.Content}}},
			Timestamp: time.Unix(0, f.rec.CreatedAtNS),
			CustomMetadata: map[string]any{
				"score":      f.score,
				"session_id": f.rec.SessionID,
			},
		})
	}
	return &memory.SearchResponse{Memories: entries}, nil
}

func cosineSimilarity(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, normA, normB float64
	for i := range a {
		fa := float64(a[i])
		fb := float64(b[i])
		dot += fa * fb
		normA += fa * fa
		normB += fb * fb
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}
