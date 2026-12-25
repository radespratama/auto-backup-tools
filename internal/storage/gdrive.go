package storage

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/drive/v3"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"

	"tools-client-backup/internal/config"
)

// GDriveScope grants access to manage backups inside an existing Google Drive folder.
const GDriveScope = drive.DriveScope

// GDriveScopeFor resolves a configured scope name ("drive.file" or "drive") to its Google OAuth scope URL.
func GDriveScopeFor(scopeName string) string {
	if strings.EqualFold(strings.TrimSpace(scopeName), config.GDriveScopeFile) {
		return drive.DriveFileScope
	}
	return drive.DriveScope
}

// GDrive implements Destination backed by Google Drive v3 using OAuth2 user refresh tokens.
type GDrive struct {
	cfg        config.GDriveConfig
	service    *drive.Service
	folderName string
}

// BuildGDriveOAuthConfig returns the OAuth2 config with default scope.
func BuildGDriveOAuthConfig(clientID, clientSecret, redirectURL string) *oauth2.Config {
	return BuildGDriveOAuthConfigWithScope(clientID, clientSecret, redirectURL, config.GDriveScopeFull)
}

// BuildGDriveOAuthConfigWithScope returns the OAuth2 config used both for runtime token refresh
// and for the interactive "auth gdrive" helper with the requested scope ("drive.file" or "drive").
func BuildGDriveOAuthConfigWithScope(clientID, clientSecret, redirectURL, scopeName string) *oauth2.Config {
	return &oauth2.Config{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		RedirectURL:  redirectURL,
		Scopes:       []string{GDriveScopeFor(scopeName)},
		Endpoint:     google.Endpoint,
	}
}

func newGDriveTokenHTTPClient() *http.Client {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// Prefer tcp4 to avoid broken VPS IPv6 routes stalling Google OAuth refreshes.
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err == nil && !strings.Contains(host, ":") {
			conn, dialErr := dialer.DialContext(ctx, "tcp4", addr)
			if dialErr == nil {
				return conn, nil
			}
			if fbConn, fbErr := dialer.DialContext(ctx, network, addr); fbErr == nil {
				return fbConn, nil
			}
			return nil, dialErr
		}
		return dialer.DialContext(ctx, network, addr)
	}
	return &http.Client{
		Timeout:   30 * time.Second,
		Transport: transport,
	}
}

func NewGDrive(ctx context.Context, cfg config.GDriveConfig) (*GDrive, error) {
	oauthCfg := BuildGDriveOAuthConfigWithScope(cfg.ClientID, cfg.ClientSecret, "http://127.0.0.1:8085/callback", cfg.Scope)
	// Bind TokenSource to a background context with a bounded HTTP client so long-running
	// daemon token refreshes are never tied to an expired initialization context.
	tokenCtx := context.WithValue(context.Background(), oauth2.HTTPClient, newGDriveTokenHTTPClient())
	tokenSource := oauthCfg.TokenSource(tokenCtx, &oauth2.Token{
		RefreshToken: cfg.RefreshToken,
	})

	srv, err := drive.NewService(ctx, option.WithTokenSource(tokenSource))
	if err != nil {
		return nil, fmt.Errorf("create google drive service: %w", err)
	}

	return &GDrive{
		cfg:     cfg,
		service: srv,
	}, nil
}

// newGDriveWithEndpoint constructs a GDrive destination pointed at a custom HTTP endpoint (for tests).
func newGDriveWithEndpoint(ctx context.Context, cfg config.GDriveConfig, endpoint string, httpClient *http.Client) (*GDrive, error) {
	srv, err := drive.NewService(
		ctx,
		option.WithEndpoint(endpoint),
		option.WithHTTPClient(httpClient),
		option.WithoutAuthentication(),
	)
	if err != nil {
		return nil, err
	}
	return &GDrive{cfg: cfg, service: srv}, nil
}

func (g *GDrive) Mode() string {
	return config.StorageModeGDrive
}

func (g *GDrive) TargetSummary() string {
	if g.folderName != "" {
		return fmt.Sprintf("gdrive://%s (%s)", g.folderName, g.cfg.FolderID)
	}
	return fmt.Sprintf("gdrive://%s", g.cfg.FolderID)
}

func (g *GDrive) Check(ctx context.Context) error {
	f, err := g.service.Files.Get(g.cfg.FolderID).
		Context(ctx).
		SupportsAllDrives(true).
		Fields("id, name, mimeType, trashed").
		Do()
	if err != nil {
		return fmt.Errorf("cannot access google drive folder %q: %w", g.cfg.FolderID, err)
	}
	if f.Trashed {
		return fmt.Errorf("google drive folder %q (%s) is in trash", f.Name, f.Id)
	}
	if f.MimeType != "application/vnd.google-apps.folder" {
		return fmt.Errorf("GDRIVE_FOLDER_ID %q points to %q (%s), not a folder", g.cfg.FolderID, f.Name, f.MimeType)
	}
	g.folderName = f.Name
	return nil
}

func escapeDriveQuery(val string) string {
	val = strings.ReplaceAll(val, `\`, `\\`)
	return strings.ReplaceAll(val, `'`, `\'`)
}

func (g *GDrive) List(ctx context.Context, namePrefix string) ([]RemoteFile, error) {
	query := fmt.Sprintf("'%s' in parents and trashed = false", escapeDriveQuery(g.cfg.FolderID))
	if namePrefix != "" {
		query += fmt.Sprintf(" and name contains '%s'", escapeDriveQuery(namePrefix))
	}

	var result []RemoteFile
	pageToken := ""
	for {
		call := g.service.Files.List().
			Context(ctx).
			Q(query).
			SupportsAllDrives(true).
			IncludeItemsFromAllDrives(true).
			PageSize(1000).
			Fields("nextPageToken, files(id, name, size, modifiedTime)")
		if pageToken != "" {
			call = call.PageToken(pageToken)
		}

		resp, err := call.Do()
		if err != nil {
			return nil, fmt.Errorf("list google drive files: %w", err)
		}

		for _, f := range resp.Files {
			if namePrefix != "" && !strings.HasPrefix(f.Name, namePrefix) {
				continue
			}
			var modTime time.Time
			if f.ModifiedTime != "" {
				modTime, _ = time.Parse(time.RFC3339, f.ModifiedTime)
			}
			result = append(result, RemoteFile{
				ID:         f.Id,
				Name:       f.Name,
				SizeBytes:  f.Size,
				ModifiedAt: modTime,
			})
		}

		if resp.NextPageToken == "" {
			break
		}
		pageToken = resp.NextPageToken
	}

	return result, nil
}

func (g *GDrive) Upload(ctx context.Context, req UploadRequest) (UploadResult, error) {
	file, err := os.Open(req.LocalPath)
	if err != nil {
		return UploadResult{}, fmt.Errorf("open local backup file: %w", err)
	}
	defer file.Close()

	contentType := req.ContentType
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	meta := &drive.File{
		Name:    req.RemoteName,
		Parents: []string{g.cfg.FolderID},
	}
	if req.SHA256 != "" {
		meta.Description = "sha256:" + req.SHA256
	}

	// Media uses Google Drive's resumable chunked upload automatically for large files.
	created, err := g.service.Files.Create(meta).
		Context(ctx).
		SupportsAllDrives(true).
		Media(file, googleapi.ContentType(contentType)).
		Fields("id, name, size, md5Checksum, webViewLink").
		Do()
	if err != nil {
		return UploadResult{}, fmt.Errorf("upload to google drive: %w", err)
	}
	if req.ExpectedSize > 0 && created.Size > 0 && created.Size != req.ExpectedSize {
		return UploadResult{}, fmt.Errorf("google drive uploaded size mismatch for %q: local=%d remote=%d", created.Name, req.ExpectedSize, created.Size)
	}

	loc := created.WebViewLink
	if loc == "" {
		loc = fmt.Sprintf("gdrive://%s/%s", g.cfg.FolderID, created.Name)
	}
	return UploadResult{
		ID:       created.Id,
		Location: loc,
	}, nil
}

func (g *GDrive) Delete(ctx context.Context, id string) error {
	if g.cfg.DeletePermanently {
		if err := g.service.Files.Delete(id).Context(ctx).SupportsAllDrives(true).Do(); err != nil {
			return fmt.Errorf("permanently delete google drive file %s: %w", id, err)
		}
		return nil
	}

	// Default: move to Google Drive Trash so accidental retention rules remain recoverable for 30 days.
	if _, err := g.service.Files.Update(id, &drive.File{Trashed: true}).
		Context(ctx).
		SupportsAllDrives(true).
		Do(); err != nil {
		return fmt.Errorf("trash google drive file %s: %w", id, err)
	}
	return nil
}
