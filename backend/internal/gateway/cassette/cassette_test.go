package cassette_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ak/aid/backend/internal/gateway/cassette"
	"github.com/ak/aid/backend/internal/gateway/guard"
)

func TestSaveScrubsSecretsBeforeDiskWriteAndReplays(t *testing.T) {
	secret := "sk-ant-api03-SECRETVALUE1234567890"
	dir := t.TempDir()
	sc, err := guard.NewScanner(guard.ModeWarn, nil) // Even in warn mode, disk writes MUST scrub!
	if err != nil {
		t.Fatalf("NewScanner: %v", err)
	}
	st := cassette.NewStore(dir, sc)

	sum, err := st.Save(cassette.Cassette{
		Header: cassette.Header{
			IngressDialect: "openai_chat",
			EgressDialect:  "openai_chat",
			Lane:           "local-gpu",
			ModelServed:    "qwen3",
			PrefixHash:     "deadbeef",
		},
		Request: cassette.RequestRecord{
			Body: json.RawMessage(`{"model":"qwen3","messages":[{"role":"user","content":"key=` + secret + `"}]}`),
		},
		Chunks: []cassette.SSEChunk{
			{DeltaMS: 10, Raw: `data: {"choices":[{"delta":{"content":"echo ` + secret + `"}}]}` + "\n\n"},
		},
		RepairedOutput: cassette.RepairedOutput{
			RepairsApplied: []string{"xml_tool_call"},
			Text:           "done",
		},
	})
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if sum.RedactionCount < 2 {
		t.Fatalf("expected >=2 redactions, got %+v", sum)
	}

	raw, err := os.ReadFile(filepath.Join(dir, sum.CassetteSHA256+".jsonl"))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatalf("canary secret leaked to cassette file: %s", string(raw))
	}

	loaded, err := st.FindMatch("qwen3", "deadbeef")
	if err != nil {
		t.Fatalf("FindMatch failed: err=%v", err)
	}
	if loaded.Header.CassetteSHA256 != sum.CassetteSHA256 {
		t.Fatalf("FindMatch hash mismatch: loaded=%+v", loaded.Header)
	}
	list, err := st.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("List failed: err=%v len=%d", err, len(list))
	}
}

func TestSaveFailsClosedWithoutScanner(t *testing.T) {
	st := cassette.NewStore(t.TempDir(), nil)
	if _, err := st.Save(cassette.Cassette{}); err == nil {
		t.Fatalf("expected fail-closed error when scanner is nil")
	}
}
