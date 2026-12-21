package guard_test

import (
	"strings"
	"testing"

	"github.com/ak/aid/backend/internal/gateway/guard"
)

func TestScannerModesAndReversibleMap(t *testing.T) {
	secret := "sk-proj-AbCdEfGhIjKlMnOpQrStUvWx123456"
	input := "Use key " + secret + " for test."

	// Redact with reversible map
	sc, err := guard.NewScanner(guard.ModeRedact, nil)
	if err != nil {
		t.Fatalf("NewScanner: %v", err)
	}
	rm := guard.NewReversibleMap()
	out, hits, blocked, err := sc.ScanAndTransform(input, rm)
	if err != nil || blocked {
		t.Fatalf("unexpected err=%v blocked=%v", err, blocked)
	}
	if strings.Contains(out, secret) {
		t.Fatalf("secret leaked in redacted output: %q", out)
	}
	if len(hits) != 1 || hits[0].Rule != "openai_key" {
		t.Fatalf("unexpected hits: %+v", hits)
	}
	if restored := rm.Restore(out); restored != input {
		t.Fatalf("Restore() = %q, want %q", restored, input)
	}

	// ScrubBytes is ALWAYS irreversible
	scrubbed, manifest, err := sc.ScrubBytes([]byte(input))
	if err != nil {
		t.Fatalf("ScrubBytes: %v", err)
	}
	if strings.Contains(string(scrubbed), secret) || manifest.Count != 1 {
		t.Fatalf("ScrubBytes failed: out=%q manifest=%+v", string(scrubbed), manifest)
	}

	// Block mode
	blk, _ := guard.NewScanner(guard.ModeBlock, nil)
	_, _, blocked, err = blk.ScanAndTransform(input, nil)
	if err != nil || !blocked {
		t.Fatalf("ModeBlock expected blocked=true, got blocked=%v err=%v", blocked, err)
	}

	// Warn mode
	warn, _ := guard.NewScanner(guard.ModeWarn, nil)
	wOut, wHits, wBlocked, err := warn.ScanAndTransform(input, nil)
	if err != nil || wBlocked || wOut != input || len(wHits) != 1 {
		t.Fatalf("ModeWarn unexpected result: out=%q hits=%+v blocked=%v err=%v", wOut, wHits, wBlocked, err)
	}
}

func TestNilScannerFailsClosed(t *testing.T) {
	var sc *guard.Scanner
	if _, _, blocked, err := sc.ScanAndTransform("hello", nil); err == nil || !blocked {
		t.Fatalf("expected fail-closed error on nil scanner, got blocked=%v err=%v", blocked, err)
	}
	if _, _, err := sc.ScrubBytes([]byte("hello")); err == nil {
		t.Fatalf("expected fail-closed error on nil ScrubBytes")
	}
}

func TestMultipleKeyFamilies(t *testing.T) {
	sc, err := guard.NewScanner(guard.ModeRedact, []guard.CustomRuleSpec{{Name: "internal_tok", Pattern: `INT_[0-9]{8}`}})
	if err != nil {
		t.Fatalf("NewScanner: %v", err)
	}
	input := "a=sk-ant-api03-1234567890abcdef b=AIzaSyA12345678901234567890123 c=AKIAIOSFODNN7EXAMPLE d=ghp_1234567890abcdefghij1234 e=INT_12345678"
	scrubbed, manifest, err := sc.ScrubBytes([]byte(input))
	if err != nil {
		t.Fatalf("ScrubBytes: %v", err)
	}
	for _, needle := range []string{"sk-ant-", "AIzaSyA", "AKIAIOS", "ghp_123", "INT_12345678"} {
		if strings.Contains(string(scrubbed), needle) {
			t.Fatalf("leaked %q in %q", needle, string(scrubbed))
		}
	}
	if manifest.Count < 5 {
		t.Fatalf("expected >=5 redactions, got %+v", manifest)
	}
}
