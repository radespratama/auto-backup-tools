package storage

import (
	"context"
	"fmt"
	"time"

	"tools-client-backup/internal/config"
)

// RemoteFile describes an existing backup artifact stored on a Destination.
type RemoteFile struct {
	ID         string
	Name       string
	SizeBytes  int64
	ModifiedAt time.Time
}

// UploadRequest describes a local file ready to be uploaded.
type UploadRequest struct {
	LocalPath    string
	RemoteName   string
	ContentType  string
	SHA256       string
	ExpectedSize int64
}

// UploadResult describes the stored remote backup object.
type UploadResult struct {
	ID       string
	Location string
}

// Destination represents a remote backup target such as Google Drive or S3/Cloudflare R2.
type Destination interface {
	// Mode returns the configured storage mode ("gdrive", "s3").
	Mode() string
	// TargetSummary returns a human-readable destination path (bucket/prefix or folder name/id).
	TargetSummary() string
	// Check validates credentials and remote folder/bucket accessibility.
	Check(ctx context.Context) error
	// List returns backup files matching namePrefix (empty lists all managed backups in the target folder/prefix).
	List(ctx context.Context, namePrefix string) ([]RemoteFile, error)
	// Upload transfers the local file to the remote destination.
	Upload(ctx context.Context, req UploadRequest) (UploadResult, error)
	// Delete removes or trashes a remote backup file by its ID.
	Delete(ctx context.Context, id string) error
}

// NewFromConfig constructs the Destination matching cfg.StorageMode.
func NewFromConfig(ctx context.Context, cfg config.Config) (Destination, error) {
	switch cfg.StorageMode {
	case config.StorageModeGDrive:
		return NewGDrive(ctx, cfg.GDrive)
	case config.StorageModeS3:
		return NewS3(ctx, cfg.S3)
	default:
		return nil, fmt.Errorf("unsupported storage mode: %s", cfg.StorageMode)
	}
}
