package repository

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	sharedopenai "github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	"github.com/google/uuid"
)

const siwcHostIDFileName = ".siwc-host-id"

type siwcHostIdentity struct {
	path string
}

// NewSIWCHostIdentity constructs the file-backed SIWC host identity adapter.
func NewSIWCHostIdentity(cfg *config.Config) ports.SIWCHostIdentity {
	return &siwcHostIdentity{path: resolveSIWCHostIDPath(cfg)}
}

func (h *siwcHostIdentity) HostID(ctx context.Context) (string, error) {
	if h == nil || h.path == "" {
		return "", errors.New("SIWC host identity is unavailable")
	}
	if ctx == nil {
		return "", errors.New("context is nil")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	data, err := os.ReadFile(h.path)
	if err == nil {
		return parseSIWCHostIDFile(data, h.path)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read SIWC host id file %s: %w", h.path, err)
	}

	if err := os.MkdirAll(filepath.Dir(h.path), 0o700); err != nil {
		return "", fmt.Errorf("create SIWC host id directory: %w", err)
	}
	candidate := newSIWCHostID()
	tempPath := filepath.Join(filepath.Dir(h.path), fmt.Sprintf(".%s.tmp-%s", siwcHostIDFileName, uuid.NewString()))
	temp, err := os.OpenFile(tempPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("create SIWC host id temporary file: %w", err)
	}
	defer func() {
		_ = os.Remove(tempPath)
	}()
	if _, err := temp.WriteString(candidate); err != nil {
		_ = temp.Close()
		return "", fmt.Errorf("write SIWC host id temporary file: %w", err)
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return "", fmt.Errorf("sync SIWC host id temporary file: %w", err)
	}
	if err := temp.Close(); err != nil {
		return "", fmt.Errorf("close SIWC host id temporary file: %w", err)
	}

	if err := os.Link(tempPath, h.path); err == nil {
		return candidate, nil
	} else if !errors.Is(err, os.ErrExist) && !os.IsExist(err) {
		return "", fmt.Errorf("atomically create SIWC host id file %s: %w", h.path, err)
	}

	data, err = os.ReadFile(h.path)
	if err != nil {
		return "", fmt.Errorf("read concurrently created SIWC host id file %s: %w", h.path, err)
	}
	return parseSIWCHostIDFile(data, h.path)
}

func resolveSIWCHostIDPath(cfg *config.Config) string {
	var nodeID, configuredPath string
	if cfg != nil {
		nodeID = strings.TrimSpace(cfg.Deployment.NodeID)
		configuredPath = strings.TrimSpace(cfg.Deployment.NodeIDFile)
	}
	dir := ""
	if configuredPath != "" {
		dir = filepath.Dir(configuredPath)
	} else {
		dir = strings.TrimSpace(os.Getenv("DATA_DIR"))
		if dir == "" {
			if info, err := os.Stat("/app/data"); err == nil && info.IsDir() {
				dir = "/app/data"
			} else {
				dir = "."
			}
		}
	}
	name := siwcHostIDFileName
	if nodeID != "" {
		name += "." + sanitizeSIWCNodeIDFilename(nodeID)
	}
	return filepath.Join(dir, name)
}

func sanitizeSIWCNodeIDFilename(value string) string {
	var b strings.Builder
	safe := true
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			_, _ = b.WriteRune(r)
		} else {
			safe = false
			_ = b.WriteByte('_')
		}
	}
	sanitized := strings.Trim(b.String(), ". ")
	if sanitized == "" || sanitized == "." || sanitized == ".." {
		safe = false
		sanitized = "node"
	}
	if !safe {
		sum := sha256.Sum256([]byte(value))
		sanitized += "-" + hex.EncodeToString(sum[:8])
	}
	return sanitized
}

func newSIWCHostID() string { return "urn:uuid:" + strings.ToLower(uuid.New().String()) }

func parseSIWCHostIDFile(data []byte, path string) (string, error) {
	hostID := strings.TrimSpace(string(data))
	if err := sharedopenai.ValidateSIWCHostID(hostID); err != nil || !strings.HasPrefix(hostID, sharedopenai.SIWCUUIDHostPrefix) {
		return "", fmt.Errorf("invalid SIWC host id file %s", path)
	}
	return hostID, nil
}

var _ ports.SIWCHostIdentity = (*siwcHostIdentity)(nil)
