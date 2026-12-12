package main

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

type r2Store struct {
	client    *s3.Client
	bucket    string
	publicURL string
}

func newR2Store(ctx context.Context, appConfig appConfig) (*r2Store, error) {
	awsConfig, err := config.LoadDefaultConfig(ctx,
		config.WithRegion("auto"),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(appConfig.R2AccessKeyID, appConfig.R2SecretAccessKey, "")),
	)
	if err != nil {
		return nil, err
	}
	client := s3.NewFromConfig(awsConfig, func(options *s3.Options) {
		options.BaseEndpoint = aws.String(appConfig.R2Endpoint)
		options.UsePathStyle = true
		options.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
	})
	return &r2Store{client: client, bucket: appConfig.R2Bucket, publicURL: appConfig.R2PublicURL}, nil
}

func (s *r2Store) Put(ctx context.Context, key, contentType string, size int64, body io.Reader, expiresAt time.Time) error {
	_, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(s.bucket), Key: aws.String(key), Body: body,
		ContentLength: aws.Int64(size), ContentType: aws.String(contentType),
		CacheControl: aws.String("no-store"),
		Metadata:     map[string]string{"expires-at": strconv.FormatInt(expiresAt.Unix(), 10)},
	}, func(o *s3.Options) {
		// An HTTP upload cannot rewind for signing or retries.
		o.APIOptions = append(o.APIOptions, v4.SwapComputePayloadSHA256ForUnsignedPayloadMiddleware)
		o.RetryMaxAttempts = 1
	})
	return err
}

const rootPrefix = "tc/v2/"

var uploadKey = regexp.MustCompile(`^tc/v2/([a-f0-9]{64})/[0-9]{19}-([0-9]{10})-[A-Za-z0-9_-]{24}([.][a-z0-9]{2,5})$`)

func (s *r2Store) scan(ctx context.Context, prefix string, visit func(uploadRecord) error) error {
	pages := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{Bucket: &s.bucket, Prefix: &prefix})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return err
		}
		for _, obj := range page.Contents {
			key := aws.ToString(obj.Key)
			parts := uploadKey.FindStringSubmatch(key)
			if parts == nil || !strings.HasPrefix(key, prefix) {
				continue
			}
			expiry, _ := strconv.ParseInt(parts[2], 10, 64)
			mimeType := mimeForExtension(parts[3])
			if mimeType == "" {
				continue
			}
			rec := uploadRecord{Key: key, URL: s.PublicURL(key), ContentType: mimeType, Size: aws.ToInt64(obj.Size), ExpiresAt: time.Unix(expiry, 0).UTC()}
			if err := visit(rec); err != nil {
				return err
			}
		}
	}
	return nil
}
func (s *r2Store) List(ctx context.Context, owner string) ([]uploadRecord, error) {
	if len(owner) != 64 {
		return nil, fmt.Errorf("invalid owner")
	}
	items := []uploadRecord{}
	err := s.scan(ctx, rootPrefix+owner+"/", func(item uploadRecord) error { items = append(items, item); return nil })
	return items, err
}

func (s *r2Store) Delete(ctx context.Context, key string) error {
	if !uploadKey.MatchString(key) {
		return fmt.Errorf("refusing to delete key outside tc prefix")
	}
	_, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)})
	return err
}

func (s *r2Store) DeleteExpired(ctx context.Context, now time.Time) (int, error) {
	deleted := 0
	err := s.scan(ctx, rootPrefix, func(item uploadRecord) error {
		if now.Before(item.ExpiresAt) {
			return nil
		}
		if err := s.Delete(ctx, item.Key); err != nil {
			return err
		}
		deleted++
		return nil
	})
	return deleted, err
}

func (s *r2Store) PublicURL(key string) string {
	parts := strings.Split(key, "/")
	for index := range parts {
		parts[index] = url.PathEscape(parts[index])
	}
	return s.publicURL + "/" + strings.Join(parts, "/")
}
