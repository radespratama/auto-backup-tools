package storage

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/transfermanager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"tools-client-backup/internal/config"
)

// S3 implements Destination for any S3-compatible object storage
// (Cloudflare R2, AWS S3, MinIO, Backblaze B2, Silo/NEO Object Storage).
type S3 struct {
	cfg      config.S3Config
	client   *s3.Client
	uploader *transfermanager.Client
}

func NewS3(ctx context.Context, cfg config.S3Config) (*S3, error) {
	awsCfg, err := awsconfig.LoadDefaultConfig(
		ctx,
		awsconfig.WithRegion(cfg.Region),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(
			cfg.AccessKeyID,
			cfg.SecretAccessKey,
			"",
		)),
		// Only send trailing checksums when required by the operation; avoids
		// incompatibilities with Cloudflare R2 and self-hosted S3 gateways.
		awsconfig.WithRequestChecksumCalculation(aws.RequestChecksumCalculationWhenRequired),
		awsconfig.WithResponseChecksumValidation(aws.ResponseChecksumValidationWhenRequired),
	)
	if err != nil {
		return nil, fmt.Errorf("load S3 config: %w", err)
	}

	client := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		o.UsePathStyle = cfg.ForcePathStyle
		if cfg.Endpoint != "" {
			o.BaseEndpoint = aws.String(cfg.Endpoint)
		}
	})

	return &S3{
		cfg:      cfg,
		client:   client,
		uploader: transfermanager.New(client),
	}, nil
}

func (s *S3) Mode() string {
	return config.StorageModeS3
}

func (s *S3) TargetSummary() string {
	if s.cfg.Prefix != "" {
		return fmt.Sprintf("s3://%s/%s", s.cfg.Bucket, s.cfg.Prefix)
	}
	return fmt.Sprintf("s3://%s", s.cfg.Bucket)
}

func (s *S3) objectKey(name string) string {
	if s.cfg.Prefix == "" {
		return name
	}
	return s.cfg.Prefix + "/" + name
}

func (s *S3) Check(ctx context.Context) error {
	// ListObjectsV2 with MaxKeys=1 verifies both bucket reachability and list permission
	// on the configured prefix (works even with prefix-scoped IAM/R2 tokens where HeadBucket may be denied).
	_, err := s.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
		Bucket:  aws.String(s.cfg.Bucket),
		Prefix:  aws.String(s.objectKey("")),
		MaxKeys: aws.Int32(1),
	})
	if err != nil {
		return fmt.Errorf("cannot access S3 target %s: %w", s.TargetSummary(), err)
	}
	return nil
}

func (s *S3) List(ctx context.Context, namePrefix string) ([]RemoteFile, error) {
	fullPrefix := s.objectKey(namePrefix)

	var result []RemoteFile
	paginator := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{
		Bucket: aws.String(s.cfg.Bucket),
		Prefix: aws.String(fullPrefix),
	})

	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list S3 objects under %q: %w", fullPrefix, err)
		}
		for _, obj := range page.Contents {
			key := aws.ToString(obj.Key)
			if key == "" || strings.HasSuffix(key, "/") {
				continue
			}
			// Keep only direct children under the configured prefix.
			rel := key
			if s.cfg.Prefix != "" {
				rel = strings.TrimPrefix(key, s.cfg.Prefix+"/")
			}
			if strings.Contains(rel, "/") {
				continue
			}
			name := path.Base(rel)
			if namePrefix != "" && !strings.HasPrefix(name, namePrefix) {
				continue
			}
			result = append(result, RemoteFile{
				ID:         key,
				Name:       name,
				SizeBytes:  aws.ToInt64(obj.Size),
				ModifiedAt: aws.ToTime(obj.LastModified),
			})
		}
	}

	return result, nil
}

func (s *S3) Upload(ctx context.Context, req UploadRequest) (UploadResult, error) {
	file, err := os.Open(req.LocalPath)
	if err != nil {
		return UploadResult{}, fmt.Errorf("open local backup file: %w", err)
	}
	defer file.Close()

	key := s.objectKey(req.RemoteName)
	contentType := req.ContentType
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	metadata := map[string]string{}
	if req.SHA256 != "" {
		metadata["sha256"] = req.SHA256
	}

	_, err = s.uploader.UploadObject(ctx, &transfermanager.UploadObjectInput{
		Bucket:      aws.String(s.cfg.Bucket),
		Key:         aws.String(key),
		Body:        file,
		ContentType: aws.String(contentType),
		Metadata:    metadata,
	})
	if err != nil {
		return UploadResult{}, fmt.Errorf("upload S3 object %q: %w", key, err)
	}

	if req.ExpectedSize > 0 {
		head, headErr := s.client.HeadObject(ctx, &s3.HeadObjectInput{
			Bucket: aws.String(s.cfg.Bucket),
			Key:    aws.String(key),
		})
		if headErr != nil {
			var respErr *smithyhttp.ResponseError
			// Write-only IAM policies may deny HeadObject (403); fail on all other errors.
			if !errors.As(headErr, &respErr) || (respErr.HTTPStatusCode() != http.StatusForbidden && respErr.HTTPStatusCode() != http.StatusMethodNotAllowed) {
				return UploadResult{}, fmt.Errorf("verify uploaded S3 object %q: %w", key, headErr)
			}
		} else if head.ContentLength != nil && *head.ContentLength != req.ExpectedSize {
			return UploadResult{}, fmt.Errorf("S3 uploaded size mismatch for %q: local=%d remote=%d", key, req.ExpectedSize, *head.ContentLength)
		}
	}

	return UploadResult{
		ID:       key,
		Location: fmt.Sprintf("s3://%s/%s", s.cfg.Bucket, key),
	}, nil
}

func (s *S3) Delete(ctx context.Context, id string) error {
	_, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(s.cfg.Bucket),
		Key:    aws.String(id),
	})
	if err != nil {
		return fmt.Errorf("delete S3 object %q: %w", id, err)
	}
	return nil
}
