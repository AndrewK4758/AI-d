package cassette

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ak/aid/backend/internal/gateway/guard"
)

var ErrNotFound = errors.New("cassette not found")

type Header struct {
	Type              string                  `json:"type"` // "header"
	SchemaVersion     int                     `json:"schema_version"`
	CassetteSHA256    string                  `json:"cassette_sha256"`
	RecordedAt        string                  `json:"recorded_at"`
	IngressDialect    string                  `json:"ingress_dialect"`
	EgressDialect     string                  `json:"egress_dialect"`
	Lane              string                  `json:"lane"`
	ModelServed       string                  `json:"model_served"`
	PrefixHash        string                  `json:"prefix_hash"`
	RedactionManifest guard.RedactionManifest `json:"redaction_manifest"`
}

type RequestRecord struct {
	Type string          `json:"type"` // "request"
	Body json.RawMessage `json:"body"`
}

type SSEChunk struct {
	Type    string `json:"type"` // "sse_chunk"
	Seq     int    `json:"seq"`
	DeltaMS int64  `json:"delta_ms"`
	Raw     string `json:"raw"`
}

type RepairedOutput struct {
	Type           string          `json:"type"` // "repaired_output"
	RepairsApplied []string        `json:"repairs_applied"`
	Thinking       string          `json:"thinking,omitempty"`
	Text           string          `json:"text,omitempty"`
	ToolCalls      json.RawMessage `json:"tool_calls,omitempty"`
}

type Cassette struct {
	Header         Header
	Request        RequestRecord
	Chunks         []SSEChunk
	RepairedOutput RepairedOutput
}

type Summary struct {
	CassetteSHA256 string `json:"cassette_sha256"`
	IngressDialect string `json:"ingress_dialect"`
	EgressDialect  string `json:"egress_dialect"`
	Lane           string `json:"lane"`
	ModelServed    string `json:"model_served"`
	PrefixHash     string `json:"prefix_hash"`
	RedactionCount int64  `json:"redaction_count"`
	ChunkCount     int64  `json:"chunk_count"`
	RecordedAt     string `json:"recorded_at"`
}

type Store struct {
	dir     string
	scanner *guard.Scanner
}

func NewStore(dir string, scanner *guard.Scanner) *Store {
	return &Store{dir: dir, scanner: scanner}
}

// Save scrubs all records via guard.Scanner.ScrubBytes before persisting
// content-addressed JSONL to disk (INV-4). Fails closed if scanner is nil.
func (s *Store) Save(c Cassette) (Summary, error) {
	if s.scanner == nil {
		return Summary{}, errors.New("cassette store missing secret scanner (fail closed)")
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return Summary{}, fmt.Errorf("create cassettes dir: %w", err)
	}

	var rulesSeen = map[string]bool{}
	totalRedactions := 0
	mergeManifest := func(m guard.RedactionManifest) {
		totalRedactions += m.Count
		for _, r := range m.RulesHit {
			rulesSeen[r] = true
		}
	}

	scrubReq, m, err := s.scanner.ScrubBytes(c.Request.Body)
	if err != nil {
		return Summary{}, fmt.Errorf("scrub cassette request: %w", err)
	}
	mergeManifest(m)
	c.Request.Type = "request"
	c.Request.Body = scrubReq

	scrubbedChunks := make([]SSEChunk, len(c.Chunks))
	for i, ch := range c.Chunks {
		sr, cm, err := s.scanner.ScrubBytes([]byte(ch.Raw))
		if err != nil {
			return Summary{}, fmt.Errorf("scrub cassette chunk %d: %w", i, err)
		}
		mergeManifest(cm)
		scrubbedChunks[i] = SSEChunk{Type: "sse_chunk", Seq: i, DeltaMS: ch.DeltaMS, Raw: string(sr)}
	}
	c.Chunks = scrubbedChunks

	c.RepairedOutput.Type = "repaired_output"
	if len(c.RepairedOutput.ToolCalls) > 0 {
		stc, tm, err := s.scanner.ScrubBytes(c.RepairedOutput.ToolCalls)
		if err != nil {
			return Summary{}, fmt.Errorf("scrub cassette tool_calls: %w", err)
		}
		mergeManifest(tm)
		c.RepairedOutput.ToolCalls = stc
	}
	if c.RepairedOutput.Thinking != "" {
		st, tm, err := s.scanner.ScrubBytes([]byte(c.RepairedOutput.Thinking))
		if err != nil {
			return Summary{}, fmt.Errorf("scrub cassette thinking: %w", err)
		}
		mergeManifest(tm)
		c.RepairedOutput.Thinking = string(st)
	}
	if c.RepairedOutput.Text != "" {
		st, tm, err := s.scanner.ScrubBytes([]byte(c.RepairedOutput.Text))
		if err != nil {
			return Summary{}, fmt.Errorf("scrub cassette text: %w", err)
		}
		mergeManifest(tm)
		c.RepairedOutput.Text = string(st)
	}

	rules := make([]string, 0, len(rulesSeen))
	for r := range rulesSeen {
		rules = append(rules, r)
	}
	sort.Strings(rules)

	// Content-address over scrubbed request + chunks + output.
	h := sha256.New()
	_, _ = h.Write(c.Request.Body)
	for _, ch := range c.Chunks {
		_, _ = h.Write([]byte(ch.Raw))
	}
	_, _ = h.Write(c.RepairedOutput.ToolCalls)
	sha := hex.EncodeToString(h.Sum(nil))

	if c.Header.RecordedAt == "" {
		c.Header.RecordedAt = time.Now().UTC().Format(time.RFC3339)
	}
	c.Header.Type = "header"
	c.Header.SchemaVersion = 1
	c.Header.CassetteSHA256 = sha
	c.Header.RedactionManifest = guard.RedactionManifest{
		RulesHit: rules,
		Count:    totalRedactions,
	}

	var buf bytes.Buffer
	writeLine := func(v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		buf.Write(b)
		buf.WriteByte('\n')
		return nil
	}
	if err := writeLine(c.Header); err != nil {
		return Summary{}, err
	}
	if err := writeLine(c.Request); err != nil {
		return Summary{}, err
	}
	for _, ch := range c.Chunks {
		if err := writeLine(ch); err != nil {
			return Summary{}, err
		}
	}
	if err := writeLine(c.RepairedOutput); err != nil {
		return Summary{}, err
	}

	dest := filepath.Join(s.dir, sha+".jsonl")
	if err := os.WriteFile(dest, buf.Bytes(), 0o600); err != nil {
		return Summary{}, fmt.Errorf("write cassette %s: %w", dest, err)
	}
	return summaryOf(c), nil
}

func (s *Store) Load(sha string) (Cassette, error) {
	if strings.ContainsAny(sha, "/\\") || sha == "" {
		return Cassette{}, ErrNotFound
	}
	path := filepath.Join(s.dir, sha+".jsonl")
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Cassette{}, ErrNotFound
	}
	if err != nil {
		return Cassette{}, err
	}
	return ParseJSONL(raw)
}

func ParseJSONL(raw []byte) (Cassette, error) {
	var c Cassette
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var env struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(line, &env); err != nil {
			return Cassette{}, fmt.Errorf("parse cassette line: %w", err)
		}
		switch env.Type {
		case "header":
			if err := json.Unmarshal(line, &c.Header); err != nil {
				return Cassette{}, err
			}
		case "request":
			if err := json.Unmarshal(line, &c.Request); err != nil {
				return Cassette{}, err
			}
		case "sse_chunk":
			var ch SSEChunk
			if err := json.Unmarshal(line, &ch); err != nil {
				return Cassette{}, err
			}
			c.Chunks = append(c.Chunks, ch)
		case "repaired_output":
			if err := json.Unmarshal(line, &c.RepairedOutput); err != nil {
				return Cassette{}, err
			}
		}
	}
	if err := sc.Err(); err != nil {
		return Cassette{}, err
	}
	return c, nil
}

func (s *Store) List() ([]Summary, error) {
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return []Summary{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]Summary, 0)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(s.dir, e.Name()))
		if err != nil {
			continue
		}
		c, err := ParseJSONL(raw)
		if err != nil {
			continue
		}
		out = append(out, summaryOf(c))
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].RecordedAt > out[j].RecordedAt
	})
	return out, nil
}

func (s *Store) FindMatch(model, prefixHash string) (Cassette, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return Cassette{}, ErrNotFound
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(s.dir, e.Name()))
		if err != nil {
			continue
		}
		c, err := ParseJSONL(raw)
		if err != nil {
			continue
		}
		if (prefixHash != "" && c.Header.PrefixHash == prefixHash) && (model == "" || c.Header.ModelServed == model) {
			return c, nil
		}
	}
	return Cassette{}, ErrNotFound
}

func summaryOf(c Cassette) Summary {
	return Summary{
		CassetteSHA256: c.Header.CassetteSHA256,
		IngressDialect: c.Header.IngressDialect,
		EgressDialect:  c.Header.EgressDialect,
		Lane:           c.Header.Lane,
		ModelServed:    c.Header.ModelServed,
		PrefixHash:     c.Header.PrefixHash,
		RedactionCount: int64(c.Header.RedactionManifest.Count),
		ChunkCount:     int64(len(c.Chunks)),
		RecordedAt:     c.Header.RecordedAt,
	}
}
