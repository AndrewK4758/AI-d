package tools

import (
	"context"
	"fmt"
	"time"

	"github.com/ak/aid/backend/internal/gateway/guard"
	"google.golang.org/adk/v2/artifact"
	"google.golang.org/genai"
)

const (
	OffloadThresholdBytes = 8 * 1024
	offloadPreviewBytes   = 1024
)

// OffloadIfOversized spills tool output larger than 8 KiB to ArtifactService
// (scrubbed fail-closed before disk write) and returns a compact head/tail preview.
func OffloadIfOversized(
	ctx context.Context,
	artSvc artifact.Service,
	scanner *guard.Scanner,
	appName, userID, sessionID, toolName, content string,
) (preview string, fileName string, offloaded bool, err error) {
	if artSvc == nil || len(content) <= OffloadThresholdBytes {
		return content, "", false, nil
	}
	safe := content
	if scanner != nil {
		sb, _, serr := scanner.ScrubBytes([]byte(content))
		if serr != nil {
			return "", "", false, fmt.Errorf("scrub artifact offload (fail closed): %w", serr)
		}
		safe = string(sb)
	}
	fileName = fmt.Sprintf("tool_%s_%d.txt", sanitizeFileToken(toolName), time.Now().UnixNano())
	if _, err := artSvc.Save(ctx, &artifact.SaveRequest{
		AppName:   appName,
		UserID:    userID,
		SessionID: sessionID,
		FileName:  fileName,
		Part:      &genai.Part{Text: safe},
	}); err != nil {
		return "", "", false, fmt.Errorf("save offloaded artifact: %w", err)
	}
	head := safe
	if len(head) > offloadPreviewBytes {
		head = head[:offloadPreviewBytes]
	}
	tail := ""
	if len(safe) > offloadPreviewBytes {
		tail = safe[len(safe)-offloadPreviewBytes:]
	}
	preview = fmt.Sprintf("%s\n...[offloaded %d bytes to artifact %s; use artifact_read to inspect]...\n%s", head, len(safe), fileName, tail)
	return preview, fileName, true, nil
}

func sanitizeFileToken(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			out = append(out, c)
		} else {
			out = append(out, '_')
		}
	}
	if len(out) == 0 {
		return "output"
	}
	return string(out)
}
