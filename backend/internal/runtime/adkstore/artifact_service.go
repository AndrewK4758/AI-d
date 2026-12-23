package adkstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ak/aid/backend/internal/store"
	"google.golang.org/adk/v2/artifact"
	"google.golang.org/genai"
)

// ArtifactService stores versioned artifact blobs content-addressed on disk
// and indexes metadata in SQLite's artifacts table.
type ArtifactService struct {
	dir   string
	store store.Store
}

var _ artifact.Service = (*ArtifactService)(nil)

func NewArtifactService(dir string, st store.Store) *ArtifactService {
	return &ArtifactService{dir: dir, store: st}
}

func (a *ArtifactService) Save(ctx context.Context, req *artifact.SaveRequest) (*artifact.SaveResponse, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(a.dir, 0o700); err != nil {
		return nil, fmt.Errorf("create artifacts dir: %w", err)
	}
	var data []byte
	mime := "text/plain"
	if req.Part.InlineData != nil {
		data = req.Part.InlineData.Data
		if req.Part.InlineData.MIMEType != "" {
			mime = req.Part.InlineData.MIMEType
		}
	} else {
		data = []byte(req.Part.Text)
	}

	sum := sha256.Sum256(data)
	shaHex := hex.EncodeToString(sum[:])
	blobPath := filepath.Join(a.dir, shaHex)
	if _, err := os.Stat(blobPath); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(blobPath, data, 0o600); err != nil {
			return nil, fmt.Errorf("write artifact blob: %w", err)
		}
	}

	versions, err := a.listVersions(ctx, req.SessionID, req.FileName)
	if err != nil {
		return nil, err
	}
	nextVer := int64(0)
	if len(versions) > 0 {
		nextVer = versions[len(versions)-1] + 1
	}

	artID := formatArtifactID(req.SessionID, req.FileName, nextVer)
	summary := string(data)
	if len(summary) > 200 {
		summary = summary[:200] + "..."
	}
	if err := a.store.RecordArtifact(ctx, store.ArtifactRecord{
		ArtifactID:  artID,
		SessionID:   req.SessionID,
		SHA256:      shaHex,
		MimeType:    mime,
		ByteSize:    int64(len(data)),
		StoragePath: blobPath,
		SummaryText: summary,
		CreatedAtNS: time.Now().UnixNano(),
	}); err != nil {
		return nil, err
	}
	return &artifact.SaveResponse{Version: nextVer}, nil
}

func (a *ArtifactService) resolveRecord(ctx context.Context, sessionID, fileName string, version *int64) (int64, store.ArtifactRecord, error) {
	ver, err := a.resolveVersion(ctx, sessionID, fileName, version)
	if err != nil {
		return 0, store.ArtifactRecord{}, err
	}
	rec, err := a.store.GetArtifact(ctx, formatArtifactID(sessionID, fileName, ver))
	if err != nil {
		return 0, store.ArtifactRecord{}, err
	}
	return ver, rec, nil
}

func (a *ArtifactService) Load(ctx context.Context, req *artifact.LoadRequest) (*artifact.LoadResponse, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	_, rec, err := a.resolveRecord(ctx, req.SessionID, req.FileName, req.Version)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(rec.StoragePath)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(rec.MimeType, "text/") {
		return &artifact.LoadResponse{Part: &genai.Part{Text: string(data)}}, nil
	}
	return &artifact.LoadResponse{
		Part: &genai.Part{InlineData: &genai.Blob{Data: data, MIMEType: rec.MimeType}},
	}, nil
}

func (a *ArtifactService) Delete(_ context.Context, req *artifact.DeleteRequest) error {
	return req.Validate()
}

func (a *ArtifactService) List(ctx context.Context, req *artifact.ListRequest) (*artifact.ListResponse, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	recs, err := a.store.ListArtifacts(ctx, req.SessionID)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var names []string
	prefix := req.SessionID + "::"
	for _, r := range recs {
		if !strings.HasPrefix(r.ArtifactID, prefix) {
			continue
		}
		rest := strings.TrimPrefix(r.ArtifactID, prefix)
		name, _, ok := cutLast(rest, "::")
		if ok && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return &artifact.ListResponse{FileNames: names}, nil
}

func (a *ArtifactService) Versions(ctx context.Context, req *artifact.VersionsRequest) (*artifact.VersionsResponse, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	vs, err := a.listVersions(ctx, req.SessionID, req.FileName)
	if err != nil {
		return nil, err
	}
	return &artifact.VersionsResponse{Versions: vs}, nil
}

func (a *ArtifactService) GetArtifactVersion(ctx context.Context, req *artifact.GetArtifactVersionRequest) (*artifact.GetArtifactVersionResponse, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	ver, rec, err := a.resolveRecord(ctx, req.SessionID, req.FileName, req.Version)
	if err != nil {
		return nil, err
	}
	return &artifact.GetArtifactVersionResponse{
		ArtifactVersion: &artifact.ArtifactVersion{
			Version:        ver,
			CanonicalURI:   "file://" + rec.StoragePath,
			CustomMetadata: map[string]any{"sha256": rec.SHA256},
			CreateTime:     time.Unix(0, rec.CreatedAtNS),
			MimeType:       rec.MimeType,
		},
	}, nil
}

func (a *ArtifactService) listVersions(ctx context.Context, sessionID, fileName string) ([]int64, error) {
	recs, err := a.store.ListArtifacts(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	prefix := sessionID + "::" + fileName + "::"
	var vs []int64
	for _, r := range recs {
		if strings.HasPrefix(r.ArtifactID, prefix) {
			if v, err := strconv.ParseInt(strings.TrimPrefix(r.ArtifactID, prefix), 10, 64); err == nil {
				vs = append(vs, v)
			}
		}
	}
	sort.Slice(vs, func(i, j int) bool { return vs[i] < vs[j] })
	return vs, nil
}

func (a *ArtifactService) resolveVersion(ctx context.Context, sessionID, fileName string, reqVer *int64) (int64, error) {
	if reqVer != nil {
		return *reqVer, nil
	}
	vs, err := a.listVersions(ctx, sessionID, fileName)
	if err != nil {
		return 0, err
	}
	if len(vs) == 0 {
		return 0, store.ErrNotFound
	}
	return vs[len(vs)-1], nil
}

func formatArtifactID(sessionID, fileName string, version int64) string {
	return fmt.Sprintf("%s::%s::%d", sessionID, fileName, version)
}

func cutLast(s, sep string) (string, string, bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
}
